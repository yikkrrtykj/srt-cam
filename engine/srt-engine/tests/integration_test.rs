use std::io::{Read, Write};
use std::net::{SocketAddr, TcpStream};
use std::thread;
use std::time::{Duration, Instant};

use srt_engine::config::{BondingMode, EgressMode, EngineConfig};
use srt_engine::pipeline::EngineHandle;
use srt_engine::srt::{connect_live_caller, SocketOpts};
use srt_engine::telemetry::{HealthSnapshot, StatsSnapshot};

fn http_get(addr: SocketAddr, path: &str) -> (u16, Vec<u8>) {
    let mut stream = TcpStream::connect_timeout(&addr, Duration::from_secs(2)).expect("connect api");
    stream
        .set_read_timeout(Some(Duration::from_secs(3)))
        .expect("set read timeout");
    let req = format!("GET {path} HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n");
    stream.write_all(req.as_bytes()).expect("write request");
    let mut raw = Vec::new();
    let _ = stream.read_to_end(&mut raw);
    let header_end = raw
        .windows(4)
        .position(|w| w == b"\r\n\r\n")
        .expect("valid http response");
    let head = String::from_utf8_lossy(&raw[..header_end]);
    let status: u16 = head
        .lines()
        .next()
        .unwrap_or("")
        .split_whitespace()
        .nth(1)
        .and_then(|s| s.parse().ok())
        .unwrap_or(0);
    (status, raw[header_end + 4..].to_vec())
}

fn fetch_stats(addr: SocketAddr) -> StatsSnapshot {
    let (status, body) = http_get(addr, "/v1/stats");
    assert_eq!(status, 200, "GET /v1/stats returned status {status}");
    serde_json::from_slice(&body).expect("parse StatsSnapshot JSON")
}

fn encode_pts(pts: u64) -> [u8; 5] {
    [
        0x21 | (((pts >> 29) & 0x0E) as u8),
        ((pts >> 22) & 0xFF) as u8,
        0x01 | (((pts >> 14) & 0xFE) as u8),
        ((pts >> 7) & 0xFF) as u8,
        0x01 | (((pts << 1) & 0xFE) as u8),
    ]
}

fn make_mpegts_video_datagram(frame_idx: usize, gop_offsets: &[usize; 4]) -> Vec<u8> {
    // 7 x 188 = 1316 bytes (standard SRT live MPEG-TS payload size)
    let mut out = vec![0xFFu8; 1316];
    let gop_base = (frame_idx / 4) * 4;
    let disp_idx = gop_base + gop_offsets[frame_idx % 4];
    let pts = ((disp_idx as f64) * 1501.5).round() as u64; // 59.94 fps in 90 kHz ticks

    // Packet 0: Video PES header on PID 0x0100 with PTS + sequence marker in payload
    out[0] = 0x47;
    out[1] = 0x41; // PUSI=1, PID high = 0x01
    out[2] = 0x00; // PID low = 0x00 -> PID 0x0100
    out[3] = 0x10 | ((frame_idx as u8) & 0x0F);
    out[4..8].copy_from_slice(&[0x00, 0x00, 0x01, 0xE0]);
    out[8..13].copy_from_slice(&[0x00, 0x00, 0x80, 0x80, 0x05]);
    out[13..18].copy_from_slice(&encode_pts(pts));
    out[18..22].copy_from_slice(&(frame_idx as u32).to_be_bytes());

    // Packets 1..6: continuation MPEG-TS packets on PID 0x0100
    for k in 1..7 {
        let base = k * 188;
        out[base] = 0x47;
        out[base + 1] = 0x01;
        out[base + 2] = 0x00;
        out[base + 3] = 0x10 | (((frame_idx + k) as u8) & 0x0F);
    }
    out
}

fn test_engine_config(queue_cap: usize) -> EngineConfig {
    EngineConfig {
        channel_id: "srt-test1".to_string(),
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
        max_preview_viewers: 2,
        preview_timeout_sec: 3,
        stats_interval_ms: 150,
    }
}

fn test_client_opts() -> SocketOpts {
    SocketOpts {
        rcvbuf_bytes: 4 * 1024 * 1024,
        sndbuf_bytes: 4 * 1024 * 1024,
        latency_ms: 80,
        pbkeylen: 16,
        rcv_timeout_ms: 300,
        snd_timeout_ms: 300,
        ..Default::default()
    }
}

