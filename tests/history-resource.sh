#!/usr/bin/env bash
# Called only by the isolated Docker rollback test on its disposable runner.
set -euo pipefail
state=$1
config=$2
out=$3
mkdir -p "$out"
cpu=$(python3 -c 'import os; print(min(os.sched_getaffinity(0)))')
docker update --cpuset-cpus "$cpu" srt-camd srt-cam{1..10} >/dev/null
docker update --memory 512m --memory-swap 512m srt-camd >/dev/null
docker inspect -f 'control cpu_set={{.HostConfig.CpusetCpus}} memory={{.HostConfig.Memory}} swap={{.HostConfig.MemorySwap}}' srt-camd | tee "$out/limits.txt"

python3 - "$state/telemetry.db" "$config/config.json" "$out" <<'PY'
import json, os, sqlite3, sys, time
from pathlib import Path

db, cfg, out = sys.argv[1:]
node = json.loads(Path(cfg).read_text())["node_id"]
end = int(os.environ.get("SRT_HISTORY_FIXTURE_END", int(time.time()) - 120))
start = end - 86399
with sqlite3.connect(db, timeout=15) as cx:
    columns = [entry[1] for entry in cx.execute("PRAGMA table_info(channel_samples)")]
    column_names = ", ".join('"' + key + '"' for key in columns)
    slots = ", ".join("?" for column in columns)
    fixture = {key: 0 for key in columns}
    fixture.update(
        node_id=node, mode="srt-relay", process_state="running",
        src_peer_ip="", dst_peer_ip="", fault_code="HEALTHY", fault_layer="none",
        fault_summary="", path_medium="", src_connected=1, dst_connected=1,
        has_native_stats=1, instance_id="resource-fixture",
        src_packets=100, dst_packets=100, src_mbps=6, dst_mbps=6,
        v4_ext_json=json.dumps({
            "stats_status": "ok", "protocol_counters_version": 1,
            "ingest_stats": {"status": "ok"}, "egress_stats": {"status": "ok"},
            "src_protocol_packets": 100, "dst_protocol_packets": 100,
            "ingest_ts": {"ts_packets": 900, "has_ts_lock": True},
            "egress_ts": {"ts_packets": 900, "has_ts_lock": True},
        }),
    )
    for channel in ("srt-cam1", "srt-cam2", "srt-cam3"):
        fixture["channel_id"] = channel
        def entries():
            for tick in range(start, end + 1, 2):
                fixture["ts"] = tick
                yield tuple(fixture[key] for key in columns)
        cx.executemany(f"INSERT INTO channel_samples ({column_names}) VALUES ({slots})", entries())
Path(out, "fixture.json").write_text(json.dumps({"from": start, "to": end, "rows_per_channel": 43200}))
PY

pids=()
cleanup() {
  for pid in "${pids[@]}"; do kill "$pid" 2>/dev/null || true; done
}
trap cleanup EXIT

media_seconds=43
sender_seconds=48
if [[ "${SRT_HISTORY_BROWSER:-}" == 1 ]]; then
  media_seconds=80
  sender_seconds=85
fi

timeout 110 ffmpeg -nostdin -loglevel error -probesize 32768 -analyzeduration 500000 \
  -i 'srt://127.0.0.1:21001?mode=caller&transtype=live' \
  -t "$media_seconds" -c copy -flush_packets 1 -y "$out/continuity.ts" &
pids+=("$!")
timeout 115 ffmpeg -nostdin -loglevel error -re \
  -f lavfi -i 'testsrc2=size=320x180:rate=25' -t "$sender_seconds" -c:v mpeg2video -bf 0 -b:v 900k \
  -f mpegts 'srt://127.0.0.1:20001?mode=caller&transtype=live&pkt_size=1316' &
pids+=("$!")
for _ in {1..14}; do
  [[ ! -s "$out/continuity.ts" ]] || break
  sleep 1
done
test -s "$out/continuity.ts"
browser_pid=""
if [[ "${SRT_HISTORY_BROWSER:-}" == 1 ]]; then
  timeout 104 node "$(dirname "$0")/history-resource-browser.cjs" "$config/config.json" "$out" &
  browser_pid=$!
  pids+=("$browser_pid")
fi

python3 - "$state/telemetry.db" "$out" <<'PY'
import concurrent.futures, json, os, sqlite3, statistics, subprocess, sys, time, urllib.parse, urllib.request
from pathlib import Path

db, path = sys.argv[1:]
out = Path(path)
fixture = json.loads((out / "fixture.json").read_text())
to = fixture["to"]

def get(url, *, peer=False):
    headers = {"Authorization": "Bearer qualification-only-cluster-token"} if peer else {}
    with urllib.request.urlopen(urllib.request.Request(url, headers=headers), timeout=20) as r:
        return json.load(r)

def media_stats():
    return get("http://127.0.0.1:28001/v1/stats")

def coverage():
    with sqlite3.connect(f"file:{db}?mode=ro", uri=True, timeout=5) as cx:
        return cx.execute("SELECT COUNT(*) FROM history_rollup_v1 WHERE channel_id='srt-cam1' AND bucket_seconds=95 AND bucket_ts BETWEEN ? AND ?", (fixture["from"], to)).fetchone()[0]

def writes():
    with sqlite3.connect(f"file:{db}?mode=ro", uri=True, timeout=5) as cx:
        return cx.execute("SELECT COUNT(*) FROM channel_samples WHERE channel_id='srt-cam1' AND ts > ?", (to,)).fetchone()[0]

