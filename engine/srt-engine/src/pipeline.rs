use std::net::SocketAddr;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Condvar, Mutex, RwLock};
use std::thread;
use std::time::{Duration, Instant};

use srt_sys::*;

use crate::config::{resolve_socket_addr, BondingMode, EgressMode, EngineConfig};
use crate::fps::TsFpsMeter;
use crate::http_api::{HttpApiDeps, HttpApiServer};
use crate::latency::LatencyTracker;
use crate::preview::PreviewHub;
use crate::ring::{InflightPacket, ReceiverState, RingQueue};
use crate::srt::{
    connect_live_caller_with_stable, connect_missing_group_members, create_live_listener,
    ensure_srt_started, recv_msg_raw, send_msg_raw, srt_version_string, state_raw, SessionMeta,
    SocketOpts, SrtEpoll, SrtSocket,
};
use crate::telemetry::{collect_raw_leg_sample, monotonic_now_ns, EngineTelemetry};
use crate::ts_cc::TsCcWriter;

const LATENCY_BATCH_CAP: usize = 32;
const BONDING_RECONNECT_INTERVAL: Duration = Duration::from_secs(3);

struct WorkerAliveGuard {
    shutdown: Arc<AtomicBool>,
    telemetry: Arc<EngineTelemetry>,
}

impl Drop for WorkerAliveGuard {
    fn drop(&mut self) {
        if !self.shutdown.load(Ordering::Acquire) {
            self.telemetry.set_workers_alive(false);
        }
    }
}

struct ShutdownWait {
    lock: Mutex<bool>,
    cv: Condvar,
}

impl ShutdownWait {
    fn new() -> Self {
        Self {
            lock: Mutex::new(false),
            cv: Condvar::new(),
        }
    }

    fn notify(&self) {
        *self.lock.lock().unwrap() = true;
        self.cv.notify_all();
    }

    fn wait_timeout(&self, dur: Duration) -> bool {
        let g = self.lock.lock().unwrap();
        if *g {
            return true;
        }
        let (g, _) = self.cv.wait_timeout(g, dur).unwrap();
        *g
    }
}

fn bind_listener_with_epoll(
    role: &str,
    addr: SocketAddr,
    opts: &SocketOpts,
) -> Result<(SrtSocket, SrtEpoll, SocketAddr), String> {
    let listener = create_live_listener(addr, opts)
        .map_err(|e| format!("bind {role} listener {addr}: {e}"))?;
    let _ = listener.set_bool(SRTO_RCVSYN, false);
    let epoll = SrtEpoll::new().map_err(|e| format!("{role} epoll create: {e}"))?;
    epoll
        .add(&listener, SRT_EPOLL_IN | SRT_EPOLL_ERR)
        .map_err(|e| format!("{role} epoll add: {e}"))?;
    let bound = listener.local_addr().unwrap_or(addr);
    Ok((listener, epoll, bound))
}

fn accept_with_epoll(
    listener: &SrtSocket,
    epoll: &SrtEpoll,
    role: &str,
    ring: &RingQueue,
) -> Option<(SrtSocket, Option<SocketAddr>)> {
    if let Ok(pair) = listener.accept() {
        return Some(pair);
    }
    if !epoll.wait_ready(150).unwrap_or(false) {
        return None;
    }
    match listener.accept() {
        Ok(pair) => Some(pair),
        Err(err) => {
            if !err.is_timeout_or_wouldblock() {
                ring.record_connect_error(format!("{role} accept failed: {err}"));
                // Prevent 100% CPU busy-spin on level-triggered SRT_EPOLL_ERR.
                thread::sleep(Duration::from_millis(25));
            }
            None
        }
    }
}

fn prepare_session(
    sock: &SrtSocket,
    is_ingest: bool,
    peer_hint: Option<String>,
    rcvbuf: i32,
    sndbuf: i32,
) -> SessionMeta {
    let _ = sock.set_bool(SRTO_RCVSYN, true);
    let _ = sock.set_bool(SRTO_SNDSYN, true);
    sock.set_io_timeouts(200, 200);
    sock.inspect_session_meta(is_ingest, peer_hint, rcvbuf, sndbuf)
}

