use std::net::SocketAddr;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, RwLock};
use std::thread;
use std::time::Duration;

use srt_sys::*;

use crate::config::{BondingMode, EgressMode, EngineConfig};
use crate::fps::{FpsReader, TsFpsMeter};
use crate::http_api::{HttpApiDeps, HttpApiServer};
use crate::latency::LatencyTracker;
use crate::preview::PreviewHub;
use crate::ring::{ReceiverState, RingQueue};
use crate::srt::{
    connect_live_caller, create_live_listener, ensure_srt_started, recv_msg_raw, send_msg_raw,
    srt_version_string, state_raw, SocketOpts, SrtEpoll, SrtSocket,
};
use crate::telemetry::{monotonic_now_ns, unix_now_sec, EngineTelemetry, StatsSnapshot};
use crate::ts_cc::TsCcMeter;

/// Running native point-to-point SRT media engine instance (1-in -> 1-out, zero local UDP hops).
pub struct EngineHandle {
    ingest_addr: SocketAddr,
    egress_listen_addr: Option<SocketAddr>,
    api_server: HttpApiServer,
    shutdown: Arc<AtomicBool>,
    ring: Arc<RingQueue>,
    telemetry: Arc<EngineTelemetry>,
    fps_reader: FpsReader,
    ingest_ts: Arc<TsCcMeter>,
    egress_ts: Arc<TsCcMeter>,
    latency: Arc<LatencyTracker>,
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
        let ingest_ts = Arc::new(TsCcMeter::new());
        let egress_ts = Arc::new(TsCcMeter::new());
        let latency = Arc::new(LatencyTracker::new());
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

