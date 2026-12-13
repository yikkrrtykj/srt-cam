const assert = require("node:assert/strict");
const { mkdir, writeFile } = require("node:fs/promises");
const { join } = require("node:path");
const { chromium } = require(process.env.PLAYWRIGHT_PACKAGE);
const { start, stop, workbench, textMatches } = require("./workbench-qualification.cjs");

const out = process.env.WORKBENCH_EVIDENCE;
const payloadBytes = 1316;

function flowingSample(leg, ts, index) {
  const messages = 1738 + Math.round(12 * Math.sin(index / 11));
  const rxRetrans = Math.floor((index + 1) * 385 / 150) - Math.floor(index * 385 / 150);
  const lost = Math.floor((index + 1) * 261 / 150) - Math.floor(index * 261 / 150);
  const mbps = messages * payloadBytes * 8 / 2e6;
  const bytes = messages * payloadBytes;
  const tsStats = {has_ts_lock: true, ts_packets: messages * 7, cc_errors: 0, sync_errors: 0, tei_errors: 0,
    active_pids: 4, duplicate_packets: 0, discontinuity_events: 0, adaptation_only_pkts: 0, null_packets: 0, non_ts_payloads: 0, partial_ts_bytes: 0};
  return {
    ...leg.sample, ts, node_id: leg.node_id, channel_id: leg.channel_id, connection_changes: {
      source_success: 0, source_reconnect: 0, destination_success: 0, destination_reconnect: 0},
    connection_totals: {source_success: 1, source_reconnect: 0, destination_success: 1, destination_reconnect: 0},
    instance_id: "owner-qualification", process_state: "running", engine_version: "srt-engine/4.0.2",
    sampled_at_ms: ts * 1000, fetched_at_ms: ts * 1000, stored_at_ms: ts * 1000, stats_age_ms: 0,
    src_connected: true, dst_connected: true, src_peer_ip: "192.0.2.11", dst_peer_ip: "198.51.100.22",
    src_mbps: mbps, dst_mbps: mbps, ingest_logical_mbps: mbps, egress_logical_mbps: mbps,
    src_rtt_ms: 197 + 2 * Math.sin(index / 7), dst_rtt_ms: 193 + 2 * Math.cos(index / 6),
    src_tsbpd_ms: 1000, dst_tsbpd_ms: 1000, src_buf_ms: 922 + Math.round(3 * Math.sin(index / 5)),
    dst_buf_ms: 154 + Math.round(4 * Math.cos(index / 9)), src_link_bw_mbps: 35, dst_max_bw_mbps: 32,
    video_fps: 60, video_resolution: "1920x1080", video_codec: "H.264",
    protocol_counters_version: 1, src_protocol_packets: messages + rxRetrans, dst_protocol_packets: messages,
    src_packets: messages, dst_packets: messages, src_bytes: bytes, dst_bytes: bytes,
    src_lost: lost, src_retrans: rxRetrans, src_dropped: 0, src_belated: 0, dst_lost: 0, dst_retrans: 0, dst_dropped: 0,
    src_reconnects: 0, dst_reconnects: 0, dst_nak_count: 0,
    fault_code: "HEALTHY", fault_layer: "none", fault_summary: "", diagnostic_observations: undefined,
    stats_status: "ok", stats_stale: false, has_native_stats: true, ingest_stats: {status:"ok"}, egress_stats: {status:"ok"},
    ingest_bonding: undefined, egress_bonding: undefined, bonding_members: undefined,
    ingest_ts: tsStats, egress_ts: {...tsStats},
    app_rx_ok_pkts: messages, app_sent_pkts: messages, app_rx_ok_bytes: bytes, app_sent_bytes: bytes,
    app_send_errs: 0, app_send_err_bytes: 0, app_queue_drops: 0, app_queue_drop_bytes: 0,
    app_reconnect_flush_pkts: 0, app_reconnect_flush_bytes: 0, app_shutdown_drop_pkts: 0, app_shutdown_drop_bytes: 0,
    app_inflight_pkts: 0, app_inflight_bytes: 0, app_queue_pending_pkts: 0, app_queue_pending_bytes: 0,
    app_rx_errors: 0, app_connect_errors: 0, app_conservation_ok: true, app_conservation_known: true,
    queue_depth: 0, queue_peak: 13, queue_cap: 512, buf_capped: false,
    relay_interval_bounds: {from_ms: (ts - 2) * 1000, to_ms: ts * 1000,
      open_pkts: 0, close_pkts: 0, open_bytes: 0, close_bytes: 0},
    app_interval_accounting: {pending_delta_pkts: 0, pending_delta_bytes: 0, pkt_imbalance: 0, byte_imbalance: 0},
    queue_drop_classes: {waiting_pkts: 0, waiting_bytes: 0, connected_pkts: 0, connected_bytes: 0, unknown_pkts: 0, unknown_bytes: 0},
    engine_latency: {
      queue_wait: {window_samples: 128, p50_ms: 0.8, p95_ms: 5, p99_ms: 8.1},
      srt_send: {window_samples: 128, p50_ms: 0.2, p95_ms: 0.6, p99_ms: 1.21},
      ingest_to_egress: {window_samples: 128, window_ms: 2000, p50_ms: 1.2, p95_ms: 6.2, p99_ms: 9.47},
    },
  };
}

