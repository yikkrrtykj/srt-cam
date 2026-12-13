"""Isolated same-host qualification using two real control planes and six SRT relays."""

import argparse
import contextlib
import heapq
import http.client
import http.server
import json
import os
from pathlib import Path
import selectors
import socket
import socketserver
import subprocess
import tempfile
import threading
import time
from urllib.error import HTTPError
from urllib.request import Request, urlopen


def wait_for(label, check, timeout=35):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        try:
            result = check()
            if result:
                return result
        except (ConnectionError, TimeoutError, OSError):
            pass
        time.sleep(0.35)
    raise AssertionError(label)


def request(port, path, token=None, timeout=6):
    headers = {"Authorization": "Bearer " + token} if token else {}
    try:
        with urlopen(Request(f"http://127.0.0.1:{port}{path}", headers=headers), timeout=timeout) as response:
            return response.status, response.headers, response.read()
    except HTTPError as error:
        with error:
            return error.code, error.headers, error.read()


def payload(port, path, token=None):
    status, _, data = request(port, path, token)
    return json.loads(data) if status == 200 else None


class UnixRuntime(socketserver.ThreadingUnixStreamServer):
    # Real relay processes run directly on the CI host. Only Docker metadata and
    # the log transport are adapted to their per-node process tables.
    daemon_threads = True

    def __init__(self, path, routes):
        super().__init__(str(path), RuntimeHandler)
        self.routes = routes
        self.delay = 0


class RuntimeHandler(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_args):
        pass

    def do_GET(self):
        parts = self.path.split("?", 1)[0].split("/")
        if len(parts) == 4 and parts[3] == "json" and self.server.delay:
            time.sleep(self.server.delay)
        route = self.server.routes.get(parts[2]) if len(parts) == 4 else None
        if not route:
            with contextlib.suppress(BrokenPipeError):
                self.send_error(404)
            return
        if parts[3] == "json":
            running = route.engine.poll() is None
            body = json.dumps({"RestartCount": 0, "State": {
                "Status": "running" if running else "exited", "Running": running,
            }}).encode()
        elif parts[3] == "logs":
            body = route.engine_log.read_bytes()
        else:
            self.send_error(404)
            return
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        with contextlib.suppress(BrokenPipeError):
            self.wfile.write(body)


class PeerLink(http.server.ThreadingHTTPServer):
    daemon_threads = True

    def __init__(self, address, upstream):
        super().__init__(address, PeerLinkHandler)
        self.upstream = upstream
        self.delay_history = False


class PeerLinkHandler(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_args):
        pass

    def do_GET(self):
        if self.server.delay_history and self.path.startswith("/api/peer/timeline?"):
            time.sleep(4)
        peer = http.client.HTTPConnection("127.0.0.1", self.server.upstream, timeout=5)
        try:
            peer.request("GET", self.path, headers={
                key: value for key, value in self.headers.items() if key.lower() != "host"
            })
            response = peer.getresponse()
            body = response.read()
            self.send_response(response.status)
            for name, value in response.getheaders():
                if name.lower() in ("content-type", "content-encoding", "x-srt-node-id",
                                    "x-srt-channel-id", "x-srt-server-time-ms"):
                    self.send_header(name, value)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
        except (ConnectionError, TimeoutError):
            with contextlib.suppress(BrokenPipeError):
                self.send_error(502)
        finally:
            peer.close()


class DelayedSRT:
    """Add a fixed 40 ms each way on just this route's UDP transport."""

    def __init__(self, public_port, engine_port):
        self.public = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        self.public.bind(("127.0.0.1", public_port))
        self.relay = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        self.relay.connect(("127.0.0.1", engine_port))
        self.running = True
        self.thread = threading.Thread(target=self.run, daemon=True)
        self.thread.start()

    def run(self):
        queue = []
        sequence = 0
        source = None
        with selectors.DefaultSelector() as sel:
            sel.register(self.public, selectors.EVENT_READ)
            sel.register(self.relay, selectors.EVENT_READ)
            while self.running:
                delay = max(0, queue[0][0] - time.monotonic()) if queue else 0.1
                for key, _ in sel.select(min(delay, 0.1)):
                    try:
                        packet, address = key.fileobj.recvfrom(65536)
                    except ConnectionError:
                        continue
                    if key.fileobj is self.public:
                        source = address
                    sequence += 1
                    heapq.heappush(queue, (time.monotonic() + 0.04, sequence, key.fileobj is self.public, packet))
                while queue and queue[0][0] <= time.monotonic():
                    _, _, incoming, packet = heapq.heappop(queue)
                    with contextlib.suppress(ConnectionError):
                        if incoming:
                            self.relay.send(packet)
                        elif source:
                            self.public.sendto(packet, source)

    def close(self):
        self.running = False
        self.thread.join()
        self.public.close()
        self.relay.close()


