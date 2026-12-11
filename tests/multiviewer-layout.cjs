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
        has_native_stats: true, stats_status: "ok", stats_stale: false, fault_code: "HEALTHY",
        src_connected: true, dst_connected: true, src_mbps: backup ? 9.12 : 9.15, dst_mbps: 8,
        src_rtt_ms: backup ? 211 : 197, dst_rtt_ms: 899,
        src_lost: backup ? 8 : 12, dst_lost: 500, src_dropped: 0, dst_dropped: 0,
        protocol_counters_version: 1, src_protocol_packets: backup ? 9992 : 9988, dst_protocol_packets: 10000,
        ingest_stats: { status: "ok" }, egress_stats: { status: "ok" },
        ingest_bonding: undefined, egress_bonding: undefined, encrypted: false,
        video_resolution: "1920x1080", video_codec: "H.264", video_fps: 60,
        audio_tracks: 1, audio_codec: "aac", audio_channels: "stereo", audio_sample_rate: 48000,
        app_send_errs: 0, app_queue_drops: 0,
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

async function openWall(browser, origin, overview, size = viewport) {
  const page = await browser.newPage({ viewport: size });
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
  await page.getByTestId("wall-tile").last().waitFor();
  assert.equal(await page.getByTestId("wall-tile").count(), overview.groups.length);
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

async function run() {
  await mkdir(output, { recursive: true });
  const origin = await start(process.env.SRT_CAMD, 18896);
  const baseline = await start(process.env.SRT_V404_CAMD, 18897);
  const overview = await fetch(origin + "/api/v1/overview").then(response => response.json());
  const browser = await chromium.launch({ channel: "chrome", headless: true });
  const evidence = [];
  try {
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
        else assert.deepEqual(layout, a[index]);
      }
      assert.equal(await after.page.getByTestId("wall-route").count(), paired ? count * 2 : 0);
      assert.equal(await after.page.getByTestId("wall-preview").count(), count);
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
        assert.equal(await abnormal.getByTestId("wall-route-issue").getAttribute("aria-label"), "Relay 发送失败");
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
    assert.deepEqual(await tiles.nth(3).locator('[data-route="backup"] td').allTextContents(), Array(5).fill("N/A"));
    assert.equal(await metric(4, "loss").textContent(), "0.00%");
    assert.equal(await tiles.nth(4).locator('[data-route="backup"]').getByTestId("wall-route-issue").getAttribute("aria-label"), "出站 SRT 弃包");
    await textMatches(tiles.nth(4).getByTestId("wall-group-status"), "主备异常");
    await tiles.nth(4).screenshot({ path: join(output, "v405-both-routes-abnormal.png") });
    assert.equal(await tiles.nth(5).getByTestId("wall-route").count(), 0);
    assert.deepEqual(await geometry(extra.page).then(layout => layout.flatMap(tile => tile.clippedMetrics)), []);
    await extra.page.getByTestId("monitor-toolbar").getByRole("button", { name: "异常" }).click();
    assert.equal(await tiles.filter({ hasText: "Signal 2" }).count(), 1);
    await extra.page.close();

    const comparison = await openWall(browser, origin, fixture(overview, 3, true));
    let historyRequests = 0;
    let omitBackup = false;
    const comparisonGroup = fixture(overview, 3, true).groups[0];
    await comparison.page.route("**/api/v1/timeline/**", route => {
      historyRequests++;
      const q = new URL(route.request().url()).searchParams;
      const from = Number(q.get("from")), to = Number(q.get("to"));
      return route.fulfill({json: { event_name: "Compare fixture", group: comparisonGroup, live_group: comparisonGroup,
        from_ts: from, to_ts: to, events: [], high_rtt_ms: 250, direction_label: comparisonGroup.direction_label,
        legs: comparisonGroup.legs.map(leg => ({
          leg, node_name: leg.node_name, sample_interval_sec: 2, host: [],
          samples: omitBackup && leg.role === "backup" ? [] :
            Array.from({length: 100}, (_, i) => ({ ...leg.sample, ts: to - 198 + 2 * i })),
          ...(omitBackup && leg.role === "backup" ? {error: "isolated peer timeout"} : {}),
        })),
      }});
    });
    await comparison.page.getByTestId("wall-tile").first().getByRole("button", { name: "详情" }).click();
    await comparison.page.getByRole("tab", { name: "主备 Compare" }).click();
    const compare = comparison.page.getByTestId("route-compare");
    await textMatches(compare.locator('[data-role="primary"]'), "9.15 Mb/s");
    await textMatches(compare.locator('[data-role="backup"]'), "9.12 Mb/s");
    await textMatches(compare.locator('[data-role="primary"]'), "VPS-A");
    await compare.locator('[data-role="backup"]').getByTestId("network-egress").waitFor();
    await comparison.page.screenshot({ path: join(output, "v405-compare.png"), fullPage: true });
    assert.equal(historyRequests, 1);
    omitBackup = true;
    await Promise.all([
      comparison.page.waitForResponse(response => response.url().includes("/api/v1/timeline/")),
      comparison.page.getByRole("button", { name: "15分钟" }).click(),
    ]);
    await compare.locator('[data-role="backup"]').getByTestId("history-failed").waitFor();
    omitBackup = false;
    await comparison.page.getByRole("tab", { name: "历史趋势" }).click();
    await comparison.page.getByText("叠加备路曲线").waitFor();
    await comparison.page.screenshot({ path: join(output, "v405-history-compare.png"), fullPage: true });
    omitBackup = true;
    await Promise.all([
      comparison.page.waitForResponse(response => response.url().includes("/api/v1/timeline/")),
      comparison.page.getByRole("button", { name: "30分钟" }).click(),
    ]);
    await textMatches(comparison.page.locator("p"), "历史不可用 · isolated peer timeout");
    await comparison.page.screenshot({ path: join(output, "v405-history-peer-timeout.png"), fullPage: true });
    await comparison.page.close();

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