function observations(...keys) {
  return Object.fromEntries(keys.map(k => [k, null]));
}

function apply(sample, overrides, signals) {
  Object.assign(sample, overrides);
  sample.diagnostic_observations = Object.fromEntries(Object.keys(signals).map(k => [
    k, {first_ts: sample.ts, last_ts: sample.ts},
  ]));
}

async function scenario(page, overview, template, leg, mode, end = Math.floor(Date.now()/1000)) {
  const live = flowingSample(leg, end, 149);
  const dual = {src_rtt_ms: 355, dst_rtt_ms: 372, fault_code: "UPSTREAM_DEGRADED", fault_layer: "upstream"};
  if (mode === "both-rtt") apply(live, dual, observations("input_rtt", "output_rtt"));
  if (mode === "relay-output") apply(live, {...dual, fault_code: "APP_EGRESS_ERROR"}, observations("relay_io", "output_rtt"));
  if (mode === "bonding") {
    live.ingest_bonding = {enabled: true, valid: true, direction: "ingest", mode:"broadcast", group_state:"degraded",
      native_group:{supported:true, valid:true, unique_mbps:9.15, unique_pkts:1738, unique_bytes:2287208, group_drop_pkts:2},
      members:[{socket_id:1, token:1, status:"connected", valid:true, rtt_valid:true, rtt_ms:197, mbps:9.15, lost:1, dropped:0},
        {socket_id:2, token:2, status:"broken", valid:false, mbps:0, rtt_ms:0, lost:0, dropped:0}]};
    apply(live, {}, observations("input_path","input_group_drop"));
  }
  const active = {...template, enabled:true, expected_active:true, legs:[{...leg, sample:live}]};
  const status = {...overview, groups:[active]};
  await page.route("**/api/v1/overview", route => route.fulfill({json: status}));
  await page.route("**/api/v1/stream", route => route.fulfill({contentType:"text/event-stream",
    body:"retry: 60000\nevent: overview\ndata: " + JSON.stringify(status) + "\n\n"}));
  let requests = 0;
  const trace = {};
  await page.route("**/api/v1/timeline/**", route => {
    requests++;
    if (mode === "history-failure" && requests > 1) return route.fulfill({status:503, json:{error:"fixture read failure"}});
    const params = new URL(route.request().url()).searchParams;
    const from = Number(params.get("from"));
    const to = Number(params.get("to"));
    if (mode === "leg-failure" && requests > 1) return route.fulfill({json:{from_ts:from,to_ts:to,group:active,live_group:active,events:[],
      legs:[{leg,node_name:leg.node_id,samples:[],host:[],error:"fixture leg unavailable"}]}});
    let points = Array.from({length:150}, (_, i) => flowingSample(leg, from + (i + 1) * 2, i));
    const events = [];
    if (mode === "history-failure" || mode === "leg-failure") {
      apply(points[4], {src_rtt_ms:355,fault_code:"UPSTREAM_DEGRADED"}, observations("input_rtt"));
      points[6].dst_rtt_ms = 372;
      events.push({id:1,node_id:leg.node_id,channel_id:leg.channel_id,signal_group_id:active.id,
        start_ts:points[6].ts,end_ts:points[7].ts,fault_code:"DOWNSTREAM_DEGRADED",summary:"test fixture"});
    }
    if (mode === "one-sided-ts") points = points.map(p => ({...p, egress_ts:undefined}));
    if (mode === "both-rtt") apply(points[70], dual, observations("input_rtt", "output_rtt"));
    if (mode === "relay-output") apply(points[70], {...dual,fault_code:"APP_EGRESS_ERROR"}, observations("relay_io", "output_rtt"));
    if (mode === "partial") points = points.slice(14).map(p => ({...p, egress_stats:{status:"unavailable"}}));
    if (mode === "history-recovered") {
      const width = Math.floor((to - from) / 900);
      const i = width > 1 ? points.findIndex((p, j) => j >= 40 && j < 60 &&
        Math.floor(p.ts / width) === Math.floor(points[j + 1].ts / width)) : 49;
      assert.ok(i >= 0);
      const zeroMedia = { src_connected:false, dst_connected:false, src_mbps:0, dst_mbps:0,
        ingest_logical_mbps:0, egress_logical_mbps:0, src_rtt_ms:0, dst_rtt_ms:0,
        src_protocol_packets:0, dst_protocol_packets:0, src_packets:0, dst_packets:0,
        src_bytes:0, dst_bytes:0, src_lost:0, src_retrans:0, ingest_ts:undefined, egress_ts:undefined,
        app_rx_ok_pkts:0, app_sent_pkts:0, app_rx_ok_bytes:0, app_sent_bytes:0,
        ingest_stats:{status:"unavailable"}, egress_stats:{status:"unavailable"} };
      const disconnected = points[i];
      const stopped = points[i + 1];
      trace.disconnected = disconnected.ts;
      trace.stopped = stopped.ts;
      apply(disconnected, {...zeroMedia, fault_code:"UPSTREAM_OFFLINE"}, observations("input_interruption","output_interruption"));
      apply(stopped, {...zeroMedia, has_native_stats:false, process_state:"exited", stats_status:"unavailable",
        relay_interval_bounds:undefined, fault_code:"CLOUD_PROCESS_DOWN"}, observations("relay_interruption"));
      if (width > 1) {
        const bucket = Math.floor(stopped.ts / width) * width;
        // Only combine the two timed, zero-media records in this scenario.
        // The SQLite regression verifies production rollup and bucket clipping.
        points.splice(i,2,{...stopped, ts:bucket, timeline_bucket:{samples:2,native_samples:1,fault_ts:stopped.ts,latest_ts:stopped.ts},
          diagnostic_observations:{...disconnected.diagnostic_observations,...stopped.diagnostic_observations}});
        points.sort((a,b)=>a.ts-b.ts);
        for (const [id, code] of [[1,"STREAM_STOPPED"],[2,"DOWNSTREAM_OFFLINE"],[3,"STATS_STALE"]]) {
          events.push({id, node_id:leg.node_id, channel_id:leg.channel_id, signal_group_id:active.id,
            start_ts:from+20*id, end_ts:from+20*id+2, fault_code:code, summary:"test fixture"});
        }
      }
    }
    const received = points.reduce((a,p)=>a+p.app_rx_ok_pkts,0);
    assert.equal(received, points.reduce((a,p)=>a+p.app_sent_pkts,0));
    return route.fulfill({json:{event_name:overview.event_name,from_ts:from,to_ts:to,group:active,live_group:active,
      direction_label:active.direction_label,events,legs:[{leg,node_name:leg.node_id,samples:points,host:[],sample_interval_sec:2}]}});
  });
  return trace;
}