def query(label, seconds, channel):
    t = time.perf_counter()
    args = urllib.parse.urlencode({"channel_id": channel, "from": to-seconds+1, "to": to})
    data = get("http://127.0.0.1:18080/api/peer/timeline?" + args, peer=True)
    ms = (time.perf_counter() - t) * 1000
    points = data["channel"]
    count = sum(p.get("src_packets", 0) for p in points)
    if count != seconds // 2 * 100:
        raise AssertionError((label, channel, count, seconds // 2 * 100))
    return {"window": label, "channel": channel, "ms": round(ms, 2), "packets": count}

before, rows_before = media_stats(), writes()
coverage_before = coverage()
bytes_before = (out / "continuity.ts").stat().st_size
end_at = time.monotonic() + (68 if os.getenv("SRT_HISTORY_BROWSER") == "1" else 21)
results, samples, writes_ms, runtime_stats = [], [], [], []
control_pid = subprocess.check_output(["docker", "inspect", "-f", "{{.State.Pid}}", "srt-camd"], text=True).strip()
with concurrent.futures.ThreadPoolExecutor(max_workers=2) as pool:
    with sqlite3.connect(db, timeout=10) as cx:
        cx.execute("CREATE TABLE IF NOT EXISTS qualification_write_probe (samples INTEGER)")
        cx.execute("INSERT INTO qualification_write_probe VALUES (0)")
    while time.monotonic() < end_at:
        first = pool.submit(query, "24h", 86400, "srt-cam1")
        label, duration = ("1h", 3600) if len(results) % 4 == 0 else ("5m", 300)
        second = pool.submit(query, label, duration, "srt-cam2")
        tick = time.perf_counter()
        with sqlite3.connect(db, timeout=5) as cx:
            cx.execute("UPDATE qualification_write_probe SET samples = samples + 1")
        writes_ms.append(round((time.perf_counter() - tick) * 1000, 3))
        results.extend([first.result(), second.result()])
        if len(results) <= 2 or len(results) % 6 == 0:
            gauge = json.loads(subprocess.check_output(["docker", "stats", "--no-stream",
                "--format", "{{json .}}", "srt-camd"], text=True))
            status = Path(f"/proc/{control_pid}/status").read_text().splitlines()
            rss = next(value for value in status if value.startswith("VmRSS:"))
            runtime_stats.append({**gauge, "rss_kib": int(rss.split()[1])})
        stats = media_stats()
        assert stats["instance_id"] == before["instance_id"] and stats["app"]["conservation_ok"]
        samples.append(stats["latency"]["ingest_to_egress"].get("p99_ms"))
        time.sleep(0.2)
after, rows_after = media_stats(), writes()
bytes_after = (out / "continuity.ts").stat().st_size
assert before["instance_id"] == after["instance_id"] and after["app"]["conservation_ok"]
assert rows_after > rows_before and bytes_after > bytes_before
assert after["app"]["tx_ok_pkts"] > before["app"]["tx_ok_pkts"]
assert after["app"]["tx_failed_pkts"] == before["app"]["tx_failed_pkts"]
assert after["app"]["queue_drop_pkts"] == before["app"]["queue_drop_pkts"]
docker = subprocess.check_output(["docker", "stats", "--no-stream", "--format", "{{json .}}",
    "srt-camd", *[f"srt-cam{i}" for i in range(1, 11)]], text=True).splitlines()
if any(line.strip() == "true" for line in subprocess.check_output(
    ["docker", "inspect", "-f", "{{.State.OOMKilled}}", "srt-camd", *[f"srt-cam{i}" for i in range(1, 11)]],
    text=True).splitlines()):
    raise AssertionError("an isolated container was OOM-killed")
report = {
    "http_queries": results, "collector_commits_before": rows_before,
    "collector_commits_after": rows_after, "receiver_bytes_before": bytes_before,
    "sealed_95s_buckets_before": coverage_before, "sealed_95s_buckets_after": coverage(),
    "receiver_bytes_after": bytes_after, "same_engine_instance": before["instance_id"],
    "tx_ok_delta": after["app"]["tx_ok_pkts"] - before["app"]["tx_ok_pkts"],
    "queue_peak_before": before["app"]["queue_peak"], "queue_peak_after": after["app"]["queue_peak"],
    "rolling_p99_ms_before": before["latency"]["ingest_to_egress"].get("p99_ms"),
    "rolling_p99_ms_during": samples,
    "docker_stats": [json.loads(line) for line in docker],
    "control_plane_under_load": runtime_stats,
    "sqlite_concurrent_writer_probe_ms": writes_ms,
}
(out / "resource.json").write_text(json.dumps(report, indent=2))
print(json.dumps({key: value for key, value in report.items() if key != "docker_stats"}))
PY

wait "${pids[0]}"
wait "${pids[1]}"
if [[ -n "$browser_pid" ]]; then wait "$browser_pid"; fi
pids=()
ffprobe -v error -select_streams v:0 -show_frames -show_entries frame=best_effort_timestamp_time \
  -of json "$out/continuity.ts" | python3 -c '
import json, sys
frames = json.load(sys.stdin)["frames"]
times = [float(f["best_effort_timestamp_time"]) for f in frames if "best_effort_timestamp_time" in f]
gaps = [b-a for a, b in zip(times, times[1:])]
assert len(times) >= 950 and max(gaps) <= 0.081 and min(gaps) > 0, (len(times), max(gaps), min(gaps))
print(json.dumps({"decoded_frames": len(times), "maximum_frame_gap_ms": round(max(gaps)*1000, 3)}))
' | tee "$out/frame-continuity.json"
