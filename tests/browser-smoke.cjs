const assert = require("node:assert/strict");
const { spawn } = require("node:child_process");
const { once } = require("node:events");
const { setTimeout: sleep } = require("node:timers/promises");
const { chromium } = require(process.env.PLAYWRIGHT_PACKAGE);

const url = "http://127.0.0.1:18891";
const camd = spawn(process.env.SRT_CAMD, ["--demo", "--listen", "127.0.0.1:18891"], { stdio: "inherit" });

// Stopping a stream from the channel sheet must not touch edits the operator has not saved yet.
async function emergencyStopKeepsDraft(browser) {
  const page = await browser.newPage({ viewport: { width: 1600, height: 900 } });
  const savedSheet = () => fetch(url + "/api/v1/event-sheet").then((response) => response.json());
  await page.goto(url + "/#/sheet");
  const eventName = page.getByPlaceholder("例如：周末联赛直播回传");
  const signals = page.locator("section").filter({ has: page.getByPlaceholder("信号名（如 PGM）") });
  await eventName.waitFor();
  const count = await signals.count();
  const savedName = await eventName.inputValue();
  await eventName.fill("未保存的场次名");
  await signals.nth(1).getByPlaceholder("信号名（如 PGM）").fill("未保存的信号名");
  await page.getByRole("button", { name: "新增信号通道" }).click();
  await page.getByText("有未保存修改", { exact: true }).waitFor();

  const stopped = page.waitForResponse((response) => response.url().endsWith("/enabled") && response.ok());
  await signals.nth(0).getByRole("switch").first().click();
  const confirm = page.getByRole("button", { name: "确认停止信号流" });
  await Promise.race([stopped, confirm.click().catch(() => {})]);
  await stopped;
  await signals.nth(0).getByText("已停止", { exact: true }).waitFor();

  assert.equal(await eventName.inputValue(), "未保存的场次名", "emergency stop discarded the event name");
  assert.equal(await signals.nth(1).getByPlaceholder("信号名（如 PGM）").inputValue(), "未保存的信号名");
  assert.equal(await signals.count(), count + 1, "emergency stop discarded the new signal");
  assert.equal(await page.getByText("有未保存修改", { exact: true }).count(), 1);
  assert.equal((await savedSheet()).event_name, savedName, "emergency stop must not save unrelated edits");

  // The merged draft still passes the server's edit lock and can be saved afterwards.
  await signals.nth(count).getByRole("button", { name: "删除" }).click();
  await page.getByRole("button", { name: "保存生效" }).click();
  await page.getByText("有未保存修改", { exact: true }).waitFor({ state: "detached" });
  const after = await savedSheet();
  assert.equal(after.event_name, "未保存的场次名");
  assert.equal(after.signal_groups[0].enabled, false);
  assert.equal(after.signal_groups[1].name, "未保存的信号名");
  await page.close();
}

// Opens the history charts of one signal. The last chart owns the zoom slider and the lowest time
// axis, so its pixels show the selected window.
async function openHistoryCharts(browser) {
  const page = await browser.newPage({ viewport: { width: 1600, height: 1100 } });
  const overview = () => fetch(url + "/api/v1/overview").then((response) => response.json());
  const history = page.waitForResponse((response) => response.url().includes("/api/v1/timeline/") && response.ok());
  await page.goto(`${url}/#/timeline/${(await overview()).groups[2].id}`);
  await history;
  const charts = page.locator("canvas");
  await charts.nth(3).waitFor();
  const picture = () => charts.nth(3).evaluate((canvas) => canvas.toDataURL());
  const settled = async () => {
    await page.mouse.move(2, 2);
    await sleep(300);
    let last = await picture();
    for (let i = 0; i < 20; i++) {
      await sleep(250);
      const next = await picture();
      if (next === last) return next;
      last = next;
    }
    throw new Error("history charts never settled");
  };
  const zoomIn = async () => {
    const box = await charts.nth(0).boundingBox();
    await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
    for (let i = 0; i < 4; i++) await page.mouse.wheel(0, -240);
    return settled();
  };
  return { page, overview, picture, settled, zoomIn };
}

// Overview updates arrive every two seconds and must not reset a zoom on the history charts.
async function timelineZoomSurvivesLiveUpdates(browser) {
  const { page, overview, picture, settled, zoomIn } = await openHistoryCharts(browser);
  const full = await settled();
  const zoomed = await zoomIn();
  assert.notEqual(zoomed, full, "the mouse wheel did not zoom the history charts");

  const from = (await overview()).updated_at;
  while ((await overview()).updated_at < from + 6) await sleep(500);
  assert.equal(await picture(), zoomed, "live updates reset the history zoom");
  await page.close();
}

