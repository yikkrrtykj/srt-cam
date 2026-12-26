const assert = require("node:assert/strict");
const { mkdir, writeFile } = require("node:fs/promises");
const { join } = require("node:path");
const { chromium } = require(process.env.PLAYWRIGHT_PACKAGE);
const { start, stop, textMatches } = require("./workbench-qualification.cjs");

const output = process.env.WORKBENCH_EVIDENCE;
const viewport = { width: 1920, height: 1080 };

function fixture(overview, count, paired) {
  const template = overview.groups.find(group => group.legs.length > 0);
  assert.ok(template);
  const leg = template.legs[0];
  const makeLeg = (channel, role) => {
    const backup = role === "backup";
    const nodeId = backup ? "backup-vps" : "primary-vps";
    const channelId = `channel-${channel}`;
    return {
      ...leg, role, node_id: nodeId, node_name: backup ? "VPS-B" : "VPS-A", channel_id: channelId, node_online: true,
      sample: {
        ...leg.sample, node_id: nodeId, channel_id: channelId, instance_id: `${nodeId}/${channelId}`,
        has_native_stats: true, stats_status: "ok", stats_stale: false, fault_code: "HEALTHY", process_state: "running",
        src_connected: true, dst_connected: true, src_mbps: backup ? 9.12 : 9.15, dst_mbps: 8,
        src_rtt_ms: backup ? 211 : 197, dst_rtt_ms: paired ? 85 : 899,
        src_lost: backup ? 8 : 12, dst_lost: paired ? 0 : 500, src_dropped: 0, dst_dropped: 0,
        protocol_counters_version: 1, src_protocol_packets: backup ? 9992 : 9988, dst_protocol_packets: 10000,
        ingest_stats: { status: "ok" }, egress_stats: { status: "ok" },
        ingest_bonding: undefined, egress_bonding: undefined, encrypted: false,
        video_resolution: "1920x1080", video_codec: "H.264", video_fps: 60,
        audio_tracks: 1, audio_codec: "aac", audio_channels: "stereo", audio_sample_rate: 48000,
        app_send_errs: 0, app_queue_drops: 0, app_sent_pkts: 1240, queue_drop_classes: undefined,
      },
    };
  };
  const groups = Array.from({ length: count }, (_, index) => {
    const channel = index + 1;
    const primary = makeLeg(channel, paired ? "primary" : "single");
    const backup = makeLeg(channel, "backup");
    if (paired && index === 1) Object.assign(backup.sample, { src_rtt_ms: 311, app_send_errs: 1 });
    if (paired && index === 2) {
      primary.node_online = false;
      primary.sample.fault_code = "NODE_UNREACHABLE";
    }
    return {
      ...template, id: `signal-${channel}`, name: `Signal ${channel}`,
      redundancy_type: paired ? "dual_hardware" : "single", enabled: true, expected_active: true,
      severity: "HEALTHY", legs: paired ? [backup, primary] : [primary],
    };
  });
  return { ...overview, groups, high_rtt_ms: 250 };
}

async function openWall(browser, origin, overview, size = viewport, clock = false) {
  const page = await browser.newPage({ viewport: size });
  if (clock) await page.clock.install();
  const requests = [];
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  page.on("request", request => {
    const path = new URL(request.url()).pathname;
    if (path.startsWith("/api/")) requests.push([request.method(), path]);
  });
  await page.route("**/api/v1/overview", route => route.fulfill({ json: overview }));
  await page.route("**/api/v1/stream", route => route.fulfill({
    contentType: "text/event-stream",
    body: `retry: 60000\nevent: overview\ndata: ${JSON.stringify(overview)}\n\n`,
  }));
  await page.route("**/api/v1/channels/**/thumbnail?*", route => {
    const backup = route.request().url().includes("/backup-vps/");
    return route.fulfill({
      contentType: "image/svg+xml",
      body: `<svg xmlns="http://www.w3.org/2000/svg" width="640" height="360">
        <rect width="640" height="360" fill="${backup ? "#273a53" : "#243930"}"/>
        <text x="320" y="188" text-anchor="middle" font-family="sans-serif" font-size="28" fill="#dce8ee">
          ${backup ? "Backup" : "Primary"} · 16:9
        </text>
      </svg>`,
    });
  });
  await page.goto(origin);
  // The initial HTML can render the demo channels before the mocked SSE
  // overview arrives. Even a matching tile count can be the wrong snapshot.
  const tiles = page.getByTestId("wall-tile");
  await tiles.getByText(overview.groups[0].name, { exact: true }).waitFor();
  assert.equal(await tiles.count(), overview.groups.length);
  return { page, requests, errors };
}

async function geometry(page) {
  return page.getByTestId("wall-tile").evaluateAll(tiles => tiles.map(tile => {
    const strip = tile.querySelector('[data-testid="wall-telemetry-strip"]');
    const rect = tile.getBoundingClientRect();
    const preview = tile.firstElementChild.getBoundingClientRect();
    return { width: rect.width, height: rect.height, x: rect.x, y: rect.y,
      preview: preview.height, stats: strip.getBoundingClientRect().height,
      clippedMetrics: Array.from(strip.querySelectorAll("td"))
        .filter(cell => cell.scrollWidth > cell.clientWidth + 1)
        .map(cell => cell.textContent) };
  }));
}

async function fullScreen(page, count) {
  await page.getByTestId("monitor-toolbar").getByRole("button", { name: "切换全屏监看" }).click();
  await page.getByTestId("tv-wall-exit-pill").waitFor();
  assert.equal(await page.getByTestId("wall-tile").count(), count);
  return geometry(page);
}

