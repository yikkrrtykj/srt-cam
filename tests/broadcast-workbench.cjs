const assert = require("node:assert/strict");
const { mkdir, writeFile } = require("node:fs/promises");
const { join } = require("node:path");
const { chromium } = require(process.env.PLAYWRIGHT_PACKAGE);
const { start, stop, workbench, routeFixture, textMatches } = require("./workbench-qualification.cjs");

const out = process.env.WORKBENCH_EVIDENCE;
const cases = [
  "normal", "idle", "source-listening", "connected-idle", "owner-waiting", "connected-overflow", "send-failure",
  "input-recovery", "input-drop", "output-drop", "input-rtt", "output-buffer", "input-ts", "output-ts", "source-interrupt",
  "receiver-disconnect", "opening-and-ending", "history-group", "bonding", "multiple", "history-partial-clean",
  "history-partial-error", "history-mixed", "legacy", "unsupported", "restart", "mismatch", "large", "stale", "no-decoder",
  "history-reconnect", "history-invalid-counters", "history-incomplete-accounting",
];

async function run() {
  await mkdir(out, { recursive: true });
  const candidate = await start(process.env.SRT_CAMD, 18892);
  const before = await start(process.env.SRT_V402_CAMD, 18895);
  const v403 = await start(process.env.SRT_V403_CAMD, 18896);
  const ov = await fetch(candidate + "/api/v1/overview").then((r) => r.json());
  const group = ov.groups.find((g) => g.legs.length);
  assert.ok(group, "demo must include an available route");
  const leg = group.legs[0];
  const browser = await chromium.launch({ channel: "chrome", headless: true });
  const perf = [];
  try {
    for (const [label, origin] of [["v402", before], ["v403", v403], ["v404", candidate]]) {
      for (let attempt = 0; attempt < 3; attempt++) {
        const page = await browser.newPage({ viewport: { width: 1920, height: 1080 } });
        const calls = { api: 0, timeline: 0, sse: 0 };
        page.on("request", r => {
          if (r.url().includes("/api/v1/")) calls.api++;
          if (r.url().includes("/api/v1/timeline/")) calls.timeline++;
          if (r.url().includes("/api/v1/stream")) calls.sse++;
        });
        await routeFixture(page, ov, group, leg, "normal");
        const started = performance.now();
        await workbench(page, origin);
        const card = page.getByTestId("relay-disposition");
        await textMatches(card.getByTestId("relay-received"), "100");
        const renderMs = performance.now() - started;
        if (attempt === 0 && label !== "v403") {
          await page.screenshot({ path: join(out, label + "-same-fixture-1920.png"), fullPage: true });
        }
        const load = await page.evaluate(() => {
          const nav = performance.getEntriesByType("navigation")[0];
          return { domContentLoadedMs: nav.domContentLoadedEventEnd, loadMs: nav.loadEventEnd,
            paint: Object.fromEntries(performance.getEntriesByType("paint").map(p => [p.name, p.startTime])) };
        });
        assert.equal(calls.sse, 1, label + " SSE subscriptions");
        assert.equal(calls.timeline, 1, label + " initial timeline queries");
        perf.push({ label, attempt, renderMs, ...calls, ...load });
        await page.close();
      }
    }

    for (const [width, height] of [[1920,1080],[2560,1440],[1280,720],[390,860]]) {
      const page = await browser.newPage({ viewport: { width, height } });
      await routeFixture(page, ov, group, leg, "normal");
      await workbench(page, candidate);
      await textMatches(page.getByTestId("relay-received"), "100");
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth + 1), "page overflow at width " + width);
      await page.screenshot({ path: join(out, "normal-" + width + ".png"), fullPage: false });
      await page.close();
    }

    for (const name of cases) {
      const page = await browser.newPage({ viewport: { width: 1280, height: 900 } });
      const errors = [];
      let timelines = 0;
      let subscriptions = 0;
      page.on("pageerror", e => errors.push(e.message));
      page.on("request", r => {
        if (r.url().includes("/api/v1/timeline/")) timelines++;
        if (r.url().includes("/api/v1/stream")) subscriptions++;
      });
      await routeFixture(page, ov, group, leg, name);
      await workbench(page, candidate);
      const card = page.getByTestId("relay-disposition");
      const findings = page.getByTestId("fault-diagnostics");
      const input = page.getByTestId("network-ingress");
      const output = page.getByTestId("network-egress");
      await page.waitForResponse(r => r.url().includes("/api/v1/timeline/"), { timeout: 200 }).catch(() => {});
      await card.waitFor();
      assert.equal(await findings.count(), 0, name + " should keep detailed faults in Diagnostics");
      assert.equal(await page.getByText("Fault Diagnostics", {exact:true}).count(), 0);
      const verifyNow = async (locator, value) => textMatches(locator, value);
      const verified = !["idle", "source-listening", "connected-idle", "restart", "stale", "mismatch", "legacy", "unsupported",
        "history-partial-clean", "history-partial-error", "history-incomplete-accounting"].includes(name);
      if (name === "history-incomplete-accounting") {
        await verifyNow(card.getByTestId("relay-received"), "100");
        await verifyNow(card, "部分时段");
      }
      if (verified) await card.getByTestId("relay-bar").waitFor();
      else assert.equal(await card.getByTestId("relay-bar").count(), 0, name);
      assert.equal(await page.getByTestId("broadcast-statistics").locator("details, summary").count(), 0);
      assert.ok(await card.evaluate(node => node.scrollWidth <= node.clientWidth + 1), name + " relay overflow");
      assert.equal(await page.getByTestId("mpeg-ts").count(), 0, name + ": MPEG-TS hidden from main view");
      assert.equal(await page.getByTestId("fault-diagnostics-toggle").count(), 0);
      if (name === "normal") {
        await verifyNow(input, "0.40%");
        await verifyNow(input, "0.50%");
        await verifyNow(output, "0.10%");
        await verifyNow(page.getByTestId("relay-disposition"), "部分时段");
        for (const label of ["5分钟", "15分钟", "30分钟"]) {
          await page.getByRole("button", { name: label, exact: true }).waitFor();
        }
        await page.getByTestId("reset-stats-btn").waitFor();
        assert.equal(await page.getByRole("button", { name: "1小时", exact: true }).count(), 0);
        assert.equal(await page.getByRole("button", { name: "24小时", exact: true }).count(), 0);
        assert.equal(await page.getByLabel("开始").count(), 0);
        await page.getByRole("tab", { name: "Diagnostics" }).click();
        await page.getByRole("button", { name: "1小时", exact: true }).click();
        await page.getByRole("tab", { name: "实时监看" }).click();
        await verifyNow(card.getByTestId("relay-received"), "1,000");
        assert.equal(timelines, 2);
        await page.screenshot({ path: join(out, "history-1h.png"), fullPage: true });
      }
      if (name === "owner-waiting") {
        await verifyNow(output.getByTestId("srt-drop-value"), "N/A");
        await verifyNow(card, "0 / 512");
        await verifyNow(card, "512 / 512");
        await verifyNow(card.getByTestId("relay-received"), "143,075");
        await verifyNow(card.getByTestId("relay-sent"), "97.11%");
        await verifyNow(card.getByTestId("relay-waiting"), "3,625");
      }
      if (name === "connected-overflow") {
        await verifyNow(card.getByTestId("relay-connected"), "9");
        await verifyNow(card.getByTestId("relay-failed"), "2");
      }
      if (name === "opening-and-ending" || name === "owner-waiting" || name === "normal") {
        const requests = timelines;
        await page.getByRole("tab", { name: "Diagnostics" }).click();
        const tech = page.getByTestId("technical-diagnostics");
        await tech.waitFor();
        assert.equal(await tech.locator("details, summary").count(), 0);
        assert.equal(timelines, requests, "Diagnostics shares the selected-range request");
        assert.equal(subscriptions, 1);
        if (name === "opening-and-ending") {
          await verifyNow(tech, "10 + 100 → 105 + 0 + 0 + 0 + 0 + 0 + 0 + 0 + 5");
          await verifyNow(tech, "13,160 + 131,600 → 138,180 + 0 + 0 + 0 + 0 + 0 + 0 + 0 + 6,580");
          await verifyNow(tech, "2 / 1");
          await page.screenshot({ path: join(out, "diagnostics.png"), fullPage: true });
        }
        if (name === "owner-waiting") await verifyNow(tech, "0 + 143,075 → 138,938 + 0 + 0 + 3,625 + 0 + 0 + 512 + 0 + 0");
        if (name === "normal") {
          await verifyNow(tech, "1 / 0");
          await verifyNow(tech.getByTestId("ingress-ts"), /^N\/A$/);
          await verifyNow(findings.getByTestId("observed-edges"), "Observed Coverage");
        }
        await page.getByRole("tab", { name: "实时监看" }).click();
        assert.equal(timelines, requests, "Returning to the workbench reuses range and data");
      }
      if (name === "large") await verifyNow(card.getByTestId("relay-unknown"), "<0.01%");
      if (name === "legacy") await verifyNow(card.getByTestId("relay-unclassified"), "3");
      if (name === "mismatch") await verifyNow(card, "Accounting Mismatch");
      if (name === "history-group") {
        for (const label of ["1小时", "24小时"]) {
          await page.getByRole("tab", { name: "Diagnostics" }).click();
          await page.getByRole("button", { name: label, exact: true }).click();
          await page.getByRole("tab", { name: "实时监看" }).click();
          await verifyNow(input, /Historical Group Drops\s*25/);
          await verifyNow(output, /Historical Group Drops\s*25/);
        }
      }
      if (name === "history-reconnect" || name === "history-invalid-counters") {
        await page.getByRole("tab", { name: "Diagnostics" }).click();
        await page.getByRole("button", { name: "24小时", exact: true }).click();
        await page.getByRole("tab", { name: "实时监看" }).click();
        await verifyNow(card.getByTestId("relay-received"), "1,000");
        if (name === "history-reconnect") {
          await verifyNow(input, /Received Packets\s*37,509/);
          await verifyNow(input, /Lost Packets\s*237\s*0\.63%/);
          await verifyNow(input, /Retransmitted Packets \(RX\)\s*307\s*0\.81%/);
        } else {
          await verifyNow(input, /Received Packets\s*N\/A/);
          await verifyNow(input, /Lost Packets\s*14\s*N\/A/);
        }
        await verifyNow(output, /Sent Packets\s*36,560/);
        await verifyNow(output, /Lost Packets\s*0\s*0\.00%/);
        assert.equal(timelines, 2);
      }
      if (name === "history-mixed") {
        await verifyNow(input, /Lost Packets\s*13\s*N\/A/);
        await verifyNow(input.getByTestId("srt-drop-value"), /1\s*N\/A/);
        await verifyNow(input, /Historical Group Drops\s*7/);
      }
      if (name.startsWith("history-partial-")) {
        await verifyNow(input, /Lost Packets\s*4\s*N\/A/);
        await verifyNow(input.getByTestId("srt-drop-value"), /2\s*N\/A/);
        await verifyNow(output, /Historical Group Drops\s*6/);
      }
      if (name === "bonding") {
        await verifyNow(input.getByTestId("srt-drop-value"), "N/A");
        await verifyNow(page.getByTestId("bonding-statistics"), "Path 1");
      }
      if (name === "no-decoder") await page.getByText("Remote playback must be verified at the decoder.").waitFor();
      await page.screenshot({ path: join(out, "fixture-" + name + ".png"), fullPage: true });
      const expected = { "connected-overflow": "Relay Queue Pressure", "bonding": "Bonding Path Degradation",
        "history-partial-error": "Media Integrity Error", "history-partial-clean": "已观测数据未见异常，部分时段缺少统计",
        "send-failure": "Relay Send Failure", "input-recovery": "Loss / Retransmission Observed",
        "input-drop": "Input Network Degradation", "output-drop": "Output Network Degradation",
        "input-rtt": "Input Network Degradation", "output-buffer": "Output Network Degradation",
        "receiver-disconnect": "Destination Disconnected",
        "source-interrupt": "Source Stream Interruption", "stale": "Insufficient Telemetry", "connected-idle": "Connected · No Media" };
      const priorQueries = timelines;
      await page.getByRole("tab", {name: "Diagnostics"}).click();
      await page.getByTestId("technical-diagnostics").getByTestId("fault-diagnostics").waitFor();
      if (expected[name]) await verifyNow(findings, expected[name]);
      if (name.startsWith("history-partial-")) {
        await verifyNow(page.getByTestId("ingress-ts"), name.endsWith("error") ? /^3$/ : /^0$/);
        await verifyNow(page.getByTestId("mpeg-ts"), "Input · 部分");
        await verifyNow(page.getByTestId("mpeg-ts"), expected[name]);
      }
      if (name === "input-ts" || name === "output-ts") {
        await page.getByRole("tab", { name: "Diagnostics" }).click();
        await verifyNow(page.getByTestId("mpeg-ts"), "Media Integrity Error");
        await page.getByRole("tab", { name: "实时监看" }).click();
      }
      if (name === "multiple") {
        await verifyNow(findings, "Input Network Degradation");
        await verifyNow(findings, "Output Network Degradation");
      }
      if (name === "input-recovery" || name === "idle" || name === "source-listening") assert.equal(await findings.locator(".text-red-400").count(), 0);
      assert.equal(timelines, priorQueries, name + " must reuse the loaded evidence");
      assert.equal(subscriptions, 1);
      assert.deepEqual(errors, [], name);
      await page.close();
      console.log("Broadcast browser fixture passed:", name);
    }

    // Verify manual Reset statistics flow (set + pinned timeline query + clear)
    {
      const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
      const errors = [];
      const timelineFroms = [];
      const resetBodies = [];
      page.on("pageerror", e => errors.push(e.message));
      page.on("request", r => {
        if (r.url().includes("/api/v1/timeline/")) {
          timelineFroms.push(Number(new URL(r.url()).searchParams.get("from")));
        }
      });
      await routeFixture(page, ov, group, leg, "normal");
      const resetTs = Math.floor(Date.now() / 1000);
      await page.route("**/api/v1/signal-groups/*/stats-reset", async route => {
        const body = route.request().postDataJSON() || {};
        resetBodies.push(body);
        const ts = body.clear ? 0 : resetTs;
        await route.fulfill({ json: { ok: true, group_id: group.id, stats_reset_ts: ts } });
      });
      await page.route("**/api/v1/timeline/**", async route => {
        const params = new URL(route.request().url()).searchParams;
        const from = Number(params.get("from"));
        const to = Number(params.get("to"));
        if (from >= resetTs) {
          await route.fulfill({ json: {
            event_name: ov.event_name, from_ts: from, to_ts: to, group, live_group: group,
            direction_label: group.direction_label, events: [],
            legs: [{ leg, node_name: leg.node_id, host: [], samples: [] }],
          } });
          return;
        }
        await route.fallback();
      });
      await workbench(page, candidate);
      await page.getByTestId("relay-received").waitFor();
      await page.getByTestId("reset-stats-btn").click();
      const sinceResetBtn = page.getByRole("button", { name: "自清零", exact: true });
      await sinceResetBtn.waitFor();
      assert.equal(await sinceResetBtn.getAttribute("aria-pressed"), "true");
      assert.ok(timelineFroms.includes(resetTs + 1), "expected timeline query from=resetTs+1, got " + JSON.stringify(timelineFroms));
      await textMatches(page.getByTestId("selected-bounds"), "自清零");
      await textMatches(page.getByTestId("selected-bounds"), "等待新采样");
      await textMatches(page.getByTestId("relay-disposition"), "自清零累计");
      assert.deepEqual(resetBodies[0], { clear: false });
      await page.getByTestId("clear-reset-btn").click();
      await sinceResetBtn.waitFor({ state: "detached" });
      assert.equal(await page.getByRole("button", { name: "5分钟", exact: true }).getAttribute("aria-pressed"), "true");
      assert.deepEqual(resetBodies[1], { clear: true });
      await page.getByRole("tab", { name: "Diagnostics" }).click();
      await page.getByRole("button", { name: "1小时", exact: true }).click();
      await page.getByRole("tab", { name: "实时监看" }).click();
      const extBadge = page.getByTestId("extended-window-badge");
      await textMatches(extBadge, "当前窗口：1小时");
      await extBadge.getByRole("button", { name: "返回 5 分钟实时" }).click();
      await extBadge.waitFor({ state: "detached" });
      assert.equal(await page.getByRole("button", { name: "5分钟", exact: true }).getAttribute("aria-pressed"), "true");
      // A successful 5-minute read must not count as retained data for a new reset.
      await textMatches(page.getByTestId("relay-received"), "100");
      await page.route("**/api/v1/timeline/**", route =>
        route.fulfill({ status: 503, json: { error: "history unavailable" } }));
      await page.getByTestId("reset-stats-btn").click();
      await sinceResetBtn.waitFor();
      const failedHistory = page.getByTestId("history-failed");
      await failedHistory.waitFor();
      assert.equal(await failedHistory.innerText(), "历史读取失败 · 无已保留数据");
      assert.equal(await page.getByTestId("selected-bounds").count(), 0);
      await textMatches(page.getByTestId("relay-received"), "N/A");
      assert.equal(timelineFroms.at(-1), resetTs + 1);
      await page.screenshot({ path: join(out, "reset-history-unavailable.png") });
      await page.getByRole("tab", { name: "Diagnostics" }).click();
      await textMatches(page.getByTestId("fault-diagnostics").getByTestId("history-failed"), "无已保留数据");
      assert.deepEqual(errors, []);
      await page.close();
      console.log("Broadcast browser fixture passed: stats-reset");
    }

    // Exercise real SSE and HTTP independently. The reset reaches the server
    // immediately, but A receives its POST response only after B has cleared it.
    {
      const a = await browser.newPage({ viewport: { width: 1440, height: 900 } });
      const b = await browser.newPage({ viewport: { width: 1440, height: 900 } });
      let release;
      const gate = new Promise(resolve => { release = resolve; });
      const clear = page => page.getByTestId("clear-reset-btn");
      const reset = a.getByTestId("reset-stats-btn");
      try {
        await workbench(a, candidate);
        await workbench(b, candidate);
        await a.route("**/api/v1/signal-groups/*/stats-reset", async route => {
          const response = await route.fetch();
          await gate;
          await route.fulfill({ response });
        });
        await reset.click();
        await Promise.all([a, b].map(page => clear(page).waitFor()));
        await clear(b).click();
        await Promise.all([a, b].map(page => clear(page).waitFor({ state: "detached" })));
        release();
        await a.locator('[data-testid="reset-stats-btn"]:enabled').waitFor();
        for (const page of [a, b]) {
          assert.equal(await clear(page).count(), 0, "late POST must not restore a cleared reset");
          assert.equal(await page.getByRole("button", { name: "5分钟", exact: true }).getAttribute("aria-pressed"), "true");
        }
      } finally {
        release();
        await Promise.all([a.close(), b.close()]);
      }
      console.log("Broadcast browser fixture passed: stats-reset-response-order");
    }

    await writeFile(join(out, "browser-performance.json"), JSON.stringify(perf, null, 2));
  } finally {
    await browser.close();
  }
}
run().catch(err => { console.error(err); process.exitCode = 1; }).finally(stop);
