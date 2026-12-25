import assert from "node:assert/strict";
import test from "node:test";
import { currentBitrate, currentObservations, directionalRange, fieldFindings, observedBitrate, observedRTT, relayCoverage, selectedRangeCoverage, streamState, transportRange } from "../web/src/lib/broadcastTelemetry.ts";
import { historicalFindings } from "../web/src/lib/workbenchHistory.ts";
import { api, getCachedTimeline, setCachedTimeline, timelineRoutes } from "../web/src/api.ts";
import { mergeLiveTimeline, retainFailedTimelineLegs } from "../web/src/lib/rollingTimeline.ts";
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

test("only observations on the current route and raw sample become current findings", () => {
  const span = { first_ts: 10, last_ts: 10 };
  const stats = sample({ node_id: "vps-2", channel_id: "cam", process_state: "running",
    diagnostic_observations: { relay_io: span, output_quality: span, input_quality: { first_ts: 8, last_ts: 10 } } });
  const route = { ...leg(stats), node_id: "vps-2", channel_id: "cam", clock_skew_ms: 3500 };
  assert.deepEqual([...currentObservations(route).keys()], ["relay_io", "output_quality"]);
  for (const changes of [{ node_id: "vps-1" }, { channel_id: "other" }, { timeline_bucket: { samples: 1 } },
    { stats_stale: true }, { stats_status: "invalid" }, { has_native_stats: false }, { ts: 11 }, { fault_code: "STATS_STALE" }]) {
    assert.equal(currentObservations({ ...route, sample: { ...stats, ...changes } }), undefined, JSON.stringify(changes));
  }
  assert.equal(currentObservations({ ...route, node_online: false }), undefined);
  const partial = { ...stats, fault_code: "NO_NATIVE_STATS", egress_stats: { status: "invalid" },
    diagnostic_observations: { input_quality: span, output_quality: span, output_unavailable: span, relay_udp: span } };
  assert.deepEqual([...currentObservations({ ...route, sample: partial }).keys()], ["input_quality", "output_unavailable", "relay_udp"]);
});

test("range-only observations stay visible in Diagnostics without becoming current faults", () => {
  const a = sample({ diagnostic_observations: { output_quality: { first_ts: 4, last_ts: 10 } } });
  const result = findings(a);
  assert.ok(result.some(f => f.name === "Output Network Degradation" && f.first === 4 && f.last === 10));
  assert.ok(!result.some(f => f.scope === "Current"));
  const live = sample({ diagnostic_observations: { output_quality: { first_ts: 10, last_ts: 10 } } });
  assert.ok(findings(live, []).some(f => f.name === "Output Network Degradation" && f.scope === "Current"));
  assert.ok(!findings(live, [a], true).some(f => f.scope === "Current"));
});

