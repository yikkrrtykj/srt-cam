const assert = require("node:assert/strict");
const { mkdir } = require("node:fs/promises");
const { spawn } = require("node:child_process");
const { once } = require("node:events");
const { join } = require("node:path");
const { setTimeout: sleep } = require("node:timers/promises");
const { chromium } = require(process.env.PLAYWRIGHT_PACKAGE);

const output = process.env.WORKBENCH_EVIDENCE;
const processes = [];

async function start(binary, port) {
  const origin = "http://127.0.0.1:" + port;
  const child = spawn(binary, ["--demo", "--listen", "127.0.0.1:" + port], { stdio: "inherit" });
  processes.push(child);
  for (let i = 0; i < 120; i++) {
    if (child.exitCode !== null) throw new Error("demo server exited " + child.exitCode);
    if (await fetch(origin + "/healthz").then((r) => r.ok).catch(() => false)) return origin;
    await sleep(250);
  }
  throw new Error("demo did not become ready");
}

function fixtureSample(leg, to, name, long) {
  const ts = to - 4;
  const sample = {
    ...leg.sample, ts, engine_version: "srt-engine/4.0.2", instance_id: "fixture-a",
    src_mbps: 10, dst_mbps: 10, src_connected: true, dst_connected: true,
    protocol_counters_version: 1, src_protocol_packets: 1000, dst_protocol_packets: 1000,
    src_lost: 4, src_retrans: 5, src_dropped: 0, src_belated: 0,
    dst_lost: 1, dst_retrans: 2, dst_dropped: 0,
    ingest_stats: { status: "ok" }, egress_stats: { status: "ok" },
    stats_status: "ok", stats_stale: false, has_native_stats: true, app_conservation_known: true,
    fault_code: "HEALTHY", fault_summary: "", fault_layer: "none",
    app_conservation_ok: true, app_rx_ok_pkts: long ? 1000 : 100, app_sent_pkts: long ? 1000 : 100,
    app_send_errs: 0, app_queue_drops: 0, app_reconnect_flush_pkts: 0, app_shutdown_drop_pkts: 0,
    app_queue_pending_pkts: 0, app_inflight_pkts: 0, queue_cap: 512, queue_depth: 0, queue_peak: 0,
    app_interval_accounting: { pending_delta_pkts: 0, pending_delta_bytes: 0, pkt_imbalance: 0, byte_imbalance: 0 },
    relay_interval_bounds: { from_ms: (ts - 2) * 1000, to_ms: ts * 1000, open_pkts: 0, close_pkts: 0, open_bytes: 0, close_bytes: 0 },
    queue_drop_classes: { waiting_pkts: 0, connected_pkts: 0, unknown_pkts: 0, waiting_bytes: 0, connected_bytes: 0, unknown_bytes: 0 },
    connection_changes: { source_success: 1, source_reconnect: 0, destination_success: 1, destination_reconnect: 0 },
    connection_totals: { source_success: 1, source_reconnect: 0, destination_success: 1, destination_reconnect: 0 },
    ingest_ts: undefined, egress_ts: undefined, ingest_bonding: undefined, egress_bonding: undefined,
  };
  if (name === "owner-waiting") {
    // Owner screenshot counts. The waiting classification here is a deliberate fixture input.
    Object.assign(sample, { app_rx_ok_pkts: 143075, app_sent_pkts: 138938, app_queue_drops: 3625, app_reconnect_flush_pkts: 512, queue_peak: 512 });
    sample.queue_drop_classes.waiting_pkts = 3625;
    sample.fault_code = "DOWNSTREAM_OFFLINE";
    sample.dst_connected = false;
    sample.dst_mbps = 0;
    sample.egress_stats.status = "unavailable";
  } else if (name === "connected-overflow") {
    Object.assign(sample, { app_sent_pkts: 89, app_queue_drops: 9, app_send_errs: 2, queue_peak: 512 });
    sample.queue_drop_classes.connected_pkts = 9;
  } else if (name === "opening-and-ending") {
    Object.assign(sample, { app_sent_pkts: 105, app_queue_pending_pkts: 5 });
    Object.assign(sample.relay_interval_bounds, { open_pkts: 10, close_pkts: 5, open_bytes: 13160, close_bytes: 6580 });
    Object.assign(sample.app_interval_accounting, { pending_delta_pkts: -5, pending_delta_bytes: -6580 });
    sample.connection_totals.source_success = 2;
    sample.connection_totals.source_reconnect = 1;
    sample.connection_changes.source_reconnect = 1;
  } else if (name === "legacy") {
    Object.assign(sample, { engine_version: "srt-engine/4.0.1", app_sent_pkts: 97, app_queue_drops: 3 });
    delete sample.queue_drop_classes;
    delete sample.relay_interval_bounds;
    delete sample.connection_totals;
    delete sample.connection_changes;
  } else if (name === "unsupported") {
    sample.engine_version = "srt-engine/4.0.0";
    sample.app_conservation_known = false;
    delete sample.relay_interval_bounds;
    delete sample.queue_drop_classes;
  } else if (name === "stale") {
    sample.stats_status = "stale";
    sample.stats_stale = true;
    sample.has_native_stats = false;
    sample.fault_code = "STATS_STALE";
    sample.fault_summary = "统计已过期";
  } else if (name === "idle") {
    Object.assign(sample, { src_connected: false, dst_connected: false, src_mbps: 0, dst_mbps: 0, app_rx_ok_pkts: 0, app_sent_pkts: 0, fault_code: "IDLE_EXPECTED_OFF" });
  } else if (name === "large") {
    sample.app_rx_ok_pkts = 1000000000000;
    sample.app_sent_pkts = 999999999999;
    sample.app_queue_drops = 1;
    sample.queue_drop_classes.unknown_pkts = 1;
  } else if (name === "restart") {
    delete sample.relay_interval_bounds;
    sample.instance_id = "fixture-restarted";
  } else if (name === "bonding") {
    sample.ingest_path_mbps = 20;
    sample.protocol_counters_version = 1;
    sample.src_protocol_packets = 100;
    sample.src_lost = 2;
    sample.ingest_stats = { status: "ok" };
    sample.ingest_bonding = {
      enabled: true, direction: "ingest", mode: "broadcast", valid: true,
      native_group: { supported: false }, path_total_mbps: 20, path_total_dropped: 2,
      members: [],
    };
  } else if (name === "mismatch") {
    sample.app_interval_accounting.pkt_imbalance = 1;
    sample.app_sent_pkts--;
  }
  if (process.env.SRT_V404_FIXTURES) {
    if (["idle", "source-listening", "connected-idle"].includes(name)) {
      Object.assign(sample, { src_lost: 0, src_retrans: 0, dst_lost: 0, dst_retrans: 0,
        src_mbps: 0, dst_mbps: 0, src_protocol_packets: 0, dst_protocol_packets: 0,
        app_rx_ok_pkts: 0, app_sent_pkts: 0, src_connected: name === "connected-idle", dst_connected: name === "connected-idle",
        fault_code: name === "idle" ? "IDLE_EXPECTED_OFF" : name === "source-listening" ? "UPSTREAM_OFFLINE" : "HEALTHY" });
      if (name === "source-listening") {
        sample.connection_totals.source_success = 0;
        sample.connection_totals.destination_success = 0;
      }
    }
    if (name === "owner-waiting") sample.connection_totals.destination_success = 0;
    if (name === "send-failure") { sample.app_send_errs = 3; sample.app_sent_pkts -= 3; }
    if (name === "input-drop" || name === "multiple") sample.src_dropped = 4;
    if (name === "output-drop" || name === "multiple") sample.dst_dropped = 9;
    if (name === "input-rtt") Object.assign(sample, {src_rtt_ms: 180, fault_code: "UPSTREAM_DEGRADED", fault_summary: "Input RTT changed with input bitrate."});
    if (name === "output-buffer") Object.assign(sample, {dst_buf_ms: 400, fault_code: "DOWNSTREAM_DEGRADED", fault_summary: "Output send buffer is growing."});
    if (name === "source-interrupt") Object.assign(sample, {src_connected: false, src_mbps: 0, fault_code: "UPSTREAM_OFFLINE"});
    if (name === "receiver-disconnect") Object.assign(sample, {dst_connected: false, dst_mbps: 0, fault_code: "DOWNSTREAM_OFFLINE"});
    const ts = cc => ({has_ts_lock: true, ts_packets: 900, cc_errors: cc, sync_errors: 0, tei_errors: 0, active_pids: 4});
    if (name === "input-ts") { sample.ingest_ts = ts(3); sample.egress_ts = ts(3); }
    if (name === "output-ts") { sample.ingest_ts = ts(0); sample.egress_ts = ts(3); }
    if (name === "bonding") {
      const member = (token, lost) => ({token, status: "connected", mbps: 10, rtt_ms: 80, rtt_valid: true, valid: true, lost, dropped: 0});
      const groupStats = {...sample.ingest_bonding, group_state: "degraded", direction: "ingest",
        native_group: {supported: true, valid: true, unique_mbps: 10, unique_pkts: 1000, unique_bytes: 1316000, group_drop_pkts: 0},
        members: [member(1, 0), member(2, 60)]};
      sample.ingest_bonding = groupStats;
      sample.egress_bonding = {...groupStats, direction: "egress", group_state: "connected"};
    }
  }
  const size = 1316;
  sample.app_rx_ok_bytes = sample.app_rx_ok_pkts * size;
  sample.app_sent_bytes = sample.app_sent_pkts * size;
  sample.app_queue_drop_bytes = sample.app_queue_drops * size;
  sample.app_send_err_bytes = sample.app_send_errs * size;
  sample.app_reconnect_flush_bytes = sample.app_reconnect_flush_pkts * size;
  if (sample.queue_drop_classes) {
    for (const kind of ["waiting", "connected", "unknown"]) {
      sample.queue_drop_classes[kind + "_bytes"] = sample.queue_drop_classes[kind + "_pkts"] * size;
    }
  }
  return sample;
}

