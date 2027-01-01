use std::io::{Read, Write};
use std::net::{SocketAddr, TcpStream, UdpSocket};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::thread;
use std::time::{Duration, Instant};

use srt_engine::config::{BondingMode, EgressMode, EngineConfig};
use srt_engine::pipeline::EngineHandle;
use srt_engine::srt::{connect_live_caller, create_live_listener, SocketOpts};
use srt_engine::telemetry::{HealthSnapshot, StatsSnapshot};

#[path = "qualification_impairment/matrix.rs"]
mod timing_matrix;

fn test_engine_config(queue_cap: usize) -> EngineConfig {
    EngineConfig {
        channel_id: "srt-cam-test".to_string(),
        ingest_listen: "127.0.0.1:0".parse().unwrap(),
        egress: EgressMode::Listener("127.0.0.1:0".parse().unwrap()),
        bonding_mode: BondingMode::Auto,
        rcvbuf_bytes: 4 * 1024 * 1024,
        sndbuf_bytes: 4 * 1024 * 1024,
        latency_ms: 80,
        passphrase: None,
        pbkeylen: 16,
        streamid: None,
        queue_cap,
        api_listen: "127.0.0.1:0".parse().unwrap(),
        stats_interval_ms: 100,
        max_preview_viewers: 4,
        preview_timeout_sec: 5,
        ..EngineConfig::default()
    }
}

fn test_client_opts() -> SocketOpts {
    SocketOpts {
        rcvbuf_bytes: 2 * 1024 * 1024,
        sndbuf_bytes: 2 * 1024 * 1024,
        latency_ms: 80,
        allow_group_connect: true,
        rcv_timeout_ms: 250,
        snd_timeout_ms: 250,
        ..Default::default()
    }
}

fn encode_pts(dst: &mut [u8], pts: u64) {
    dst[0] = 0x21 | (((pts >> 30) & 0x07) << 1) as u8;
    dst[1] = ((pts >> 22) & 0xFF) as u8;
    dst[2] = 0x01 | (((pts >> 15) & 0x7F) << 1) as u8;
    dst[3] = ((pts >> 7) & 0xFF) as u8;
    dst[4] = 0x01 | ((pts & 0x7F) << 1) as u8;
}

/// Build a 7x188=1316-byte MPEG-TS datagram with valid 0..15 Continuity Counters on PID 0x0100,
/// a 59.94 fps B-frame-reordered video PES PTS on packet 0, and a sequence ID tag.
fn make_mpegts_video_datagram(frame_idx: usize, gop_offsets: &[usize]) -> Vec<u8> {
    let mut buf = vec![0xFFu8; 1316];
    let gop = gop_offsets.len();
    let display_idx = (frame_idx / gop) * gop + gop_offsets[frame_idx % gop];
    let pts = 90_000 + ((display_idx as u64) * 90_000 * 1001) / 60_000;

    let base_cc = (frame_idx * 7) as u8;
    for slot in 0..7 {
        let p = &mut buf[slot * 188..(slot + 1) * 188];
        p[0] = 0x47;
        p[1] = if slot == 0 { 0x41 } else { 0x01 }; // PUSI on slot 0, PID 0x0100
        p[2] = 0x00;
        p[3] = 0x10 | ((base_cc.wrapping_add(slot as u8)) & 0x0F); // payload only + valid CC
        if slot == 0 {
            p[4..13].copy_from_slice(&[0x00, 0x00, 0x01, 0xE0, 0x00, 0x00, 0x80, 0x80, 0x05]);
            encode_pts(&mut p[13..18], pts);
            p[18..22].copy_from_slice(&(frame_idx as u32).to_be_bytes());
        }
    }
    buf
}

fn http_get(addr: SocketAddr, path: &str) -> (u16, Vec<u8>) {
    let mut s = TcpStream::connect(addr).expect("connect api");
    s.set_read_timeout(Some(Duration::from_secs(3))).unwrap();
    let req = format!("GET {path} HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n");
    s.write_all(req.as_bytes()).unwrap();
    let mut resp = Vec::new();
    let _ = s.read_to_end(&mut resp);
    let hdr_end = resp
        .windows(4)
        .position(|w| w == b"\r\n\r\n")
        .expect("HTTP header delimiter");
    let head = String::from_utf8_lossy(&resp[..hdr_end]);
    let status = head
        .lines()
        .next()
        .and_then(|l| l.split_whitespace().nth(1))
        .and_then(|c| c.parse::<u16>().ok())
        .unwrap_or(0);
    (status, resp[hdr_end + 4..].to_vec())
}

fn fetch_stats(addr: SocketAddr) -> StatsSnapshot {
    let (status, body) = http_get(addr, "/v1/stats");
    assert_eq!(status, 200, "GET /v1/stats status={status}");
    serde_json::from_slice(&body).expect("parse StatsSnapshot JSON")
}

fn wait_until<F: Fn() -> bool>(timeout: Duration, pred: F) -> bool {
    let deadline = Instant::now() + timeout;
    while Instant::now() < deadline {
        if pred() {
            return true;
        }
        thread::sleep(Duration::from_millis(25));
    }
    pred()
}

/// Deterministic in-process UDP fault-injection proxy (no root / tc required) supporting
/// packet drop, burst drop, jitter delay, and packet reordering on caller->server media flow.
struct UdpImpairmentProxy {
    listen_addr: SocketAddr,
    stop: Arc<AtomicBool>,
    handle: Option<thread::JoinHandle<()>>,
}

#[derive(Clone, Copy)]
struct ImpairmentProfile {
    /// Drop 1 out of every N data packets (> 64 bytes) from client -> server (0 = disabled).
    drop_every_n: u64,
    /// Burst drop window [burst_start, burst_end) in data packet index (0, 0 = disabled).
    burst_start: u64,
    burst_end: u64,
    /// Reorder pair every M data packets (0 = disabled).
    reorder_every_m: u64,
    /// Artificial jitter delay in milliseconds on every 3rd packet.
    jitter_ms: u64,
}

impl UdpImpairmentProxy {
    fn start(target: SocketAddr, profile: ImpairmentProfile) -> Self {
        let front = UdpSocket::bind("127.0.0.1:0").expect("bind proxy front");
        let back = UdpSocket::bind("127.0.0.1:0").expect("bind proxy back");
        front.set_read_timeout(Some(Duration::from_millis(10))).unwrap();
        back.set_read_timeout(Some(Duration::from_millis(10))).unwrap();
        let listen_addr = front.local_addr().unwrap();
        let stop = Arc::new(AtomicBool::new(false));
        let stop_c = Arc::clone(&stop);

        let handle = thread::spawn(move || {
            let mut client_addr: Option<SocketAddr> = None;
            let mut buf = [0u8; 2048];
            let mut data_idx = 0u64;
            let mut held_for_reorder: Option<Vec<u8>> = None;

            while !stop_c.load(Ordering::Relaxed) {
                if let Ok((n, src)) = front.recv_from(&mut buf) {
                    client_addr = Some(src);
                    // SRT data packets have MSB=0 on first byte and payload > 16 bytes; keep handshake/control intact.
                    let is_srt_data = n > 64 && (buf[0] & 0x80) == 0;
                    if is_srt_data {
                        data_idx += 1;
                        if profile.burst_end > profile.burst_start
                            && data_idx >= profile.burst_start
                            && data_idx < profile.burst_end
                        {
                            continue; // drop entire burst
                        }
                        if profile.drop_every_n > 0 && data_idx % profile.drop_every_n == 0 {
                            continue; // drop packet
                        }
                        if profile.jitter_ms > 0 && data_idx % 3 == 0 {
                            thread::sleep(Duration::from_millis(profile.jitter_ms));
                        }
                        if profile.reorder_every_m > 0 && data_idx % profile.reorder_every_m == 0 {
                            if held_for_reorder.is_none() {
                                held_for_reorder = Some(buf[..n].to_vec());
                                continue;
                            }
                        }
                    }
                    let _ = back.send_to(&buf[..n], target);
                    if let Some(held) = held_for_reorder.take() {
                        let _ = back.send_to(&held, target);
                    }
                }
                while let Ok((n, _)) = back.recv_from(&mut buf) {
                    if let Some(caddr) = client_addr {
                        let _ = front.send_to(&buf[..n], caddr);
                    }
                }
            }
        });

        Self {
            listen_addr,
            stop,
            handle: Some(handle),
        }
    }

