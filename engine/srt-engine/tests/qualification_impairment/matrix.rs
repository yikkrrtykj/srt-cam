use super::*;
use std::cmp::Reverse;
use std::collections::BinaryHeap;
use std::sync::atomic::AtomicU64;

/// Apply fixed one-way delay in both directions and seeded loss only to ingress media.
fn delayed_loss_proxy(
    target: SocketAddr,
    rtt_ms: u64,
    loss_per_mille: u64,
) -> (UdpImpairmentProxy, Arc<AtomicU64>) {
    let front = UdpSocket::bind("127.0.0.1:0").expect("bind delay proxy front");
    let back = UdpSocket::bind("127.0.0.1:0").expect("bind delay proxy back");
    front.set_nonblocking(true).expect("nonblocking front");
    back.set_nonblocking(true).expect("nonblocking back");
    let listen_addr = front.local_addr().unwrap();
    let stop = Arc::new(AtomicBool::new(false));
    let dropped = Arc::new(AtomicU64::new(0));
    let (stop_c, dropped_c) = (stop.clone(), dropped.clone());
    let handle = thread::spawn(move || {
        let mut client = None;
        let mut buf = [0; 2048];
        let mut arrivals = BinaryHeap::new();
        let one_way = Duration::from_millis(rtt_ms / 2);
        let mut sequence = 0;
        let mut rng = 0x7217_a5d4_3f86_b2cau64;
        while !stop_c.load(Ordering::Relaxed) {
            for (ingress, socket) in [(true, &front), (false, &back)] {
                for _ in 0..64 {
                    let (n, source) = match socket.recv_from(&mut buf) {
                        Ok(packet) => packet,
                        Err(e) if e.kind() == std::io::ErrorKind::WouldBlock => break,
                        Err(e) => panic!("proxy receive: {e}"),
                    };
                    let destination = if ingress {
                        client = Some(source);
                        if n > 64 && buf[0] & 0x80 == 0 {
                            rng ^= rng << 13;
                            rng ^= rng >> 7;
                            rng ^= rng << 17;
                            if rng % 1000 < loss_per_mille {
                                dropped_c.fetch_add(1, Ordering::Relaxed);
                                continue;
                            }
                        }
                        target
                    } else if let Some(client) = client {
                        client
                    } else {
                        continue;
                    };
                    sequence += 1;
                    assert!(arrivals.len() < 16_384, "bounded proxy exceeded test capacity");
                    arrivals.push(Reverse((
                        Instant::now() + one_way, sequence, ingress, destination, buf[..n].to_vec(),
                    )));
                }
            }
            while arrivals.peek().is_some_and(|Reverse((due, ..))| *due <= Instant::now()) {
                let Reverse((_, _, ingress, destination, bytes)) = arrivals.pop().unwrap();
                let socket = if ingress { &back } else { &front };
                socket.send_to(&bytes, destination).expect("proxy send");
            }
            thread::sleep(Duration::from_micros(500));
        }
    });
    (UdpImpairmentProxy { listen_addr, stop, handle: Some(handle) }, dropped)
}

#[test]
#[ignore = "isolated delay and drop qualification"]
fn qualification_delay_and_loss_matrix() {
    thread::scope(|cases| {
        for rtt_ms in [20, 100, 250, 400] {
            let _case = cases.spawn(move || {
                for loss_per_mille in [0, 1, 10, 30, 50, 100, 150] {
                    run_case(rtt_ms, loss_per_mille);
                }
            });
        }
    });
}

fn run_case(rtt_ms: u64, loss_per_mille: u64) {
    const MESSAGES: usize = 1500;
    let mut cfg = test_engine_config(512);
    cfg.latency_ms = 800;
    let mut engine = EngineHandle::start(cfg).expect("start isolated engine");
    let (proxy, injected_drops) = delayed_loss_proxy(engine.ingest_addr(), rtt_ms, loss_per_mille);
    let opts = SocketOpts { latency_ms: 800, ..test_client_opts() };
    let receiver = connect_live_caller(&[engine.egress_listen_addr().unwrap()], BondingMode::None, &opts)
        .expect("matrix receiver");
    let sender = connect_live_caller(&[proxy.addr()], BondingMode::None, &opts)
        .expect("matrix sender");
    assert!(wait_until(Duration::from_secs(4), || {
        let s = fetch_stats(engine.api_addr());
        s.ingest.connected && s.egress.connected
    }));

    let finished = Arc::new(AtomicBool::new(false));
    let done = finished.clone();
    let recv_thread = thread::spawn(move || {
        let mut buf = [0; 2048];
        let mut count = 0;
        let mut previous = None;
        let mut drain = None;
        let timeout = Instant::now() + Duration::from_secs(15);
        loop {
            if done.load(Ordering::Acquire) && drain.is_none() {
                drain = Some(Instant::now() + Duration::from_secs(3));
            }
            if count == MESSAGES || Instant::now() > drain.unwrap_or(timeout) {
                break;
            }
            match receiver.recv_msg(&mut buf) {
                Ok(1316) => {
                    let sequence = u32::from_be_bytes(buf[18..22].try_into().unwrap()) as usize;
                    assert!(sequence < MESSAGES);
                    assert!(previous.is_none_or(|id| id < sequence), "duplicate/reordered media");
                    assert_eq!(
                        &buf[..1316],
                        make_mpegts_video_datagram(sequence, &[0, 3, 1, 2]).as_slice()
                    );
                    previous = Some(sequence);
                    count += 1;
                }
                Ok(n) => panic!("invalid MPEG-TS message length: {n}"),
                Err(e) if e.is_timeout_or_wouldblock() => {}
                Err(e) => panic!("matrix receiver: {e}"),
            }
        }
        count
    });

    let start = Instant::now();
    for seq in 0..MESSAGES {
        let due = start + Duration::from_millis(seq as u64 * 2);
        thread::sleep(due.saturating_duration_since(Instant::now()));
        sender.send_msg(&make_mpegts_video_datagram(seq, &[0, 3, 1, 2])).expect("matrix send");
    }
    finished.store(true, Ordering::Release);
    let received = recv_thread.join().expect("matrix receiver");
    let stats = fetch_stats(engine.api_addr());
    let dropped = injected_drops.load(Ordering::Relaxed);
    println!(
        "SRT_IMPAIRMENT rtt_ms={rtt_ms} loss_per_mille={loss_per_mille} attempted={MESSAGES} received={received} proxy_drops={dropped} observed_rtt_ms={} native_receive_drop={} app_rx={} app_tx={}",
        stats.ingest.rtt_ms, stats.ingest.pkt_dropped_total, stats.app.rx_ok_pkts, stats.app.tx_ok_pkts
    );
    assert!(stats.app.conservation_ok);
    assert_eq!(stats.app.tx_ok_pkts, received as u64);
    if loss_per_mille == 0 {
        assert_eq!(dropped, 0);
        assert_eq!(received, MESSAGES);
    } else {
        assert!(dropped > 0, "nonzero loss profile did not exercise any packet loss");
        // The fixture deliberately allows residual loss, but must detect a collapsed relay.
        assert!(
            received >= MESSAGES * 9 / 10,
            "{rtt_ms}ms RTT, {loss_per_mille}‰ loss: only {received}/{MESSAGES} delivered"
        );
    }
    drop(sender);
    engine.stop();
}
