use std::net::SocketAddr;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, RwLock};
use std::thread;
use std::time::Duration;

use srt_sys::*;

use crate::config::{BondingMode, EgressMode, EngineConfig};
use crate::fps::{FpsReader, TsFpsMeter};
use crate::http_api::{HttpApiDeps, HttpApiServer};
use crate::preview::PreviewHub;
use crate::ring::RingQueue;
use crate::srt::{
    connect_live_caller, create_live_listener, ensure_srt_started, recv_msg_raw, send_msg_raw,
    srt_version_string, state_raw, SocketOpts, SrtEpoll, SrtSocket,
};
use crate::telemetry::{monotonic_now_ns, unix_now_sec, EngineTelemetry, StatsSnapshot};

/// Running native point-to-point SRT media engine instance (1-in -> 1-out, zero local UDP hops).
pub struct EngineHandle {
    ingest_addr: SocketAddr,
    egress_listen_addr: Option<SocketAddr>,
    api_server: HttpApiServer,
    shutdown: Arc<AtomicBool>,
    ring: Arc<RingQueue>,
    telemetry: Arc<EngineTelemetry>,
    fps_reader: FpsReader,
    preview_hub: Arc<PreviewHub>,
    workers: Vec<thread::JoinHandle<()>>,
}

impl EngineHandle {
    pub fn start(cfg: EngineConfig) -> Result<Self, String> {
        cfg.validate()?;
        ensure_srt_started();

        let srt_ver = srt_version_string();
        let telemetry = Arc::new(EngineTelemetry::new(cfg.channel_id.clone(), srt_ver));
        let ring = Arc::new(RingQueue::new(cfg.queue_cap));
        let preview_hub = PreviewHub::new(cfg.max_preview_viewers);
        let (fps_meter, fps_reader) = TsFpsMeter::new();
        let shutdown = Arc::new(AtomicBool::new(false));

        let active_ingest: Arc<RwLock<Option<SrtSocket>>> = Arc::new(RwLock::new(None));
        let active_egress: Arc<RwLock<Option<SrtSocket>>> = Arc::new(RwLock::new(None));

        let base_opts = SocketOpts {
            rcvbuf_bytes: cfg.rcvbuf_bytes,
            sndbuf_bytes: cfg.sndbuf_bytes,
            latency_ms: cfg.latency_ms,
            passphrase: cfg.passphrase.clone(),
            pbkeylen: cfg.pbkeylen,
            streamid: cfg.streamid.clone(),
            allow_group_connect: cfg.bonding_mode.allow_group_connect(),
            rcv_timeout_ms: 200,
            snd_timeout_ms: 200,
        };

        // 1. Bind ingest listener & register epoll synchronously before returning so a caller
        // connecting immediately after startup can never beat epoll registration.
        let ingest_listener = create_live_listener(cfg.ingest_listen, &base_opts)
            .map_err(|e| format!("bind ingest listener {}: {e}", cfg.ingest_listen))?;
        let _ = ingest_listener.set_bool(SRTO_RCVSYN, false);
        let ingest_epoll = SrtEpoll::new().map_err(|e| format!("ingest epoll create: {e}"))?;
        ingest_epoll
            .add(&ingest_listener, SRT_EPOLL_IN | SRT_EPOLL_ERR)
            .map_err(|e| format!("ingest epoll add: {e}"))?;
        let ingest_addr = ingest_listener
            .local_addr()
            .unwrap_or(cfg.ingest_listen);
        telemetry.set_src_buf(ingest_listener.inspect_buffers(cfg.rcvbuf_bytes, cfg.sndbuf_bytes));

        // 2. Bind egress listener & register epoll synchronously if running in Listener mode.
        let (egress_listener, egress_epoll, egress_listen_addr) = match &cfg.egress {
            EgressMode::Listener(addr) => {
                let ln = create_live_listener(*addr, &base_opts)
                    .map_err(|e| format!("bind egress listener {addr}: {e}"))?;
                let _ = ln.set_bool(SRTO_RCVSYN, false);
                let ep = SrtEpoll::new().map_err(|e| format!("egress epoll create: {e}"))?;
                ep.add(&ln, SRT_EPOLL_IN | SRT_EPOLL_ERR)
                    .map_err(|e| format!("egress epoll add: {e}"))?;
                let bound = ln.local_addr().unwrap_or(*addr);
                telemetry.set_dst_buf(ln.inspect_buffers(cfg.rcvbuf_bytes, cfg.sndbuf_bytes));
                (Some(ln), Some(ep), Some(bound))
            }
            EgressMode::Caller(_) => (None, None, None),
        };

        // 3. Start loopback HTTP API server (/v1/stats, /v1/ts, /v1/healthz).
        let api_server = HttpApiServer::start(
            cfg.api_listen,
            HttpApiDeps {
                telemetry: Arc::clone(&telemetry),
                ring: Arc::clone(&ring),
                fps: fps_reader.clone(),
                preview: Arc::clone(&preview_hub),
                shutdown: Arc::clone(&shutdown),
                preview_timeout: Duration::from_secs(cfg.preview_timeout_sec),
            },
        )?;

        let mut workers = Vec::with_capacity(3);

        // 4. Spawn Ingest worker thread
        {
            let telemetry = Arc::clone(&telemetry);
            let ring = Arc::clone(&ring);
            let preview_hub = Arc::clone(&preview_hub);
            let shutdown = Arc::clone(&shutdown);
            let active_ingest = Arc::clone(&active_ingest);
            let rcvbuf = cfg.rcvbuf_bytes;
            let sndbuf = cfg.sndbuf_bytes;
            let h = thread::Builder::new()
                .name("srt-ingest".to_string())
                .spawn(move || {
                    ingest_loop(
                        ingest_listener,
                        ingest_epoll,
                        rcvbuf,
                        sndbuf,
                        fps_meter,
                        telemetry,
                        ring,
                        preview_hub,
                        active_ingest,
                        shutdown,
                    );
                })
                .map_err(|e| format!("spawn ingest thread: {e}"))?;
            workers.push(h);
        }

        // 5. Spawn Egress worker thread
        {
            let telemetry = Arc::clone(&telemetry);
            let ring = Arc::clone(&ring);
            let shutdown = Arc::clone(&shutdown);
            let active_egress = Arc::clone(&active_egress);
            let egress_mode = cfg.egress.clone();
            let bonding_mode = cfg.bonding_mode;
            let opts = base_opts.clone();
            let h = thread::Builder::new()
                .name("srt-egress".to_string())
                .spawn(move || {
                    egress_loop(
                        egress_listener,
                        egress_epoll,
                        egress_mode,
                        bonding_mode,
                        opts,
                        telemetry,
                        ring,
                        active_egress,
                        shutdown,
                    );
                })
                .map_err(|e| format!("spawn egress thread: {e}"))?;
            workers.push(h);
        }

        // 6. Spawn 500ms native libsrt stats sampler thread
        {
            let telemetry = Arc::clone(&telemetry);
            let shutdown = Arc::clone(&shutdown);
            let active_ingest = Arc::clone(&active_ingest);
            let active_egress = Arc::clone(&active_egress);
            let interval = Duration::from_millis(cfg.stats_interval_ms.max(100));
            let h = thread::Builder::new()
                .name("srt-stats".to_string())
                .spawn(move || {
                    stats_loop(interval, telemetry, active_ingest, active_egress, shutdown);
                })
                .map_err(|e| format!("spawn stats thread: {e}"))?;
            workers.push(h);
        }

        Ok(Self {
            ingest_addr,
            egress_listen_addr,
            api_server,
            shutdown,
            ring,
            telemetry,
            fps_reader,
            preview_hub,
            workers,
        })
    }