async function verifyFont(page) {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("DOM.enable");
  await cdp.send("CSS.enable");
  const {root} = await cdp.send("DOM.getDocument");
  const {nodeId} = await cdp.send("DOM.querySelector", {nodeId:root.nodeId,selector:'[data-testid="network-ingress"] header span'});
  assert.ok(nodeId, "SRT direction Chinese label is available for font audit");
  const {fonts} = await cdp.send("CSS.getPlatformFontsForNode", {nodeId});
  assert.ok(fonts.some(f => /CJK|Noto Sans SC|WenQuanYi|Microsoft YaHei|SimSun/i.test(f.familyName) && f.glyphCount >= 2), JSON.stringify(fonts));
  await cdp.detach();
  return fonts;
}

async function run() {
  await mkdir(out,{recursive:true});
  const candidate = await start(process.env.SRT_CAMD,18892);
  const before = await start(process.env.SRT_V402_CAMD,18895);
  const ov = await fetch(candidate + "/api/v1/overview").then(r=>r.json());
  const group = ov.groups.find(g=>g.legs.length);
  assert.ok(group);
  const leg = group.legs[0];
  const browser = await chromium.launch({channel:"chrome",headless:true});
  try {
    const sizes = [[1920,1080],[2560,1440],[1280,720],[390,860]];
    let fonts, positions;
    for (const [width,height] of sizes) {
      const page = await browser.newPage({viewport:{width,height}});
      await scenario(page,ov,group,leg,"normal");
      await workbench(page,candidate);
      await textMatches(page.getByTestId("network-ingress"), "1000.0 ms");
      await textMatches(page.getByTestId("relay-disposition"), "9.470 ms");
      await textMatches(page.getByTestId("network-ingress"), "261");
      await textMatches(page.getByTestId("network-ingress"), "385");
      assert.equal(await page.getByTestId("mpeg-ts").count(), 0, "MPEG-TS must be hidden from main view");
      await page.getByTestId("transmission-charts").locator("canvas").first().waitFor();
      assert.equal(await page.getByTestId("fault-diagnostics").count(), 0);
      assert.equal(await page.getByText("Fault Diagnostics", { exact: true }).count(), 0);
      assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth <= window.innerWidth+1));
      if(width===1920) {
        fonts = await verifyFont(page);
        positions = {};
        for (const id of ["network-ingress","network-egress","relay-disposition"]) {
          const box = await page.getByTestId(id).boundingBox();
          assert.ok(box && box.y >= 0 && box.y+box.height <= height, id+" extends past first screen: "+JSON.stringify(box));
          positions[id] = box;
        }
        assert.equal(await page.getByTestId("fault-diagnostics-toggle").count(), 0);
        assert.ok(Math.max(...Object.values(positions).map(box=>box.y)) -
          Math.min(...Object.values(positions).map(box=>box.y)) <= 1, "live statistics must occupy one row");

        const charts = page.getByTestId("transmission-charts");
        const dirSwitch = charts.getByTestId("chart-direction-switch");
        await dirSwitch.waitFor();
        const inBtn = dirSwitch.getByRole("button", { name: /入站 Input/ });
        const outBtn = dirSwitch.getByRole("button", { name: /出站 Output/ });
        assert.equal(await inBtn.getAttribute("aria-pressed"), "true");
        await charts.getByRole("button", { name: "Receive Buffer" }).waitFor();
        await outBtn.click();
        assert.equal(await outBtn.getAttribute("aria-pressed"), "true");
        await charts.getByRole("button", { name: "Send Buffer" }).waitFor();
        await inBtn.click();
        assert.equal(await inBtn.getAttribute("aria-pressed"), "true");

        await page.screenshot({path:join(out,"normal-"+width+".png"),fullPage:false});
        await page.getByRole("tab",{name:"Diagnostics"}).click();
        await page.getByTestId("technical-diagnostics").waitFor();
        await textMatches(page.getByTestId("ingress-ts"), /^0$/);
        await page.screenshot({path:join(out,"diagnostics.png"),fullPage:true});
        await page.getByRole("tab",{name:"实时监看"}).click();
      } else {
        await page.screenshot({path:join(out,"normal-"+width+".png"),fullPage:width===390});
      }
      if(width===390) {
        await page.getByTestId("relay-disposition").screenshot({path:join(out,"mobile-relay.png")});
        await page.getByTestId("network-ingress").screenshot({path:join(out,"mobile-input.png")});
        await page.getByTestId("network-egress").screenshot({path:join(out,"mobile-output.png")});
        await page.getByRole("tab",{name:"Diagnostics"}).click();
        await page.getByTestId("mpeg-ts").screenshot({path:join(out,"mobile-mpeg-ts.png")});
      }
      await page.close();
    }
    await writeFile(join(out,"render-proof.json"),JSON.stringify({fonts,positions,fixture:"150 two-second intervals, synthetic"},null,2));
    const comparisonTime = new Date(Math.floor(Date.now()/1000)*1000);
    for(const [label,origin] of [["v402",before],["v404",candidate]]) {
      const page = await browser.newPage({viewport:{width:1920,height:1080}});
      await page.clock.setFixedTime(comparisonTime);
      await scenario(page,ov,group,leg,"normal",comparisonTime.getTime()/1000);
      await workbench(page,origin);
      await textMatches(page.getByTestId("relay-received"), /260,\d{3}/);
      await page.screenshot({path:join(out,label+"-same-evidence.png"),fullPage:true});
      await page.close();
    }
    for(const mode of ["both-rtt","relay-output","history-recovered","partial","one-sided-ts","bonding","diagnostics","history-failure","leg-failure"]) {
      const page = await browser.newPage({viewport:{width:1920,height:1080}});
      if ((mode === "history-failure" || mode === "leg-failure")) await page.clock.install();
      const trace = await scenario(page,ov,group,leg,mode);
      await workbench(page,candidate);
      assert.equal(await page.getByTestId("mpeg-ts").count(), 0, mode+": MPEG-TS hidden from main view");
      const findings=page.getByTestId("fault-diagnostics");
      await textMatches(page.getByTestId("relay-received"), /[\d,]{4,}/);
      assert.equal(await findings.count(), 0, mode);
      if (mode==="partial") await textMatches(page.getByTestId("network-egress"), "观测不全");
      const liveBounds = await page.getByTestId("selected-bounds").innerText();
      await page.getByRole("tab",{name:"Diagnostics"}).click();
      await page.getByTestId("technical-diagnostics").getByTestId("fault-diagnostics").waitFor();
      assert.equal(await page.getByTestId("selected-bounds").innerText(), liveBounds);
      if(mode==="both-rtt") {await textMatches(findings,"Input RTT Elevated");await textMatches(findings,"Output RTT Elevated");}
      if(mode==="relay-output") {await textMatches(findings,"Application I/O Error");await textMatches(findings,"Output RTT Elevated");}
      if(mode==="history-recovered") {
        await textMatches(findings,"Input Transport Interruption");
        await textMatches(findings,"Output Transport Interruption");
        await textMatches(findings,"Relay Interruption");
        const expectedTime = () => page.evaluate(ts => new Date(ts * 1000).toLocaleString("en-GB", {fractionalSecondDigits:3,hour:"2-digit",minute:"2-digit",second:"2-digit",day:"2-digit",month:"short"}), trace.disconnected);
        await textMatches(findings.locator("p").filter({hasText:"Input Transport Interruption"}), await expectedTime());
        await textMatches(page.getByLabel("Stream Overview"),"Input Streaming");
        for (const label of ["1小时","24小时"]) {
          await page.getByRole("button",{name:label,exact:true}).click();
          await textMatches(findings,"Recorded incident");
          await textMatches(findings,"Planned Stop");
          await textMatches(findings,"Output Transport Interruption");
          await textMatches(findings.locator("p").filter({hasText:"Output Transport Interruption"}), await expectedTime());
        }
      }
      if(mode==="partial") {
        await textMatches(page.getByTestId("partial-data"),"Output 观测不足");
        assert.equal(await page.getByTestId("full-health").count(),0);
      }
      if(mode==="one-sided-ts") {
        await page.getByRole("tab",{name:"Diagnostics"}).click();
        await page.getByTestId("technical-diagnostics").waitFor();
        await textMatches(page.getByTestId("egress-ts"), /^N\/A$/);
        await textMatches(page.getByTestId("ts-partial-data"),"Output MPEG-TS 暂无观测");
        await page.getByRole("tab",{name:"实时监看"}).click();
      }
      if(mode==="bonding") {
        await textMatches(findings,"Bonding Path Degradation");
        await textMatches(findings,"Input Group Drops");
      }
      if(mode==="history-failure" || mode==="leg-failure") {
        const retained = await page.getByTestId("selected-bounds").innerText();
        await textMatches(findings,"Input RTT Elevated");
        await textMatches(findings,"Output Network Degradation");
        await page.getByRole("tab",{name:"实时监看"}).click();
        await page.clock.fastForward(60_500);
        await textMatches(page.getByTestId("transmission-charts").getByTestId("history-failed"),"上次成功数据");
        assert.equal(await page.getByTestId("selected-bounds").innerText(),retained);
        assert.equal(await findings.count(), 0);
      }
      await page.screenshot({path:join(out,mode+".png"),fullPage:true});
      if (mode==="history-failure" || mode==="leg-failure") {
        const retained = await page.getByTestId("selected-bounds").innerText();
        await page.getByRole("tab",{name:"Diagnostics"}).click();
        await textMatches(page.getByTestId("history-failed"),"上次成功数据");
        assert.equal(await page.getByTestId("selected-bounds").innerText(),retained);
        await textMatches(findings,"Input RTT Elevated");
        await textMatches(findings,"Output Network Degradation");
        assert.equal(await page.getByTestId("full-health").count(),0);
        await textMatches(page.getByTestId("relay-coverage")," – ");
        await page.screenshot({path:join(out,mode+"-diagnostics.png"),fullPage:true});
      }
      await page.close();
      console.log("Owner UX qualification passed:",mode);
    }
  } finally {await browser.close();}
}
run().catch(err=>{console.error(err);process.exitCode=1;}).finally(stop);