    fn addr(&self) -> SocketAddr {
        self.listen_addr
    }
}

impl Drop for UdpImpairmentProxy {
    fn drop(&mut self) {
        self.stop.store(true, Ordering::Relaxed);
        if let Some(h) = self.handle.take() {
            let _ = h.join();
        }
    }
}

#[test]
fn point_to_point_srt_relay_conservation_ts_cc_latency_readonly_and_preview() {
    let mut engine = EngineHandle::start(test_engine_config(256)).expect("start engine");
    let ingest_addr = engine.ingest_addr();
    let egress_addr = engine.egress_listen_addr().expect("egress listener addr");
    let api_addr = engine.api_addr();
    let instance_id = engine.instance_id().to_string();
    assert_eq!(instance_id.len(), 32, "instance_id must be 32-char hex");

    // Empty idle engine must report None (N/A) for latency percentiles.
    let idle = fetch_stats(api_addr);
    assert_eq!(idle.instance_id, instance_id);
    assert!(idle.latency.queue_wait.p50_ms.is_none());
    assert!(idle.latency.srt_send.p95_ms.is_none());
    assert!(idle.latency.ingest_to_egress.p99_ms.is_none());
    assert!(idle.app.conservation_ok);

    let opts = test_client_opts();
    let sender = connect_live_caller(&[ingest_addr], BondingMode::None, &opts).expect("connect sender");
    let receiver =
        connect_live_caller(&[egress_addr], BondingMode::None, &opts).expect("connect receiver");

    assert!(
        wait_until(Duration::from_secs(3), || {
            let s = fetch_stats(api_addr);
            s.ingest.connected && s.egress.connected
        }),
        "both ingest and egress should be connected"
    );

    let total_frames = 90usize;
    let recv_handle = thread::spawn(move || {
        let mut received_ids = Vec::with_capacity(total_frames);
        let mut buf = vec![0u8; 2048];
        let deadline = Instant::now() + Duration::from_secs(5);
        while received_ids.len() < total_frames && Instant::now() < deadline {
            match receiver.recv_msg(&mut buf) {
                Ok(n) if n == 1316 => {
                    let id = u32::from_be_bytes([buf[18], buf[19], buf[20], buf[21]]);
                    received_ids.push(id);
                }
                Ok(_) => {}
                Err(e) if e.is_timeout_or_wouldblock() => continue,
                Err(e) => panic!("receiver error: {e}"),
            }
        }
        received_ids
    });

    let preview_handle = thread::spawn(move || {
        assert!(wait_until(Duration::from_secs(2), || {
            let (st, body) = http_get(api_addr, "/v1/healthz");
            if st != 200 {
                return false;
            }
            let h: HealthSnapshot = serde_json::from_slice(&body).unwrap();
            h.flowing
        }));
        let mut s = TcpStream::connect(api_addr).expect("connect preview");
        s.set_read_timeout(Some(Duration::from_secs(2))).unwrap();
        s.write_all(b"GET /v1/ts HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n")
            .unwrap();
        let mut out = Vec::new();
        let mut tmp = [0u8; 4096];
        let deadline = Instant::now() + Duration::from_secs(2);
        while out.len() < 4096 && Instant::now() < deadline {
            match s.read(&mut tmp) {
                Ok(0) => break,
                Ok(n) => out.extend_from_slice(&tmp[..n]),
                Err(_) => break,
            }
        }
        out
    });

    let gop_offsets = [0usize, 3, 1, 2];
    for i in 0..total_frames {
        let pkt = make_mpegts_video_datagram(i, &gop_offsets);
        sender.send_msg(&pkt).expect("send packet");
        thread::sleep(Duration::from_millis(16));
    }

    let received_ids = recv_handle.join().expect("recv thread");
    assert_eq!(received_ids.len(), total_frames);
    for (idx, id) in received_ids.iter().enumerate() {
        assert_eq!(*id as usize, idx, "packet order/integrity mismatch at {idx}");
    }

    let preview_bytes = preview_handle.join().expect("preview thread");
    let hdr_end = preview_bytes
        .windows(4)
        .position(|w| w == b"\r\n\r\n")
        .expect("preview HTTP header");
    let head = String::from_utf8_lossy(&preview_bytes[..hdr_end]);
    assert!(head.contains("200 OK"), "preview expected 200 OK, got {head}");
    assert!(head.contains("video/mp2t"));
    assert_eq!(preview_bytes[hdr_end + 4], 0x47);

    // Wait for sampler ticks and verify strictly read-only GET /v1/stats behavior.
    thread::sleep(Duration::from_millis(260));
    let s1 = fetch_stats(api_addr);
    let s1_again = fetch_stats(api_addr);
    assert_eq!(
        s1_again.app.tx_ok_pkts, s1.app.tx_ok_pkts,
        "GET /v1/stats must be strictly read-only and never clear counters"
    );
    thread::sleep(Duration::from_millis(220));
    let s2 = fetch_stats(api_addr);
    assert!(
        s2.sample_seq > s1.sample_seq,
        "sampler thread must advance sample_seq: s1={} s2={}",
        s1.sample_seq,
        s2.sample_seq
    );
    assert!(s2.sampled_at_ms >= s1.sampled_at_ms);

    // Exact packet & byte conservation
    assert!(s2.app.conservation_ok, "app={:?}", s2.app);
    assert_eq!(s2.app.pkt_imbalance, 0);
    assert_eq!(s2.app.byte_imbalance, 0);
    assert_eq!(s2.app.rx_ok_pkts, total_frames as u64);
    assert_eq!(s2.app.rx_ok_bytes, (total_frames * 1316) as u64);
    assert_eq!(s2.app.tx_ok_pkts, total_frames as u64);
    assert_eq!(s2.app.tx_ok_bytes, (total_frames * 1316) as u64);
    assert_eq!(s2.app.tx_failed_pkts, 0);
    assert_eq!(s2.app.queue_drop_pkts, 0);
    assert_eq!(s2.app.reconnect_flush_pkts, 0);
    assert_eq!(s2.app.rx_errors_total, 0);
    assert_eq!(s2.app.connect_errors_total, 0);

    // MPEG-TS CC integrity on both ingest and egress-submitted streams (7 TS pkts per 1316B payload)
    assert_eq!(s2.ingest_ts.ts_packets_total, (total_frames * 7) as u64);
    assert_eq!(s2.egress_ts.ts_packets_total, (total_frames * 7) as u64);
    assert_eq!(s2.ingest_ts.cc_errors_total, 0);
    assert_eq!(s2.egress_ts.cc_errors_total, 0);
    assert_eq!(s2.ingest_ts.sync_errors_total, 0);
    assert_eq!(s2.egress_ts.sync_errors_total, 0);

    // Engine-internal latency percentiles populated
    assert_eq!(s2.latency.queue_wait.samples_total, total_frames as u64);
    assert_eq!(s2.latency.srt_send.samples_total, total_frames as u64);
    assert_eq!(s2.latency.ingest_to_egress.samples_total, total_frames as u64);
    assert!(s2.latency.queue_wait.p50_ms.is_some());
    assert!(s2.latency.srt_send.p95_ms.is_some());
    assert!(s2.latency.ingest_to_egress.p99_ms.is_some());
    assert!(s2.latency.queue_peak >= 1);

    // Explicit unsupported remote receiver stats semantics on egress
    assert_eq!(s2.ingest.remote_rcv_stats_status, "local_receiver");
    assert_eq!(s2.egress.remote_rcv_stats_status, "unsupported");
    assert!(s2.egress.remote_rcv_drop_pkts.is_none());
    assert!(s2.egress.remote_rcv_loss_pkts.is_none());

    assert!(s2.ingest.tsbpd_ms > 0.0);
    assert!(s2.socket_buf.src_eff_bytes > 0);
    assert!(s2.socket_buf.dst_eff_bytes > 0);
    assert!((s2.video_fps - 59.94).abs() < 1.0, "fps={}", s2.video_fps);
    assert!(wait_until(Duration::from_secs(2), || {
        fetch_stats(api_addr).preview_viewers == 0
    }));

    let (hstatus, hbody) = http_get(api_addr, "/v1/healthz");
    assert_eq!(hstatus, 200);
    let health: HealthSnapshot = serde_json::from_slice(&hbody).expect("parse healthz");
    assert!(health.ok && health.flowing);
    assert_eq!(health.packets, total_frames as u64);
    assert_eq!(health.instance_id, instance_id);

    drop(sender);
    engine.stop();
}