function historyPoint(sample, name) {
  if (!name.startsWith("history-")) return sample;
  const leg = { single_samples: 4, comparable_samples: 4, group_samples: 0, group_drop_samples: 0,
    single_lost: 4, single_retrans: 5, single_dropped: 0, ts_observed_samples: 0 };
  const history = {
    samples: 4, native_samples: 4, app_conservation_samples: 4, latest_ts: sample.ts, fault_ts: sample.ts,
    ingest_evidence: { ...leg }, egress_evidence: { ...leg },
  };
  sample.timeline_bucket = history;
  if (name === "history-incomplete-accounting") {
    // All native samples are present, but only the latest has conservation evidence.
    history.app_conservation_samples = 1;
  } else if (name === "history-group") {
    const group = { enabled: true, mode: "broadcast", valid: true,
      native_group: { supported: true, valid: true, group_drop_pkts: 0 }, members: [],
      path_total_dropped: 1000, path_total_mbps: 20 };
    sample.ingest_bonding = { ...group, direction: "ingest" };
    sample.egress_bonding = { ...group, direction: "egress" };
    const evidence = { single_samples: 0, comparable_samples: 0, group_samples: 4,
      group_drop_samples: 4, group_drop_pkts: 25, ts_observed_samples: 0 };
    history.ingest_evidence = { ...evidence };
    history.egress_evidence = { ...evidence };
  } else if (name === "history-reconnect" || name === "history-invalid-counters") {
    const idle = name === "history-reconnect";
    Object.assign(sample, {
      src_protocol_packets: idle ? 37509 : 1000, src_packets: idle ? 37509 : 1000,
      src_bytes: idle ? 50920000 : 1316000, src_lost: idle ? 237 : 14, src_retrans: idle ? 307 : 2,
      dst_protocol_packets: 36560, dst_packets: 36560, dst_bytes: 49720000, dst_lost: 0, dst_retrans: 0,
    });
    Object.assign(history.ingest_evidence, { single_samples: 3, comparable_samples: 3, idle_samples: idle ? 1 : 0,
      single_lost: sample.src_lost, single_retrans: sample.src_retrans });
    Object.assign(history.egress_evidence, { single_samples: 3, comparable_samples: 3, idle_samples: 1,
      single_lost: 0, single_retrans: 0 });
  } else if (name === "history-mixed") {
    sample.protocol_counters_version = 0;
    Object.assign(history.ingest_evidence, {
      single_samples: 3, comparable_samples: 2, single_lost: 13, single_retrans: 17, single_dropped: 1,
      group_samples: 1, group_drop_samples: 1, group_drop_pkts: 7,
    });
  } else {
    sample.has_native_stats = false;
    sample.stats_status = "unavailable";
    history.native_samples = 2;
    history.app_conservation_samples = 2;
    sample.app_conservation_known = false;
    history.ingest_ts = { ts_packets: 200, cc_errors: name === "history-partial-error" ? 3 : 0 };
    Object.assign(history.ingest_evidence, {
      single_samples: 2, comparable_samples: 2, single_dropped: 2, ts_observed_samples: 2,
    });
    Object.assign(history.egress_evidence, {
      single_samples: 0, comparable_samples: 0, single_lost: null, single_retrans: null, single_dropped: null,
      group_samples: 2, group_drop_samples: 1, group_drop_pkts: 6,
    });
  }
  return sample;
}

