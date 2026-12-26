use std::io::{IoSlice, Read, Write};
use std::net::{SocketAddr, TcpListener, TcpStream};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{mpsc, Arc, Mutex};
use std::thread;
use std::time::{Duration, Instant};

use serde::Serialize;

use crate::fps::FpsReader;
use crate::latency::LatencyTracker;
use crate::preview::PreviewHub;
use crate::ring::RingQueue;
use crate::telemetry::{monotonic_now_ns, EngineTelemetry};
use crate::ts_cc::TsCcReader;

const API_WORKERS: usize = 4;
const API_QUEUE_CAP: usize = 32;

pub struct HttpApiDeps {
    pub telemetry: Arc<EngineTelemetry>,
    pub ring: Arc<RingQueue>,
    pub fps: FpsReader,
    pub ingest_ts: TsCcReader,
    pub egress_ts: TsCcReader,
    pub latency: Arc<LatencyTracker>,
    pub preview: Arc<PreviewHub>,
    pub shutdown: Arc<AtomicBool>,
    pub preview_timeout: Duration,
}

pub struct HttpApiServer {
    bound_addr: SocketAddr,
    shutdown: Arc<AtomicBool>,
    handle: Option<thread::JoinHandle<()>>,
}

impl HttpApiServer {
    pub fn start(listen_addr: SocketAddr, deps: HttpApiDeps) -> Result<Self, String> {
        let listener = TcpListener::bind(listen_addr)
            .map_err(|e| format!("bind api listener {listen_addr}: {e}"))?;
        listener
            .set_nonblocking(true)
            .map_err(|e| format!("api set_nonblocking: {e}"))?;
        let bound_addr = listener
            .local_addr()
            .map_err(|e| format!("api local_addr: {e}"))?;
        let shutdown = Arc::clone(&deps.shutdown);

        let handle = thread::Builder::new()
            .name("srt-api".to_string())
            .spawn(move || accept_loop(listener, Arc::new(deps)))
            .map_err(|e| format!("spawn api thread: {e}"))?;

        Ok(Self {
            bound_addr,
            shutdown,
            handle: Some(handle),
        })
    }

    pub fn bound_addr(&self) -> SocketAddr {
        self.bound_addr
    }

    pub fn stop(&mut self) {
        self.shutdown.store(true, Ordering::Release);
        if let Some(h) = self.handle.take() {
            let _ = h.join();
        }
    }
}

impl Drop for HttpApiServer {
    fn drop(&mut self) {
        self.stop();
    }
}

fn accept_loop(listener: TcpListener, deps: Arc<HttpApiDeps>) {
    let (tx, rx) = mpsc::sync_channel::<TcpStream>(API_QUEUE_CAP);
    let rx = Arc::new(Mutex::new(rx));
    let mut pool = Vec::with_capacity(API_WORKERS);
    for idx in 0..API_WORKERS {
        let rx = Arc::clone(&rx);
        let d = Arc::clone(&deps);
        if let Ok(h) = thread::Builder::new()
            .name(format!("srt-api-w{idx}"))
            .spawn(move || loop {
                let stream = {
                    let guard = rx.lock().unwrap();
                    guard.recv()
                };
                match stream {
                    Ok(stream) => handle_client(stream, Arc::clone(&d)),
                    Err(_) => break,
                }
            })
        {
            pool.push(h);
        }
    }

    while !deps.shutdown.load(Ordering::Acquire) {
        match listener.accept() {
            Ok((stream, _)) => {
                if deps.shutdown.load(Ordering::Acquire) {
                    break;
                }
                if let Err(
                    mpsc::TrySendError::Full(mut stream)
                    | mpsc::TrySendError::Disconnected(mut stream),
                ) = tx.try_send(stream)
                {
                    let _ = write_simple(
                        &mut stream,
                        503,
                        "Service Unavailable",
                        "text/plain",
                        b"server busy\n",
                        false,
                        false,
                    );
                }
            }
            Err(ref e) if e.kind() == std::io::ErrorKind::WouldBlock => {
                thread::sleep(Duration::from_millis(20));
            }
            Err(ref e) if e.kind() == std::io::ErrorKind::Interrupted => continue,
            Err(_) => {
                thread::sleep(Duration::from_millis(20));
            }
        }
    }
    drop(tx);
    for h in pool {
        let _ = h.join();
    }
}