fn wait_until<F: Fn() -> bool>(timeout: Duration, pred: F) -> bool {
    let deadline = Instant::now() + timeout;
    while Instant::now() < deadline {
        if pred() {
            return true;
        }
        thread::sleep(Duration::from_millis(25));
    }
    false
}

#[test]
fn point_to_point_srt_relay_stats_fps_and_preview_tap() {
    let mut engine = EngineHandle::start(test_engine_config(512)).expect("start engine");
    let ingest_addr = engine.ingest_addr();
    let egress_addr = engine.egress_listen_addr().expect("egress listener addr");
    let api_addr = engine.api_addr();

    let opts = test_client_opts();
    let sender = connect_live_caller(&[ingest_addr], BondingMode::None, &opts).expect("connect sender");
    let receiver =
        connect_live_caller(&[egress_addr], BondingMode::None, &opts).expect("connect receiver");

    assert!(
        wait_until(Duration::from_secs(3), || {
            let s = fetch_stats(api_addr);
            s.ingest.connected && s.egress.connected
        }),
        "expected both ingest and egress connected"
    );

    // Stream 120 frames at real 59.94 fps (~2.0s) so PTS-exact FPS meter locks cleanly.
    let total_frames = 120usize;
    let recv_thread = thread::spawn(move || {
        let mut received_ids = Vec::with_capacity(total_frames);
        let mut buf = vec![0u8; 2048];
        let deadline = Instant::now() + Duration::from_secs(6);
        while received_ids.len() < total_frames && Instant::now() < deadline {
            match receiver.recv_msg(&mut buf) {
                Ok(n) if n == 1316 => {
                    assert_eq!(buf[0], 0x47);
                    let id = u32::from_be_bytes([buf[18], buf[19], buf[20], buf[21]]);
                    received_ids.push(id);
                }
                Ok(_) => {}
                Err(e) if e.is_timeout_or_wouldblock() => continue,
                Err(e) => panic!("receiver error: {e}"),
            }
        }
        (received_ids, receiver)
    });

    // Spawn an on-demand preview client mid-stream to test GET /v1/ts
    let preview_handle = thread::spawn(move || {
        thread::sleep(Duration::from_millis(400));
        let mut stream = TcpStream::connect_timeout(&api_addr, Duration::from_secs(2))
            .expect("connect preview");
        stream
            .set_read_timeout(Some(Duration::from_secs(2)))
            .expect("preview timeout");
        let req = "GET /v1/ts HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n";
        stream.write_all(req.as_bytes()).expect("write preview req");
        let mut chunk = vec![0u8; 4096];
        let mut total = Vec::new();
        while total.len() < 1316 {
            match stream.read(&mut chunk) {
                Ok(0) => break,
                Ok(n) => total.extend_from_slice(&chunk[..n]),
                Err(_) => break,
            }
        }
        total
    });

    let gop_offsets = [0usize, 3, 1, 2];
    let start = Instant::now();
    for i in 0..total_frames {
        let target = start + Duration::from_micros(((i as f64) * 16_683.33) as u64);
        let now = Instant::now();
        if target > now {
            thread::sleep(target - now);
        }
        let pkt = make_mpegts_video_datagram(i, &gop_offsets);
        let sent = sender.send_msg(&pkt).expect("send mpegts datagram");
        assert_eq!(sent, 1316);
    }

    let (received_ids, _receiver_keepalive) = recv_thread.join().expect("recv thread");
    assert_eq!(
        received_ids.len(),
        total_frames,
        "expected all {total_frames} datagrams delivered end-to-end"
    );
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
    assert_eq!(
        preview_bytes[hdr_end + 4],
        0x47,
        "preview body must start with MPEG-TS sync byte 0x47"
    );

    // Wait for at least one stats tick after stream finishes and check monotonic sample_seq.
    thread::sleep(Duration::from_millis(300));
    let s1 = fetch_stats(api_addr);
    let s2 = fetch_stats(api_addr);
    assert!(s2.sample_seq > s1.sample_seq, "sample_seq must strictly increase");
    assert_eq!(s2.app.sent_ok_pkts, total_frames as u64);
    assert_eq!(s2.app.sent_ok_bytes, (total_frames * 1316) as u64);
    assert_eq!(s2.app.send_err_pkts, 0);
    assert_eq!(s2.app.queue_drop_pkts, 0);
    assert!(s2.ingest.pkt_total >= total_frames as u64);
    assert!(s2.egress.pkt_total >= total_frames as u64);
    assert!(
        s2.ingest.rtt_ms.is_finite() && s2.ingest.rtt_ms >= 0.0,
        "expected valid ingest RTT, got {}",
        s2.ingest.rtt_ms
    );
    assert!(
        s2.egress.rtt_ms.is_finite() && s2.egress.rtt_ms >= 0.0,
        "expected valid egress RTT, got {}",
        s2.egress.rtt_ms
    );
    assert!(s2.ingest.tsbpd_ms > 0.0, "expected positive ingest TSBPD latency from srt_bistats");
    assert!(s2.socket_buf.src_eff_bytes > 0);
    assert!(s2.socket_buf.dst_eff_bytes > 0);
    assert!(
        (s2.video_fps - 59.94).abs() < 1.0,
        "expected inline PTS-exact FPS ~59.94, got {}",
        s2.video_fps
    );
    assert!(
        wait_until(Duration::from_secs(2), || fetch_stats(api_addr).preview_viewers == 0),
        "preview_viewers must return to 0 after client closes"
    );

    let (hstatus, hbody) = http_get(api_addr, "/v1/healthz");
    assert_eq!(hstatus, 200);
    let health: HealthSnapshot = serde_json::from_slice(&hbody).expect("parse healthz");
    assert!(health.ok && health.flowing);
    assert_eq!(health.packets, total_frames as u64);

    drop(sender);
    engine.stop();
}