async function routeFixture(page, ov, group, leg, name) {
  const to = Math.floor(Date.now() / 1000);
  const active = { ...group, ...(process.env.SRT_V404_FIXTURES ? { enabled: true, expected_active: name !== "idle" } : {}), legs: [{ ...leg, sample: fixtureSample(leg, to, name, false) }] };
  const live = { ...ov, groups: [active] };
  await page.route("**/api/v1/overview", (route) => route.fulfill({ json: live }));
  await page.route("**/api/v1/stream", (route) => route.fulfill({
    contentType: "text/event-stream", body: "retry: 60000\nevent: overview\ndata: " + JSON.stringify(live) + "\n\n",
  }));
  await page.route("**/api/v1/timeline/**", (route) => {
    const params = new URL(route.request().url()).searchParams;
    const from = Number(params.get("from"));
    const to = Number(params.get("to"));
    const sample = historyPoint(fixtureSample(leg, to, name, to - from > 600), name);
    return route.fulfill({ json: {
      event_name: ov.event_name, from_ts: from, to_ts: to, group: active, live_group: active,
      direction_label: active.direction_label, events: [],
      legs: [{ leg, node_name: leg.node_id, host: [], samples: [sample] }],
    } });
  });
}

async function workbench(page, origin) {
  await page.goto(origin);
  await page.getByTestId("monitor-toolbar").getByRole("button", { name: "工作台" }).click();
  await page.getByRole("tab", { name: "实时监看" }).click();
}