struct ParsedRequest<'a> {
    method: &'a str,
    path: &'a str,
    keep_alive: bool,
}

fn read_request<'a>(
    stream: &mut TcpStream,
    buf: &'a mut [u8; 2048],
    deadline: Instant,
    shutdown: &AtomicBool,
) -> Option<ParsedRequest<'a>> {
    let mut used = 0usize;
    let mut header_end: Option<usize> = None;
    while used < buf.len() {
        if shutdown.load(Ordering::Acquire) {
            return None;
        }
        let now = Instant::now();
        if now >= deadline {
            return None;
        }
        let slice = deadline
            .saturating_duration_since(now)
            .min(Duration::from_millis(200))
            .max(Duration::from_millis(20));
        let _ = stream.set_read_timeout(Some(slice));
        match stream.read(&mut buf[used..]) {
            Ok(0) => break,
            Ok(n) => {
                used += n;
                if let Some(pos) = buf[..used].windows(4).position(|w| w == b"\r\n\r\n") {
                    header_end = Some(pos + 4);
                    break;
                }
                if let Some(pos) = buf[..used].windows(2).position(|w| w == b"\n\n") {
                    header_end = Some(pos + 2);
                    break;
                }
            }
            Err(ref e) if e.kind() == std::io::ErrorKind::Interrupted => continue,
            Err(ref e)
                if matches!(
                    e.kind(),
                    std::io::ErrorKind::WouldBlock | std::io::ErrorKind::TimedOut
                ) =>
            {
                if shutdown.load(Ordering::Acquire) {
                    return None;
                }
                continue;
            }
            Err(_) => return None,
        }
    }
    let end = header_end?;
    let raw_headers = std::str::from_utf8(&buf[..end]).ok()?;
    let mut lines = raw_headers.split('\n');
    let req_line = lines.next()?.trim_end_matches('\r');
    let mut parts = req_line.split_whitespace();
    let method = parts.next()?;
    let raw_target = parts.next()?;
    let version = parts.next().unwrap_or("HTTP/1.0");
    let path = raw_target.split('?').next().unwrap_or(raw_target);

    let mut conn_close = false;
    let mut conn_keep = false;
    for line in lines {
        let line = line.trim_end_matches('\r');
        if let Some((k, v)) = line.split_once(':') {
            if k.trim().eq_ignore_ascii_case("connection") {
                let lv = v.trim().to_ascii_lowercase();
                if lv.contains("close") {
                    conn_close = true;
                } else if lv.contains("keep-alive") {
                    conn_keep = true;
                }
            }
        }
    }
    let keep_alive = if conn_close {
        false
    } else if conn_keep {
        true
    } else {
        version.eq_ignore_ascii_case("HTTP/1.1")
    } && used == end;
    Some(ParsedRequest {
        method,
        path,
        keep_alive,
    })
}

