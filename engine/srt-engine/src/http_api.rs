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
use crate::ts_cc::TsCcMeter;

const API_WORKERS: usize = 4;
const API_QUEUE_CAP: usize = 32;

pub struct HttpApiDeps {
    pub telemetry: Arc<EngineTelemetry>,
    pub ring: Arc<RingQueue>,
    pub fps: FpsReader,
    pub ingest_ts: Arc<TsCcMeter>,
    pub egress_ts: Arc<TsCcMeter>,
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
        self.shutdown.store(true, Ordering::Relaxed);
        let wake_addr = if self.bound_addr.ip().is_unspecified() {
            SocketAddr::from(([127, 0, 0, 1], self.bound_addr.port()))
        } else {
            self.bound_addr
        };
        let _ = TcpStream::connect_timeout(&wake_addr, Duration::from_millis(100));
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

    for conn in listener.incoming() {
        if deps.shutdown.load(Ordering::Relaxed) {
            break;
        }
        let Ok(stream) = conn else {
            continue;
        };
        if let Err(mpsc::TrySendError::Full(stream) | mpsc::TrySendError::Disconnected(stream)) =
            tx.try_send(stream)
        {
            let d = Arc::clone(&deps);
            let _ = thread::Builder::new()
                .name("srt-api-req".to_string())
                .spawn(move || handle_client(stream, d));
        }
    }
    drop(tx);
    for h in pool {
        let _ = h.join();
    }
}

fn read_request_line<'a>(stream: &mut TcpStream, buf: &'a mut [u8; 2048]) -> Option<&'a str> {
    let mut used = 0usize;
    while used < buf.len() {
        let n = match stream.read(&mut buf[used..]) {
            Ok(0) => break,
            Ok(n) => n,
            Err(_) => break,
        };
        used += n;
        if buf[..used].windows(4).any(|w| w == b"\r\n\r\n")
            || buf[..used].windows(2).any(|w| w == b"\n\n")
        {
            break;
        }
    }
    if used == 0 {
        return None;
    }
    let line_end = buf[..used]
        .iter()
        .position(|&b| b == b'\n')
        .unwrap_or(used);
    let line = std::str::from_utf8(&buf[..line_end]).ok()?;
    Some(line.trim_end_matches('\r'))
}

fn handle_client(mut stream: TcpStream, deps: Arc<HttpApiDeps>) {
    let _ = stream.set_nodelay(true);
    let _ = stream.set_read_timeout(Some(Duration::from_secs(2)));
    let _ = stream.set_write_timeout(Some(Duration::from_secs(3)));

    let mut req_buf = [0u8; 2048];
    let Some(request_line) = read_request_line(&mut stream, &mut req_buf) else {
        return;
    };

    let mut parts = request_line.split_whitespace();
    let method = parts.next().unwrap_or("");
    let raw_target = parts.next().unwrap_or("");
    let path = raw_target.split('?').next().unwrap_or(raw_target);

    if method != "GET" {
        let _ = write_simple(
            &mut stream,
            405,
            "Method Not Allowed",
            "text/plain",
            b"method not allowed\n",
        );
        return;
    }

    match path {
        "/v1/stats" => {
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
            write_json(&mut stream, &snap);
        }
        "/v1/healthz" | "/healthz" => {
            let fps = deps.fps.fps(monotonic_now_ns());
            let (rx_ok_pkts, rx_ok_bytes) = deps.ring.rx_totals();
            let snap = deps.telemetry.health_snapshot(
                fps,
                deps.preview.viewer_count(),
                rx_ok_pkts,
                rx_ok_bytes,
            );
            write_json(&mut stream, &snap);
        }
        "/v1/ts" | "/ts" => {
            // Offload long-lived TS streaming off the short-request worker pool.
            let _ = thread::Builder::new()
                .name("srt-api-ts".to_string())
                .spawn(move || handle_ts_stream(&mut stream, &deps));
        }
        _ => {
            let _ = write_simple(&mut stream, 404, "Not Found", "text/plain", b"not found\n");
        }
    }
}

fn handle_ts_stream(stream: &mut TcpStream, deps: &HttpApiDeps) {
    if !deps.telemetry.is_flowing() {
        let _ = write_simple(
            stream,
            503,
            "Service Unavailable",
            "text/plain",
            b"no active stream\n",
        );
        return;
    }

    let Some(sub) = deps.preview.subscribe() else {
        let _ = write_simple(
            stream,
            429,
            "Too Many Requests",
            "text/plain",
            b"too many preview viewers\n",
        );
        return;
    };

    let header = "HTTP/1.1 200 OK\r\n\
                  Content-Type: video/mp2t\r\n\
                  Cache-Control: no-store\r\n\
                  Connection: close\r\n\r\n";
    if stream.write_all(header.as_bytes()).is_err() {
        return;
    }

    let deadline = Instant::now() + deps.preview_timeout;
    while !deps.shutdown.load(Ordering::Relaxed) && Instant::now() < deadline {
        match sub.receiver().recv_timeout(Duration::from_millis(200)) {
            Ok(pkt) => {
                if stream.write_all(&pkt).is_err() {
                    break;
                }
            }
            Err(mpsc::RecvTimeoutError::Timeout) => continue,
            Err(mpsc::RecvTimeoutError::Disconnected) => break,
        }
    }
}

fn write_json<T: Serialize>(stream: &mut TcpStream, value: &T) {
    match serde_json::to_vec(value) {
        Ok(body) => {
            let _ = write_simple(stream, 200, "OK", "application/json", &body);
        }
        Err(_) => {
            let _ = write_simple(
                stream,
                500,
                "Internal Server Error",
                "text/plain",
                b"json encode error\n",
            );
        }
    }
}

fn write_all_two(stream: &mut TcpStream, mut a: &[u8], mut b: &[u8]) -> std::io::Result<()> {
    while !a.is_empty() || !b.is_empty() {
        let n = if a.is_empty() {
            stream.write(b)?
        } else if b.is_empty() {
            stream.write(a)?
        } else {
            stream.write_vectored(&[IoSlice::new(a), IoSlice::new(b)])?
        };
        if n == 0 {
            return Err(std::io::Error::new(
                std::io::ErrorKind::WriteZero,
                "failed to write whole response",
            ));
        }
        if n >= a.len() {
            b = &b[n - a.len()..];
            a = &[];
        } else {
            a = &a[n..];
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
) -> std::io::Result<()> {
    let mut header = [0u8; 256];
    let mut cursor = std::io::Cursor::new(&mut header[..]);
    write!(
        cursor,
        "HTTP/1.1 {code} {reason}\r\n\
         Content-Type: {content_type}\r\n\
         Content-Length: {}\r\n\
         Cache-Control: no-store\r\n\
         Connection: close\r\n\r\n",
        body.len()
    )?;
    let hdr_len = cursor.position() as usize;
    write_all_two(stream, &header[..hdr_len], body)
}
