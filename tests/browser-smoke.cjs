const assert = require("node:assert/strict");
const { spawn } = require("node:child_process");
const { once } = require("node:events");
const { setTimeout: sleep } = require("node:timers/promises");
const { chromium } = require(process.env.PLAYWRIGHT_PACKAGE);

const url = "http://127.0.0.1:18891";
const camd = spawn(process.env.SRT_CAMD, ["--demo", "--listen", "127.0.0.1:18891"], { stdio: "inherit" });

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