#[test]
fn disconnected_receiver_does_not_block_ingest_or_copy_bitrate() {
    let mut engine = EngineHandle::start(test_engine_config(16)).expect("start engine");
    let ingest_addr = engine.ingest_addr();
    let api_addr = engine.api_addr();

    let sender = connect_live_caller(&[ingest_addr], BondingMode::None, &test_client_opts())
        .expect("connect sender");

    assert!(
        wait_until(Duration::from_secs(2), || fetch_stats(api_addr).ingest.connected),
        "ingest should connect even with no receiver"
    );

    let gop_offsets = [0usize, 3, 1, 2];
    for i in 0..80 {
        let pkt = make_mpegts_video_datagram(i, &gop_offsets);
        sender.send_msg(&pkt).expect("send packet");
        thread::sleep(Duration::from_millis(5));
    }

    thread::sleep(Duration::from_millis(350));
    let stats = fetch_stats(api_addr);

    assert!(stats.ingest.connected);
    assert!(!stats.egress.connected, "egress must be disconnected");
    assert_eq!(
        stats.egress.mbps, 0.0,
        "egress mbps must NEVER copy ingest bitrate"
    );
    assert_eq!(stats.app.sent_ok_pkts, 0);
    assert!(
        stats.app.queue_drop_pkts > 0,
        "bounded ring queue must drop overflow without blocking ingest, got {}",
        stats.app.queue_drop_pkts
    );
    assert!(stats.ingest.pkt_total >= 80);

    drop(sender);
    engine.stop();
}