fn handle_client(mut stream: TcpStream, deps: Arc<HttpApiDeps>) {
    let _ = stream.set_nodelay(true);
    let _ = stream.set_nonblocking(false);
    let _ = stream.set_write_timeout(Some(Duration::from_secs(3)));

    let mut req_buf = [0u8; 2048];
    let mut handled = 0usize;
    const MAX_KEEP_ALIVE_REQS: usize = 256;

    while !deps.shutdown.load(Ordering::Acquire) && handled < MAX_KEEP_ALIVE_REQS {
        let deadline = if handled == 0 {
            Instant::now() + Duration::from_secs(2)
        } else {
            Instant::now() + Duration::from_secs(5)
        };
        let Some(req) = read_request(&mut stream, &mut req_buf, deadline, &deps.shutdown) else {
            return;
        };
        handled += 1;
        let is_head = req.method == "HEAD";
        let is_get = req.method == "GET";
        let keep_alive = req.keep_alive && handled < MAX_KEEP_ALIVE_REQS;

        match req.path {
            "/v1/stats" if is_get => {
                // Strictly read-only: never invokes srt_bistats, never clears or mutates counters.
                let fps = deps.fps.fps(monotonic_now_ns());
                let app = deps.ring.accounting_snapshot();
                let lat = deps.latency.snapshot(app.queue_peak);
                let snap = deps.telemetry.stats_snapshot(
                    fps,
                    deps.preview.viewer_count(),
                    app,
                    deps.ingest_ts.snapshot(),
                    deps.egress_ts.snapshot(),
                    lat,
                );
                if !write_json(&mut stream, &snap, keep_alive) || !keep_alive {
                    return;
                }
            }
            "/v1/healthz" | "/healthz" if is_get || is_head => {
                let fps = deps.fps.fps(monotonic_now_ns());
                let (rx_ok_pkts, rx_ok_bytes) = deps.ring.rx_totals();
                let snap = deps.telemetry.health_snapshot(
                    fps,
                    deps.preview.viewer_count(),
                    rx_ok_pkts,
                    rx_ok_bytes,
                );
                let code = if snap.ok { 200 } else { 503 };
                let reason = if snap.ok { "OK" } else { "Service Unavailable" };
                let body = match serde_json::to_vec(&snap) {
                    Ok(b) => b,
                    Err(_) => {
                        let _ = write_simple(
                            &mut stream,
                            500,
                            "Internal Server Error",
                            "text/plain",
                            b"json encode error\n",
                            false,
                            is_head,
                        );
                        return;
                    }
                };
                if write_simple(
                    &mut stream,
                    code,
                    reason,
                    "application/json",
                    &body,
                    keep_alive,
                    is_head,
                )
                .is_err()
                    || !keep_alive
                {
                    return;
                }
            }
            "/v1/ts" | "/ts" if is_get => {
                // Check flowing and reserve bounded preview slot BEFORE spawning a streaming thread.
                if !deps.telemetry.is_flowing() {
                    let _ = write_simple(
                        &mut stream,
                        503,
                        "Service Unavailable",
                        "text/plain",
                        b"no active stream\n",
                        false,
                        false,
                    );
                    return;
                }
                let Some(sub) = deps.preview.subscribe() else {
                    let _ = write_simple(
                        &mut stream,
                        429,
                        "Too Many Requests",
                        "text/plain",
                        b"too many preview viewers\n",
                        false,
                        false,
                    );
                    return;
                };
                let d = Arc::clone(&deps);
                if thread::Builder::new()
                    .name("srt-api-ts".to_string())
                    .spawn(move || handle_ts_stream(&mut stream, sub, &d))
                    .is_err()
                {
                    return;
                }
                return;
            }
            "/v1/stats" | "/v1/ts" | "/ts" | "/v1/healthz" | "/healthz" => {
                let _ = write_simple(
                    &mut stream,
                    405,
                    "Method Not Allowed",
                    "text/plain",
                    b"method not allowed\n",
                    false,
                    is_head,
                );
                return;
            }
            _ => {
                if write_simple(
                    &mut stream,
                    404,
                    "Not Found",
                    "text/plain",
                    b"not found\n",
                    keep_alive,
                    is_head,
                )
                .is_err()
                    || !keep_alive
                {
                    return;
                }
            }
        }
    }
}