// Match the simultaneous samples in TestLiveRouteSimultaneousObservations.
// The backup shares a Channel ID with the primary. Only one node has the fault.
async function checkDiagnosticConsistency(browser, origin, overview) {
  const cases = [
    { name: "relay-output", fault: "APP_EGRESS_ERROR", sample: { app_send_errs: 2, dst_retrans: 67 },
      codes: ["relay_io", "output_quality"], tag: "转·出", evidence: ["转发发送失败 2", "出站重传 67 包"],
      findings: ["Application I/O Error", "Output Network Degradation"] },
    { name: "both-retransmit", fault: "UPSTREAM_DEGRADED", sample: { src_retrans: 41, dst_retrans: 73 },
      codes: ["input_quality", "output_quality"], tag: "入·出", evidence: ["入站重传 41 包", "出站重传 73 包"],
      findings: ["Input Network Degradation", "Output Network Degradation"] },
    { name: "udp-input", fault: "CLOUD_UDP_BUF_DROP", sample: { buf_capped: true, src_retrans: 54 },
      codes: ["relay_udp", "input_quality"], tag: "入·转", evidence: ["入站重传 54 包", "转发UDP 缓冲异常"],
      findings: ["VPS UDP Errors", "Input Network Degradation"] },
    { name: "latency-output", fault: "UPSTREAM_DEGRADED", sample: { src_tsbpd_ms: 120, dst_retrans: 62 },
      codes: ["input_latency_risk", "output_quality"], tag: "入·出", evidence: ["入站时延余量风险", "出站重传 62 包"],
      findings: ["Input Latency Margin Risk", "Output Network Degradation"] },
    { name: "stale", fault: "STATS_STALE", sample: { stats_stale: true, app_send_errs: 2, dst_retrans: 67 },
      codes: ["relay_io", "output_quality"], tag: "?", evidence: ["遥测过期"], hidden: /重传|发送失败/ },
    { name: "legacy", fault: "DOWNSTREAM_DEGRADED", sample: { dst_retrans: 67 },
      tag: "OUT", evidence: ["出站链路波动"] },
    { name: "other-direction-unknown", fault: "NO_NATIVE_STATS",
      sample: { ingest_stats: { status: "invalid" }, src_retrans: 41, dst_retrans: 73 },
      codes: ["input_unavailable", "output_quality"], tag: "OUT", evidence: ["入站遥测未知", "出站重传 73 包"],
      status: "备路异常", hidden: /重传 41/ },
    { name: "old-span", fault: "HEALTHY", sample: { dst_retrans: 1 }, codes: ["output_quality"],
      tag: "", evidence: ["出站9.00 Mb/s"], hidden: /重传|波动/ },
    { name: "legacy-interrupted", fault: "DOWNSTREAM_OFFLINE", sample: { dst_connected: false, dst_mbps: 0, connection_totals: { destination_success: 1 } },
      tag: "OUT", evidence: ["出站连接中断"], hidden: /待拉流/ },
    { name: "waiting", fault: "DOWNSTREAM_OFFLINE", sample: { dst_connected: false, dst_mbps: 0, connection_totals: { destination_success: 0 } },
      codes: ["output_waiting"], tag: "OUT", evidence: ["出站待拉流"], status: "备路待拉流", hidden: /中断/ },
    { name: "interrupted", fault: "DOWNSTREAM_OFFLINE", sample: { dst_connected: false, dst_mbps: 0, connection_totals: { destination_success: 1 } },
      codes: ["output_interruption"], tag: "OUT", evidence: ["出站连接中断"], status: "备路异常", hidden: /待拉流/ },
    { name: "input-waiting", fault: "UPSTREAM_OFFLINE", sample: { src_connected: false, src_mbps: 0 },
      codes: ["input_waiting"], tag: "IN", evidence: ["入站等待推流"], status: "备路待推流", hidden: /中断/ },
    { name: "input-interrupted", fault: "UPSTREAM_OFFLINE", sample: { src_connected: false, src_mbps: 0 },
      codes: ["input_interruption"], tag: "IN", evidence: ["入站连接中断"], status: "备路异常", hidden: /等待推流/ },
    { name: "connected-idle", fault: "DOWNSTREAM_OFFLINE", sample: { dst_mbps: 0 },
      codes: ["output_idle"], tag: "OUT", evidence: ["出站已连接无流量"], hidden: /待拉流|中断/ },
    { name: "planned", fault: "STREAM_STOPPED", sample: { app_send_errs: 1 },
      codes: ["planned_stop"], tag: "", evidence: ["已停止"], hidden: /中断|发送失败/ },
    { name: "standby", fault: "IDLE_EXPECTED_OFF", sample: {},
      tag: "", evidence: ["待机"], hidden: /中断|待拉流/, status: "待机" },
    { name: "standby-relay", fault: "IDLE_EXPECTED_OFF", sample: { app_send_errs: 2 },
      codes: ["relay_io"], tag: "转发", evidence: ["转发发送失败 2"], hidden: /中断/, status: "备路异常" },
    { name: "bonding", fault: "PATH_MEMBER_DEGRADED", sample: {
      ingest_bonding: { enabled: true, valid: true, group_state: "degraded", members: [], native_group: { supported: false } },
      src_rtt_ms: 900 },
      codes: ["input_path"], tag: "IN", evidence: ["入站成员路径异常"], hidden: /RTT 900/ },
    { name: "wrong-node", fault: "HEALTHY", sample: { node_id: "primary-vps", src_rtt_ms: 911, dst_retrans: 67 },
      codes: ["output_quality"], tag: "?", evidence: ["遥测未知"], hidden: /重传|911/ },
  ];
  const report = [];
  for (const test of cases) {
    const data = fixture(overview, 1, true);
    const group = data.groups[0];
    const [backup, primary] = group.legs;
    const ts = Math.floor(Date.now() / 1000);
    for (const { sample } of group.legs) Object.assign(sample, {
      ts, src_lost: 0, dst_lost: 0, src_retrans: 0, dst_retrans: 0, src_mbps: 9, dst_mbps: 9,
      src_rtt_ms: 50, dst_rtt_ms: 60, src_tsbpd_ms: 0, fault_summary: "", diagnostic_observations: undefined,
    });
    const role = test.name === "both-retransmit" ? "primary" : "backup";
    const other = role === "primary" ? "backup" : "primary";
    if (test.fault === "IDLE_EXPECTED_OFF") {
      Object.assign(group, { expected_active: false, severity: "IDLE" });
      for (const { sample } of group.legs) Object.assign(sample, {
        fault_code: test.fault, src_connected: false, dst_connected: false, src_mbps: 0, dst_mbps: 0, app_sent_pkts: 0,
      });
    }
    Object.assign((role === "primary" ? primary : backup).sample, test.sample, { fault_code: test.fault,
      diagnostic_observations: test.codes && Object.fromEntries(test.codes.map(code =>
        [code, { first_ts: test.name === "old-span" ? ts - 60 : ts, last_ts: ts }])),
    });
    if (test.name === "planned") group.enabled = false;
    const { page, requests, errors } = await openWall(browser, origin, data);
    const tile = page.getByTestId("wall-tile");
    const row = tile.locator('[data-route="' + role + '"]');
    const marker = row.getByTestId("wall-route-issue");
    const tag = (await marker.allTextContents()).join("");
    assert.equal(tag, test.tag, test.name);
    const status = await tile.getByTestId("wall-group-status").textContent();
    if (test.status) assert.equal(status, test.status);
    const tone = await row.getAttribute("data-tone");
    if (test.name.endsWith("waiting")) assert.equal(tone, "warn");
    if (test.name.endsWith("interrupted")) assert.equal(tone, "crit");
    if (test.name === "standby-relay") {
      await page.getByTestId("monitor-toolbar").getByRole("button", { name: "异常" }).click();
      assert.equal(await tile.count(), 1);
    }
    assert.equal(await tile.locator('[data-route="' + other + '"]').getByTestId("wall-route-issue").count(), 0);
    assert.equal(requests.filter(([, path]) => path.startsWith("/api/v1/timeline/")).length, 0);
    if (test.findings) {
      await textMatches(tile.getByTestId("wall-group-status"), role === "primary" ? "主路异常" : "备路异常");
      assert.equal(await row.locator('[data-metric="loss"]').textContent(), "0.00%");
      await row.screenshot({ path: join(output, "v405-wall-" + test.name + ".png") });
    }
    await page.route("**/api/v1/timeline/**", route => route.fulfill({ json: {
      group, live_group: group, from_ts: ts - 300, to_ts: ts, events: [],
      legs: group.legs.map(leg => ({ leg, samples: [], host: [] })),
    } }));
    await Promise.all([
      page.waitForRequest(request => request.url().includes("/api/v1/timeline/")),
      tile.getByRole("button", { name: "详情" }).click(),
    ]);
    const routes = page.getByTestId("live-routes");
    const current = routes.locator('[data-role="' + role + '"]');
    const cells = await current.evaluate(el => Array.from(el.children, child => child.textContent));
    for (const text of test.evidence) assert.ok(cells.some(cell => cell.includes(text)), test.name + ": " + cells);
    if (test.hidden) assert.doesNotMatch(cells.join(" "), test.hidden);
    if (test.name === "wrong-node") {
      await current.click();
      const rtt = page.getByTestId("network-ingress").locator("dl").first().locator("div").filter({ hasText: "RTT" });
      assert.equal(await rtt.locator("dd").innerText(), "N/A");
    }
    assert.doesNotMatch(await routes.locator('[data-role="' + other + '"]').innerText(), /重传|发送失败|余量风险|UDP 缓冲/);
    if (test.findings) {
      await routes.screenshot({ path: join(output, "v405-live-" + test.name + ".png") });
      await current.click();
      await page.getByRole("tab", { name: "Diagnostics" }).click();
      const findings = page.getByTestId("fault-diagnostics").locator("p").filter({ hasText: "Current ·" });
      for (const name of test.findings) await textMatches(findings, name);
    }
    const sse = requests.filter(([, path]) => path === "/api/v1/stream").length;
    const timeline = requests.filter(([, path]) => path.startsWith("/api/v1/timeline/")).length;
    assert.equal(sse, 1);
    assert.equal(timeline, 1);
    assert.deepEqual(errors, []);
    report.push({ name: test.name, role, tag, status, tone, cells, sse, timeline });
    await page.close();
  }
  await writeFile(join(output, "diagnostic-consistency.json"), JSON.stringify(report, null, 2));
  console.log("Live diagnostic consistency passed:", report.length);
}