#[test]
fn disconnected_receiver_overflow_reconnect_flush_and_strict_conservation() {
    let mut engine = EngineHandle::start(test_engine_config(16)).expect("start engine");
    let ingest_addr = engine.ingest_addr();
    let egress_addr = engine.egress_listen_addr().expect("egress listener");
    let api_addr = engine.api_addr();

    let sender = connect_live_caller(&[ingest_addr], BondingMode::None, &test_client_opts())
        .expect("connect sender");

    assert!(wait_until(Duration::from_secs(2), || {
        fetch_stats(api_addr).ingest.connected
    }));

    // Send 80 packets with NO receiver connected -> 64 evicted by queue overflow, 16 pending in queue.
    let gop_offsets = [0usize, 3, 1, 2];
    for i in 0..80 {
        let pkt = make_mpegts_video_datagram(i, &gop_offsets);
        sender.send_msg(&pkt).expect("send packet");
        thread::sleep(Duration::from_millis(4));
    }

    assert!(wait_until(Duration::from_secs(2), || {
        fetch_stats(api_addr).app.rx_ok_pkts == 80
    }));
    let s_disc = fetch_stats(api_addr);
    assert!(s_disc.ingest.connected);
    assert!(!s_disc.egress.connected);
    assert_eq!(s_disc.egress.mbps, 0.0, "egress must never copy ingest bitrate");
    assert!(s_disc.app.conservation_ok);
    assert_eq!(s_disc.app.rx_ok_pkts, 80);
    assert_eq!(s_disc.app.tx_ok_pkts, 0);
    assert_eq!(s_disc.app.queue_drop_pkts, 64);
    assert_eq!(s_disc.app.queue_drop_bytes, 64 * 1316);
    assert_eq!(s_disc.app.queue_drop_classes.waiting_pkts, 64);
    assert_eq!(s_disc.app.queue_drop_classes.waiting_bytes, 64 * 1316);
    assert_eq!(s_disc.app.queue_drop_classes.connected_pkts, 0);
    assert_eq!(s_disc.app.queue_drop_classes.unknown_pkts, 0);
    assert_eq!(s_disc.ingest.connections_total, 1);
    assert_eq!(s_disc.ingest.reconnections_total, 0);
    assert_eq!(s_disc.egress.connections_total, 0);
    assert_eq!(s_disc.app.queue_pending_pkts, 16);
    assert_eq!(s_disc.app.queue_pending_bytes, 16 * 1316);
    assert_eq!(s_disc.app.reconnect_flush_pkts, 0);

    // Now connect receiver -> stale 16 queued packets must be flushed into reconnect_flush_* (separate from queue_drop!)
    let receiver = connect_live_caller(&[egress_addr], BondingMode::None, &test_client_opts())
        .expect("connect receiver");
    assert!(wait_until(Duration::from_secs(2), || {
        let s = fetch_stats(api_addr);
        s.egress.connected && s.app.reconnect_flush_pkts == 16
    }));

    // Send 20 live packets and verify they deliver cleanly while conservation stays 100% exact.
    let recv_th = thread::spawn(move || {
        let mut count = 0usize;
        let mut buf = vec![0u8; 2048];
        let deadline = Instant::now() + Duration::from_secs(3);
        while count < 20 && Instant::now() < deadline {
            match receiver.recv_msg(&mut buf) {
                Ok(1316) => count += 1,
                Ok(_) => {}
                Err(e) if e.is_timeout_or_wouldblock() => continue,
                Err(_) => break,
            }
        }
        count
    });
    for i in 80..100 {
        let pkt = make_mpegts_video_datagram(i, &gop_offsets);
        sender.send_msg(&pkt).expect("send live after reconnect");
        thread::sleep(Duration::from_millis(8));
    }
    assert_eq!(recv_th.join().unwrap(), 20);

    let s_after = fetch_stats(api_addr);
    assert!(s_after.app.conservation_ok, "app={:?}", s_after.app);
    assert_eq!(s_after.app.rx_ok_pkts, 100);
    assert_eq!(s_after.app.tx_ok_pkts, 20);
    assert_eq!(s_after.app.queue_drop_pkts, 64);
    assert_eq!(s_after.app.reconnect_flush_pkts, 16);
    assert_eq!(s_after.app.reconnect_flush_bytes, 16 * 1316);
    assert_eq!(s_after.app.queue_pending_pkts, 0);
    assert_eq!(s_after.app.inflight_pkts, 0);
    assert_eq!(s_after.egress.connections_total, 1);
    assert_eq!(s_after.egress.reconnections_total, 0);
    assert!(wait_until(Duration::from_secs(3), || !fetch_stats(api_addr).egress.connected));
    let reconnected = connect_live_caller(&[egress_addr], BondingMode::None, &test_client_opts())
        .expect("reconnect receiver");
    assert!(wait_until(Duration::from_secs(2), || {
        let stats = fetch_stats(api_addr);
        stats.egress.connected && stats.egress.connections_total == 2
    }));
    assert_eq!(fetch_stats(api_addr).egress.reconnections_total, 1);
    drop(reconnected);

    drop(sender);
    engine.stop();
}