fn cleanup_partial_start(
    shutdown: &AtomicBool,
    shutdown_wait: &ShutdownWait,
    ring: &RingQueue,
    api_server: &mut HttpApiServer,
    workers: &mut Vec<thread::JoinHandle<()>>,
) {
    shutdown.store(true, Ordering::Release);
    shutdown_wait.notify();
    ring.close();
    api_server.stop();
    for h in workers.drain(..) {
        let _ = h.join();
    }
}

fn resolve_caller_addrs(fallback: &[SocketAddr], specs: &[String]) -> Vec<SocketAddr> {
    if specs.len() != fallback.len() {
        return fallback.to_vec();
    }
    specs
        .iter()
        .zip(fallback.iter())
        .map(|(spec, fb)| resolve_socket_addr(spec, "egress caller address", spec).unwrap_or(*fb))
        .collect()
}

/// Running native point-to-point SRT media engine instance (1-in -> 1-out, zero local UDP hops).
pub struct EngineHandle {
    ingest_addr: SocketAddr,
    egress_listen_addr: Option<SocketAddr>,
    api_server: HttpApiServer,
    shutdown: Arc<AtomicBool>,
    shutdown_wait: Arc<ShutdownWait>,
    ring: Arc<RingQueue>,
    telemetry: Arc<EngineTelemetry>,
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
        let (ingest_ts, ingest_ts_reader) = TsCcWriter::new();
        let (egress_ts, egress_ts_reader) = TsCcWriter::new();
        let latency = Arc::new(LatencyTracker::new());
        let shutdown = Arc::new(AtomicBool::new(false));
        let shutdown_wait = Arc::new(ShutdownWait::new());

        let active_ingest: Arc<RwLock<Option<SrtSocket>>> = Arc::new(RwLock::new(None));
        let active_egress: Arc<RwLock<Option<SrtSocket>>> = Arc::new(RwLock::new(None));

        let ingest_opts = SocketOpts {
            rcvbuf_bytes: cfg.rcvbuf_bytes,
            sndbuf_bytes: cfg.sndbuf_bytes,
            latency_ms: cfg.effective_ingest_latency_ms(),
            passphrase: cfg.effective_ingest_passphrase().map(ToOwned::to_owned),
            pbkeylen: cfg.pbkeylen,
            streamid: None,
            allow_group_connect: cfg.bonding_mode.allow_group_connect(),
            rcv_timeout_ms: 200,
            snd_timeout_ms: 200,
        };
        let egress_opts = SocketOpts {
            rcvbuf_bytes: cfg.rcvbuf_bytes,
            sndbuf_bytes: cfg.sndbuf_bytes,
            latency_ms: cfg.effective_egress_latency_ms(),
            passphrase: cfg.effective_egress_passphrase().map(ToOwned::to_owned),
            pbkeylen: cfg.pbkeylen,
            streamid: cfg.streamid.clone(),
            allow_group_connect: cfg.bonding_mode.allow_group_connect(),
            rcv_timeout_ms: 200,
            snd_timeout_ms: 200,
        };
        let group_min_stable_ms = cfg.effective_group_min_stable_ms();

        if let EgressMode::Caller(ref targets) = cfg.egress {
            telemetry.set_expected_egress_members(targets.len());
        }

        // 1. Bind ingest listener & register epoll synchronously before returning.
        let (ingest_listener, ingest_epoll, ingest_addr) =
            bind_listener_with_epoll("ingest", cfg.ingest_listen, &ingest_opts)?;
        telemetry.set_src_buf(ingest_listener.inspect_buffers(cfg.rcvbuf_bytes, cfg.sndbuf_bytes));