fn handle_ts_stream(
    stream: &mut TcpStream,
    sub: crate::preview::PreviewSubscription,
    deps: &HttpApiDeps,
) {
    let header = "HTTP/1.1 200 OK\r\n\
                  Content-Type: video/mp2t\r\n\
                  Cache-Control: no-store\r\n\
                  Connection: close\r\n\r\n";
    if write_all_retry(stream, header.as_bytes()).is_err() {
        return;
    }

    let deadline = Instant::now() + deps.preview_timeout;
    let mut not_flowing_since: Option<Instant> = None;
    while !deps.shutdown.load(Ordering::Acquire) && Instant::now() < deadline {
        match sub.receiver().recv_timeout(Duration::from_millis(200)) {
            Ok(pkt) => {
                not_flowing_since = None;
                if write_all_retry(stream, &pkt).is_err() {
                    break;
                }
            }
            Err(mpsc::RecvTimeoutError::Timeout) => {
                if !deps.telemetry.is_flowing() {
                    let since = not_flowing_since.get_or_insert_with(Instant::now);
                    if since.elapsed() >= Duration::from_secs(2) {
                        break;
                    }
                } else {
                    not_flowing_since = None;
                }
            }
            Err(mpsc::RecvTimeoutError::Disconnected) => break,
        }
    }
}

fn write_json<T: Serialize>(stream: &mut TcpStream, value: &T, keep_alive: bool) -> bool {
    match serde_json::to_vec(value) {
        Ok(body) => write_simple(stream, 200, "OK", "application/json", &body, keep_alive, false).is_ok(),
        Err(_) => {
            let _ = write_simple(
                stream,
                500,
                "Internal Server Error",
                "text/plain",
                b"json encode error\n",
                false,
                false,
            );
            false
        }
    }
}

fn write_all_retry(stream: &mut TcpStream, mut data: &[u8]) -> std::io::Result<()> {
    while !data.is_empty() {
        match stream.write(data) {
            Ok(0) => {
                return Err(std::io::Error::new(
                    std::io::ErrorKind::WriteZero,
                    "failed to write whole response",
                ));
            }
            Ok(n) => data = &data[n..],
            Err(ref e) if e.kind() == std::io::ErrorKind::Interrupted => continue,
            Err(e) => return Err(e),
        }
    }
    Ok(())
}

fn write_all_two(stream: &mut TcpStream, mut a: &[u8], mut b: &[u8]) -> std::io::Result<()> {
    while !a.is_empty() || !b.is_empty() {
        let res = if a.is_empty() {
            stream.write(b)
        } else if b.is_empty() {
            stream.write(a)
        } else {
            stream.write_vectored(&[IoSlice::new(a), IoSlice::new(b)])
        };
        match res {
            Ok(0) => {
                return Err(std::io::Error::new(
                    std::io::ErrorKind::WriteZero,
                    "failed to write whole response",
                ));
            }
            Ok(n) => {
                if n >= a.len() {
                    b = &b[n - a.len()..];
                    a = &[];
                } else {
                    a = &a[n..];
                }
            }
            Err(ref e) if e.kind() == std::io::ErrorKind::Interrupted => continue,
            Err(e) => return Err(e),
        }
    }
    Ok(())
}

fn write_simple(
    stream: &mut TcpStream,
    code: u16,
    reason: &str,
    content_type: &str,
    body: &[u8],
    keep_alive: bool,
    head_only: bool,
) -> std::io::Result<()> {
    let conn = if keep_alive { "keep-alive" } else { "close" };
    let mut header = [0u8; 256];
    let mut cursor = std::io::Cursor::new(&mut header[..]);
    write!(
        cursor,
        "HTTP/1.1 {code} {reason}\r\n\
         Content-Type: {content_type}\r\n\
         Content-Length: {}\r\n\
         Cache-Control: no-store\r\n\
         Connection: {conn}\r\n\r\n",
        body.len()
    )?;
    let hdr_len = cursor.position() as usize;
    if head_only {
        write_all_retry(stream, &header[..hdr_len])
    } else {
        write_all_two(stream, &header[..hdr_len], body)
    }
}