    pub fn ingest_addr(&self) -> SocketAddr {
        self.ingest_addr
    }

    pub fn egress_listen_addr(&self) -> Option<SocketAddr> {
        self.egress_listen_addr
    }

    pub fn api_addr(&self) -> SocketAddr {
        self.api_server.bound_addr()
    }

    pub fn snapshot(&self) -> StatsSnapshot {
        self.telemetry.stats_snapshot(
            self.fps_reader.fps(monotonic_now_ns()),
            self.preview_hub.viewer_count(),
            self.ring.depth(),
            self.ring.cap(),
            self.ring.dropped_total(),
        )
    }

    pub fn stop(&mut self) {
        self.shutdown.store(true, Ordering::Relaxed);
        self.ring.close();
        self.api_server.stop();
        for h in self.workers.drain(..) {
            let _ = h.join();
        }
    }
}

impl Drop for EngineHandle {
    fn drop(&mut self) {
        self.stop();
    }
}

#[allow(clippy::too_many_arguments)]
fn ingest_loop(
    listener: SrtSocket,
    epoll: SrtEpoll,
    rcvbuf: i32,
    sndbuf: i32,
    mut fps_meter: TsFpsMeter,
    telemetry: Arc<EngineTelemetry>,
    ring: Arc<RingQueue>,
    preview_hub: Arc<PreviewHub>,
    active_ingest: Arc<RwLock<Option<SrtSocket>>>,
    shutdown: Arc<AtomicBool>,
) {
    let mut recv_buf = vec![0u8; 2048];

    while !shutdown.load(Ordering::Relaxed) {
        let accepted = match listener.accept() {
            Ok(pair) => pair,
            Err(_) => {
                let events = match epoll.wait(150) {
                    Ok(ev) => ev,
                    Err(_) => continue,
                };
                if events.is_empty() {
                    continue;
                }
                match listener.accept() {
                    Ok(pair) => pair,
                    Err(_) => continue,
                }
            }
        };
        let (sock, peer_opt) = accepted;

        let _ = sock.set_bool(SRTO_RCVSYN, true);
        let _ = sock.set_bool(SRTO_SNDSYN, true);
        sock.set_io_timeouts(200, 200);
        let raw_fd = sock.raw();
        let is_group = sock.is_group();
        let bonding_mode = sock.group_type_str().to_string();
        let peer_ip = peer_opt
            .map(|a| a.ip().to_string())
            .filter(|s| !s.is_empty())
            .unwrap_or_else(|| sock.peer_ip_string());
        let encrypted = sock.is_encrypted(true);
        let buf_inspect = sock.inspect_buffers(rcvbuf, sndbuf);

        eprintln!(
            "[srt-engine] ingest connected peer={} group={} mode={} rcvbuf={}/{} (capped={})",
            peer_ip,
            is_group,
            if bonding_mode.is_empty() {
                "single"
            } else {
                &bonding_mode
            },
            buf_inspect.udp_rcv_eff,
            buf_inspect.udp_rcv_req,
            buf_inspect.rcv_capped
        );

        {
            let mut slot = active_ingest.write().unwrap();
            *slot = Some(sock);
        }
        telemetry.on_ingest_connected(peer_ip, encrypted, is_group, bonding_mode, buf_inspect);
        fps_meter.reset();

        while !shutdown.load(Ordering::Relaxed) {
            match recv_msg_raw(raw_fd, &mut recv_buf) {
                Ok(0) => continue,
                Ok(n) => {
                    let payload = &recv_buf[..n];
                    let now_ns = monotonic_now_ns();
                    fps_meter.observe(payload, now_ns);
                    telemetry.record_ingest_packet(n, unix_now_sec());

                    let pkt: Arc<[u8]> = Arc::from(payload);
                    preview_hub.broadcast(&pkt);
                    // Non-blocking push into bounded ring queue; slow/disconnected egress NEVER stalls ingest.
                    ring.push(pkt);
                }
                Err(err) if err.is_timeout_or_wouldblock() => {
                    let st = state_raw(raw_fd);
                    if st >= SRTS_BROKEN {
                        break;
                    }
                    continue;
                }
                Err(err) => {
                    eprintln!("[srt-engine] ingest session ended: {err}");
                    break;
                }
            }
        }

        let finished_sock = {
            let mut slot = active_ingest.write().unwrap();
            slot.take()
        };
        telemetry.on_ingest_disconnected(finished_sock.as_ref());
        drop(finished_sock);
        fps_meter.reset();
        eprintln!("[srt-engine] ingest disconnected");
    }
}

