import assert from "node:assert/strict";
import test from "node:test";
import { directionalRange, fieldFindings, relayCoverage, streamState, transportRange } from "../web/src/lib/broadcastTelemetry.ts";
import { summarizeRelay } from "../web/src/lib/relayDisposition.ts";

const sample = (extra = {}) => ({
  ts: 10, instance_id: "test", has_native_stats: true, stats_status: "ok",
  ingest_stats: {status: "ok"}, egress_stats: {status: "ok"}, src_connected: true, dst_connected: true,
  src_mbps: 8, dst_mbps: 8, protocol_counters_version: 1,
  src_protocol_packets: 100, dst_protocol_packets: 100, src_lost: 4, dst_lost: 2,
  src_retrans: 3, dst_retrans: 2, src_dropped: 0, dst_dropped: 0, src_belated: 2,
  ...extra,
});
const group = {enabled: true, expected_active: true};
const leg = (stats, online = true) => ({ sample: stats, node_online: online });
function findings(stats, points = [stats], historical = false) {
  const relay = summarizeRelay(points);
  return fieldFindings(group, leg(stats), points, directionalRange(points, true), directionalRange(points, false),
    transportRange(points, true), transportRange(points, false), relay, summarizeRelay(points, true), historical);
}

test("connection, streaming, listening, expected standby and unavailable are distinct", () => {
  assert.deepEqual(streamState(group, leg(sample()), true), {label: "Streaming", tone: "ok"});
  assert.equal(streamState(group, leg(sample({dst_mbps: 0})), false).label, "Connected");
  assert.equal(streamState(group, leg(sample({dst_connected: false})), false).label, "Listening");
  assert.equal(streamState(group, leg(sample({src_connected: false, fault_code: "UPSTREAM_OFFLINE",
    connection_totals: {source_success: 1}})), true).label, "Disconnected");
  assert.equal(streamState({...group, expected_active: false}, leg(sample({fault_code: "IDLE_EXPECTED_OFF"})), true).label, "Standby");
  assert.equal(streamState({...group, enabled: false}, leg(sample()), false).label, "Stopped");
  assert.equal(streamState(group, leg(sample(), false), false).label, "Unavailable");
});

test("only compatible directional protocol samples supply a denominator", () => {
  const a = sample();
  assert.equal(directionalRange([a], true).denominator, 104);
  assert.equal(directionalRange([a], false).denominator, 100);
  for (const extra of [{instance_id: "new"}, {protocol_counters_version: 0}, {stats_stale: true}]) {
    const b = sample(extra);
    const data = directionalRange([a, b], true);
    assert.equal(data.denominator, null);
    assert.ok(data.lost >= 4);
  }
  assert.equal(directionalRange([sample({instance_id: undefined})], true).denominator, null);
});

test("historical group drop comes from the interval evidence, independent for both directions", () => {
  const evidence = group_drop_pkts => ({single_samples: 0, comparable_samples: 0, group_samples: 4,
    group_drop_samples: 4, group_drop_pkts, ts_observed_samples: 0});
  const p = sample({timeline_bucket: {samples: 4, native_samples: 4, ingest_evidence: evidence(25), egress_evidence: evidence(7)},
    ingest_bonding: {enabled: true, native_group: {group_drop_pkts: 0}}, egress_bonding: {enabled: true, path_total_dropped: 1000}});
  assert.equal(directionalRange([p], true).groupDropped, 25);
  assert.equal(directionalRange([p], false).groupDropped, 7);
  assert.equal(directionalRange([p], true).singleDropped, null);
  assert.equal(directionalRange([p], false).denominator, null);
});

test("partial TS evidence preserves known errors and never invents zero observations", () => {
  const p = sample({has_native_stats: false, timeline_bucket: {samples: 4, native_samples: 1,
    ingest_evidence: {ts_observed_samples: 1}, ingest_ts: {cc_errors: 3, ts_packets: 50}}});
  assert.equal(transportRange([p], true).sum("cc_errors"), 3);
  assert.equal(transportRange([p], true).partial, true);
  assert.equal(transportRange([p], false).sum("cc_errors"), null);
  assert.ok(findings(p).some(f => f.name === "Media Integrity Error"));
});

test("coverage comparison uses endpoint seconds and retains genuine boundaries", () => {
  const accounted = {from: 10_830, to: 20_570};
  assert.equal(relayCoverage(accounted, {from: 10, to: 20}), false);
  assert.equal(relayCoverage(accounted, {from: 9, to: 20}), true);
  assert.equal(relayCoverage(accounted, {from: 10, to: 21}), true);
});

test("transport evidence identifies the observed direction and reports simultaneous symptoms", () => {
  const a = sample();
  assert.ok(findings(a).every(f => f.tone !== "bad"));
  const b = sample({src_dropped: 8, dst_dropped: 5});
  assert.ok(findings(b).some(f => f.segment === "SRT Input" && f.tone === "bad"));
  assert.ok(findings(b).some(f => f.segment === "SRT Output" && f.tone === "bad"));
  const stale = sample({stats_stale: true, fault_code: "UPSTREAM_OFFLINE"});
  assert.ok(findings(stale, [a]).some(f => f.name === "Insufficient Telemetry"));
  assert.ok(!findings(stale, [a], true).some(f => f.name === "Source Stream Interruption" || f.name === "Insufficient Telemetry"));
});

test("a proven accounting mismatch survives later loss of coverage", () => {
  const missing = sample({has_native_stats: false});
  const bad = sample({app_conservation_known: true, app_interval_accounting: {pkt_imbalance: 1, byte_imbalance: 0},
    relay_interval_bounds: { from_ms: 1000, to_ms: 2000, open_pkts: 0, close_pkts: 0, open_bytes: 0, close_bytes: 0 }});
  assert.equal(summarizeRelay([bad, missing]).state, "mismatch");
});