async function textMatches(locator, value) {
  await locator.filter({ hasText: value }).waitFor();
}

async function run() {
  await mkdir(output, { recursive: true });
  const origin = await start(process.env.SRT_CAMD, 18892);
  const baseline = await start(process.env.SRT_BASE_CAMD, 18893);
  const reviewed = await start(process.env.SRT_BEFORE_CAMD, 18894);
  const ov = await fetch(origin + "/api/v1/overview").then((r) => r.json());
  const group = ov.groups.find((g) => g.legs.length);
  assert.ok(group, "expected an available demo route");
  const leg = group.legs[0];
  const browser = await chromium.launch({ channel: "chrome", headless: true });
  try {
    const before = await browser.newPage({ viewport: { width: 1520, height: 960 } });
    await workbench(before, baseline);
    const old = before.getByText("应用层收发守恒闭环", { exact: true }).first();
    await old.scrollIntoViewIfNeeded();
    await before.screenshot({ path: join(output, "00-v401-before.png") });
    await before.close();
    const beforeHistory = await browser.newPage({ viewport: { width: 1520, height: 960 } });
    await routeFixture(beforeHistory, ov, group, leg, "history-group");
    await workbench(beforeHistory, reviewed);
    const beforeGroup = beforeHistory.getByTestId("network-ingress");
    await textMatches(beforeGroup.getByTestId("srt-drop-value"), /^0$/);
    await beforeGroup.screenshot({ path: join(output, "02-bonding-before.png") });
    await beforeHistory.close();
    const cases = [
      ["normal", "校验通过", true], ["idle", "校验通过", false], ["owner-waiting", "校验通过", true],
      ["connected-overflow", "校验通过", true], ["opening-and-ending", "校验通过", true],
      ["legacy", "区间数据不完整", false], ["unsupported", "当前引擎版本不支持", false],
      ["stale", "暂无有效数据", false], ["restart", "区间数据不完整", false],
      ["mismatch", "收发数据存在差异", false], ["large", "校验通过", true],
      ["bonding", "校验通过", true],
      ["history-group", "校验通过", true],
      ["history-mixed", "校验通过", true],
      ["history-partial-error", "区间数据不完整", false],
      ["history-partial-clean", "区间数据不完整", false],
    ];
    for (const [name, verdict, hasBar] of cases) {
      const narrow = name === "large";
      const viewport = narrow ? { width: 390, height: 860 } : { width: 1520, height: 960 };
      const page = await browser.newPage({ viewport });
      const errors = [];
      page.on("pageerror", (e) => errors.push(e.message));
      await routeFixture(page, ov, group, leg, name);
      await workbench(page, origin);
      const card = page.getByTestId("relay-disposition");
      await textMatches(card.getByTestId("relay-verdict"), verdict);
      assert.equal(await card.getByTestId("relay-bar").count(), hasBar ? 1 : 0);
      assert.ok(await card.evaluate((node) => node.scrollWidth <= node.clientWidth + 1), "card overflow " + name);
      if (name === "owner-waiting") {
        await textMatches(page.getByTestId("network-egress").getByTestId("srt-drop-value"), "N/A");
        await textMatches(card.getByTestId("relay-queue"), "当前队列（快照）· 0/512");
        await textMatches(card.getByTestId("relay-queue"), "队列峰值（启动以来）· 512");
        await textMatches(card.getByTestId("relay-received"), "143,075");
        await textMatches(card.getByTestId("relay-sent"), "97.11%");
        await textMatches(card.getByTestId("relay-waiting"), "3,625");
        await textMatches(card.getByTestId("relay-formula"), "143,075 = 138,938 + 3,625 + 512");
      }
      if (name === "opening-and-ending") {
        await textMatches(card.getByTestId("relay-formula"), "110 = 105 + 5");
        await card.getByText("高级详情", { exact: true }).click();
        await card.getByRole("button", { name: "显示字节数" }).click();
        await textMatches(card.getByTestId("relay-formula"), "144,760 = 138,180 + 6,580");
        await page.getByText("高级统计 · UDP、原生 SRT、Bonding 与 TS", { exact: true }).click();
        await page.getByText("· 启动以来 2 / 1", { exact: true }).waitFor();
      }
      if (name === "connected-overflow") {
        await textMatches(card.getByTestId("relay-connected"), "9");
        await textMatches(card.getByTestId("relay-failed"), "2");
      }
      if (name === "large") await textMatches(card.getByTestId("relay-unknown"), "<0.01%");
      if (name === "legacy") await textMatches(card.getByTestId("relay-unclassified"), "3");
      if (name === "bonding") {
        await textMatches(page.getByTestId("network-ingress").getByTestId("srt-drop-value"), "N/A");
        await page.getByText("高级统计 · UDP、原生 SRT、Bonding 与 TS", { exact: true }).click();
        await page.getByText(/物理路径合计 20\.00 Mb\/s/).first().waitFor();
      }
      if (name === "history-group") {
        for (const label of ["1小时", "24小时"]) {
          await page.getByRole("button", { name: label, exact: true }).click();
          await textMatches(card.getByTestId("relay-range"), "最近" + label);
          for (const side of ["ingress", "egress"]) {
            await textMatches(page.getByTestId("network-" + side).getByTestId("srt-drop-value"), "25");
          }
        }
        await page.getByTestId("network-ingress").screenshot({ path: join(output, "03-bonding-after.png") });
      }
      if (name === "history-mixed") {
        const network = page.getByTestId("network-ingress");
        await textMatches(network.locator("dl").first(), "13 (N/A)");
        await textMatches(network.getByTestId("srt-drop-value"), "普通 1 · 组级 7");
      }
      if (name.startsWith("history-partial-")) {
        const network = page.getByTestId("network-ingress");
        await textMatches(network.locator("dl").first(), "4 (N/A)");
        await textMatches(network.getByTestId("srt-drop-value"), "2");
        await textMatches(page.getByTestId("network-egress").getByTestId("srt-drop-value"), "6");
        const ts = page.getByTestId("ingress-ts");
        await textMatches(ts, name.endsWith("error") ? "检测到异常" : "已观测数据未见异常，部分时段缺少统计");
        if (name.endsWith("error")) await textMatches(ts, "连续性错误 3");
        await page.getByText("高级统计 · UDP、原生 SRT、Bonding 与 TS", { exact: true }).click();
        const advanced = page.getByTestId("advanced-ingress-ts");
        await textMatches(advanced, name.endsWith("error") ? "连续性错误 3" : "已观测数据未见异常，部分时段缺少统计");
        await network.screenshot({ path: join(output, name + "-network.png") });
      }
      if (name === "normal") {
        await textMatches(card.getByTestId("relay-coverage"), "所选范围仅部分覆盖");
        await textMatches(page.getByTestId("ingress-ts"), "暂无有效 TS 观测");
        await textMatches(page.getByTestId("network-ingress").locator("dl").first(), "0.40%");
        await textMatches(page.getByTestId("network-ingress").locator("dl").first(), "0.50%");
        await textMatches(page.getByTestId("network-egress").locator("dl").first(), "0.10%");
        await page.getByText("高级统计 · UDP、原生 SRT、Bonding 与 TS", { exact: true }).click();
        await page.getByText("· 启动以来 1 / 0", { exact: true }).first().waitFor();
        await page.getByText("高级统计 · UDP、原生 SRT、Bonding 与 TS", { exact: true }).click();
        await card.scrollIntoViewIfNeeded();
        await page.screenshot({ path: join(output, "01-v402-desktop.png") });
        await page.getByRole("button", { name: "1小时", exact: true }).click();
        await textMatches(card.getByTestId("relay-range"), "最近1小时");
        await textMatches(card.getByTestId("relay-received"), "1,000");
        await card.screenshot({ path: join(output, "history-hour.png") });
      }
      await card.screenshot({ path: join(output, name + ".png") });
      assert.deepEqual(errors, []);
      await page.close();
      console.log("Workbench browser fixture passed:", name);
    }
  } finally {
    await browser.close();
  }
}

async function stop() {
  await Promise.all(processes.map(async (child) => {
    if (child.exitCode === null && child.signalCode === null) {
      child.kill();
      await once(child, "exit");
    }
  }));
}
module.exports = {start, stop, workbench, routeFixture, textMatches};
if (require.main === module) run().catch((error) => {
  console.error(error);
  process.exitCode = 1;
}).finally(stop);
