const assert = require("node:assert/strict");
const { readFile, writeFile } = require("node:fs/promises");
const { chromium } = require(process.env.PLAYWRIGHT_PACKAGE);
const { join } = require("node:path");

async function session(browser, origin, username, i) {
  const ctx = await browser.newContext({ viewport: {width: 1440, height: 900} });
  const login = await ctx.request.post(origin + "/api/v1/auth/login", {
    data: {username, password: "qualification-only-password"},
  });
  assert.ok(login.ok(), "disposable control-plane login " + login.status());
  const page = await ctx.newPage();
  const requests = {api: 0, sse: 0, timeline: 0};
  const queryMs = [];
  const errors = [];
  page.on("pageerror", e => errors.push(e.message));
  page.on("request", r => {
    const url = r.url();
    if (url.includes("/api/v1/")) requests.api++;
    if (url.includes("/api/v1/stream")) requests.sse++;
    if (url.includes("/api/v1/timeline/")) requests.timeline++;
  });
  page.on("requestfinished", r => {
    if (r.url().includes("/api/v1/timeline/")) queryMs.push(r.timing().responseEnd);
  });
  const init = page.waitForResponse(r => r.url().includes("/api/v1/timeline/") && r.ok());
  await page.goto(origin);
  await page.getByTestId("monitor-toolbar").getByRole("button", {name:"工作台"}).click();
  await (await init).finished();
  const changes = [];
  for (const label of i === 0 ? ["1小时", "24小时", "15分钟"] : ["24小时", "1小时", "15分钟"]) {
    const started = performance.now();
    const history = page.waitForResponse(r => r.url().includes("/api/v1/timeline/") && r.ok());
    await page.getByRole("button", {name: label, exact: true}).click();
    await (await history).finished();
    changes.push({label, waitMs: performance.now() - started});
  }
  const periodic = await page.waitForResponse(r => r.url().includes("/api/v1/timeline/") && r.ok(), {timeout: 75_000});
  await periodic.finished();
  const tech = page.getByRole("tab", {name:"Diagnostics", exact:true});
  if (await tech.count()) {
    await tech.click();
    await page.getByTestId("technical-diagnostics").waitFor();
    await page.getByRole("tab", {name:"实时监看"}).click();
  }
  assert.equal(requests.sse, 1, "one SSE connection per concurrently open workbench");
  assert.equal(requests.timeline, 5, "one request per range, one periodic reconciliation, and no extra Diagnostics request");
  assert.deepEqual(errors, []);
  const nav = await page.evaluate(() => {
    const n = performance.getEntriesByType("navigation")[0];
    return {domContentLoadedMs: n.domContentLoadedEventEnd, loadMs: n.loadEventEnd};
  });
  await ctx.close();
  return {requests, queryMs, changes, ...nav};
}

async function main() {
  const [cfg, out] = process.argv.slice(2);
  const config = JSON.parse(await readFile(cfg, "utf8"));
  const browser = await chromium.launch({channel:"chrome", headless:true});
  try {
    const results = await Promise.all([0, 1].map(i => session(browser, "http://127.0.0.1:18080", config.auth.username, i)));
    await writeFile(join(out, "true-browser-requests.json"), JSON.stringify(results, null, 2));
    console.log("Actual browser requests:", JSON.stringify(results));
  } finally {
    await browser.close();
  }
}
main().catch(err => { console.error(err); process.exitCode=1; });