#[test]
fn native_srt_bonding_broadcast_ingest_reports_members_and_survives_link_failure() {
    let mut engine = EngineHandle::start(test_engine_config(256)).expect("start engine");
    let ingest_addr = engine.ingest_addr();
    let egress_addr = engine.egress_listen_addr().expect("egress listener");
    let api_addr = engine.api_addr();

    let opts = test_client_opts();
    // Connect a 2-member SRT_GTYPE_BROADCAST Bonding Caller to the engine's ingest listener.
    let bonded_sender = connect_live_caller(
        &[ingest_addr, ingest_addr],
        BondingMode::Broadcast,
        &opts,
    )
    .expect("connect 2-member broadcast bonding caller");
    assert!(bonded_sender.is_group(), "sender must be an SRT_GROUP");

    let receiver =
        connect_live_caller(&[egress_addr], BondingMode::None, &opts).expect("connect receiver");

    assert!(
        wait_until(Duration::from_secs(3), || {
            let s = fetch_stats(api_addr);
            s.ingest.connected
                && s.egress.connected
                && s.ingest.is_bonding
                && s.ingest.bonding_members.len() >= 2
        }),
        "expected 2-member bonding ingest group connected, got: {:?}",
        fetch_stats(api_addr).ingest
    );

    let snap_before = fetch_stats(api_addr);
    assert_eq!(snap_before.ingest.bonding_mode, "broadcast");
    assert_eq!(snap_before.ingest.bonding_members.len(), 2);

    // Start receiver thread expecting 60 packets across a mid-stream single-link cut!
    let recv_thread = thread::spawn(move || {
        let mut received = Vec::new();
        let mut buf = vec![0u8; 2048];
        let deadline = Instant::now() + Duration::from_secs(5);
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
        thread::sleep(Duration::from_millis(10));
    }

    // Cut member link #0 mid-stream; Broadcast group must seamlessly deliver remaining 30 packets on member #1!
    let sender_members = bonded_sender.group_data().expect("sender group_data");
    assert_eq!(sender_members.len(), 2);
    unsafe {
        let _ = srt_sys::srt_close(sender_members[0].socket_id);
    }

    for i in 30..60 {
        let pkt = make_mpegts_video_datagram(i, &gop_offsets);
        bonded_sender.send_msg(&pkt).expect("send phase2 after single-link failure");
        thread::sleep(Duration::from_millis(10));
    }

    let received = recv_thread.join().expect("bonding recv thread");
    assert_eq!(
        received.len(),
        60,
        "Broadcast bonding must deliver all 60 packets seamlessly across single-link failure (got {})",
        received.len()
    );

    drop(bonded_sender);
    engine.stop();
}

#[test]
fn egress_bonding_caller_with_aes_encryption_delivers_end_to_end() {
    use srt_engine::srt::create_live_listener;

    let pass = "srt-cam-v4-secret-key".to_string();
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

    let mut engine = EngineHandle::start(cfg).expect("start bonding caller engine");
    let ingest_addr = engine.ingest_addr();
    let api_addr = engine.api_addr();

    let recv_thread = thread::spawn(move || {
        let (sock, _) = receiver_ln.accept().expect("accept bonded caller");
        assert!(sock.is_group(), "accepted egress connection must be SRT_GROUP");
        sock.set_io_timeouts(300, 300);
        let mut received = Vec::new();
        let mut buf = vec![0u8; 2048];
        let deadline = Instant::now() + Duration::from_secs(5);
        while received.len() < 40 && Instant::now() < deadline {
            match sock.recv_msg(&mut buf) {
                Ok(n) if n == 1316 => {
                    let id = u32::from_be_bytes([buf[18], buf[19], buf[20], buf[21]]);
                    received.push(id);
                }
                Ok(_) => {}
                Err(e) if e.is_timeout_or_wouldblock() => continue,
                Err(e) => panic!("encrypted receiver error: {e}"),
            }
        }
        (received, sock)
    });

    let mut sender_opts = test_client_opts();
    sender_opts.passphrase = Some(pass);
    sender_opts.pbkeylen = 16;
    let sender = connect_live_caller(&[ingest_addr], BondingMode::None, &sender_opts)
        .expect("connect encrypted sender");

    assert!(
        wait_until(Duration::from_secs(3), || {
            let s = fetch_stats(api_addr);
            s.ingest.connected && s.egress.connected && s.egress.is_bonding
        }),
        "expected encrypted ingest + bonded backup egress connected"
    );

    let gop_offsets = [0usize, 3, 1, 2];
    for i in 0..40 {
        let pkt = make_mpegts_video_datagram(i, &gop_offsets);
        sender.send_msg(&pkt).expect("send encrypted packet");
        thread::sleep(Duration::from_millis(10));
    }

    let (received, _keep_sock) = recv_thread.join().expect("encrypted recv thread");
    assert_eq!(received.len(), 40);

    thread::sleep(Duration::from_millis(250));
    let snap = fetch_stats(api_addr);
    assert!(snap.ingest.encrypted, "ingest must report AES encrypted");
    assert!(snap.egress.encrypted, "egress must report AES encrypted");
    assert_eq!(snap.egress.bonding_mode, "backup");
    assert_eq!(snap.egress.bonding_members.len(), 2);
    assert_eq!(snap.app.sent_ok_pkts, 40);
    assert_eq!(snap.app.send_err_pkts, 0);

    drop(sender);
    engine.stop();
}