#[test]
fn connected_egress_burst_classifies_real_queue_overflow() {
    let mut cfg = test_engine_config(8);
    cfg.sndbuf_bytes = 65_536;
    let mut engine = EngineHandle::start(cfg).expect("start engine");
    let sender = connect_live_caller(
        &[engine.ingest_addr()], BondingMode::None, &test_client_opts(),
    ).expect("connect sender");
    let receive_opts = SocketOpts { rcvbuf_bytes: 65_536, ..test_client_opts() };
    let receiver = connect_live_caller(
        &[engine.egress_listen_addr().unwrap()], BondingMode::None, &receive_opts,
    ).expect("connect receiver");
    let api = engine.api_addr();
    assert!(wait_until(Duration::from_secs(3), || {
        let s = fetch_stats(api);
        s.ingest.connected && s.egress.connected
    }));

    // Keep the live receive socket connected but leave it unread during the burst.
    let packet = make_mpegts_video_datagram(0, &[0, 3, 1, 2]);
    for _ in 0..6 {
        for _ in 0..256 {
            sender.send_msg(&packet).expect("send burst");
        }
        if wait_until(Duration::from_millis(400), || {
            fetch_stats(api).app.queue_drop_classes.connected_pkts > 0
        }) {
            break;
        }
    }
    let stats = fetch_stats(api);
    let classes = stats.app.queue_drop_classes;
    assert!(stats.egress.connected && classes.connected_pkts > 0, "observed app counters: {:?}", stats.app);
    assert_eq!(classes.waiting_pkts, 0);
    assert_eq!(classes.unknown_pkts, 0);
    assert_eq!(classes.connected_pkts, stats.app.queue_drop_pkts);
    assert_eq!(classes.connected_bytes, stats.app.queue_drop_bytes);
    assert!(stats.app.conservation_ok);
    drop(receiver);
    drop(sender);
    engine.stop();
}

#[test]
fn connect_errors_are_strictly_separated_from_media_tx_failures() {
    // Allocate a closed UDP port so egress caller connect reliably fails without hanging.
    let tmp_udp = UdpSocket::bind("127.0.0.1:0").unwrap();
    let unreachable_addr = tmp_udp.local_addr().unwrap();
    drop(tmp_udp);

    let mut cfg = test_engine_config(32);
    cfg.egress = EgressMode::Caller(vec![unreachable_addr]);
    cfg.bonding_mode = BondingMode::None;

    let mut engine = EngineHandle::start(cfg).expect("start caller engine");
    let api_addr = engine.api_addr();

    assert!(
        wait_until(Duration::from_secs(5), || {
            fetch_stats(api_addr).app.connect_errors_total >= 1
        }),
        "expected connect_errors_total >= 1 on unreachable egress caller target"
    );
    let snap = fetch_stats(api_addr);
    assert!(snap.app.connect_errors_total >= 1);
    assert_eq!(
        snap.app.tx_failed_pkts, 0,
        "connect failures must NEVER be counted as media tx_failed_pkts"
    );
    assert!(snap.app.conservation_ok);
    engine.stop();
}

#[test]
fn native_srt_bonding_broadcast_deduplicates_group_stats_and_survives_link_failure() {
    let mut engine = EngineHandle::start(test_engine_config(256)).expect("start engine");
    let ingest_addr = engine.ingest_addr();
    let egress_addr = engine.egress_listen_addr().expect("egress listener");
    let api_addr = engine.api_addr();

    let opts = test_client_opts();
    let bonded_sender =
        connect_live_caller(&[ingest_addr, ingest_addr], BondingMode::Broadcast, &opts)
            .expect("connect 2-member broadcast bonding caller");
    assert!(bonded_sender.is_group());

    let receiver =
        connect_live_caller(&[egress_addr], BondingMode::None, &opts).expect("connect receiver");

    assert!(wait_until(Duration::from_secs(3), || {
        let s = fetch_stats(api_addr);
        s.ingest.connected
            && s.egress.connected
            && s.ingest_bonding.enabled
            && s.ingest_bonding.members.len() >= 2
    }));

    let recv_thread = thread::spawn(move || {
        let mut received = Vec::new();
        let mut buf = vec![0u8; 2048];
        let deadline = Instant::now() + Duration::from_secs(8);
        while received.len() < 60 && Instant::now() < deadline {
            match receiver.recv_msg(&mut buf) {
                Ok(n) if n == 1316 => {
                    let id = u32::from_be_bytes([buf[18], buf[19], buf[20], buf[21]]);
                    received.push(id);
                }
                Ok(_) => {}
                Err(e) if e.is_timeout_or_wouldblock() => continue,
                Err(e) => panic!("bonding receiver error: {e}"),
            }
        }
        received
    });

    let gop_offsets = [0usize, 3, 1, 2];
    for i in 0..30 {
        let pkt = make_mpegts_video_datagram(i, &gop_offsets);
        bonded_sender.send_msg(&pkt).expect("send phase1 bonded");
        thread::sleep(Duration::from_millis(12));
    }

    // The final packets can reach the receiver after a sampler tick under runner contention.
    // Observe both counter sources before cutting link 0.
    assert!(
        wait_until(Duration::from_secs(3), || {
            let stats = fetch_stats(api_addr);
            stats.ingest_bonding.native_group.valid
                && stats.ingest_bonding.native_group.unique_pkts_total >= 30
                && stats.ingest_bonding.path_total_pkts >= 55
        }),
        "expected sampled group and physical-path totals for the first phase"
    );
    let mid = fetch_stats(api_addr);
    assert!(mid.ingest_bonding.enabled);
    assert_eq!(mid.ingest_bonding.mode, "broadcast");
    assert!(mid.ingest_bonding.native_group.supported);
    assert_eq!(
        mid.ingest_bonding.native_group.unique_pkts_total, 30,
        "native SRT group unique packets must reflect deduplicated media (30), not 60 physical pkts"
    );
    assert!(
        mid.ingest_bonding.path_total_pkts >= 55,
        "physical path total across 2 broadcast links should reflect ~2x traffic, got {}",
        mid.ingest_bonding.path_total_pkts
    );
    assert_eq!(
        mid.ingest.pkt_unique_total, 30,
        "top-level ingest.pkt_unique_total must stay deduplicated"
    );

    // Cut member link #0 mid-stream; member #1 must deliver remaining 30 packets with 0 group drops.
    let sender_members = bonded_sender.group_data().expect("sender group_data");
    assert_eq!(sender_members.len(), 2);
    unsafe {
        let _ = srt_sys::srt_close(sender_members[0].socket_id);
    }

    for i in 30..60 {
        let pkt = make_mpegts_video_datagram(i, &gop_offsets);
        bonded_sender.send_msg(&pkt).expect("send phase2 after cut");
        thread::sleep(Duration::from_millis(12));
    }

    let received = recv_thread.join().expect("bonding recv thread");
    assert_eq!(received, (0..60).collect::<Vec<u32>>());

    assert!(
        wait_until(Duration::from_secs(3), || {
            let stats = fetch_stats(api_addr);
            stats.ingest_bonding.native_group.valid
                && stats.ingest_bonding.native_group.unique_pkts_total >= 60
        }),
        "expected sampled group totals for the second phase"
    );
    let fin = fetch_stats(api_addr);
    assert!(fin.app.conservation_ok);
    assert_eq!(fin.app.rx_ok_pkts, 60);
    assert_eq!(fin.app.tx_ok_pkts, 60);
    assert_eq!(fin.ingest_bonding.native_group.unique_pkts_total, 60);
    assert_eq!(fin.ingest_bonding.native_group.group_drop_pkts_total, Some(0));
    assert_eq!(fin.ingest_ts.cc_errors_total, 0);
    assert_eq!(fin.egress_ts.cc_errors_total, 0);

    drop(bonded_sender);
    engine.stop();
}