// A snapshot shows the window the operator zoomed to, and leaving it returns to the same window.
async function timelineZoomSurvivesSnapshot(browser) {
  const { page, settled, zoomIn } = await openHistoryCharts(browser);
  const enter = async () => {
    await page.getByRole("button", { name: "全屏快照" }).click();
    await page.getByRole("button", { name: "退出快照" }).waitFor();
    return settled();
  };
  const leave = async () => {
    await page.getByRole("button", { name: "退出快照" }).click();
    await page.getByRole("button", { name: "全屏快照" }).waitFor();
    return settled();
  };
  const full = await settled();
  const fullSnapshot = await enter();
  assert.equal(await leave(), full, "an unzoomed chart changed after a snapshot");

  const zoomed = await zoomIn();
  assert.notEqual(zoomed, full, "the mouse wheel did not zoom the history charts");
  const zoomedSnapshot = await enter();
  const restored = await leave();
  const lost = [
    zoomedSnapshot === fullSnapshot && "the snapshot shows the full range",
    restored !== zoomed && "leaving the snapshot reset the zoom",
  ].filter(Boolean);
  assert.deepEqual(lost, []);
  await page.close();
}

async function run() {
  let ready = false;
  for (let attempt = 0; attempt < 120; attempt++) {
    if (camd.exitCode !== null) throw new Error(`demo server exited ${camd.exitCode}`);
    ready = await fetch(url + "/healthz").then((response) => response.ok).catch(() => false);
    if (ready) break;
    await sleep(250);
  }
  assert.ok(ready, "demo server did not start");
  const browser = await chromium.launch({ channel: "chrome", headless: true });
  try {
    const page = await browser.newPage({ viewport: { width: 1600, height: 900 } });
    const errors = [];
    page.on("pageerror", (error) => errors.push(error.message));
    const toolbar = page.getByTestId("monitor-toolbar");
    await page.goto(url);
    await toolbar.waitFor();
    await toolbar.getByRole("button", { name: "多画面墙" }).click();
    await toolbar.getByRole("button", { name: "切换全屏监看" }).waitFor();
    const historyResponse = page.waitForResponse((response) =>
      response.url().includes("/api/v1/timeline/") && response.ok());
    await toolbar.getByRole("button", { name: "工作台" }).click();
    await page.getByRole("tab", { name: "实时监看" }).waitFor();
    await page.getByRole("tab", { name: "历史趋势" }).click();
    await historyResponse;
    assert.equal(await page.getByRole("tab", { name: "历史趋势" }).getAttribute("aria-selected"), "true");
    assert.deepEqual(errors, []);

    const ov = await fetch(url + "/api/v1/overview").then((response) => response.json());
    const template = ov.groups.find((group) => group.legs.length > 0);
    assert.ok(template, "demo must include at least one channel fixture");
    const primary = { ...template.legs[0], role: "primary", node_online: true };
    const backup = { ...primary, role: "backup", node_id: "fixture-backup",
      sample: { ...primary.sample, node_id: "fixture-backup" } };
    const dual = { ...template, enabled: true, redundancy_type: "dual_hardware" };
    const unknown = {
      ...dual,
      id: "peer-telemetry-unavailable",
      name: "Peer telemetry unavailable",
      // An older control plane can still report this old severity during a rolling upgrade.
      severity: "CRITICAL_OUTAGE",
      legs: [{ ...primary, node_online: false, sample: { ...primary.sample, fault_code: "NODE_UNREACHABLE" } }, backup],
    };
    const protectedRoute = {
      ...dual,
      id: "observed-relay-route",
      name: "Observed relay route",
      severity: "DEGRADED_PROTECTED",
      legs: [
        { ...primary, node_online: true, sample: { ...primary.sample, fault_code: "UPSTREAM_OFFLINE" } },
        { ...backup, node_online: true, sample: { ...backup.sample, fault_code: "HEALTHY" } },
      ],
    };
    const wall = await browser.newPage({ viewport: { width: 1600, height: 900 } });
    wall.on("pageerror", (error) => errors.push(error.message));
    const fixture = { ...ov, groups: [unknown, protectedRoute] };
    await wall.route("**/api/v1/stream", (route) => route.fulfill({
      contentType: "text/event-stream",
      body: `event: overview\ndata: ${JSON.stringify(fixture)}\n\n`,
    }));
    await wall.route("**/api/v1/overview", (route) => route.fulfill({ json: fixture }));
    await wall.goto(url);
    await wall.getByTestId("monitor-toolbar").getByRole("button", { name: "多画面墙" }).click();
    const tiles = wall.getByTestId("wall-tile");
    await tiles.filter({ hasText: unknown.name }).getByText("遥测未知", { exact: true }).waitFor();
    await tiles.filter({ hasText: protectedRoute.name }).getByText("有可用路径", { exact: true }).waitFor();
    assert.equal(await tiles.getByText("备路接管", { exact: true }).count(), 0);
    assert.deepEqual(errors, []);
    console.log("Browser smoke passed: multiviewer, workbench and history request");

    const failed = [];
    for (const check of [timelineZoomSurvivesLiveUpdates, timelineZoomSurvivesSnapshot, emergencyStopKeepsDraft]) {
      try {
        await check(browser);
        console.log("Browser regression passed:", check.name);
      } catch (error) {
        console.error("Browser regression failed:", check.name, error);
        failed.push(check.name);
      }
    }
    assert.deepEqual(failed, []);
  } finally {
    await browser.close();
  }
}

run().catch((error) => {
  console.error(error);
  process.exitCode = 1;
}).finally(async () => {
  if (camd.exitCode === null && camd.signalCode === null) {
    camd.kill();
    await once(camd, "exit");
  }
});
