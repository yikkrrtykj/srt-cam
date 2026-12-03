use std::io::{BufRead, BufReader, Write};
use std::net::{SocketAddr, TcpListener, TcpStream};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{mpsc, Arc};
use std::thread;
use std::time::{Duration, Instant};

use crate::fps::FpsReader;
use crate::latency::LatencyTracker;
use crate::preview::PreviewHub;
use crate::ring::RingQueue;
use crate::telemetry::{monotonic_now_ns, EngineTelemetry};
use crate::ts_cc::TsCcMeter;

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
    for conn in listener.incoming() {
        if deps.shutdown.load(Ordering::Relaxed) {
            break;
        }
        let Ok(stream) = conn else {
            continue;
        };
        let d = Arc::clone(&deps);
        let _ = thread::Builder::new()
            .name("srt-api-req".to_string())
            .spawn(move || handle_client(stream, d));
    }
}

fn handle_client(mut stream: TcpStream, deps: Arc<HttpApiDeps>) {
    let _ = stream.set_read_timeout(Some(Duration::from_secs(2)));
    let _ = stream.set_write_timeout(Some(Duration::from_secs(3)));

    let request_line = {
        let mut reader = BufReader::new(&stream);
        let mut line = String::new();
        if reader.read_line(&mut line).unwrap_or(0) == 0 {
            return;
        }
        let mut hdr = String::new();
        for _ in 0..64 {
            hdr.clear();
            let n = reader.read_line(&mut hdr).unwrap_or(0);
            if n == 0 || hdr == "\r\n" || hdr == "\n" {
                break;
            }
        }
        line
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
            match serde_json::to_vec(&snap) {
                Ok(body) => {
                    let _ = write_simple(&mut stream, 200, "OK", "application/json", &body);
                }
                Err(_) => {
                    let _ = write_simple(
                        &mut stream,
                        500,
                        "Internal Server Error",
                        "text/plain",
                        b"json encode error\n",
                    );
                }
            }
        }
        "/v1/healthz" | "/healthz" => {
            let fps = deps.fps.fps(monotonic_now_ns());
            let app = deps.ring.accounting_snapshot();
            let snap = deps.telemetry.health_snapshot(
                fps,
                deps.preview.viewer_count(),
                app.rx_ok_pkts,
                app.rx_ok_bytes,
            );
            if let Ok(body) = serde_json::to_vec(&snap) {
                let _ = write_simple(&mut stream, 200, "OK", "application/json", &body);
            }
        }
        "/v1/ts" | "/ts" => {
            handle_ts_stream(&mut stream, &deps);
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
    let _ = stream.flush();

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

fn write_simple(
    stream: &mut TcpStream,
    code: u16,
    reason: &str,
    content_type: &str,
    body: &[u8],
) -> std::io::Result<()> {
    let header = format!(
        "HTTP/1.1 {code} {reason}\r\n\
         Content-Type: {content_type}\r\n\
         Content-Length: {}\r\n\
         Cache-Control: no-store\r\n\
         Connection: close\r\n\r\n",
        body.len()
    );
    stream.write_all(header.as_bytes())?;
    stream.write_all(body)?;
    stream.flush()
}