class Route:
    def __init__(self, node, index, output):
        self.node = node
        self.index = index
        self.channel = f"srt-cam{index}"
        self.backup = node == "vps-2"
        self.ingest = 20000 + index + (20 if self.backup else 0)
        self.egress = 21000 + index + (20 if self.backup else 0)
        self.sender_port = self.ingest if not self.backup else 23000 + index
        self.prefix = f"{node}-{self.channel}"
        self.engine_log = output / f"{self.prefix}-engine.log"
        self.crc = output / f"{self.prefix}-decoded.framecrc"

    def leg(self):
        return {"node_id": self.node, "channel_id": self.channel, "mode": "srt-relay",
                "role": "backup" if self.backup else "primary", "in_port": self.ingest,
                "out_port": self.egress}

    def decoded(self):
        lines = self.crc.read_text().splitlines() if self.crc.exists() else []
        return tuple(sum(line.startswith(f"{i},") for line in lines) for i in range(2))


def qualify(args, scratch, resources, checks):
    output = args.output
    media_epoch = time.monotonic()

    def stop(proc):
        if proc.poll() is None:
            proc.terminate()
            try:
                proc.wait(timeout=4)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()

    def launch(argv, log):
        with log.open("ab") as stream:
            child = subprocess.Popen([str(item) for item in argv], stdout=stream, stderr=subprocess.STDOUT)
        resources.callback(stop, child)
        return child

    def serve(server):
        worker = threading.Thread(target=server.serve_forever, daemon=True)
        worker.start()
        resources.callback(server.server_close)
        resources.callback(server.shutdown)

    def passed(name, **details):
        checks.append({"check": name, **details})
        print(name, flush=True)

    primary, backup = ([Route(node, i, output) for i in range(1, 4)] for node in ("vps-1", "vps-2"))
    routes = primary + backup
    for route in routes:
        route.engine = launch([args.engine, "--channel-id", route.channel, "--ingest-listen",
            f"127.0.0.1:{route.ingest}", "--egress-listen", f"127.0.0.1:{route.egress}",
            "--api-listen", f"127.0.0.1:{route.ingest + 8000}", "--latency-ms", "350",
            "--bonding-mode", "none"], route.engine_log)
        if route.backup:
            delay = DelayedSRT(route.sender_port, route.ingest)
            resources.callback(delay.close)

    def start_sender(route):
        rate = (680 if route.backup else 360) + route.index * 70
        route.sender = launch(["ffmpeg", "-hide_banner", "-loglevel", "warning", "-nostdin",
            "-re", "-f", "lavfi", "-i", "testsrc2=size=160x90:rate=10",
            "-re", "-f", "lavfi", "-i", f"sine=frequency={400 + route.index * 30 + 10 * route.backup}",
            "-c:v", "libx264", "-threads", "1", "-preset", "ultrafast", "-tune", "zerolatency",
            "-g", "10", "-c:a", "aac", "-b:a", "48k", "-muxrate", f"{rate}k", "-f", "mpegts",
            "-output_ts_offset", f"{time.monotonic() - media_epoch:.3f}",
            f"srt://127.0.0.1:{route.sender_port}?pkt_size=1316&latency=350000"],
            output / f"{route.prefix}-sender.log")

    for route in routes:
        wait_for(f"{route.prefix} native engine readiness", lambda: request(route.ingest + 8000, "/v1/healthz")[0] == 200)
        start_sender(route)
        route.receiver = launch(["ffmpeg", "-hide_banner", "-loglevel", "info", "-nostdin", "-y",
            "-threads", "1", "-i", f"srt://127.0.0.1:{route.egress}?latency=350000",
            "-map", "0:v:0", "-map", "0:a:0", "-threads", "1", "-flush_packets", "1",
            "-f", "framecrc", route.crc],
            output / f"{route.prefix}-receiver.log")

    events = scratch / "event-sheet.json"
    events.write_text(json.dumps({"event_name": "Three programs six software routes",
        "signal_groups": [{"id": f"program-{a.index}", "name": f"Program {a.index}",
            "direction": "venue_to_hub", "redundancy_type": "dual_hardware", "expected_active": True,
            "legs": [b.leg(), a.leg()]} for a, b in zip(primary, backup)]}))
    tls_test_token = "isolated-qualification-" + os.urandom(18).hex()
    ports = {"vps-1": 48101, "vps-2": 48102}
    link = PeerLink(("127.0.0.1", 48103), ports["vps-2"])
    serve(link)
    runtimes = {}
    daemon_configs = {}
    for node in ("vps-1", "vps-2"):
        runtime_path = scratch / f"{node}.sock"
        runtime = UnixRuntime(runtime_path, {route.channel: route for route in routes if route.node == node})
        runtimes[node] = runtime
        serve(runtime)
        config = scratch / f"{node}.json"
        config.write_text(json.dumps({"node_id": node, "display_name": node.upper(),
            "listen_addr": f"127.0.0.1:{ports[node]}", "cluster_token": tls_test_token,
            "sample_interval_sec": 1, "docker_socket": str(runtime_path), "db_path": str(scratch / f"{node}.db"),
            "is_primary_monitor": node == "vps-1",
            "peers": [{"node_id": "vps-2", "api_url": "http://127.0.0.1:48103",
                "api_token": tls_test_token}] if node == "vps-1" else []}))
        daemon_configs[node] = config

    def start_control(node):
        argv = [args.camd, "--config", daemon_configs[node], "--events", events]
        if args.single_core:
            argv = ["taskset", "-c", str(min(os.sched_getaffinity(0))), *argv]
        proc = launch(argv, output / f"{node}-control.log")
        wait_for(node + " control readiness", lambda: (payload(ports[node], "/healthz") or {}).get("node_id") == node)
        return proc

    remote = start_control("vps-2")
    local = start_control("vps-1")
    port = ports["vps-1"]
    peer_port = ports["vps-2"]
    assert request(peer_port, "/api/peer/live", "wrong-token")[0] == 401
    assert request(peer_port, "/api/peer/live", tls_test_token)[1]["X-SRT-Node-ID"] == "vps-2"
    assert payload(peer_port, "/api/peer/live", tls_test_token)["node_id"] == "vps-2"
    passed("Peer token and independent control nodes", local_pid=local.pid, remote_pid=remote.pid)

    def current():
        overview = payload(port, "/api/v1/overview")
        return {g["id"]: {l["node_id"]: l for l in g["legs"]} for g in (overview or {}).get("groups", [])}

    def linked(groups, node, group="program-1"):
        leg = groups.get(group, {}).get(node, {})
        sample = leg.get("sample", {})
        return leg.get("node_online") and sample.get("has_native_stats") and sample.get("src_connected") and sample.get("src_mbps", 0) > 0.1

    def all_linked():
        groups = current()
        return groups if all(linked(groups, r.node, f"program-{r.index}") for r in routes) else None

    try:
        live = wait_for("three programs / six live SRT routes", all_linked, 60)
    except AssertionError:
        (output / "startup-overview.json").write_text(json.dumps(payload(port, "/api/v1/overview"), indent=2))
        for route in routes:
            raw = payload(route.ingest + 8000, "/v1/stats")
            (output / f"{route.prefix}-startup-native.json").write_text(json.dumps(raw, indent=2))
        raise
    try:
        wait_for("all six receivers decode video and audio", lambda: all(min(r.decoded()) >= 10 for r in routes), 60)
    except AssertionError:
        print("Receiver counters before process shutdown:", {r.prefix: r.decoded() for r in routes}, flush=True)
        raise
    evidence = {}
    for i in range(1, 4):
        legs = live[f"program-{i}"]
        a, b = (legs[node]["sample"] for node in ("vps-1", "vps-2"))
        assert a["channel_id"] == b["channel_id"] == f"srt-cam{i}"
        assert a["node_id"] == "vps-1" and b["node_id"] == "vps-2"
        assert legs["vps-1"]["role"] == "primary" and legs["vps-2"]["role"] == "backup"
        assert a["instance_id"] != b["instance_id"]
        assert b["src_rtt_ms"] > a["src_rtt_ms"] + 20, (a["src_rtt_ms"], b["src_rtt_ms"])
        evidence[f"program-{i}"] = [{"node": s["node_id"], "input_mbps": s["src_mbps"],
            "input_rtt_ms": s["src_rtt_ms"], "instance": s["instance_id"]} for s in (a, b)]
    passed("Six independent real SRT routes with decoded audio and video", routes=evidence,
           decoded={r.prefix: r.decoded() for r in routes})

    path = "/api/v1/timeline/program-1"
    def history_ready():
        response = payload(port, path)
        return response if response and all(leg["samples"] for leg in response["legs"]) else None

    history = wait_for("remote history through Peer API", history_ready)
    for leg in history["legs"]:
        assert all(sample["node_id"] == leg["leg"]["node_id"] and sample["channel_id"] == "srt-cam1"
                   for sample in leg["samples"])
    logs = payload(port, "/api/v1/channels/vps-2/srt-cam1/logs")
    assert logs["node_id"] == "vps-2" and logs["channel_id"] == "srt-cam1" and logs["total_lines"] > 0
    counts = [r.decoded()[0] for r in routes]
    for node in ("vps-1", "vps-2", "vps-1"):
        status, headers, frame = wait_for(f"{node} native preview", lambda: (
            result if (result := request(port, f"/api/v1/channels/{node}/srt-cam1/thumbnail"))[0] == 200 else None
        ), 30)
        assert headers["Content-Type"].startswith("image/") and len(frame) > 100
        (output / f"{node}-preview.jpg").write_bytes(frame)
    wait_for("decoded media advances after alternating previews",
             lambda: all(r.decoded()[0] > count for r, count in zip(routes, counts)))
    passed("Remote preview, history, logs and receiver progress during preview selection")

    decoded_before = [r.decoded()[0] for r in routes]
    link.delay_history = True
    try:
        before = time.monotonic()
        partial = payload(port, path)
        elapsed = time.monotonic() - before
        by_node = {leg["leg"]["node_id"]: leg for leg in partial["legs"]}
        assert 2.7 < elapsed < 4.0 and by_node["vps-1"]["samples"] and by_node["vps-2"]["error"]
        assert by_node["vps-2"]["samples"] == [] and by_node["vps-2"]["retryable"]
        assert not by_node["vps-1"].get("retryable")
    finally:
        link.delay_history = False
    passed("Bounded slow peer history with local history retained", timeout_seconds=elapsed)

    start, end = partial["from_ts"], partial["to_ts"]
    retry = payload(port, f"{path}?from={start}&to={end}&retry_node=vps-2&retry_channel=srt-cam1")
    assert (retry["from_ts"], retry["to_ts"]) == (start, end)
    assert len(retry["legs"]) == 1 and retry["legs"][0]["leg"] == by_node["vps-2"]["leg"]
    recovered = retry["legs"][0]
    assert not recovered.get("error") and recovered["samples"]
    assert all(sample["node_id"] == "vps-2" and sample["channel_id"] == "srt-cam1"
               and start <= sample["ts"] <= end for sample in recovered["samples"])
    wait_for("all receivers progress across a slow history request and route retry",
             lambda: all(r.decoded()[0] > n for r, n in zip(routes, decoded_before)))
    passed("Retry only the failed remote history route in the original window",
           node="vps-2", channel="srt-cam1", window=[start, end], samples=len(recovered["samples"]),
           video_frames_advanced=[r.decoded()[0] - n for r, n in zip(routes, decoded_before)])

    link.upstream = port
    try:
        assert request(port, "/api/v1/channels/vps-2/srt-cam1/thumbnail")[0] == 204
        assert request(port, "/api/v1/channels/vps-2/srt-cam1/logs")[0] != 200
        wrong = payload(port, path)
        assert next(leg for leg in wrong["legs"] if leg["leg"]["node_id"] == "vps-2")["error"]
    finally:
        link.upstream = peer_port
    passed("Wrong management destination cannot substitute same-named route")

    def media_state(a, b):
        groups = current()
        return groups if bool(linked(groups, "vps-1")) == a and bool(linked(groups, "vps-2")) == b else None

    def receiver_progress(label, active_routes):
        before = {route.prefix: route.decoded() for route in active_routes}
        def observe():
            counts = {route.prefix: route.decoded() for route in active_routes}
            return counts if all(all(end > start + 3 for start, end in zip(before[key], current))
                                 for key, current in counts.items()) else None
        after = wait_for(label, observe)
        return {"before": before, "after": after}

    stop(primary[0].sender)
    wait_for("primary loss while backup continues", lambda: media_state(False, True))
    backup_during_primary_failure = receiver_progress("backup decodes during primary interruption", [backup[0]])
    start_sender(primary[0])
    wait_for("primary recovery", all_linked)
    stop(backup[0].sender)
    wait_for("backup loss while primary continues", lambda: media_state(True, False))
    primary_during_backup_failure = receiver_progress("primary decodes during backup interruption", [primary[0]])
    stop(primary[0].sender)
    wait_for("both ingress routes interrupted", lambda: media_state(False, False))
    start_sender(primary[0])
    start_sender(backup[0])
    wait_for("both paths recover", all_linked)
    media_after_recovery = receiver_progress("six receivers decode after source reconnection", routes)
    passed("Independent primary, backup and simultaneous source interruptions and recovery",
           primary=primary_during_backup_failure, backup=backup_during_primary_failure,
           recovered=media_after_recovery)

    runtimes["vps-2"].delay = 12
    def stale_peer():
        overview = payload(port, "/api/v1/overview") or {}
        nodes = {node["node_id"]: node for node in overview.get("nodes", [])}
        peer = nodes.get("vps-2", {})
        return peer.get("online") and peer.get("error") == "节点遥测时间无效或已过期"

    try:
        wait_for("reachable peer serves an expired snapshot", stale_peer, 65)
        stale = current()["program-1"]["vps-2"]
        assert stale["node_online"] and not stale["sample"].get("has_native_stats")
        assert linked(current(), "vps-1")
    finally:
        runtimes["vps-2"].delay = 0
    wait_for("fresh remote sample recovery", all_linked, 50)
    passed("Reachable stale telemetry is withheld and recovers")

    stop(local)
    primary_down = receiver_progress("remote receivers continue after primary monitor exits", backup)
    local = start_control("vps-1")
    stop(remote)
    wait_for("remote control offline", lambda: not current().get("program-2", {}).get("vps-2", {}).get("node_online"))
    remote_down = receiver_progress("remote media continues after remote control exits", backup)
    remote = start_control("vps-2")
    wait_for("remote node recovers", all_linked)
    passed("Control-plane outages and restart preserve remote media and peer recovery",
           primary_down=primary_down, remote_down=remote_down, single_core=args.single_core,
           control_cpu_affinity={node: sorted(os.sched_getaffinity(proc.pid))
                                 for node, proc in (("vps-1", local), ("vps-2", remote))})


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--camd", type=Path, required=True)
    parser.add_argument("--engine", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--single-core", action="store_true")
    args = parser.parse_args()
    args.camd = args.camd.resolve()
    args.engine = args.engine.resolve()
    args.output.mkdir(parents=True, exist_ok=True)
    checks = []
    try:
        with tempfile.TemporaryDirectory(prefix="srt405-") as directory, contextlib.ExitStack() as resources:
            qualify(args, Path(directory), resources, checks)
    finally:
        (args.output / "checks.json").write_text(json.dumps(checks, indent=2) + "\n")


if __name__ == "__main__":
    main()