#[test]
fn live_ingest_single_broadcast_single_broadcast_keeps_counters_and_media() {
    let mut engine = EngineHandle::start(test_engine_config(256)).expect("start engine");
    let api_addr = engine.api_addr();
    let ingest_addr = engine.ingest_addr();
    let opts = test_client_opts();
    let receiver = connect_live_caller(
        &[engine.egress_listen_addr().expect("egress listener")],
        BondingMode::None,
        &opts,
    )
    .expect("connect receiver");
    let instance = engine.instance_id().to_owned();
    const MESSAGES: usize = 20;
    let phases = [
        (BondingMode::None, 20, 0),
        (BondingMode::Broadcast, 20, 20),
        (BondingMode::None, 40, 20),
        (BondingMode::Broadcast, 40, 40),
    ];

    for (phase, (mode, single_total, group_total)) in phases.into_iter().enumerate() {
        let expect_group = matches!(mode, BondingMode::Broadcast);
        let endpoints = if expect_group {
            vec![ingest_addr, ingest_addr]
        } else {
            vec![ingest_addr]
        };
        let sender = connect_live_caller(&endpoints, mode, &opts).expect("connect phase sender");
        assert!(wait_until(Duration::from_secs(4), || {
            let s = fetch_stats(api_addr);
            s.ingest.connected
                && s.egress.connected
                && s.ingest.reconnects_total == phase as u64 + 1
                && s.ingest.is_bonding == expect_group
                && (!expect_group || s.ingest_bonding.members.len() == 2)
        }), "phase {phase} never established its expected session");

        let start = phase * MESSAGES;
        let end = start + MESSAGES;
        for seq in start..end {
            sender
                .send_msg(&make_mpegts_video_datagram(seq, &[0, 3, 1, 2]))
                .expect("send");
            thread::sleep(Duration::from_millis(7));
        }
        let mut buf = [0; 2048];
        let mut received = Vec::with_capacity(MESSAGES);
        let deadline = Instant::now() + Duration::from_secs(4);
        while received.len() < MESSAGES && Instant::now() < deadline {
            match receiver.recv_msg(&mut buf) {
                Ok(1316) => received.push(u32::from_be_bytes(buf[18..22].try_into().unwrap())),
                Ok(n) => panic!("unexpected media message length: {n}"),
                Err(e) if e.is_timeout_or_wouldblock() => continue,
                Err(e) => panic!("receive phase {phase}: {e}"),
            }
        }
        assert_eq!(received, (start as u32..end as u32).collect::<Vec<_>>());
        assert!(wait_until(Duration::from_secs(2), || {
            let s = fetch_stats(api_addr);
            s.instance_id == instance
                && s.ingest.pkt_unique_total == end as u64
                && s.ingest.single_pkt_total == single_total
                && s.ingest_bonding.native_group.unique_pkts_total == group_total
                && s.app.rx_ok_pkts == end as u64
                && s.app.tx_ok_pkts == end as u64
                && s.app.conservation_ok
        }), "phase {phase} counter mismatch: {:?}", fetch_stats(api_addr));
        drop(sender);
        assert!(wait_until(Duration::from_secs(6), || !fetch_stats(api_addr).ingest.connected),
            "phase {phase} did not disconnect");
    }

    engine.stop();
}

#[test]
fn simultaneous_bidirectional_bonding_ingest_and_egress_with_backup_failover() {
    let pass = "srt-cam-v401-dual-bond".to_string();
    let dst_opts = SocketOpts {
        rcvbuf_bytes: 2 * 1024 * 1024,
        sndbuf_bytes: 2 * 1024 * 1024,
        latency_ms: 80,
        passphrase: Some(pass.clone()),
        pbkeylen: 16,
        allow_group_connect: true,
        rcv_timeout_ms: 300,
        snd_timeout_ms: 300,
        ..Default::default()
    };
    let receiver_ln =
        create_live_listener("127.0.0.1:0".parse().unwrap(), &dst_opts).expect("receiver listener");
    let receiver_addr = receiver_ln.local_addr().expect("receiver addr");

    let mut cfg = test_engine_config(256);
    cfg.egress = EgressMode::Caller(vec![receiver_addr, receiver_addr]);
    cfg.bonding_mode = BondingMode::Backup;
    cfg.passphrase = Some(pass.clone());
    cfg.pbkeylen = 16;

    let mut engine = EngineHandle::start(cfg).expect("start dual-bonding engine");
    let ingest_addr = engine.ingest_addr();
    let api_addr = engine.api_addr();

    let cut_primary = Arc::new(AtomicBool::new(false));
    let cut_primary_c = Arc::clone(&cut_primary);

    let recv_thread = thread::spawn(move || {
        let (sock, _) = receiver_ln.accept().expect("accept bonded caller");
        assert!(sock.is_group());
        sock.set_io_timeouts(300, 300);
        let mut received = Vec::new();
        let mut buf = vec![0u8; 2048];
        let mut cut_done = false;
        let deadline = Instant::now() + Duration::from_secs(6);
        while received.len() < 50 && Instant::now() < deadline {
            if !cut_done && cut_primary_c.load(Ordering::Relaxed) {
                if let Ok(members) = sock.group_data() {
                    if let Some(active) = members.iter().find(|m| m.status_str() == "running") {
                        unsafe {
                            let _ = srt_sys::srt_close(active.socket_id);
                        }
                        cut_done = true;
                    }
                }
            }
            match sock.recv_msg(&mut buf) {
                Ok(n) if n == 1316 => {
                    let id = u32::from_be_bytes([buf[18], buf[19], buf[20], buf[21]]);
                    received.push(id);
                }
                Ok(_) => {}
                Err(e) if e.is_timeout_or_wouldblock() => continue,
                Err(e) => panic!("dual-bonding receiver error: {e}"),
            }
        }
        (received, sock)
    });

    // Connect 2-member Broadcast Bonding sender on ingest at the SAME TIME as 2-member Backup Bonding on egress!
    let mut sender_opts = test_client_opts();
    sender_opts.passphrase = Some(pass);
    sender_opts.pbkeylen = 16;
    let bonded_sender =
        connect_live_caller(&[ingest_addr, ingest_addr], BondingMode::Broadcast, &sender_opts)
            .expect("connect encrypted broadcast ingest");

    assert!(
        wait_until(Duration::from_secs(4), || {
            let s = fetch_stats(api_addr);
            s.ingest_bonding.enabled
                && s.ingest_bonding.members.len() == 2
                && s.egress_bonding.enabled
                && s.egress_bonding.members.len() == 2
        }),
        "both ingest_bonding and egress_bonding must report 2 members simultaneously"
    );

    let gop_offsets = [0usize, 3, 1, 2];
    for i in 0..25 {
        let pkt = make_mpegts_video_datagram(i, &gop_offsets);
        bonded_sender.send_msg(&pkt).expect("send dual-bond p1");
        thread::sleep(Duration::from_millis(12));
    }

    // Trigger Backup egress primary link failover mid-stream!
    cut_primary.store(true, Ordering::Relaxed);
    thread::sleep(Duration::from_millis(80));

    for i in 25..50 {
        let pkt = make_mpegts_video_datagram(i, &gop_offsets);
        bonded_sender.send_msg(&pkt).expect("send dual-bond p2");
        thread::sleep(Duration::from_millis(12));
    }

    let (received, _keep) = recv_thread.join().expect("recv thread");
    assert!(
        received.len() >= 35 && received.iter().any(|&id| id >= 45),
        "backup failover must switch to standby link and deliver post-failover packets (got {}/50, max_id={:?})",
        received.len(),
        received.iter().max()
    );

    thread::sleep(Duration::from_millis(250));
    let snap = fetch_stats(api_addr);
    assert!(snap.ingest.encrypted && snap.egress.encrypted);
    assert!(snap.ingest_bonding.enabled && snap.ingest_bonding.mode == "broadcast");
    assert_eq!(snap.ingest_bonding.members.len(), 2);
    assert!(snap.egress_bonding.enabled && snap.egress_bonding.mode == "backup");
    assert!(snap.egress_bonding.native_group.supported);
    assert_eq!(snap.egress_bonding.native_group.remote_rcv_stats_status, "unsupported");
    assert!(snap.egress_bonding.native_group.remote_rcv_drop_pkts.is_none());
    assert!(snap.app.conservation_ok);

    drop(bonded_sender);
    engine.stop();
}

