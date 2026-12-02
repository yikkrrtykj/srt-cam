//! Linux loopback load driver for comparing exact srt-engine binaries.
use std::io::{BufRead, BufReader, Read, Write};
use std::net::{SocketAddr, TcpStream};
use std::process::{Child, Command};
use std::thread;
use std::time::{Duration, Instant};

use serde_json::{json, Value};
use srt_engine::config::BondingMode;
use srt_engine::srt::{connect_live_caller, SocketOpts};

const MESSAGE_BYTES: usize = 1316;

struct Relay {
    child: Child,
    stats: SocketAddr,
    input: SocketAddr,
    output: SocketAddr,
}

impl Relay {
    fn start(bin: &str, index: u16, preview_timeout: u64) -> Self {
        let addr = |base| SocketAddr::from(([127, 0, 0, 1], base + index));
        let (stats, input, output) = (addr(29000), addr(29100), addr(29200));
        let child = Command::new(bin)
            .args([
                format!("--channel-id=bench-{index}"),
                format!("--ingest-listen={input}"),
                format!("--egress-listen={output}"),
                format!("--api-listen={stats}"),
                format!("--preview-timeout-sec={preview_timeout}"),
                "--latency-ms=120".to_owned(),
            ])
            .spawn()
            .expect("spawn exact relay binary");
        Self { child, stats, input, output }
    }
}

impl Drop for Relay {
    fn drop(&mut self) {
        let _ = self.child.kill();
        let _ = self.child.wait();
    }
}

fn get_stats(addr: SocketAddr) -> Option<(Value, usize, f64)> {
    let started = Instant::now();
    let mut socket = TcpStream::connect_timeout(&addr, Duration::from_secs(1)).ok()?;
    socket.set_read_timeout(Some(Duration::from_secs(1))).ok()?;
    socket
        .write_all(b"GET /v1/stats HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n")
        .ok()?;
    let mut response = Vec::new();
    socket.read_to_end(&mut response).ok()?;
    let header = response.windows(4).position(|v| v == b"\r\n\r\n")?;
    if !response.starts_with(b"HTTP/1.1 200 ") {
        return None;
    }
    let body = &response[header + 4..];
    Some((
        serde_json::from_slice(body).ok()?,
        body.len(),
        started.elapsed().as_secs_f64() * 1000.0,
    ))
}

fn proc_usage(pid: u32) -> (u64, u64, u64) {
    let stat = std::fs::read_to_string(format!("/proc/{pid}/stat")).expect("process CPU");
    let fields = stat.rsplit_once(')').unwrap().1.split_whitespace().collect::<Vec<_>>();
    let ticks = fields[11].parse::<u64>().unwrap() + fields[12].parse::<u64>().unwrap();
    let status = std::fs::read_to_string(format!("/proc/{pid}/status")).expect("process memory");
    let get_kib = |key| {
        status.lines().find_map(|line| line.strip_prefix(key))
            .and_then(|value| value.split_whitespace().next()?.parse::<u64>().ok())
            .expect("memory field")
    };
    (ticks, get_kib("VmRSS:"), get_kib("VmHWM:"))
}

fn ts_message(seq: u64) -> [u8; MESSAGE_BYTES] {
    let mut payload = [0xff; MESSAGE_BYTES];
    for (slot, packet) in payload.chunks_exact_mut(188).enumerate() {
        packet[..4].copy_from_slice(&[0x47, 0x01, 0x00, 0x10 | ((seq * 7 + slot as u64) % 16) as u8]);
    }
    payload[4..12].copy_from_slice(&seq.to_be_bytes());
    payload
}