test("historical direction graphs leave gaps and retain observed zero bitrate", () => {
  const partial = sample({dst_rtt_ms: 0, src_rtt_ms: 197, dst_mbps: 0, egress_stats: {status: "unavailable"}});
  assert.equal(observedRTT(partial, true), 197);
  assert.equal(observedRTT(partial, false), null);
  assert.equal(observedBitrate(partial, true), 8);
  assert.equal(observedBitrate(partial, false), null);
  const idle = {...partial, dst_connected: false};
  assert.equal(observedBitrate(idle, false), 0);
  assert.equal(observedRTT(idle, false), null);
  assert.equal(observedBitrate({...partial, stats_stale: true}, true), null);
  assert.equal(observedRTT({...partial, stats_stale: true}, true), null);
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

test("rolling replay keeps live samples that arrived before a slower history response and trims both legs", () => {
  const route = id => ({node_id: "vps", channel_id: id});
  const one = route("one");
  const two = route("two");
  const chunk = (leg, ...samples) => ({leg, samples});
  const oldRange = {group: {id: "g"}, from_ts: 100, to_ts: 400, legs: [
    chunk(one, sample({ts: 100, timeline_bucket: {latest_ts: 105}}), sample({ts: 400})),
    chunk(two, sample({ts: 101}), sample({ts: 248})),
  ]};
  const event = ts => ({id: "g", legs: [
    {...one, node_online: true, sample: sample({ts})},
    {...two, node_online: false, sample: sample({ts: 450})},
  ]});
  const first = mergeLiveTimeline(oldRange, null, event(402), 300);
  const next = mergeLiveTimeline(oldRange, first, event(404), 300);
  assert.equal(next.from_ts, 104);
  assert.deepEqual(next.legs[0].samples.map(p => p.ts), [400, 402, 404]);
  assert.deepEqual(next.legs[1].samples.map(p => p.ts), [248]);
  assert.equal(mergeLiveTimeline(next, null, event(404), 300), next);
});

test("mergeLiveTimeline pins from_ts and excludes pre-reset points when fixedFromTs is provided", () => {
  const legId = { node_id: "vps", channel_id: "one" };
  const server = {
    group: { id: "g" },
    from_ts: 100,
    to_ts: 120,
    legs: [{ leg: legId, samples: [sample({ ...legId, ts: 98 }), sample({ ...legId, ts: 100 }), sample({ ...legId, ts: 120 })] }],
  };
  const live = ts => ({ id: "g", legs: [{ ...legId, node_online: true, sample: sample({ ...legId, ts }) }] });
  const first = mergeLiveTimeline(server, null, live(500), 60, 101);
  assert.equal(first.from_ts, 101);
  assert.equal(first.to_ts, 500);
  assert.deepEqual(first.legs[0].samples.map(p => p.ts), [120, 500]);
  const emptyPostReset = {
    group: { id: "g" },
    from_ts: 501,
    to_ts: 501,
    legs: [{ leg: legId, samples: [] }],
  };
  const waiting = mergeLiveTimeline(emptyPostReset, null, live(500), 60, 501);
  assert.equal(waiting.from_ts, 501);
  assert.equal(waiting.to_ts, 501);
  assert.deepEqual(waiting.legs[0].samples, []);
  const arrived = mergeLiveTimeline(emptyPostReset, waiting, live(502), 60, 501);
  assert.equal(arrived.from_ts, 501);
  assert.equal(arrived.to_ts, 502);
  assert.deepEqual(arrived.legs[0].samples.map(p => p.ts), [502]);
});

test("mergeLiveTimeline keeps floor-aligned downsampled bucket at fixedFromTs", () => {
  const legId = { node_id: "vps", channel_id: "one" };
  const bucketSample = sample({
    ...legId,
    ts: 1000,
    timeline_bucket: { samples: 4, native_samples: 4, latest_ts: 1009, fault_ts: 1005 },
  });
  const server = {
    group: { id: "g" },
    from_ts: 1001,
    to_ts: 2800,
    legs: [{ leg: legId, samples: [bucketSample, sample({ ...legId, ts: 1010 })] }],
  };
  const live = ts => ({ id: "g", legs: [{ ...legId, node_online: true, sample: sample({ ...legId, ts }) }] });
  const merged = mergeLiveTimeline(server, null, live(2802), 1800, 1001);
  assert.equal(merged.from_ts, 1001);
  assert.equal(merged.to_ts, 2802);
  assert.deepEqual(merged.legs[0].samples.map(p => p.ts), [1000, 1010, 2802]);
});

test("a newer cross-route sample cannot advance the history window or leak into the other route", () => {
  const backup = { node_id: "vps-2", channel_id: "cam" };
  const server = { group: { id: "g" }, from_ts: 1, to_ts: 10, legs: [{ leg: backup, samples: [sample(backup)] }] };
  for (const change of [{ node_id: "vps-1" }, { channel_id: "other" }, { timeline_bucket: { samples: 5 } },
    { fault_code: "STATS_STALE" }, { stats_stale: true }]) {
    const stats = sample({ ...backup, ts: 12, diagnostic_observations: { output_quality: { first_ts: 12, last_ts: 12 } }, ...change });
    const live = { id: "g", legs: [{ ...backup, ...leg(stats) }] };
    assert.equal(mergeLiveTimeline(server, null, live, 10), server, JSON.stringify(change));
  }
});

test("only a route with usable history can advance the rolling range", () => {
  const primary = { node_id: "vps-1", channel_id: "cam" };
  const backup = { node_id: "vps-2", channel_id: "cam" };
  const server = { group: { id: "g" }, from_ts: 1, to_ts: 11,
    legs: [{ leg: primary, samples: [sample({ ...primary, ts: 1 })] }] };
  const live = { id: "g", legs: [{ ...backup, ...leg(sample({ ...backup, ts: 15 })) }] };
  assert.equal(mergeLiveTimeline(server, null, live, 10), server);
  const failed = { ...server, legs: [...server.legs, { leg: backup, samples: [], error: "timeout" }] };
  assert.equal(mergeLiveTimeline(failed, null, live, 10), failed);
});

test("simultaneous disconnects and a connected but idle receiver do not share a verdict", () => {
  const counts = {source_success: 1, destination_success: 2};
  const both = sample({src_connected: false, dst_connected: false, src_mbps: 0, dst_mbps: 0,
    fault_code: "UPSTREAM_OFFLINE", connection_totals: counts});
  assert.ok(findings(both).some(f => f.name === "Source Stream Interruption" && f.scope === "Current"));
  assert.ok(findings(both).some(f => f.name === "Destination Disconnected" && f.scope === "Current"));
  const idle = sample({dst_mbps: 0, fault_code: "DOWNSTREAM_OFFLINE", connection_totals: counts});
  assert.ok(findings(idle).some(f => f.name === "Destination Connected · No Media"));
  assert.ok(!findings(idle).some(f => f.name === "Destination Disconnected"));
});

test("explicit recent ranges neither consume nor overwrite the rolling window cache", async () => {
  const id = "exact-recent";
  const now = Math.floor(Date.now() / 1000);
  const cached = {from_ts: now - 300, to_ts: now, legs: []};
  const exact = {from_ts: now - 305, to_ts: now - 5};
  setCachedTimeline(id, 300, cached);
  const fetchBefore = globalThis.fetch;
  let called = false;
  globalThis.fetch = async url => {
    called = true;
    assert.ok(url.includes("from=" + exact.from_ts + "&to=" + exact.to_ts));
    return new Response(JSON.stringify(exact));
  };
  try {
    assert.deepEqual(await api.timeline(id, exact.from_ts, exact.to_ts, {exactRange: true}), exact);
    assert.ok(called);
    assert.deepEqual(getCachedTimeline(id, 300), cached);
  } finally {
    globalThis.fetch = fetchBefore;
  }
});

const retryPrimary = {leg:{node_id:"one",channel_id:"same",role:"primary"},samples:[{ts:5}],host:[]};
const retryBackup = {leg:{node_id:"two",channel_id:"same",role:"backup"},samples:[],host:[]};
const retryFixture = {
  group:{id:"pair"}, from_ts:1, to_ts:86401, events:[{node_id:"one"}],
  legs:[retryPrimary, {...retryBackup, error:"timeout", retryable:true}],
};
const nextTurn = () => new Promise(resolve => setImmediate(resolve));

function historyRecovery(t, respond, initial = retryFixture) {
  t.mock.timers.enable({apis:["setTimeout"]});
  const requests = [], partials = [];
  const ctrl = new AbortController();
  t.mock.method(globalThis, "fetch", async url => {
    const params = new URL(url,"http://localhost").searchParams;
    requests.push(Object.fromEntries(params));
    const reply = requests.length === 1 ? initial : respond(requests.length - 1, params);
    return reply instanceof Response ? reply : Response.json(reply);
  });
  const result = api.timeline("pair", 1, 86401, {
    exactRange:true, signal:ctrl.signal, onPartial: response => partials.push(response),
  });
  return {requests, partials, ctrl, result};
}

test("history retries keep original bounds and never re-query a successful route", async t => {
  const {requests, partials, result} = historyRecovery(t, attempt => ({
    ...retryFixture, events:[], legs:[attempt === 1 ? retryFixture.legs[1] : {...retryBackup, samples:[{ts:42}]}],
  }));
  await nextTurn();
  assert.deepEqual(partials,[retryFixture]);
  for (const [i,delay] of [2000,5000].entries()) {
    t.mock.timers.tick(delay-1);
    await nextTurn();
    assert.equal(requests.length, i+1);
    t.mock.timers.tick(1);
    await nextTurn();
    assert.deepEqual(requests.at(-1), {from:"1",to:"86401",retry_node:"two",retry_channel:"same"});
  }
  const data = await result;
  assert.deepEqual(data.legs[0], retryPrimary);
  assert.deepEqual(data.events,retryFixture.events);
  assert.equal(data.legs[1].error,undefined);
  assert.equal(data.legs[1].samples[0].ts,42);
  t.mock.timers.tick(120000);
  assert.equal(requests.length,3);
});

test("persistent peer failure stops after three retries and keeps the other route", async t => {
  const {requests, result} = historyRecovery(t, () => ({...retryFixture,legs:[retryFixture.legs[1]]}));
  for (const delay of [2000,5000,10000]) {
    await nextTurn();
    t.mock.timers.tick(delay);
  }
  assert.deepEqual(await result,retryFixture);
  t.mock.timers.tick(120000);
  await nextTurn();
  assert.equal(requests.length,4);
});

test("changing history scope cancels the pending backoff", async t => {
  const {requests, ctrl, result} = historyRecovery(t, () => retryFixture);
  await nextTurn();
  ctrl.abort();
  await assert.rejects(result, {name:"AbortError"});
  t.mock.timers.tick(120000);
  assert.equal(requests.length,1);
});

test("failed, healthy and mismatched legs cannot substitute for each other", async t => {
  const bad = {...retryBackup, samples:[{ts:999}], leg:{...retryBackup.leg,node_id:"one"}};
  const {requests, result} = historyRecovery(t, () => ({...retryFixture, legs:[bad]}));
  await nextTurn();
  t.mock.timers.tick(2000);
  const data = await result;
  assert.equal(requests.length,2);
  assert.deepEqual(data.legs[0],retryPrimary);
  assert.equal(data.legs[1].error,"timeout");
  assert.deepEqual(data.legs[1].samples,[]);
  const routes = [retryPrimary.leg,retryBackup.leg];
  const good = {...retryFixture,legs:[retryPrimary,retryBackup]};
  setCachedTimeline("pair",86400,good);
  assert.equal(getCachedTimeline("pair",86400,15000,timelineRoutes(routes)),good);
  assert.equal(getCachedTimeline("pair",86400,15000,timelineRoutes(routes.reverse())),null);
});

test("a scoped proxy 503 and network loss consume the remaining retry budget", async t => {
  const {requests, result} = historyRecovery(t, attempt => {
    if (attempt === 1) return Response.json({}, {status:503});
    if (attempt === 2) throw new TypeError("failed to fetch");
    return {...retryFixture,legs:[retryBackup]};
  });
  for (const delay of [2000,5000,10000]) {
    await nextTurn();
    t.mock.timers.tick(delay);
  }
  const data = await result;
  assert.deepEqual(data.legs,[retryPrimary,retryBackup]);
  assert.equal(requests.length,4);
  assert.ok(requests.slice(1).every(q => q.retry_node === "two" && q.retry_channel === "same"));
});

for (const response of [{status:401}, {status:503, headers:{"Retry-After":"60"}}]) {
  test("scoped HTTP " + response.status + " with auth or Retry-After stops backoff", async t => {
    const {requests, result} = historyRecovery(t, () => Response.json({}, response));
    await nextTurn();
    t.mock.timers.tick(2000);
    const data = await result;
    assert.deepEqual(data.legs[0], retryPrimary);
    assert.equal(data.legs[1].retryable, false);
    assert.equal(requests.length,2);
  });
}

test("a peer reload invalidates cache and prevents mixing a retry from the new endpoint", async t => {
  const routes = [retryPrimary.leg,retryBackup.leg];
  const old = {...retryFixture, live_group:{peer_revision:10}};
  const current = {...old, live_group:{peer_revision:11}, legs:[retryBackup]};
  setCachedTimeline("peer-edit",300,{...old,legs:[retryPrimary,retryBackup]});
  assert.ok(getCachedTimeline("peer-edit",300,15000,timelineRoutes(routes,10)));
  assert.equal(getCachedTimeline("peer-edit",300,15000,timelineRoutes(routes,11)),null);
  const {result} = historyRecovery(t, () => current,old);
  await nextTurn();
  t.mock.timers.tick(2000);
  assert.equal((await result).legs[1].error,"timeout");
});

test("SSE updates do not extend the SQL cache lifetime", t => {
  t.mock.timers.enable({apis:["Date"],now:20000});
  const data = {...retryFixture,legs:[retryPrimary,retryBackup]};
  setCachedTimeline("age",300,data);
  t.mock.timers.tick(14000);
  setCachedTimeline("age",300,{...data,to_ts:86415},true);
  assert.equal(getCachedTimeline("age",300).to_ts,86415);
  t.mock.timers.tick(1100);
  assert.equal(getCachedTimeline("age",300),null);
});

test("permanent or legacy errors never enable retries", async t => {
  const initial = {...retryFixture,legs:[retryPrimary,{...retryBackup,error:"identity mismatch"}]};
  const {requests,result} = historyRecovery(t, () => retryFixture,initial);
  assert.deepEqual(await result,initial);
  t.mock.timers.tick(120000);
  assert.equal(requests.length,1);
});

test("Bonding member fallback bitrate does not prove a logical stream", () => {
  const observed = leg(sample({src_mbps: 10, ingest_bonding: {enabled: true, valid: false}}));
  assert.equal(currentBitrate(observed, true), null);
  assert.equal(streamState(group, observed, true).label, "Connected");
});

test("restore independent observations and legacy incidents without using bucket or current state as event time", () => {
  const a = leg(sample({ts: 50, src_connected: true, dst_connected: true}));
  a.node_id = "n"; a.channel_id = "c";
  const points = [sample({ts: 10, fault_code: "UPSTREAM_OFFLINE", timeline_bucket:{fault_ts: 12}, diagnostic_observations:{
    input_interruption:{first_ts:12,last_ts:13}, output_interruption:{first_ts:13,last_ts:14}, relay_interruption:{first_ts:14,last_ts:14},
  }}), sample({ts: 16, fault_code: "STREAM_STOPPED", timeline_bucket:{fault_ts: 18}})];
  const event = {id:1,node_id:"n",channel_id:"c",start_ts: 15,end_ts:17,fault_code:"DOWNSTREAM_OFFLINE"};
  const result = historicalFindings(points, [event, {...event,id:2,start_ts:19,end_ts:0},
    {...event,id:3,channel_id:"other",fault_code:"STATS_STALE"}], a, {from:10,to:20});
  assert.ok(result.some(x=>x.name==="Input Transport Interruption"&&x.first===12&&x.last===13));
  assert.ok(result.some(x=>x.name==="Output Transport Interruption"&&x.first===13&&x.last===14));
  assert.ok(result.some(x=>x.name==="Relay Interruption"&&x.first===14));
  assert.ok(result.some(x=>x.name==="Planned Stop"&&x.first===18&&x.tone==="unknown"));
  assert.ok(result.some(x=>x.timeSource==="incident"&&x.first===15&&x.last===17));
  assert.ok(result.some(x=>x.incidentId===2&&x.first===19&&x.last===undefined));
  assert.ok(result.every(x=>x.first>=12&&x.name!=="Telemetry Unavailable"));
});

test("edge offset, direction gaps, thin samples and errors cannot qualify selected range health", () => {
  const r={from:10,to:20};
  const full={from:10000,to:20000,state:"verified"};
  const complete={observedSamples:5,totalSamples:5};
  const noOut={observedSamples:0,totalSamples:5};
  assert.equal(selectedRangeCoverage(r,full,complete,complete,2,false).full,true);
  assert.equal(selectedRangeCoverage(r,full,complete,noOut,2,false).partial,true);
  assert.equal(selectedRangeCoverage(r,full,complete,complete,2,true).full,false);
  assert.equal(selectedRangeCoverage(r,{...full,to:18000},complete,complete,2,false).offset,true);
  assert.equal(selectedRangeCoverage(r,{...full,to:18000},complete,complete,2,false).full,false);
  assert.equal(selectedRangeCoverage(r,{...full,from:10830},complete,complete,2,false).offset,true);
  assert.equal(selectedRangeCoverage(r,{...full,from:10830},complete,complete,2,false).full,false);
  assert.equal(selectedRangeCoverage(r,{...full,to:17000},complete,complete,2,false).partial,true);
  assert.equal(selectedRangeCoverage(r,{state:"unavailable"},complete,complete,2,false).full,false);
});

test("per-leg history failure retains only the actual last successful snapshot", () => {
  const identity = {node_id:"n",channel_id:"c"};
  const priorIncident = {...identity,id:1,start_ts:11,end_ts:13,fault_code:"DOWNSTREAM_OFFLINE"};
  const good = {group:{id:"g"},from_ts:10,to_ts:20,events:[priorIncident,{...priorIncident,channel_id:"other"}],
    legs:[{leg:identity,sample_interval_sec:2,host:[],samples:[sample({ts:19, diagnostic_observations:{
      input_interruption:{first_ts:19,last_ts:19},
    }})]}]};
  const error = {group:{id:"g"},from_ts:20,to_ts:30,events:[],legs:[{leg:identity,samples:[],host:[],error:"unavailable"}]};
  assert.equal(retainFailedTimelineLegs(error,null).legs[0].retained_range,undefined);
  const retained=retainFailedTimelineLegs(error,good);
  const retainedLeg=retained.legs[0];
  assert.deepEqual(retainedLeg.retained_range,{from:10,to:20});
  assert.deepEqual(retainedLeg.retained_events,[priorIncident]);
  assert.equal(retainedLeg.sample_interval_sec,2);
  const observed=historicalFindings(retainedLeg.samples,retainedLeg.retained_events,identity,retainedLeg.retained_range);
  assert.deepEqual(observed.map(f=>[f.first,f.timeSource]),[[19,"sample"],[11,"incident"]]);
  const next=mergeLiveTimeline(retained,null,{id:"g",legs:[{...identity,node_online:true,sample:sample({ts:31})}]},10);
  assert.deepEqual(next.legs[0].samples.map(s=>s.ts),[19]);
  assert.deepEqual(retainFailedTimelineLegs(error,next).legs[0].retained_range,{from:10,to:20});
  assert.deepEqual(retainFailedTimelineLegs(error,next).legs[0].retained_events,[priorIncident]);
});

import { test as uxHardeningTest } from "node:test";
import uxAssert from "node:assert/strict";
import { dedupeFindings, sampleSpanSec, srtPacketsToMbps } from "../web/src/lib/broadcastTelemetry.ts";

uxHardeningTest("srtPacketsToMbps converts SRT drops/retrans to Mb/s bounded by physical packet size", () => {
  const sample = {
    ts: 1000,
    src_mbps: 10,
    dst_mbps: 10,
    src_packets: 1899,
    dst_packets: 1899,
    src_protocol_packets: 1899,
    dst_protocol_packets: 1899,
    protocol_counters_version: 1,
    src_bytes: 2_500_000,
    dst_bytes: 2_500_000,
  };
  uxAssert.equal(srtPacketsToMbps(sample, true, null, 2), null);
  uxAssert.equal(srtPacketsToMbps(sample, true, 0, 2), 0);

  const drop50 = srtPacketsToMbps(sample, true, 50, 2);
  uxAssert.ok(drop50 !== null && drop50 > 0.2 && drop50 < 0.35, `expected ~0.263 Mb/s, got ${drop50}`);

  const skewedSample = { ...sample, src_bytes: 0, src_packets: 5, src_protocol_packets: 5 };
  const dropHigh = srtPacketsToMbps(skewedSample, true, 50, 2);
  uxAssert.ok(dropHigh !== null && dropHigh <= 0.35 && dropHigh < sample.src_mbps, `must not exceed push ceiling: ${dropHigh}`);

  const bucketSample = {
    ...sample,
    src_bytes: 0,
    src_packets: 0,
    src_protocol_packets: 0,
    timeline_bucket: { samples: 30, native_samples: 30, latest_ts: 1060, fault_ts: 1000 },
  };
  uxAssert.equal(sampleSpanSec(bucketSample, 2, 2), 60);
  const bucketDrop = srtPacketsToMbps(bucketSample, true, 100, 2, 2);
  uxAssert.ok(bucketDrop !== null && bucketDrop > 0.01 && bucketDrop < 0.03, `bucket 60s rate ~0.018 Mb/s, got ${bucketDrop}`);
});

uxHardeningTest("dedupeFindings collapses repeated (segment, name), elevates worst tone, and toggles TS findings", () => {
  const findings = [
    { segment: "SRT Input", name: "Input RTT Elevated", tone: "warn", evidence: "210 ms", first: 100, last: 110, check: "RTT" },
    { segment: "SRT Input", name: "Input RTT Elevated", tone: "bad", scope: "Current", evidence: "260 ms", check: "RTT" },
    { segment: "SRT Output", name: "Media Integrity Error", tone: "bad", evidence: "3 CC errors", check: "MPEG-TS CC" },
    { segment: "Relay", name: "Relay Queue Pressure", tone: "warn", evidence: "queue 80%", check: "Queue" },
  ];

  const mainView = dedupeFindings(findings, { includeTS: false });
  uxAssert.equal(mainView.length, 2);
  uxAssert.equal(mainView[0].name, "Input RTT Elevated");
  uxAssert.equal(mainView[0].tone, "bad");
  uxAssert.equal(mainView[0].scope, "Current");
  uxAssert.equal(mainView[0].first, 100);
  uxAssert.equal(mainView[0].last, 110);
  uxAssert.equal(mainView[1].name, "Relay Queue Pressure");

  const withTS = dedupeFindings(findings, { includeTS: true });
  uxAssert.equal(withTS.length, 3);
  uxAssert.ok(withTS.some((f) => f.name === "Media Integrity Error"));
});

import { summarizeProtocol } from "../web/src/lib/historicalTelemetry.ts";

uxHardeningTest("single-socket v1 stream keeps valid percentage denominator across idle start and reconnects", () => {
  const idleOrReconnect = {
    ts: 100,
    instance_id: "inst-1",
    has_native_stats: true,
    stats_status: "ok",
    stats_stale: false,
    protocol_counters_version: 1,
    ingest_stats: { status: "unavailable" },
    egress_stats: { status: "unavailable" },
    src_connected: false,
    dst_connected: false,
    src_protocol_packets: 0,
    dst_protocol_packets: 0,
    src_lost: 0,
    src_retrans: 0,
    src_dropped: 0,
    dst_lost: 0,
    dst_retrans: 0,
    dst_dropped: 0,
  };
  const streamingIn = {
    ts: 102,
    instance_id: "inst-1",
    has_native_stats: true,
    stats_status: "ok",
    stats_stale: false,
    protocol_counters_version: 1,
    ingest_stats: { status: "ok" },
    egress_stats: { status: "ok" },
    src_connected: true,
    dst_connected: true,
    src_protocol_packets: 37509,
    dst_protocol_packets: 36560,
    src_packets: 37509,
    dst_packets: 36560,
    src_bytes: 50_920_000,
    dst_bytes: 49_720_000,
    src_lost: 237,
    src_retrans: 307,
    src_dropped: 0,
    dst_lost: 0,
    dst_retrans: 0,
    dst_dropped: 0,
    connection_changes: { source_reconnect: 1, destination_reconnect: 1 },
  };

  const ingress = directionalRange([idleOrReconnect, streamingIn], true);
  const egress = directionalRange([idleOrReconnect, streamingIn], false);
  uxAssert.equal(ingress.packets, 37509);
  uxAssert.equal(ingress.denominator, 37746);
  uxAssert.equal(ingress.reconnects, 1);
  uxAssert.equal(egress.packets, 36560);
  uxAssert.equal(egress.denominator, 36560);

  const staleLeg = { ...idleOrReconnect, ingest_stats: { status: "stale" } };
  uxAssert.equal(summarizeProtocol([staleLeg, streamingIn], true).denominator, null);

  const contradictory = { ...idleOrReconnect, src_protocol_packets: 50, src_lost: 3 };
  uxAssert.equal(summarizeProtocol([contradictory, streamingIn], true).denominator, null);
  for (const extra of [{ src_connected: true }, { src_bytes: 1 }, { src_belated: 1 }, { src_packets: 1 },
    { src_mbps: 1 }, { ingest_stats: { status: "invalid" } }, { ingest_stats: undefined }]) {
    const raw = [{ ...idleOrReconnect, ...extra }, streamingIn];
    uxAssert.equal(directionalRange(raw, true).denominator, null, JSON.stringify(extra));
    uxAssert.equal(directionalRange(raw, false).denominator, 36560);
  }
  uxAssert.equal(directionalRange([{ ...idleOrReconnect, dst_nak_count: 1 }, streamingIn], false).denominator, null);
});

test("mixed buckets require directional proof that all noncomparable samples were idle", () => {
  const valid = { single_samples: 2, comparable_samples: 2, group_samples: 0, group_drop_samples: 0,
    single_lost: 4, single_retrans: 2, single_dropped: 0 };
  const partial = { ...valid, single_samples: 1, comparable_samples: 1, single_lost: 14 };
  for (const input of [true, false]) {
    for (const idle of [undefined, 0]) {
      const unknown = { ...partial, idle_samples: idle };
      const bucket = sample({ src_protocol_packets: 1000, dst_protocol_packets: 1000,
        src_bytes: 1316000, dst_bytes: 1316000,
        timeline_bucket: { samples: 2, native_samples: 2,
          ingest_evidence: input ? unknown : valid, egress_evidence: input ? valid : unknown } });
      const range = directionalRange([bucket], input);
      assert.equal(range.denominator, null);
      assert.equal(range.packets, null);
      assert.equal(range.bytes, null);
      assert.equal(range.lost, 14);
      assert.equal(range.partial, true);
      assert.equal(directionalRange([bucket], !input).denominator, input ? 1000 : 1004);
    }
  }
});

uxHardeningTest("pure single-socket v1 bucket with brief reconnect preserves packets, bytes, and denominator", () => {
  const bucket = {
    ts: 3600,
    instance_id: "inst-1",
    has_native_stats: true,
    stats_status: "ok",
    protocol_counters_version: 1,
    src_protocol_packets: 37509,
    dst_protocol_packets: 36560,
    src_packets: 37509,
    dst_packets: 36560,
    src_bytes: 50_920_000,
    dst_bytes: 49_720_000,
    timeline_bucket: {
      samples: 30,
      native_samples: 30,
      latest_ts: 3658,
      fault_ts: 3600,
      ingest_evidence: {
        single_samples: 28,
        comparable_samples: 28,
        idle_samples: 2,
        group_samples: 0,
        group_drop_samples: 0,
        single_lost: 237,
        single_retrans: 307,
        single_dropped: 0,
        ts_observed_samples: 28,
      },
      egress_evidence: {
        single_samples: 28,
        comparable_samples: 28,
        idle_samples: 2,
        group_samples: 0,
        group_drop_samples: 0,
        single_lost: 0,
        single_retrans: 0,
        single_dropped: 0,
        ts_observed_samples: 28,
      },
    },
  };

  const inRange = directionalRange([bucket], true);
  uxAssert.equal(inRange.packets, 37509);
  uxAssert.equal(inRange.bytes, 50_920_000);
  uxAssert.equal(inRange.denominator, 37746);

  const outRange = directionalRange([bucket], false);
  uxAssert.equal(outRange.packets, 36560);
  uxAssert.equal(outRange.bytes, 49_720_000);
  uxAssert.equal(outRange.denominator, 36560);
});