#[test]
fn single_link_udp_impairment_burst_triggers_ts_cc_error_and_preserves_conservation() {
    let mut cfg = test_engine_config(256);
    cfg.latency_ms = 60;
    let mut engine = EngineHandle::start(cfg).expect("start engine");
    let ingest_addr = engine.ingest_addr();
    let egress_addr = engine.egress_listen_addr().expect("egress listener");
    let api_addr = engine.api_addr();

    // Inject moderate loss + jitter + reorder + an unrecoverable 35-packet blackout burst (> 60ms TSBPD)
    let proxy = UdpImpairmentProxy::start(
        ingest_addr,
        ImpairmentProfile {
            drop_every_n: 12,
            burst_start: 20,
            burst_end: 55,
            reorder_every_m: 9,
            jitter_ms: 4,
        },
    );

    let mut opts = test_client_opts();
    opts.latency_ms = 60;
    let sender = connect_live_caller(&[proxy.addr()], BondingMode::None, &opts).expect("connect sender");
    let receiver = connect_live_caller(&[egress_addr], BondingMode::None, &opts).expect("connect receiver");

    assert!(wait_until(Duration::from_secs(3), || {
        let s = fetch_stats(api_addr);
        s.ingest.connected && s.egress.connected
    }));

    let recv_th = thread::spawn(move || {
        let mut count = 0usize;
        let mut buf = vec![0u8; 2048];
        let deadline = Instant::now() + Duration::from_secs(4);
        while Instant::now() < deadline {
            match receiver.recv_msg(&mut buf) {
                Ok(1316) => count += 1,
                Ok(_) => {}
                Err(e) if e.is_timeout_or_wouldblock() => {
                    if count > 0 {
                        // Drain until quiet after stream ends
                        continue;
                    }
                }
                Err(_) => break,
            }
        }
        count
    });

    let gop_offsets = [0usize, 3, 1, 2];
    for i in 0..90 {
        let pkt = make_mpegts_video_datagram(i, &gop_offsets);
        sender.send_msg(&pkt).expect("send impaired single-link");
        thread::sleep(Duration::from_millis(12));
    }

    let delivered = recv_th.join().unwrap();
    assert!(delivered > 20, "expected partial delivery across burst, got {delivered}");

    thread::sleep(Duration::from_millis(250));
    let snap = fetch_stats(api_addr);
    assert!(snap.app.conservation_ok, "app={:?}", snap.app);
    assert_eq!(snap.app.pkt_imbalance, 0);
    assert_eq!(snap.app.byte_imbalance, 0);
    assert!(snap.ingest.pkt_lost_total > 0, "expected SRT loss on impaired link");
    assert!(
        snap.ingest_ts.cc_errors_total > 0 || snap.ingest.pkt_dropped_total > 0,
        "burst > TSBPD should trigger either TS CC error or SRT drop: ts={:?} ingest={:?}",
        snap.ingest_ts,
        snap.ingest
    );

    drop(sender);
    engine.stop();
}

#[test]
fn isolated_fault_injection_broadcast_impairment_separates_member_loss_from_group_drops() {
    let mut engine = EngineHandle::start(test_engine_config(256)).expect("start engine");
    let ingest_addr = engine.ingest_addr();
    let egress_addr = engine.egress_listen_addr().expect("egress listener");
    let api_addr = engine.api_addr();

    // Link 1 runs through heavy impairment proxy (20% drop + jitter + reorder + 10-pkt burst drop);
    // Link 2 runs directly on clean loopback.
    let proxy = UdpImpairmentProxy::start(
        ingest_addr,
        ImpairmentProfile {
            drop_every_n: 5,
            burst_start: 20,
            burst_end: 32,
            reorder_every_m: 7,
            jitter_ms: 8,
        },
    );

    let opts = test_client_opts();
    let bonded_sender =
        connect_live_caller(&[proxy.addr(), ingest_addr], BondingMode::Broadcast, &opts)
            .expect("connect impaired+clean broadcast group");
    let receiver =
        connect_live_caller(&[egress_addr], BondingMode::None, &opts).expect("connect receiver");

    assert!(wait_until(Duration::from_secs(4), || {
        let s = fetch_stats(api_addr);
        s.ingest_bonding.enabled && s.ingest_bonding.members.len() == 2 && s.egress.connected
    }));

    let recv_th = thread::spawn(move || {
        let mut count = 0usize;
        let mut buf = vec![0u8; 2048];
        let deadline = Instant::now() + Duration::from_secs(6);
        while count < 60 && Instant::now() < deadline {
            match receiver.recv_msg(&mut buf) {
                Ok(1316) => count += 1,
                Ok(_) => {}
                Err(e) if e.is_timeout_or_wouldblock() => continue,
                Err(_) => break,
            }
        }
        count
    });

    let gop_offsets = [0usize, 3, 1, 2];
    for i in 0..60 {
        let pkt = make_mpegts_video_datagram(i, &gop_offsets);
        bonded_sender.send_msg(&pkt).expect("send impaired broadcast");
        thread::sleep(Duration::from_millis(12));
    }

    assert_eq!(recv_th.join().unwrap(), 60, "clean link must protect all 60 packets");

    thread::sleep(Duration::from_millis(300));
    let snap = fetch_stats(api_addr);
    assert!(
        snap.ingest_bonding.path_total_lost > 0,
        "impaired member link must report physical path loss, got {:?}",
        snap.ingest_bonding
    );
    assert_eq!(
        snap.ingest_bonding.native_group.group_drop_pkts_total,
        Some(0),
        "native group drops must remain 0 when clean member protected the stream"
    );
    assert_eq!(
        snap.ingest.pkt_dropped_total, 0,
        "top-level ingest.pkt_dropped_total must NOT copy physical member losses/drops"
    );
    assert_eq!(snap.ingest_ts.cc_errors_total, 0);
    assert_eq!(snap.egress_ts.cc_errors_total, 0);
    assert!(snap.app.conservation_ok);

    drop(bonded_sender);
    engine.stop();
}

#[test]
fn process_restart_produces_distinct_instance_id() {
    let mut e1 = EngineHandle::start(test_engine_config(32)).expect("start e1");
    let id1 = e1.instance_id().to_string();
    e1.stop();

    let mut e2 = EngineHandle::start(test_engine_config(32)).expect("start e2");
    let id2 = e2.instance_id().to_string();
    e2.stop();

    assert_ne!(id1, id2, "each engine process startup must mint a unique instance_id");
}