fn open_preview(addr: SocketAddr, deadline: Instant) -> u64 {
    while Instant::now() < deadline {
        let mut socket = TcpStream::connect(addr).expect("preview connection");
        socket.set_read_timeout(Some(Duration::from_millis(500))).unwrap();
        socket
            .write_all(b"GET /v1/ts HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n")
            .unwrap();
        let mut stream = BufReader::new(socket);
        let mut line = String::new();
        stream.read_line(&mut line).expect("preview status line");
        if line.starts_with("HTTP/1.1 503 ") {
            thread::sleep(Duration::from_millis(25));
            continue;
        }
        assert!(line.starts_with("HTTP/1.1 200 "), "preview status: {line}");
        loop {
            line.clear();
            let n = stream.read_line(&mut line).expect("preview headers");
            assert!(n > 0, "preview closed before emitting the header delimiter");
            if line == "\r\n" { break; }
        }
        let mut bytes = 0;
        let mut buf = [0; 8192];
        while Instant::now() < deadline {
            match stream.read(&mut buf) {
                Ok(0) => break,
                Ok(n) => bytes += n as u64,
                Err(e) if matches!(e.kind(), std::io::ErrorKind::TimedOut | std::io::ErrorKind::WouldBlock) => {}
                Err(e) => panic!("preview read: {e}"),
            }
        }
        return bytes;
    }
    0
}

fn setting(name: &str, default: u64) -> u64 {
    std::env::var(name).map_or(default, |value| value.parse::<u64>().expect(name))
}