async function run() {
  await mkdir(output, { recursive: true });
  const origin = await start(process.env.SRT_CAMD, 18896);
  const baseline = await start(process.env.SRT_V404_CAMD, 18897);
  const overview = await fetch(origin + "/api/v1/overview").then(response => response.json());
  const browser = await chromium.launch({ channel: "chrome", headless: true });
  const evidence = [];
  try {
    await checkDiagnosticConsistency(browser, origin, overview);
    for (const count of [1, 3, 6, 9, 10, 16]) {
      const paired = count > 1;
      const data = fixture(overview, count, paired);
      const before = await openWall(browser, baseline, data);
      const after = await openWall(browser, origin, data);
      const a = await geometry(before.page);
      const b = await geometry(after.page);
      for (const [index, layout] of b.entries()) {
        assert.ok(Math.abs(layout.width - a[index].width) <= 1, "tile width changed");
        assert.ok(layout.preview >= a[index].preview - 30, "preview shrank by more than one stats row");
        assert.ok(layout.preview > 80, "preview was compressed out of the wall");
        const delta = layout.stats - a[index].stats;
        if (paired) {
          assert.ok(delta >= 25 && delta <= 30, "unexpected paired strip increase: " + delta);
          assert.deepEqual(layout.clippedMetrics, []);
        }
        else {
          // Flex viewport fill reclaims 8px left by V4.0.4's calc(100vh-48px) under a 40px (3rem@13px) header,
          // shifting vertical centering by +4px while keeping all single-tile dimensions identical.
          const { y: ay, ...aDim } = a[index];
          const { y: by, ...bDim } = layout;
          assert.deepEqual(bDim, aDim);
          assert.ok(Math.abs(by - ay) <= 5, `unexpected single-tile vertical shift: ${by} vs ${ay}`);
        }
      }
      assert.equal(await after.page.getByTestId("wall-route").count(), paired ? count * 2 : 0);
      assert.equal(await after.page.getByTestId("wall-preview").count(), count);
      if (!paired) {
        for (const view of [before, after]) {
          await textMatches(view.page.getByTestId("wall-telemetry-strip"), "Output 500 (5.00%)");
        }
        await textMatches(after.page.getByTestId("wall-group-status"), "线路异常");
      }
      assert.ok(after.requests.every(([, path]) => !path.startsWith("/api/v1/timeline/")));
      assert.ok(b.every(tile => tile.y + tile.height <= viewport.height + 1), "tile clipped at viewport edge");
      await after.page.getByTestId("wall-tile").first().getByRole("img").waitFor();
      await before.page.getByTestId("wall-tile").first().getByRole("img").waitFor();
      await before.page.screenshot({ path: join(output, `v404-${count}-1920.png`) });
      await after.page.screenshot({ path: join(output, `v405-${count}-1920.png`) });

      if (count === 3) {
        const tile = after.page.getByTestId("wall-tile").first();
        const route = role => tile.locator(`[data-route="${role}"]`);
        assert.equal(await tile.getByTestId("wall-route").first().getAttribute("data-node"), "primary-vps");
        await textMatches(route("primary"), "0.12%");
        await textMatches(route("backup"), "0.08%");
        await textMatches(route("primary"), "1080p60");
        await textMatches(route("backup"), "AAC 2CH");
        await textMatches(route("backup"), "211 ms");
        await textMatches(route("primary"), "9.15 Mb/s");
        await textMatches(route("backup"), "9.12 Mb/s");
        assert.equal(await route("backup").getAttribute("data-channel"), "channel-1");
        assert.equal(await tile.getByTestId("wall-preview").getAttribute("data-node"), "primary-vps");
        const preview = tile.getByRole("combobox");
        await Promise.all([
          after.page.waitForRequest(request => request.url().includes("/backup-vps/channel-1/thumbnail")),
          preview.selectOption("backup"),
        ]);
        assert.equal(await tile.getByTestId("wall-preview").getAttribute("data-node"), "backup-vps");
        await tile.getByRole("img").waitFor();
        await tile.screenshot({ path: join(output, "v405-manual-backup-preview.png") });
        assert.equal(await tile.getByRole("img").evaluate(img => getComputedStyle(img).objectFit), "contain");
        await preview.selectOption("primary");
        assert.equal(await tile.getByTestId("wall-preview").getAttribute("data-node"), "primary-vps");
        await preview.selectOption("auto");
        assert.equal(await tile.getByTestId("wall-preview").getAttribute("data-node"), "primary-vps");
        const abnormal = after.page.getByTestId("wall-tile").nth(1);
        await textMatches(abnormal.getByTestId("wall-group-status"), "备路异常");
        assert.equal(await abnormal.locator('[data-route="backup"]').getAttribute("data-tone"), "crit");
        assert.equal(await abnormal.locator('[data-route="primary"]').getAttribute("data-tone"), "ok");
        assert.equal(await abnormal.locator('[data-route="backup"] [data-metric="rtt"]').getAttribute("data-tone"), "warn");
        assert.equal(await abnormal.locator('[data-route="primary"] [data-metric="rtt"]').getAttribute("data-tone"), "active");
        assert.match(await abnormal.getByTestId("wall-route-issue").getAttribute("aria-label"), /转发 发送失败 1/);
        const unknown = after.page.getByTestId("wall-tile").nth(2);
        await textMatches(unknown, "遥测未知");
        assert.deepEqual(await unknown.locator('[data-route="primary"] td').allTextContents(), Array(5).fill("N/A"));
        assert.equal(await unknown.getByTestId("wall-preview").getAttribute("data-node"), "backup-vps");
        await unknown.screenshot({ path: join(output, "v405-offline-primary-auto-backup.png") });
        await abnormal.screenshot({ path: join(output, "v405-backup-issue.png") });
        assert.ok(after.requests.every(([method]) => method === "GET"), "preview switch sent a write request");
        assert.equal(after.requests.filter(([, path]) => path === "/api/v1/stream").length, 1);
      }

      const beforeFullScreen = await fullScreen(before.page, count);
      const afterFullScreen = await fullScreen(after.page, count);
      assert.ok(afterFullScreen.every((tile, i) => tile.y + tile.height <= viewport.height + 1 &&
        tile.preview >= beforeFullScreen[i].preview - 30 && tile.clippedMetrics.length === 0));
      evidence.push({ count, before: a[0], after: b[0],
        beforeFullScreen: beforeFullScreen[0], afterFullScreen: afterFullScreen[0] });
      await before.page.screenshot({ path: join(output, `v404-${count}-fullscreen.png`) });
      await after.page.screenshot({ path: join(output, `v405-${count}-fullscreen.png`) });
      assert.deepEqual([...before.errors, ...after.errors], []);
      await before.page.close();
      await after.page.close();
      console.log("Multiviewer Chromium layout passed:", count);
    }
    for (const [changes, expected] of [
      [{ dst_lost: 500 }, "Output 500 (5.00%)"],
      [{ dst_lost: 0, dst_dropped: 7 }, "Output 7 (0.07%)"],
      [{ dst_lost: 3 }, "Output 3 (0.03%)"],
      [{ src_lost: 12, src_protocol_packets: 9988, dst_lost: 3 }, "Input 12 (0.12%)"],
      [{ dst_lost: 0, dst_protocol_packets: undefined }, "N/A"],
      [{ dst_lost: 3, dst_protocol_packets: undefined }, "Output 3 (N/A)"],
      [{ dst_lost: 3, stats_stale: true }, "N/A"],
      [{ dst_lost: 3, ingest_stats: { status: "invalid" } }, "Output 3 (0.03%)"],
      [{ dst_lost: 500, fault_code: "NO_NATIVE_STATS", ingest_stats: { status: "unavailable" } }, "Output 500 (5.00%)"],
      [{ dst_lost: 500, fault_code: "NO_NATIVE_STATS", process_state: "unknown" }, "N/A"],
      [{ dst_lost: 0, dst_dropped: 7, fault_code: "NO_NATIVE_STATS", ingest_stats: { status: "stale" } }, "Output 7 (0.07%)"],
      [{ dst_lost: 0 }, "0 (0.00%)"],
    ]) {
      const single = fixture(overview, 1, false);
      Object.assign(single.groups[0].legs[0].sample, { src_lost: 0, src_protocol_packets: 10000, dst_rtt_ms: 60 }, changes);
      const { page } = await openWall(browser, origin, single);
      const cell = page.getByTestId("wall-telemetry-strip").locator("> div").nth(3);
      assert.equal(await cell.locator("> div").last().textContent(), expected);
      await page.close();
    }

    const mixed = fixture(overview, 6, true);
    const backups = mixed.groups.map(group => group.legs[0]);
    Object.assign(backups[0], { node_online: false });
    Object.assign(backups[1].sample, { src_rtt_ms: 311, app_send_errs: 0 });
    Object.assign(backups[2].sample, { src_protocol_packets: undefined });
    Object.assign(backups[3].sample, { ingest_stats: { status: "invalid" } });
    Object.assign(backups[4].sample, { src_lost: 0, dst_dropped: 7 });
    Object.assign(mixed.groups[4].legs[1].sample, { fault_code: "UPSTREAM_OFFLINE", fault_summary: "Primary source stopped",
      src_connected: false, src_mbps: 0 });
    mixed.groups[5].redundancy_type = "single";
    mixed.groups[5].legs = [mixed.groups[5].legs[1]];
    const extra = await openWall(browser, origin, mixed, { width: 1600, height: 900 });
    const tiles = extra.page.getByTestId("wall-tile");
    const metric = (index, name) => tiles.nth(index).locator(`[data-route="backup"] [data-metric="${name}"]`);
    await textMatches(tiles.nth(0).getByTestId("wall-group-status"), "备路遥测未知");
    await tiles.nth(0).screenshot({ path: join(output, "v405-offline-backup.png") });
    await textMatches(tiles.nth(1).getByTestId("wall-group-status"), "备路异常");
    assert.equal(await tiles.nth(2).getByTestId("wall-preview").getAttribute("data-node"), "backup-vps");
    assert.equal(await metric(2, "loss").textContent(), "N/A");
    await textMatches(tiles.nth(2).locator('[data-route="backup"]').getByTestId("wall-route-issue"), "IN");
    assert.deepEqual(await tiles.nth(3).locator('[data-route="backup"] td').allTextContents(), Array(5).fill("N/A"));
    assert.equal(await metric(4, "loss").textContent(), "0.00%");
    assert.equal(await tiles.nth(4).locator('[data-route="backup"]').getByTestId("wall-route-issue").getAttribute("aria-label"), "出站 弃包 7");
    await textMatches(tiles.nth(4).getByTestId("wall-group-status"), "主备异常");
    await tiles.nth(4).screenshot({ path: join(output, "v405-both-routes-abnormal.png") });
    assert.equal(await tiles.nth(5).getByTestId("wall-route").count(), 0);
    assert.deepEqual(await geometry(extra.page).then(layout => layout.flatMap(tile => tile.clippedMetrics)), []);
    await extra.page.getByTestId("monitor-toolbar").getByRole("button", { name: "异常" }).click();
    assert.equal(await tiles.filter({ hasText: "Signal 2" }).count(), 1);
    await extra.page.close();

    // Even below the server's alert threshold, a non-zero Output reading must
    // be discoverable without changing the independent Input percentage.
    const isolated = fixture(overview, 1, true);
    const [remote, local] = isolated.groups[0].legs;
    Object.assign(remote.sample, { src_lost: 0, dst_lost: 3 });
    const low = await openWall(browser, origin, isolated);
    await textMatches(low.page.getByTestId("wall-group-status"), "备路异常");
    await textMatches(low.page.getByTestId("wall-route-issue"), "OUT");
    await textMatches(low.page.locator('[data-route="backup"] [data-metric="loss"]'), "0.00%");
    await low.page.close();
    Object.assign(remote.sample, { fault_code: "NO_NATIVE_STATS", ingest_stats: { status: "unavailable" }, dst_dropped: 7 });
    Object.assign(local.sample, { fault_code: "APP_EGRESS_ERROR", app_rx_errors: 2, app_connect_errors: 3 });
    const partial = await openWall(browser, origin, isolated);
    await partial.page.getByTestId("wall-tile").getByRole("button", { name: "详情" }).click();
    const partialRows = partial.page.getByTestId("live-routes");
    await textMatches(partialRows.locator('[data-role="backup"]'), "遥测未知");
    await textMatches(partialRows.locator('[data-role="backup"]'), "弃包 7");
    await textMatches(partialRows.locator('[data-role="primary"]'), "接收失败 2");
    await textMatches(partialRows.locator('[data-role="primary"]'), "出站连接失败 3");
    await partial.page.close();
    Object.assign(local.sample, { fault_code: "HEALTHY", app_rx_errors: 0, app_connect_errors: 0 });
    Object.assign(remote.sample, { stats_stale: true, dst_lost: 500, app_send_errs: 99 });
    Object.assign(local.sample, { src_dropped: 12, app_queue_drops: 7, queue_drop_classes: { waiting_pkts: 7 } });
    const stale = await openWall(browser, origin, isolated, { width: 390, height: 844 });
    await stale.page.getByTestId("wall-tile").getByRole("button", { name: "详情" }).click();
    const strips = stale.page.getByTestId("live-routes");
    await textMatches(strips.locator('[data-role="backup"]'), "遥测过期");
    await textMatches(strips.locator('[data-role="primary"]'), "弃包 12");
    await textMatches(strips.locator('[data-role="primary"]'), "待拉流丢弃 7");
    assert.doesNotMatch(await strips.innerText(), /发送失败 99|检测丢失 500/);
    assert.ok(await strips.evaluate(el => el.scrollWidth <= el.clientWidth + 1));
    await strips.screenshot({ path: join(output, "v405-live-stale-mobile.png") });
    await stale.page.close();

    const live = fixture(overview, 3, true);
    const [backupLeg, primaryLeg] = live.groups[0].legs;
    Object.assign(backupLeg.sample, { src_lost: 0, dst_lost: 3, app_send_errs: 1 });
    Object.assign(primaryLeg.sample, { src_lost: 0, dst_lost: 500, dst_rtt_ms: 899 });
    const comparison = await openWall(browser, origin, live, viewport, true);
    const first = comparison.page.getByTestId("wall-tile").first();
    await textMatches(first.getByTestId("wall-group-status"), "主备异常");
    await textMatches(first.locator('[data-route="primary"] [data-metric="loss"]'), "0.00%");
    await textMatches(first.locator('[data-route="primary"]').getByTestId("wall-route-issue"), "OUT");
    await first.screenshot({ path: join(output, "v405-output-warning.png") });
    let historyRequests = 0;
    const dayRequests = [];
    let omitBackup = false;
    const comparisonGroup = fixture(overview, 3, true).groups[0];
    for (const leg of comparisonGroup.legs) Object.assign(leg.sample, { dst_lost: 500, dst_rtt_ms: 899 });
    await comparison.page.route("**/api/v1/timeline/**", route => {
      historyRequests++;
      const q = new URL(route.request().url()).searchParams;
      const from = Number(q.get("from")), to = Number(q.get("to"));
      if (to - from === 86400) dayRequests.push(Object.fromEntries(q));
      const retry = q.has("retry_node");
      const legs = comparisonGroup.legs.filter(leg => !retry ||
        (leg.node_id === q.get("retry_node") && leg.channel_id === q.get("retry_channel")));
      return route.fulfill({json: { event_name: "Compare fixture", group: comparisonGroup, live_group: comparisonGroup,
        from_ts: from, to_ts: to, events: [], high_rtt_ms: 250, direction_label: comparisonGroup.direction_label,
        legs: legs.map(leg => ({
          leg, node_name: leg.node_name, sample_interval_sec: 2, host: [],
          samples: !retry && omitBackup && leg.role === "backup" ? [] :
            Array.from({length: 100}, (_, i) => ({ ...leg.sample, ts: to - 198 + 2 * i })),
          ...(!retry && omitBackup && leg.role === "backup"
            ? {error: "isolated peer timeout", retryable: to - from === 86400} : {}),
        })),
      }});
    });
    await first.getByRole("button", { name: "详情" }).click();
    const routes = comparison.page.getByTestId("live-routes");
    const livePrimary = routes.locator('[data-role="primary"]');
    const liveBackup = routes.locator('[data-role="backup"]');
    await textMatches(livePrimary, "检测丢失 500 包 (5.00%)");
    await textMatches(livePrimary, "RTT 899 ms");
    await textMatches(liveBackup, "发送失败 1");
    await textMatches(liveBackup, "检测丢失 3 包 (0.03%)");
    await livePrimary.click();
    assert.equal(await livePrimary.getAttribute("aria-pressed"), "true");
    await textMatches(comparison.page.getByTestId("network-ingress"), "197.0 ms");
    await comparison.page.getByTestId("transmission-charts").locator("canvas").first().waitFor();
    const assertCompact = async () => {
      assert.equal(await comparison.page.getByTestId("fault-diagnostics").count(), 0);
      assert.equal(await comparison.page.getByText("Fault Diagnostics", { exact: true }).count(), 0);
      assert.equal(await comparison.page.getByTestId("broadcast-statistics").locator("details, summary").count(), 0);
    };
    await assertCompact();
    const chartHeader = comparison.page.getByTestId("transmission-charts");
    const bounds = await chartHeader.getByTestId("selected-bounds").innerText();
    const liveMetricIds = ["network-ingress", "network-egress", "relay-disposition"];
    const metricIds = [...liveMetricIds,"mpeg-ts"];
    assert.equal(await comparison.page.getByTestId("mpeg-ts").count(), 0);
    const directionSwitch = chartHeader.getByTestId("chart-direction-switch");
    await directionSwitch.getByRole("button", {name:/出站 Output/}).click();
    await chartHeader.getByRole("button", { name: "Send Buffer" }).waitFor();
    await comparison.page.screenshot({path:join(output,"v405-live-output.png")});
    await directionSwitch.getByRole("button", {name:/入站 Input/}).click();
    await chartHeader.getByRole("button", { name: "Receive Buffer" }).waitFor();
    assert.equal(historyRequests,1,"chart direction must reuse loaded history");
    const liveGeometry = await comparison.page.evaluate(ids => {
      const rect = id => document.querySelector('[data-testid="' + id + '"]').getBoundingClientRect();
      const charts = rect("transmission-charts");
      return Object.fromEntries(ids.map(id => {
        const box = rect(id);
        return [id, { gap: box.top - charts.bottom, bottom: box.bottom }];
      }));
    }, liveMetricIds);
    for (const [id, box] of Object.entries(liveGeometry)) {
      assert.ok(box.gap >= 0 && box.gap <= 12 && box.bottom <= viewport.height, id + " " + JSON.stringify(box));
    }
    await writeFile(join(output, "live-layout.json"), JSON.stringify(liveGeometry, null, 2));
    await routes.screenshot({ path: join(output, "v405-live-detail.png") });
    await comparison.page.screenshot({ path: join(output, "v405-live-routes.png") });
    const diagnostics = comparison.page.getByTestId("technical-diagnostics");
    await comparison.page.getByRole("tab", { name: "Diagnostics" }).click();
    await textMatches(diagnostics.getByTestId("fault-diagnostics"), "Lost Packets 1,200");
    await diagnostics.getByTestId("mpeg-ts").waitFor();
    assert.equal(await diagnostics.getByTestId("selected-bounds").innerText(), bounds);
    await comparison.page.screenshot({ path: join(output, "v405-diagnostics.png") });
    await comparison.page.getByRole("tab", { name: "实时监看" }).click();
    await assertCompact();
    await liveBackup.click();
    assert.equal(await liveBackup.getAttribute("aria-pressed"), "true");
    await textMatches(comparison.page.getByTestId("network-ingress"), "211.0 ms");
    await comparison.page.getByRole("tab", { name: "Diagnostics" }).click();
    await textMatches(diagnostics.getByTestId("fault-diagnostics"), "Lost Packets 800");
    assert.doesNotMatch(await diagnostics.getByTestId("fault-diagnostics").innerText(), /Lost Packets 1,200/);
    assert.ok(comparison.requests.every(([method]) => method === "GET"));
    await comparison.page.getByRole("tab", { name: "主备 Compare" }).click();
    const compare = comparison.page.getByTestId("route-compare");
    await textMatches(compare.locator('[data-role="primary"]'), "9.15 Mb/s");
    await textMatches(compare.locator('[data-role="backup"]'), "9.12 Mb/s");
    await textMatches(compare.locator('[data-role="primary"]'), "VPS-A");
    await compare.locator('[data-role="backup"]').getByTestId("network-egress").waitFor();
    await comparison.page.screenshot({ path: join(output, "v405-compare.png"), fullPage: true });
    assert.equal(historyRequests, 1, "realtime, route selection, Diagnostics and Compare share one history request");
    const primaryOverview = compare.locator('[data-role="primary"]').getByTestId("compare-overview");
    const backupOverview = compare.locator('[data-role="backup"]').getByTestId("compare-overview");
    const alignment = [];
    async function checkAlignment(scenario) {
      await assertCompact();
      for (const width of [1920, 1440, 1280]) {
        await comparison.page.setViewportSize({ width, height: 1080 });
        const offsets = await compare.evaluate(async (el, ids) => {
          await document.fonts.ready;
          await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
          return Object.fromEntries(["compare-overview", ...ids].map(id => {
            const [a,b] = el.querySelectorAll('[data-testid="' + id + '"]');
            return [id, Math.abs(a.getBoundingClientRect().top - b.getBoundingClientRect().top)];
          }));
        }, metricIds);
        assert.ok(Object.values(offsets).every(diff => diff <= 1), JSON.stringify({ scenario, width, offsets }));
        const gaps = await compare.getByTestId("compare-route").evaluateAll(routes => routes.map(route =>
          route.querySelector('[data-testid="network-ingress"]').getBoundingClientRect().top -
          route.querySelector('[data-testid="compare-overview"]').getBoundingClientRect().bottom));
        assert.ok(gaps.every(gap => gap >= 0 && gap <= 10), "empty diagnostics row: " + gaps);
        alignment.push({ scenario, width, offsets });
      }
      await comparison.page.setViewportSize(viewport);
    }
    await checkAlignment("normal");
    omitBackup = true;
    // A periodic refresh retains only the failed route's previous window.
    const previousBounds = await backupOverview.getByTestId("selected-bounds").innerText();
    await comparison.page.clock.fastForward(60_500);
    await textMatches(backupOverview.getByTestId("history-failed"), "上次成功数据");
    assert.equal(await backupOverview.getByTestId("selected-bounds").innerText(), previousBounds);
    assert.notEqual(await primaryOverview.getByTestId("selected-bounds").innerText(), previousBounds);
    assert.equal(await primaryOverview.getByTestId("history-failed").count(), 0);
    await textMatches(compare.locator('[data-role="backup"]').getByTestId("network-ingress"), "800");
    await checkAlignment("peer-retained");
    await comparison.page.screenshot({path:join(output, "v405-compare-retained.png")});
    // Switching windows cannot carry evidence forward from the previous selection.
    await Promise.all([
      comparison.page.waitForResponse(response => response.url().includes("/api/v1/timeline/")),
      comparison.page.getByRole("button", { name: "15分钟" }).click(),
    ]);
    await textMatches(backupOverview.getByTestId("history-failed"), "无已保留数据");
    assert.equal(await backupOverview.getByTestId("selected-bounds").count(), 0);
    assert.equal(await primaryOverview.getByTestId("history-failed").count(), 0);
    await textMatches(compare.locator('[data-role="primary"]').getByTestId("network-ingress"), "1,200");
    await checkAlignment("peer-timeout");
    await comparison.page.screenshot({path:join(output, "v405-compare-timeout.png")});
    await writeFile(join(output, "compare-alignment.json"), JSON.stringify(alignment, null, 2));
    omitBackup = false;
    await comparison.page.getByRole("tab", { name: "历史趋势" }).click();
    await comparison.page.getByText("叠加备路曲线").waitFor();
    await comparison.page.getByText("本路异常记录", {exact:false}).waitFor();
    await comparison.page.screenshot({ path: join(output, "v405-history-compare.png"), fullPage: true });
    omitBackup = true;
    await Promise.all([
      comparison.page.waitForResponse(response => response.url().includes("/api/v1/timeline/")),
      comparison.page.getByRole("button", { name: "30分钟" }).click(),
    ]);
    await textMatches(comparison.page.locator("p"), "历史不可用 · isolated peer timeout");
    await comparison.page.screenshot({ path: join(output, "v405-history-peer-timeout.png"), fullPage: true });
    await comparison.page.getByRole("tab", { name: "Diagnostics" }).click();
    const streams = () => comparison.requests.filter(([, path]) => path === "/api/v1/stream").length;
    const streamsBefore = streams();
    await comparison.page.getByRole("button", { name: "24小时" }).click();
    await comparison.page.getByRole("tab", { name: "主备 Compare" }).click();
    await textMatches(backupOverview.getByTestId("history-failed"), "无已保留数据");
    await primaryOverview.getByTestId("selected-bounds").waitFor();
    const primaryBounds = await primaryOverview.getByTestId("selected-bounds").innerText();
    await comparison.page.clock.fastForward(2100);
    await backupOverview.getByTestId("selected-bounds").waitFor();
    assert.equal(await primaryOverview.getByTestId("selected-bounds").innerText(), primaryBounds);
    assert.equal(await compare.getByTestId("history-failed").count(), 0);
    await comparison.page.clock.fastForward(20000);
    assert.equal(dayRequests.length, 2);
    assert.deepEqual(dayRequests[1], { ...dayRequests[0], retry_node: backupLeg.node_id, retry_channel: backupLeg.channel_id });
    assert.equal(streams(), streamsBefore);
    await writeFile(join(output, "history-recovery.json"), JSON.stringify({dayRequests, streamsBefore, streamsAfter: streams()}, null, 2));
    await comparison.page.screenshot({path:join(output,"v405-history-recovered.png"), fullPage:true});
    await comparison.page.close();

    // A previous HTTP snapshot cannot drive current status or restart actions.
    const current = await openWall(browser, origin, live, viewport, true);
    const oldSnapshot = structuredClone(comparisonGroup);
    oldSnapshot.legs[0].sample.src_rtt_ms = 777;
    oldSnapshot.legs[0].sample.fault_summary = "stale-history-snapshot";
    const historyBounds = [];
    await current.page.route("**/api/v1/timeline/**", route => {
      const params = new URL(route.request().url()).searchParams;
      const from = Number(params.get("from")), to = Number(params.get("to"));
      historyBounds.push([from, to]);
      return route.fulfill({json: {
        group: comparisonGroup, live_group: oldSnapshot, from_ts: from, to_ts: to, events: [],
        legs: comparisonGroup.legs.map(leg => ({leg, host: [], samples:[{...leg.sample, ts:to}]})),
      }});
    });
    await current.page.getByTestId("wall-tile").first().getByRole("button",{name:"详情"}).click();
    await current.page.getByRole("tab", {name:"历史趋势"}).click();
    await current.page.getByText("本路异常记录", {exact:false}).waitFor();
    await current.page.getByText("RTT 211ms", {exact:true}).first().waitFor();
    assert.equal(await current.page.getByText("stale-history-snapshot").count(), 0);
    assert.equal(await current.page.getByText("RTT 777ms", {exact:true}).count(), 0);
    await current.page.getByLabel("开始时间").fill("2026-12-01T12:00");
    await current.page.getByLabel("结束时间").fill("2026-12-01T13:15");
    for (const name of ["查询","刷新历史"]) {
      await Promise.all([
        current.page.waitForResponse(response => response.url().includes("/api/v1/timeline/")),
        current.page.getByRole("button", {name, exact:true}).click(),
      ]);
    }
    assert.equal(historyBounds.at(-1)[1] - historyBounds.at(-1)[0], 4500);
    assert.deepEqual(historyBounds.at(-1), historyBounds.at(-2));
    await current.page.clock.fastForward(12500);
    await current.page.getByTestId("history-live-unavailable").waitFor();
    assert.equal(await current.page.getByText("RTT 211ms", {exact:true}).count(), 0);
    await current.page.getByText("本路异常记录", {exact:false}).waitFor();
    assert.deepEqual(current.errors, []);
    await current.page.close();

    const unavailable = await openWall(browser, origin, live);
    await unavailable.page.route("**/api/v1/timeline/**", route => {
      const params = new URL(route.request().url()).searchParams;
      const from = Number(params.get("from")), to = Number(params.get("to"));
      if (to - from === 300) return route.fulfill({ status: 503, json: {error: "test unavailable"} });
      const primary = live.groups[0].legs.find(leg => leg.role === "primary");
      return route.fulfill({json: {group: live.groups[0], live_group: live.groups[0], from_ts: from, to_ts: to,
        events: [], legs: [{leg: primary, samples: [{...primary.sample, ts: to}], host: []}] }});
    });
    await unavailable.page.getByTestId("wall-tile").first().getByRole("button", {name: "详情"}).click();
    const charts = unavailable.page.getByTestId("transmission-charts");
    await textMatches(charts.getByTestId("history-failed"), "无已保留数据");
    assert.equal(await charts.getByText("历史曲线不可用").count(), 2);
    assert.equal(await charts.getByText("正在加载曲线数据...").count(), 0);
    await unavailable.page.getByRole("tab", {name: "主备 Compare"}).click();
    await unavailable.page.getByRole("button", {name: "15分钟"}).click();
    const missing = unavailable.page.getByTestId("route-compare");
    await missing.locator('[data-role="primary"]').getByTestId("selected-bounds").waitFor();
    await textMatches(missing.locator('[data-role="backup"]').getByTestId("history-failed"), "无已保留数据");
    assert.equal(await missing.locator('[data-role="backup"]').getByTestId("selected-bounds").count(), 0);
    assert.deepEqual(unavailable.errors, []);
    await unavailable.page.close();

    const mobile = await openWall(browser, origin, fixture(overview, 3, true), { width: 390, height: 844 });
    assert.ok(await mobile.page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth));
    await mobile.page.screenshot({ path: join(output, "v405-3-mobile.png") });
    await mobile.page.close();
    await writeFile(join(output, "geometry.json"), JSON.stringify(evidence, null, 2));
  } finally {
    await browser.close();
  }
}

run().catch(error => { console.error(error); process.exitCode = 1; }).finally(stop);