#[test]
fn relays_live_payload_larger_than_1316_bytes() {
    let mut engine = EngineHandle::start(test_engine_config(64)).expect("start engine");
    let ingest_addr = engine.ingest_addr();
    let egress_addr = engine.egress_listen_addr().expect("egress listener addr");
    let api_addr = engine.api_addr();

    let opts = test_client_opts();
    let sender = connect_live_caller(&[ingest_addr], BondingMode::None, &opts).expect("sender");
    let receiver =
        connect_live_caller(&[egress_addr], BondingMode::None, &opts).expect("receiver");

    assert!(wait_until(Duration::from_secs(4), || {
        let s = fetch_stats(api_addr);
        s.ingest.connected && s.egress.connected
    }));

    let mut payload = vec![0x5Au8; 1400];
    payload[0..4].copy_from_slice(&0xDEADBEEFu32.to_be_bytes());
    let expected = payload.clone();

    let recv_th = thread::spawn(move || {
        let mut buf = vec![0u8; 2048];
        let deadline = Instant::now() + Duration::from_secs(4);
        while Instant::now() < deadline {
            match receiver.recv_msg(&mut buf) {
                Ok(n) => return Some(buf[..n].to_vec()),
                Err(e) if e.is_timeout_or_wouldblock() => continue,
                Err(_) => return None,
            }
        }
        None
    });

    sender
        .send_msg(&payload)
        .expect("send 1400B payload without SRT_ELARGEMSG");
    let received = recv_th.join().unwrap().expect("receive 1400B payload");
    assert_eq!(received, expected, "1400B live payload must relay verbatim");

    drop(sender);
    engine.stop();
}

#[test]
fn http_api_head_healthz_keep_alive_and_prompt_shutdown() {
    let mut engine = EngineHandle::start(test_engine_config(32)).expect("start engine");
    let api_addr = engine.api_addr();

    let mut stream = TcpStream::connect(api_addr).expect("connect api");
    stream
        .set_read_timeout(Some(Duration::from_secs(2)))
        .expect("set read timeout");

    // 1. HEAD /v1/healthz returns headers with empty body over Keep-Alive.
    stream
        .write_all(b"HEAD /v1/healthz HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: keep-alive\r\n\r\n")
        .expect("write HEAD");
    let (status1, body1) = read_one_http_response(&mut stream, false);
    assert_eq!(status1, 200);
    assert!(body1.is_empty(), "HEAD /v1/healthz must have empty body");

    // 2. Reuse the exact same TCP connection for two consecutive GET /v1/stats calls.
    for _ in 0..2 {
        stream
            .write_all(b"GET /v1/stats HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: keep-alive\r\n\r\n")
            .expect("write GET /v1/stats");
        let (status, body) = read_one_http_response(&mut stream, true);
        assert_eq!(status, 200);
        let snap: StatsSnapshot = serde_json::from_slice(&body).expect("parse stats json");
        assert!(snap.app.conservation_ok);
    }

    // 3. Engine stop must return promptly even while an idle Keep-Alive socket remains open.
    let stop_start = Instant::now();
    engine.stop();
    let elapsed = stop_start.elapsed();
    assert!(
        elapsed < Duration::from_secs(1),
        "engine.stop() took {elapsed:?} with an idle Keep-Alive connection open"
    );
    drop(stream);
}

fn read_one_http_response(stream: &mut TcpStream, expect_body: bool) -> (u16, Vec<u8>) {
    let mut raw = Vec::with_capacity(4096);
    let mut tmp = [0u8; 1024];
    let header_end = loop {
        let n = stream.read(&mut tmp).expect("read http header");
        assert!(n > 0, "unexpected EOF waiting for HTTP header");
        raw.extend_from_slice(&tmp[..n]);
        if let Some(pos) = raw.windows(4).position(|w| w == b"\r\n\r\n") {
            break pos + 4;
        }
    };
    let head = String::from_utf8_lossy(&raw[..header_end]);
    let mut lines = head.split("\r\n");
    let status_line = lines.next().expect("status line");
    let status: u16 = status_line
        .split_whitespace()
        .nth(1)
        .expect("status code")
        .parse()
        .expect("parse status code");
    let mut content_len: usize = 0;
    for line in lines {
        if let Some((k, v)) = line.split_once(':') {
            if k.trim().eq_ignore_ascii_case("content-length") {
                content_len = v.trim().parse().expect("content-length");
            }
        }
    }
    if !expect_body {
        assert!(content_len > 0, "HEAD /v1/healthz must advertise Content-Length");
        return (status, raw[header_end..].to_vec());
    }
    let mut body = raw[header_end..].to_vec();
    while body.len() < content_len {
        let n = stream.read(&mut tmp).expect("read http body");
        assert!(n > 0, "unexpected EOF reading HTTP body");
        body.extend_from_slice(&tmp[..n]);
    }
    if body.len() > content_len {
        body.truncate(content_len);
    }
    (status, body)
}

#[test]
fn disconnected_leg_clears_stats_valid_peer_ip_encrypted_and_max_bw() {
    let mut cfg = test_engine_config(32);
    cfg.passphrase = Some("supersecretpassphrase".to_string());
    cfg.pbkeylen = 16;
    let mut engine = EngineHandle::start(cfg).expect("start encrypted engine");
    let ingest_addr = engine.ingest_addr();
    let api_addr = engine.api_addr();

    let mut opts = test_client_opts();
    opts.passphrase = Some("supersecretpassphrase".to_string());
    opts.pbkeylen = 16;
    let sender = connect_live_caller(&[ingest_addr], BondingMode::None, &opts).expect("sender");

    assert!(wait_until(Duration::from_secs(4), || {
        let s = fetch_stats(api_addr);
        s.ingest.connected && s.ingest.stats_valid && s.ingest.encrypted && !s.ingest.peer_ip.is_empty()
    }));

    drop(sender);
    assert!(wait_until(Duration::from_secs(5), || {
        let s = fetch_stats(api_addr);
        !s.ingest.connected
    }));

    let s = fetch_stats(api_addr);
    assert!(!s.ingest.stats_valid, "stats_valid must reset on disconnect");
    assert!(s.ingest.peer_ip.is_empty(), "peer_ip must reset on disconnect");
    assert!(!s.ingest.encrypted, "encrypted must reset on disconnect");
    assert_eq!(s.ingest.max_bw_mbps, 0.0, "max_bw_mbps must reset on disconnect");

    engine.stop();
}

/// Accept one SRT group and record `(packet id, arrival time)` until `stop`.
fn spawn_group_receiver(
    listener: srt_engine::srt::SrtSocket,
    stop: Arc<AtomicBool>,
) -> thread::JoinHandle<Vec<(u32, Instant)>> {
    thread::spawn(move || {
        let (sock, _) = listener.accept().expect("accept bonded caller");
        sock.set_io_timeouts(100, 100);
        let mut got = Vec::new();
        let mut buf = vec![0u8; 2048];
        while !stop.load(Ordering::Relaxed) {
            match sock.recv_msg(&mut buf) {
                Ok(1316) => got.push((
                    u32::from_be_bytes([buf[18], buf[19], buf[20], buf[21]]),
                    Instant::now(),
                )),
                Ok(_) => {}
                Err(e) if e.is_timeout_or_wouldblock() => {}
                Err(_) => break,
            }
        }
        got
    })
}