        // 2. Bind egress listener & register epoll synchronously if running in Listener mode.
        let (egress_listener, egress_epoll, egress_listen_addr) = match &cfg.egress {
            EgressMode::Listener(addr) => {
                let (ln, ep, bound) = bind_listener_with_epoll("egress", *addr, &egress_opts)?;
                telemetry.set_dst_buf(ln.inspect_buffers(cfg.rcvbuf_bytes, cfg.sndbuf_bytes));
                (Some(ln), Some(ep), Some(bound))
            }
            EgressMode::Caller(_) => (None, None, None),
        };

        // 3. Start loopback HTTP API server (/v1/stats, /v1/ts, /v1/healthz).
        let mut api_server = HttpApiServer::start(
            cfg.api_listen,
            HttpApiDeps {
                telemetry: Arc::clone(&telemetry),
                ring: Arc::clone(&ring),
                fps: fps_reader,
                ingest_ts: ingest_ts_reader,
                egress_ts: egress_ts_reader,
                latency: Arc::clone(&latency),
                preview: Arc::clone(&preview_hub),
                shutdown: Arc::clone(&shutdown),
                preview_timeout: Duration::from_secs(cfg.preview_timeout_sec),
            },
        )?;

        let mut workers = Vec::with_capacity(3);

        // 4. Spawn Ingest worker thread
        let ingest_spawn = {
            let telemetry = Arc::clone(&telemetry);
            let ring = Arc::clone(&ring);
            let preview_hub = Arc::clone(&preview_hub);
            let shutdown = Arc::clone(&shutdown);
            let active_ingest = Arc::clone(&active_ingest);
            let rcvbuf = cfg.rcvbuf_bytes;
            let sndbuf = cfg.sndbuf_bytes;
            thread::Builder::new()
                .name("srt-ingest".to_string())
                .spawn(move || {
                    let _alive = WorkerAliveGuard {
                        shutdown: Arc::clone(&shutdown),
                        telemetry: Arc::clone(&telemetry),
                    };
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
        };
        match ingest_spawn {
            Ok(h) => workers.push(h),
            Err(e) => {
                cleanup_partial_start(&shutdown, &shutdown_wait, &ring, &mut api_server, &mut workers);
                return Err(format!("spawn ingest thread: {e}"));
            }
        }

        // 5. Spawn Egress worker thread
        let egress_spawn = {
            let telemetry = Arc::clone(&telemetry);
            let ring = Arc::clone(&ring);
            let latency = Arc::clone(&latency);
            let shutdown = Arc::clone(&shutdown);
            let shutdown_wait = Arc::clone(&shutdown_wait);
            let active_egress = Arc::clone(&active_egress);
            let egress_mode = cfg.egress.clone();
            let caller_specs = cfg.egress_caller_specs.clone();
            let bonding_mode = cfg.bonding_mode;
            let opts = egress_opts;
            thread::Builder::new()
                .name("srt-egress".to_string())
                .spawn(move || {
                    let _alive = WorkerAliveGuard {
                        shutdown: Arc::clone(&shutdown),
                        telemetry: Arc::clone(&telemetry),
                    };
                    egress_loop(
                        egress_listener,
                        egress_epoll,
                        egress_mode,
                        caller_specs,
                        bonding_mode,
                        group_min_stable_ms,
                        opts,
                        telemetry,
                        ring,
                        egress_ts,
                        latency,
                        active_egress,
                        shutdown,
                        shutdown_wait,
                    );
                })
        };
        match egress_spawn {
            Ok(h) => workers.push(h),
            Err(e) => {
                cleanup_partial_start(&shutdown, &shutdown_wait, &ring, &mut api_server, &mut workers);
                return Err(format!("spawn egress thread: {e}"));
            }
        }

        // 6. Spawn single-owner periodic native libsrt stats sampler thread
        let stats_spawn = {
            let telemetry = Arc::clone(&telemetry);
            let ring = Arc::clone(&ring);
            let shutdown = Arc::clone(&shutdown);
            let shutdown_wait = Arc::clone(&shutdown_wait);
            let active_ingest = Arc::clone(&active_ingest);
            let active_egress = Arc::clone(&active_egress);
            let interval = Duration::from_millis(cfg.stats_interval_ms.max(100));
            thread::Builder::new()
                .name("srt-stats".to_string())
                .spawn(move || {
                    let _alive = WorkerAliveGuard {
                        shutdown: Arc::clone(&shutdown),
                        telemetry: Arc::clone(&telemetry),
                    };
                    stats_loop(
                        interval,
                        telemetry,
                        ring,
                        active_ingest,
                        active_egress,
                        shutdown,
                        shutdown_wait,
                    );
                })
        };
        match stats_spawn {
            Ok(h) => workers.push(h),
            Err(e) => {
                cleanup_partial_start(&shutdown, &shutdown_wait, &ring, &mut api_server, &mut workers);
                return Err(format!("spawn stats thread: {e}"));
            }
        }

        Ok(Self {
            ingest_addr,
            egress_listen_addr,
            api_server,
            shutdown,
            shutdown_wait,
            ring,
            telemetry,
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

    pub fn workers_alive(&self) -> bool {
        !self.workers.is_empty() && self.workers.iter().all(|h| !h.is_finished())
    }

    pub fn stop(&mut self) {
        self.shutdown.store(true, Ordering::Release);
        self.shutdown_wait.notify();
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
    mut ingest_ts: TsCcWriter,
    telemetry: Arc<EngineTelemetry>,
    ring: Arc<RingQueue>,
    preview_hub: Arc<PreviewHub>,
    active_ingest: Arc<RwLock<Option<SrtSocket>>>,
    shutdown: Arc<AtomicBool>,
) {
    let mut recv_buf = ring.take_buf();

    while !shutdown.load(Ordering::Acquire) {
        let Some((sock, peer_opt)) = accept_with_epoll(&listener, &epoll, "ingest", &ring) else {
            continue;
        };

        let meta = prepare_session(
            &sock,
            true,
            peer_opt.map(|a| a.ip().to_string()),
            rcvbuf,
            sndbuf,
        );
        let raw_fd = meta.raw_fd;

        eprintln!(
            "[srt-engine] ingest connected peer={} group={} mode={} rcvbuf={}/{} (capped={})",
            meta.peer_ip,
            meta.is_group,
            if meta.bonding_mode.is_empty() {
                "single"
            } else {
                &meta.bonding_mode
            },
            meta.buf_inspect.udp_rcv_eff,
            meta.buf_inspect.udp_rcv_req,
            meta.buf_inspect.rcv_capped
        );

        {
            let mut slot = active_ingest.write().unwrap();
            telemetry.on_ingest_connected(
                raw_fd,
                meta.peer_ip,
                meta.encrypted,
                meta.is_group,
                meta.bonding_mode,
                meta.buf_inspect,
            );
            *slot = Some(sock);
        }
        fps_meter.reset();
        ingest_ts.reset_session();
        let mut last_activity_ns: i64 = 0;

        while !shutdown.load(Ordering::Acquire) {
            match recv_msg_raw(raw_fd, &mut recv_buf) {
                Ok(0) => continue,
                Ok(n) => {
                    let rx_ns = monotonic_now_ns();
                    let payload = &recv_buf[..n];
                    ingest_ts.observe_with(payload, |pkt| fps_meter.observe_ts_packet(pkt, rx_ns));
                    if last_activity_ns == 0 || rx_ns.saturating_sub(last_activity_ns) >= 250_000_000 {
                        telemetry.mark_ingest_activity_mono(rx_ns);
                        last_activity_ns = rx_ns;
                    }

                    preview_hub.broadcast_slice(payload);
                    // Single-mutex conservation enqueue; slow/disconnected egress NEVER stalls ingest.
                    let enqueued_ns = monotonic_now_ns();
                    let (_, next_buf) = ring.enqueue_rx_buf(recv_buf, n, rx_ns, enqueued_ns);
                    recv_buf = next_buf;
                }
                Err(err) if err.is_timeout_or_wouldblock() => {
                    if state_raw(raw_fd) >= SRTS_BROKEN {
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

        let finished_sock = active_ingest.write().unwrap().take();
        let final_raw = finished_sock.as_ref().map(collect_raw_leg_sample);
        let (app_rx_bytes, _) = ring.rx_tx_bytes();
        telemetry.on_ingest_disconnected(final_raw.as_ref(), app_rx_bytes);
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
    caller_specs: Vec<String>,
    bonding_mode: BondingMode,
    group_min_stable_ms: i32,
    opts: SocketOpts,
    telemetry: Arc<EngineTelemetry>,
    ring: Arc<RingQueue>,
    mut egress_ts: TsCcWriter,
    latency: Arc<LatencyTracker>,
    active_egress: Arc<RwLock<Option<SrtSocket>>>,
    shutdown: Arc<AtomicBool>,
    shutdown_wait: Arc<ShutdownWait>,
) {
    match mode {
        EgressMode::Listener(_) => {
            let (Some(listener), Some(epoll)) = (listener_opt, epoll_opt) else {
                return;
            };

            while !shutdown.load(Ordering::Acquire) {
                let Some((sock, peer_opt)) = accept_with_epoll(&listener, &epoll, "egress", &ring)
                else {
                    continue;
                };
                run_egress_session(
                    sock,
                    peer_opt.map(|a| a.ip().to_string()),
                    None,
                    &opts,
                    &telemetry,
                    &ring,
                    &mut egress_ts,
                    &latency,
                    &active_egress,
                    &shutdown,
                );
            }
        }
        EgressMode::Caller(targets) => {
            let mut backoff_ms = 300u64;
            while !shutdown.load(Ordering::Acquire) {
                let resolved = resolve_caller_addrs(&targets, &caller_specs);
                match connect_live_caller_with_stable(
                    &resolved,
                    bonding_mode,
                    &opts,
                    group_min_stable_ms,
                ) {
                    Ok(sock) => {
                        backoff_ms = 300;
                        let peer_hint = resolved.first().map(|a| a.ip().to_string());
                        let reconnect_ctx = if sock.is_group() && targets.len() > 1 {
                            Some((targets.as_slice(), caller_specs.as_slice()))
                        } else {
                            None
                        };
                        run_egress_session(
                            sock,
                            peer_hint,
                            reconnect_ctx,
                            &opts,
                            &telemetry,
                            &ring,
                            &mut egress_ts,
                            &latency,
                            &active_egress,
                            &shutdown,
                        );
                    }
                    Err(err) => {
                        // Connect failure is tracked strictly separately from media send failures!
                        ring.record_connect_error(format!("egress caller connect failed: {err}"));
                        if shutdown_wait.wait_timeout(Duration::from_millis(backoff_ms)) {
                            break;
                        }
                        backoff_ms = (backoff_ms * 2).min(2000);
                    }
                }
            }
        }
    }
}

fn try_reconnect_missing_members(
    active_egress: &Arc<RwLock<Option<SrtSocket>>>,
    fallback: &[SocketAddr],
    specs: &[String],
    opts: &SocketOpts,
    in_flight: &Arc<AtomicBool>,
    shutdown: &Arc<AtomicBool>,
) {
    if in_flight.load(Ordering::Acquire) || shutdown.load(Ordering::Acquire) {
        return;
    }
    let missing = {
        let guard = active_egress.read().unwrap();
        let Some(sock) = guard.as_ref() else {
            return;
        };
        if !sock.is_group() {
            return;
        }
        let Ok(members) = sock.group_data() else {
            return;
        };
        let resolved = resolve_caller_addrs(fallback, specs);
        let mut missing: Vec<(SocketAddr, u16)> = Vec::new();
        for (idx, addr) in resolved.iter().enumerate() {
            let present = members.iter().any(|m| {
                m.peer_addr == Some(*addr)
                    && matches!(
                        m.member_state,
                        SRT_GST_RUNNING | SRT_GST_IDLE | SRT_GST_PENDING
                    )
            });
            if !present {
                missing.push((*addr, (resolved.len() - idx) as u16));
            }
        }
        missing
    };
    if missing.is_empty() || in_flight.swap(true, Ordering::AcqRel) {
        return;
    }
    let active_egress = Arc::clone(active_egress);
    let opts = opts.clone();
    let thread_in_flight = Arc::clone(in_flight);
    let thread_shutdown = Arc::clone(shutdown);
    if thread::Builder::new()
        .name("srt-bond-reconn".to_string())
        .spawn(move || {
            if !thread_shutdown.load(Ordering::Acquire) {
                let guard = active_egress.read().unwrap();
                if !thread_shutdown.load(Ordering::Acquire) {
                    if let Some(sock) = guard.as_ref() {
                        if sock.is_group() {
                            if let Err(err) =
                                connect_missing_group_members(sock.raw(), &missing, &opts)
                            {
                                eprintln!(
                                    "[srt-engine] bonding egress member reconnect failed ({} missing): {err}",
                                    missing.len()
                                );
                            } else {
                                eprintln!(
                                    "[srt-engine] bonding egress initiated reconnect for {} missing member(s)",
                                    missing.len()
                                );
                            }
                        }
                    }
                }
                drop(guard);
            }
            thread_in_flight.store(false, Ordering::Release);
        })
        .is_err()
    {
        in_flight.store(false, Ordering::Release);
    }
}

#[allow(clippy::too_many_arguments)]
fn run_egress_session(
    sock: SrtSocket,
    peer_hint: Option<String>,
    reconnect_ctx: Option<(&[SocketAddr], &[String])>,
    opts: &SocketOpts,
    telemetry: &Arc<EngineTelemetry>,
    ring: &Arc<RingQueue>,
    egress_ts: &mut TsCcWriter,
    latency: &Arc<LatencyTracker>,
    active_egress: &Arc<RwLock<Option<SrtSocket>>>,
    shutdown: &Arc<AtomicBool>,
) {
    let meta = prepare_session(&sock, false, peer_hint, opts.rcvbuf_bytes, opts.sndbuf_bytes);
    let raw_fd = meta.raw_fd;

    // Flush stale queued backlog when egress connects so decoder starts at live edge,
    // recording exact flushed pkts/bytes into reconnect_flush_* for full conservation.
    ring.set_receiver_state(ReceiverState::Unknown);
    let (flushed_pkts, flushed_bytes) = ring.flush_for_reconnect();
    ring.clear_egress_errors();
    egress_ts.reset_session();
    eprintln!(
        "[srt-engine] egress connected peer={} group={} mode={} sndbuf={}/{} (capped={}) flushed_stale={} ({} B)",
        meta.peer_ip,
        meta.is_group,
        if meta.bonding_mode.is_empty() {
            "single"
        } else {
            &meta.bonding_mode
        },
        meta.buf_inspect.udp_snd_eff,
        meta.buf_inspect.udp_snd_req,
        meta.buf_inspect.snd_capped,
        flushed_pkts,
        flushed_bytes
    );

    {
        let mut slot = active_egress.write().unwrap();
        telemetry.on_egress_connected(
            raw_fd,
            meta.peer_ip,
            meta.encrypted,
            meta.is_group,
            meta.bonding_mode,
            meta.buf_inspect,
        );
        *slot = Some(sock);
    }
    ring.set_receiver_state(ReceiverState::Connected);

    let mut lat_batch: Vec<(i64, i64, i64, Option<i64>)> = Vec::with_capacity(LATENCY_BATCH_CAP);
    let mut last_send_err_log: Option<Instant> = None;
    let mut last_member_check = Instant::now();
    let reconnect_in_flight = Arc::new(AtomicBool::new(false));

    if state_raw(raw_fd) < SRTS_BROKEN {
        let mut pending_inflight: Option<InflightPacket<'_>> = None;
        while !shutdown.load(Ordering::Acquire) {
            if let Some((fallback, specs)) = reconnect_ctx {
                if last_member_check.elapsed() >= BONDING_RECONNECT_INTERVAL {
                    try_reconnect_missing_members(
                        active_egress,
                        fallback,
                        specs,
                        opts,
                        &reconnect_in_flight,
                        shutdown,
                    );
                    last_member_check = Instant::now();
                }
            }
            let inflight = match pending_inflight.take() {
                Some(p) => p,
                None => match ring.pop_for_send(Duration::from_millis(150)) {
                    Some(p) => p,
                    None => {
                        if !lat_batch.is_empty() {
                            latency.record_batch(&lat_batch);
                            lat_batch.clear();
                        }
                        if state_raw(raw_fd) >= SRTS_BROKEN {
                            break;
                        }
                        continue;
                    }
                },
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
                    lat_batch.push((
                        send_done_ns,
                        queue_wait_ns,
                        send_done_ns.saturating_sub(send_start_ns),
                        Some(send_done_ns.saturating_sub(rx_ns)),
                    ));
                    if lat_batch.len() >= LATENCY_BATCH_CAP {
                        latency.record_batch(&lat_batch);
                        lat_batch.clear();
                    }
                    // Single-lock settle + recycle + pop next packet.
                    pending_inflight = ring.settle_ok_and_pop_next(inflight, Duration::from_millis(150));
                    if pending_inflight.is_none() {
                        if !lat_batch.is_empty() {
                            latency.record_batch(&lat_batch);
                            lat_batch.clear();
                        }
                        if state_raw(raw_fd) >= SRTS_BROKEN {
                            break;
                        }
                    }
                }
                Err(err) => {
                    let send_done_ns = monotonic_now_ns();
                    let fatal = err.is_fatal_disconnect() || state_raw(raw_fd) >= SRTS_BROKEN;
                    let err_str = err.to_string();
                    if fatal {
                        eprintln!("[srt-engine] egress session ended: {err_str}");
                    } else if last_send_err_log
                        .map(|t| t.elapsed() >= Duration::from_secs(5))
                        .unwrap_or(true)
                    {
                        eprintln!("[srt-engine] egress send error: {err_str}");
                        last_send_err_log = Some(Instant::now());
                    }
                    inflight.complete_tx_failed(err_str);
                    lat_batch.push((
                        send_done_ns,
                        queue_wait_ns,
                        send_done_ns.saturating_sub(send_start_ns),
                        None,
                    ));
                    if fatal || lat_batch.len() >= LATENCY_BATCH_CAP {
                        latency.record_batch(&lat_batch);
                        lat_batch.clear();
                    }
                    if fatal {
                        break;
                    }
                }
            }
        }
    }

    if !lat_batch.is_empty() {
        latency.record_batch(&lat_batch);
        lat_batch.clear();
    }

    ring.set_receiver_state(ReceiverState::Waiting);
    let finished_sock = active_egress.write().unwrap().take();
    let final_raw = finished_sock.as_ref().map(collect_raw_leg_sample);
    let (_, app_tx_bytes) = ring.rx_tx_bytes();
    telemetry.on_egress_disconnected(final_raw.as_ref(), app_tx_bytes);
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
    shutdown_wait: Arc<ShutdownWait>,
) {
    while !shutdown.load(Ordering::Acquire) {
        if shutdown_wait.wait_timeout(interval) || shutdown.load(Ordering::Acquire) {
            break;
        }
        let (app_rx_bytes, app_tx_bytes) = ring.rx_tx_bytes();
        // Collect native libsrt FFI stats outside telemetry.inner so /v1/stats never blocks behind FFI locks.
        let ingest_raw = {
            let in_guard = active_ingest.read().unwrap();
            in_guard.as_ref().map(collect_raw_leg_sample)
        };
        let egress_raw = {
            let out_guard = active_egress.read().unwrap();
            out_guard.as_ref().map(collect_raw_leg_sample)
        };
        telemetry.apply_tick(
            ingest_raw.as_ref(),
            egress_raw.as_ref(),
            app_rx_bytes,
            app_tx_bytes,
        );
    }
}