#[allow(clippy::too_many_arguments)]
fn egress_loop(
    listener_opt: Option<SrtSocket>,
    epoll_opt: Option<SrtEpoll>,
    mode: EgressMode,
    bonding_mode: BondingMode,
    opts: SocketOpts,
    telemetry: Arc<EngineTelemetry>,
    ring: Arc<RingQueue>,
    active_egress: Arc<RwLock<Option<SrtSocket>>>,
    shutdown: Arc<AtomicBool>,
) {
    match mode {
        EgressMode::Listener(_) => {
            let (Some(listener), Some(epoll)) = (listener_opt, epoll_opt) else {
                return;
            };

            while !shutdown.load(Ordering::Relaxed) {
                let accepted = match listener.accept() {
                    Ok(pair) => pair,
                    Err(_) => {
                        let events = match epoll.wait(150) {
                            Ok(ev) => ev,
                            Err(_) => continue,
                        };
                        if events.is_empty() {
                            continue;
                        }
                        match listener.accept() {
                            Ok(pair) => pair,
                            Err(_) => continue,
                        }
                    }
                };
                let (sock, peer_opt) = accepted;
                run_egress_session(
                    sock,
                    peer_opt.map(|a| a.ip().to_string()),
                    &opts,
                    &telemetry,
                    &ring,
                    &active_egress,
                    &shutdown,
                );
            }
        }
        EgressMode::Caller(targets) => {
            let mut backoff_ms = 300u64;
            while !shutdown.load(Ordering::Relaxed) {
                match connect_live_caller(&targets, bonding_mode, &opts) {
                    Ok(sock) => {
                        backoff_ms = 300;
                        let peer_hint = targets.first().map(|a| a.ip().to_string());
                        run_egress_session(
                            sock,
                            peer_hint,
                            &opts,
                            &telemetry,
                            &ring,
                            &active_egress,
                            &shutdown,
                        );
                    }
                    Err(err) => {
                        telemetry.record_egress_send_err(format!("connect failed: {err}"));
                        let mut slept = 0u64;
                        while slept < backoff_ms && !shutdown.load(Ordering::Relaxed) {
                            thread::sleep(Duration::from_millis(50));
                            slept += 50;
                        }
                        backoff_ms = (backoff_ms * 2).min(2000);
                    }
                }
            }
        }
    }
}

