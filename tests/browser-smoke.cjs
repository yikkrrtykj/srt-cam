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