#[test]
#[ignore = "isolated Linux load qualification"]
fn compare_bin() {
    let bin = std::env::var("SRT_BENCH_BIN").expect("SRT_BENCH_BIN must identify an exact binary");
    let channels = u16::try_from(setting("SRT_BENCH_CHANNELS", 10)).expect("channel count");
    let seconds = setting("SRT_BENCH_SECONDS", 1800);
    let mbps = setting("SRT_BENCH_MBPS", 10);
    let stats_ms = setting("SRT_BENCH_STATS_MS", 2000);
    let preview = std::env::var("SRT_BENCH_PREVIEW").as_deref() == Ok("1");
    assert!((1..=10).contains(&channels) && seconds > 0 && mbps > 0 && stats_ms >= 100);
    let count = seconds * mbps * 1_000_000 / (MESSAGE_BYTES as u64 * 8);
    let duration = Duration::from_secs(seconds);
    let period = Duration::from_millis(stats_ms);
    let hz = unsafe { libc::sysconf(libc::_SC_CLK_TCK) as f64 };
    assert!(hz > 0.0);
    let relays: Vec<_> = (1..=channels).map(|index| Relay::start(&bin, index, seconds + 5)).collect();
    let opts = SocketOpts {
        rcvbuf_bytes: 2 * 1024 * 1024,
        sndbuf_bytes: 2 * 1024 * 1024,
        latency_ms: 120,
        rcv_timeout_ms: 200,
        snd_timeout_ms: 200,
        ..SocketOpts::default()
    };
    let mut ready = Vec::new();
    for relay in &relays {
        let deadline = Instant::now() + Duration::from_secs(5);
        while get_stats(relay.stats).is_none() {
            assert!(Instant::now() < deadline, "engine {} failed to start", relay.stats);
            thread::sleep(Duration::from_millis(20));
        }
        let rx = connect_live_caller(&[relay.output], BondingMode::None, &opts).expect("connect consumer");
        let tx = connect_live_caller(&[relay.input], BondingMode::None, &opts).expect("connect producer");
        ready.push((rx, tx));
    }
    let start = Instant::now() + Duration::from_millis(500);
    let end = start + duration;
    let mut writers = Vec::new();
    let mut readers = Vec::new();
    let mut previews = Vec::new();
    for (index, (rx, tx)) in ready.into_iter().enumerate() {
        writers.push(thread::spawn(move || {
            for seq in 0..count {
                let offset_ns = (u128::from(seq) * duration.as_nanos() / u128::from(count)) as u64;
                thread::sleep((start + Duration::from_nanos(offset_ns)).saturating_duration_since(Instant::now()));
                tx.send_msg(&ts_message(seq)).expect("SRT send");
            }
            // Keep the session open through the last message's TSBPD deadline.
            thread::sleep((end + Duration::from_secs(2)).saturating_duration_since(Instant::now()));
        }));
        readers.push(thread::spawn(move || {
            let mut payload = [0; 2048];
            let mut received = 0;
            let mut integrity_errors = 0;
            while received < count && Instant::now() < end + Duration::from_secs(4) {
                match rx.recv_msg(&mut payload) {
                    Ok(n) => {
                        let expected = ts_message(received);
                        if n != MESSAGE_BYTES || payload[..n] != expected {
                            integrity_errors += 1;
                        }
                        received += 1;
                    }
                    Err(e) if e.is_timeout_or_wouldblock() => {}
                    Err(e) => panic!("SRT receive: {e}"),
                }
            }
            (received, integrity_errors)
        }));
        if preview {
            let addr = relays[index].stats;
            previews.push(thread::spawn(move || open_preview(addr, end)));
        }
    }

    thread::sleep(start.saturating_duration_since(Instant::now()));
    let start_usage: Vec<_> = relays.iter().map(|r| proc_usage(r.child.id())).collect();
    let mut samples = Vec::new();
    let mut tick = start;
    while tick < end {
        thread::sleep(tick.saturating_duration_since(Instant::now()));
        let snapshot: Vec<_> = relays.iter().map(|r| get_stats(r.stats).expect("stats during load")).collect();
        let resources: Vec<_> = relays.iter().map(|r| proc_usage(r.child.id())).collect();
        samples.push((snapshot, resources));
        tick += period;
    }
    thread::sleep(end.saturating_duration_since(Instant::now()));
    let elapsed = start.elapsed().as_secs_f64();
    let end_usage: Vec<_> = relays.iter().map(|r| proc_usage(r.child.id())).collect();
    for writer in writers {
        writer.join().expect("writer");
    }
    let receipts: Vec<_> = readers.into_iter().map(|r| r.join().expect("reader")).collect();
    let preview_bytes: Vec<_> = previews.into_iter().map(|r| r.join().expect("preview")).collect();

    let mut output = std::env::var_os("SRT_BENCH_OUT").map(|path| std::fs::File::create(path).expect("create JSONL"));
    for (index, relay) in relays.iter().enumerate() {
        let (final_stats, _, _) = get_stats(relay.stats).expect("final telemetry");
        let (received, integrity_errors) = receipts[index];
        let trace: Vec<_> = samples.iter().map(|(s, r)| {
            let (data, body_bytes, fetch_ms) = &s[index];
            json!({
                "body_bytes": body_bytes, "fetch_ms": fetch_ms,
                "cpu_ticks": r[index].0, "rss_kib": r[index].1, "peak_rss_kib": r[index].2,
                "app": data.get("app"), "latency": data.get("latency"),
            })
        }).collect();
        let mut summary = json!({
            "engine_version": final_stats["engine_version"], "channel_index": index + 1,
            "requested_mbps": mbps, "requested_seconds": seconds, "measured_seconds": elapsed,
            "stats_ms": stats_ms, "expected_messages": count, "received_messages": received,
            "integrity_errors": integrity_errors, "received_bytes": received * MESSAGE_BYTES as u64,
            "cpu_seconds": (end_usage[index].0 - start_usage[index].0) as f64 / hz,
            "initial_rss_kib": start_usage[index].1, "end_rss_kib": end_usage[index].1,
            "peak_rss_kib": end_usage[index].2,
            "preview_bytes": preview_bytes.get(index), "final_stats": final_stats,
        });
        println!("SRT_BENCH {}", summary);
        if let Some(out) = &mut output {
            summary["samples"] = json!(trace);
            writeln!(out, "{summary}").expect("write raw samples");
        }
        assert_eq!((received, integrity_errors), (count, 0), "channel {}", index + 1);
        if preview {
            assert!(preview_bytes[index] > MESSAGE_BYTES as u64, "preview did not receive media");
        }
        let app = &final_stats["app"];
        if app["conservation_ok"].is_boolean() {
            assert_eq!(app["conservation_ok"], true);
            assert_eq!(app["tx_ok_pkts"], count);
            assert_eq!(app["tx_failed_pkts"], 0);
        } else {
            assert_eq!(app["sent_ok_pkts"], count);
            assert_eq!(app["send_err_pkts"], 0);
        }
    }
}