/// Hostname bonding targets whose DNS never answers must not delay a single send.
#[test]
fn hanging_dns_never_pauses_egress_sends_or_shutdown() {
    use std::sync::{Condvar, Mutex};

    let listener = create_live_listener("127.0.0.1:0".parse().unwrap(), &test_client_opts())
        .expect("receiver listener");
    let target = listener.local_addr().expect("receiver addr");
    let stop_recv = Arc::new(AtomicBool::new(false));
    let receiver = spawn_group_receiver(listener, Arc::clone(&stop_recv));

    let mut cfg = test_engine_config(64);
    cfg.egress = EgressMode::Caller(vec![target, target]);
    cfg.egress_caller_specs = vec!["main.test:9000".to_string(), "spare.test:9000".to_string()];
    cfg.bonding_mode = BondingMode::Broadcast;

    // Lookups hang until the end of the test and report which thread was blocked.
    let callers: Arc<Mutex<Vec<String>>> = Arc::default();
    let released = Arc::new((Mutex::new(false), Condvar::new()));
    let resolver = {
        let callers = Arc::clone(&callers);
        let released = Arc::clone(&released);
        Arc::new(move |_: &str| {
            let name = thread::current().name().unwrap_or("?").to_string();
            callers.lock().unwrap().push(name);
            let (lock, cv) = &*released;
            let _g = cv
                .wait_timeout_while(lock.lock().unwrap(), Duration::from_secs(20), |r| !*r)
                .unwrap();
            None
        })
    };
    let mut engine = EngineHandle::start_with_resolver(cfg, resolver).expect("start engine");
    let api_addr = engine.api_addr();
    let sender = connect_live_caller(&[engine.ingest_addr()], BondingMode::None, &test_client_opts())
        .expect("sender");
    assert!(
        wait_until(Duration::from_secs(3), || fetch_stats(api_addr).egress.connected),
        "egress must connect from the startup addresses without waiting for DNS"
    );

    // 8 s of media spans at least two of the 3 s refresh ticks.
    let gop = [0usize, 3, 1, 2];
    let sending = Instant::now();
    let mut sent = 0usize;
    while sending.elapsed() < Duration::from_secs(8) {
        sender.send_msg(&make_mpegts_video_datagram(sent, &gop)).expect("send");
        sent += 1;
        thread::sleep(Duration::from_millis(10));
    }
    thread::sleep(Duration::from_millis(400));
    let snap = fetch_stats(api_addr);

    let stopping = Instant::now();
    engine.stop();
    let stop_took = stopping.elapsed();
    stop_recv.store(true, Ordering::Relaxed);
    let got = receiver.join().expect("receiver");
    *released.0.lock().unwrap() = true;
    released.1.notify_all();

    let callers = callers.lock().unwrap().clone();
    assert!(!callers.is_empty(), "the hanging resolver was never exercised");
    assert!(
        callers.iter().all(|name| name.starts_with("srt-dns-")),
        "name resolution ran outside the DNS threads: {callers:?}"
    );
    let max_gap = got.windows(2).map(|w| w[1].1 - w[0].1).max().unwrap_or_default();
    eprintln!(
        "hanging DNS: sent={sent} received={} max_gap={max_gap:?} dropped={} stop={stop_took:?} lookups={callers:?}",
        got.len(),
        snap.app.queue_drop_pkts
    );
    assert!(max_gap < Duration::from_millis(1000), "media paused for {max_gap:?}");
    assert_eq!(snap.app.queue_drop_pkts, 0, "ring overflowed while DNS was hanging");
    assert!(got.len() + 5 >= sent, "received {} of {sent}", got.len());
    assert!(stop_took < Duration::from_secs(3), "shutdown waited for DNS: {stop_took:?}");
}

/// The cached address still follows DNS: a changed record is used for the next connection.
#[test]
fn refreshed_dns_address_is_used_for_the_next_connect() {
    let listener = create_live_listener("127.0.0.1:0".parse().unwrap(), &test_client_opts())
        .expect("receiver listener");
    let moved_to = listener.local_addr().expect("receiver addr");
    // The startup address has no SRT peer; a bound UDP socket keeps the port reserved.
    let dead = UdpSocket::bind("127.0.0.1:0").expect("reserve port");

    let mut cfg = test_engine_config(64);
    cfg.egress = EgressMode::Caller(vec![dead.local_addr().unwrap()]);
    cfg.egress_caller_specs = vec!["moved.test:9000".to_string()];
    cfg.bonding_mode = BondingMode::None;
    let mut engine =
        EngineHandle::start_with_resolver(cfg, Arc::new(move |_: &str| Some(moved_to))).expect("start");
    let api_addr = engine.api_addr();
    assert!(
        wait_until(Duration::from_secs(12), || fetch_stats(api_addr).egress.connected),
        "egress never followed the changed DNS record"
    );
    engine.stop();
}

/// One running plus one idle standby link is the normal state of a Backup caller.
#[test]
fn backup_caller_with_idle_standby_reports_connected_until_a_link_is_lost() {
    let listener = create_live_listener("127.0.0.1:0".parse().unwrap(), &test_client_opts())
        .expect("receiver listener");
    let target = listener.local_addr().expect("receiver addr");
    // The second path runs through a UDP proxy so the test can cut it for good.
    let proxy = UdpImpairmentProxy::start(
        target,
        ImpairmentProfile {
            drop_every_n: 0,
            burst_start: 0,
            burst_end: 0,
            reorder_every_m: 0,
            jitter_ms: 0,
        },
    );
    let stop_recv = Arc::new(AtomicBool::new(false));
    let receiver = spawn_group_receiver(listener, Arc::clone(&stop_recv));

    let mut cfg = test_engine_config(128);
    cfg.egress = EgressMode::Caller(vec![target, proxy.addr()]);
    cfg.bonding_mode = BondingMode::Backup;
    let mut engine = EngineHandle::start(cfg).expect("start engine");
    let api_addr = engine.api_addr();
    let sender = connect_live_caller(&[engine.ingest_addr()], BondingMode::None, &test_client_opts())
        .expect("sender");

    let gop = [0usize, 3, 1, 2];
    let stop_send = Arc::new(AtomicBool::new(false));
    let media = {
        let stop_send = Arc::clone(&stop_send);
        thread::spawn(move || {
            let mut i = 0;
            while !stop_send.load(Ordering::Relaxed) {
                let _ = sender.send_msg(&make_mpegts_video_datagram(i, &gop));
                i += 1;
                thread::sleep(Duration::from_millis(10));
            }
        })
    };

    let statuses = |s: &StatsSnapshot| {
        let mut v: Vec<String> = s.egress_bonding.members.iter().map(|m| m.status.clone()).collect();
        v.sort();
        v
    };
    // Backup may briefly run both links while it qualifies the main one.
    let connected = wait_until(Duration::from_secs(8), || {
        let s = fetch_stats(api_addr);
        statuses(&s) == ["idle", "running"] && s.egress_bonding.group_state == "connected"
    });
    let healthy = fetch_stats(api_addr);

    drop(proxy);
    let degraded = wait_until(Duration::from_secs(12), || {
        fetch_stats(api_addr).egress_bonding.group_state == "degraded"
    });
    stop_send.store(true, Ordering::Relaxed);
    media.join().unwrap();
    engine.stop();
    stop_recv.store(true, Ordering::Relaxed);
    let _ = receiver.join();
    assert!(
        connected,
        "healthy main + standby reported as {} {:?}",
        healthy.egress_bonding.group_state,
        statuses(&healthy)
    );
    assert!(degraded, "losing the standby link must still degrade the group");
}