fn run_egress_session(
    sock: SrtSocket,
    peer_hint: Option<String>,
    opts: &SocketOpts,
    telemetry: &Arc<EngineTelemetry>,
    ring: &Arc<RingQueue>,
    active_egress: &Arc<RwLock<Option<SrtSocket>>>,
    shutdown: &Arc<AtomicBool>,
) {
    let _ = sock.set_bool(SRTO_RCVSYN, true);
    let _ = sock.set_bool(SRTO_SNDSYN, true);
    sock.set_io_timeouts(200, 200);
    let raw_fd = sock.raw();
    let is_group = sock.is_group();
    let bonding_mode = sock.group_type_str().to_string();
    let peer_ip = peer_hint
        .filter(|s| !s.is_empty())
        .unwrap_or_else(|| sock.peer_ip_string());
    let encrypted = sock.is_encrypted(false);
    let buf_inspect = sock.inspect_buffers(opts.rcvbuf_bytes, opts.sndbuf_bytes);

    // Flush stale queued packets if queue accumulated backlog while disconnected so decoder
    // starts cleanly at the live edge.
    let flushed = ring.flush();
    eprintln!(
        "[srt-engine] egress connected peer={} group={} mode={} sndbuf={}/{} (capped={}) flushed_stale={}",
        peer_ip,
        is_group,
        if bonding_mode.is_empty() {
            "single"
        } else {
            &bonding_mode
        },
        buf_inspect.udp_snd_eff,
        buf_inspect.udp_snd_req,
        buf_inspect.snd_capped,
        flushed
    );

    {
        let mut slot = active_egress.write().unwrap();
        *slot = Some(sock);
    }
    telemetry.on_egress_connected(peer_ip, encrypted, is_group, bonding_mode, buf_inspect);

    while !shutdown.load(Ordering::Relaxed) {
        let st = state_raw(raw_fd);
        if st >= SRTS_BROKEN {
            break;
        }
        let Some(pkt) = ring.pop_timeout(Duration::from_millis(150)) else {
            continue;
        };
        // Strict send error checking — NEVER ignore srt_sendmsg2 return value!
        match send_msg_raw(raw_fd, &pkt) {
            Ok(n) => {
                telemetry.record_egress_send_ok(n);
            }
            Err(err) => {
                telemetry.record_egress_send_err(err.to_string());
                if err.is_fatal_disconnect() || state_raw(raw_fd) >= SRTS_BROKEN {
                    eprintln!("[srt-engine] egress session ended: {err}");
                    break;
                }
            }
        }
    }

    let finished_sock = {
        let mut slot = active_egress.write().unwrap();
        slot.take()
    };
    telemetry.on_egress_disconnected(finished_sock.as_ref());
    drop(finished_sock);
    eprintln!("[srt-engine] egress disconnected");
}

fn stats_loop(
    interval: Duration,
    telemetry: Arc<EngineTelemetry>,
    active_ingest: Arc<RwLock<Option<SrtSocket>>>,
    active_egress: Arc<RwLock<Option<SrtSocket>>>,
    shutdown: Arc<AtomicBool>,
) {
    let step = Duration::from_millis(50);
    while !shutdown.load(Ordering::Relaxed) {
        let mut elapsed = Duration::ZERO;
        while elapsed < interval && !shutdown.load(Ordering::Relaxed) {
            thread::sleep(step);
            elapsed += step;
        }
        if shutdown.load(Ordering::Relaxed) {
            break;
        }
        {
            let guard = active_ingest.read().unwrap();
            if let Some(ref sock) = *guard {
                telemetry.poll_ingest(sock);
            }
        }
        {
            let guard = active_egress.read().unwrap();
            if let Some(ref sock) = *guard {
                telemetry.poll_egress(sock);
            }
        }
    }
}