        // 1. Bind ingest listener & register epoll synchronously before returning.
        let ingest_listener = create_live_listener(cfg.ingest_listen, &base_opts)
            .map_err(|e| format!("bind ingest listener {}: {e}", cfg.ingest_listen))?;
        let _ = ingest_listener.set_bool(SRTO_RCVSYN, false);
        let ingest_epoll = SrtEpoll::new().map_err(|e| format!("ingest epoll create: {e}"))?;
        ingest_epoll
            .add(&ingest_listener, SRT_EPOLL_IN | SRT_EPOLL_ERR)
            .map_err(|e| format!("ingest epoll add: {e}"))?;
        let ingest_addr = ingest_listener.local_addr().unwrap_or(cfg.ingest_listen);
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
                ingest_ts: Arc::clone(&ingest_ts),
                egress_ts: Arc::clone(&egress_ts),
                latency: Arc::clone(&latency),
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
            let ingest_ts = Arc::clone(&ingest_ts);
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
                        ingest_ts,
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
            let egress_ts = Arc::clone(&egress_ts);
            let latency = Arc::clone(&latency);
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
                        egress_ts,
                        latency,
                        active_egress,
                        shutdown,
                    );
                })
                .map_err(|e| format!("spawn egress thread: {e}"))?;
            workers.push(h);
        }

        // 6. Spawn single-owner periodic native libsrt stats sampler thread
        {
            let telemetry = Arc::clone(&telemetry);
            let ring = Arc::clone(&ring);
            let shutdown = Arc::clone(&shutdown);
            let active_ingest = Arc::clone(&active_ingest);
            let active_egress = Arc::clone(&active_egress);
            let interval = Duration::from_millis(cfg.stats_interval_ms.max(100));
            let h = thread::Builder::new()
                .name("srt-stats".to_string())
                .spawn(move || {
                    stats_loop(
                        interval,
                        telemetry,
                        ring,
                        active_ingest,
                        active_egress,
                        shutdown,
                    );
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
            ingest_ts,
            egress_ts,
            latency,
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

    pub fn instance_id(&self) -> &str {
        self.telemetry.instance_id()
    }

    pub fn snapshot(&self) -> StatsSnapshot {
        let app = self.ring.accounting_snapshot();
        let lat = self.latency.snapshot(app.queue_peak);
        self.telemetry.stats_snapshot(
            self.fps_reader.fps(monotonic_now_ns()),
            self.preview_hub.viewer_count(),
            app,
            self.ingest_ts.snapshot(),
            self.egress_ts.snapshot(),
            lat,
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
    ingest_ts: Arc<TsCcMeter>,
    telemetry: Arc<EngineTelemetry>,
    ring: Arc<RingQueue>,
    preview_hub: Arc<PreviewHub>,
    active_ingest: Arc<RwLock<Option<SrtSocket>>>,
    shutdown: Arc<AtomicBool>,
) {
    let mut recv_buf = ring.take_buf();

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
                    Err(err) => {
                        if !err.is_timeout_or_wouldblock() {
                            ring.record_connect_error(format!("ingest accept failed: {err}"));
                        }
                        continue;
                    }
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
            telemetry.on_ingest_connected(raw_fd, peer_ip, encrypted, is_group, bonding_mode, buf_inspect);
            *slot = Some(sock);
        }
        fps_meter.reset();
        ingest_ts.reset_session();
        let mut last_activity_ns: i64 = 0;

        while !shutdown.load(Ordering::Relaxed) {
            match recv_msg_raw(raw_fd, &mut recv_buf) {
                Ok(0) => continue,
                Ok(n) => {
                    let rx_ns = monotonic_now_ns();
                    let payload = &recv_buf[..n];
                    fps_meter.observe(payload, rx_ns);
                    ingest_ts.observe(payload);
                    if last_activity_ns == 0 || rx_ns.saturating_sub(last_activity_ns) >= 250_000_000 {
                        telemetry.mark_ingest_activity(unix_now_sec());
                        last_activity_ns = rx_ns;
                    }

                    preview_hub.broadcast_slice(payload);
                    // Single-mutex conservation enqueue; slow/disconnected egress NEVER stalls ingest.
                    let enqueued_ns = monotonic_now_ns();
                    let (_, next_buf) = ring.enqueue_rx_buf(recv_buf, n, rx_ns, enqueued_ns);
                    recv_buf = next_buf;
                }
                Err(err) if err.is_timeout_or_wouldblock() => {
                    let st = state_raw(raw_fd);
                    if st >= SRTS_BROKEN {
                        break;
                    }
                    continue;
                }
                Err(err) => {
                    ring.record_rx_error(format!("ingest recv ended: {err}"));
                    eprintln!("[srt-engine] ingest session ended: {err}");
                    break;
                }
            }
        }

        let finished_sock = {
            let mut slot = active_ingest.write().unwrap();
            slot.take()
        };
        let app_rx_bytes = ring.accounting_snapshot().rx_ok_bytes;
        telemetry.on_ingest_disconnected(finished_sock.as_ref(), app_rx_bytes);
        drop(finished_sock);
        fps_meter.reset();
        ingest_ts.reset_session();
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
    egress_ts: Arc<TsCcMeter>,
    latency: Arc<LatencyTracker>,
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
                            Err(err) => {
                                if !err.is_timeout_or_wouldblock() {
                                    ring.record_connect_error(format!("egress accept failed: {err}"));
                                }
                                continue;
                            }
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
                    &egress_ts,
                    &latency,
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
                            &egress_ts,
                            &latency,
                            &active_egress,
                            &shutdown,
                        );
                    }
                    Err(err) => {
                        // Connect failure is tracked strictly separately from media send failures!
                        ring.record_connect_error(format!("egress caller connect failed: {err}"));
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

#[allow(clippy::too_many_arguments)]
fn run_egress_session(
    sock: SrtSocket,
    peer_hint: Option<String>,
    opts: &SocketOpts,
    telemetry: &Arc<EngineTelemetry>,
    ring: &Arc<RingQueue>,
    egress_ts: &Arc<TsCcMeter>,
    latency: &Arc<LatencyTracker>,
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

    // Flush stale queued backlog when egress connects so decoder starts at live edge,
    // recording exact flushed pkts/bytes into reconnect_flush_* for full conservation.
    ring.set_receiver_state(ReceiverState::Unknown);
    let (flushed_pkts, flushed_bytes) = ring.flush_for_reconnect();
    ring.clear_egress_errors();
    egress_ts.reset_session();
    eprintln!(
        "[srt-engine] egress connected peer={} group={} mode={} sndbuf={}/{} (capped={}) flushed_stale={} ({} B)",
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
        flushed_pkts,
        flushed_bytes
    );

    {
        let mut slot = active_egress.write().unwrap();
        telemetry.on_egress_connected(raw_fd, peer_ip, encrypted, is_group, bonding_mode, buf_inspect);
        *slot = Some(sock);
    }
    ring.set_receiver_state(ReceiverState::Connected);

    if state_raw(raw_fd) < SRTS_BROKEN {
        while !shutdown.load(Ordering::Relaxed) {
            let Some(inflight) = ring.pop_for_send(Duration::from_millis(150)) else {
                if state_raw(raw_fd) >= SRTS_BROKEN {
                    break;
                }
                continue;
            };
            let send_start_ns = monotonic_now_ns();
            let queue_wait_ns = send_start_ns.saturating_sub(inflight.enqueued_ns());
            let rx_ns = inflight.rx_ns();

            // Strict send error checking — NEVER ignore srt_sendmsg2 return value!
            match send_msg_raw(raw_fd, inflight.payload()) {
                Ok(_) => {
                    let send_done_ns = monotonic_now_ns();
                    // Inspect MPEG-TS continuity only on messages successfully submitted to egress libsrt.
                    egress_ts.observe(inflight.payload());
                    inflight.complete_tx_ok();
                    latency.record_tx_ok_at(
                        send_done_ns,
                        queue_wait_ns,
                        send_done_ns.saturating_sub(send_start_ns),
                        send_done_ns.saturating_sub(rx_ns),
                    );
                }
                Err(err) => {
                    let send_done_ns = monotonic_now_ns();
                    let fatal = err.is_fatal_disconnect() || state_raw(raw_fd) >= SRTS_BROKEN;
                    let err_str = err.to_string();
                    inflight.complete_tx_failed(err_str.clone());
                    latency.record_tx_attempt_at(
                        send_done_ns,
                        queue_wait_ns,
                        send_done_ns.saturating_sub(send_start_ns),
                    );
                    if fatal {
                        eprintln!("[srt-engine] egress session ended: {err_str}");
                        break;
                    }
                }
            }
        }
    }

    ring.set_receiver_state(ReceiverState::Waiting);
    let finished_sock = {
        let mut slot = active_egress.write().unwrap();
        slot.take()
    };
    let app_tx_bytes = ring.accounting_snapshot().tx_ok_bytes;
    telemetry.on_egress_disconnected(finished_sock.as_ref(), app_tx_bytes);
    drop(finished_sock);
    egress_ts.reset_session();
    eprintln!("[srt-engine] egress disconnected");
}

fn stats_loop(
    interval: Duration,
    telemetry: Arc<EngineTelemetry>,
    ring: Arc<RingQueue>,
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
        let app = ring.accounting_snapshot();
        let in_guard = active_ingest.read().unwrap();
        let out_guard = active_egress.read().unwrap();
        telemetry.sample_tick(
            in_guard.as_ref(),
            out_guard.as_ref(),
            app.rx_ok_bytes,
            app.tx_ok_bytes,
        );
    }
}
