// Optional helper for TestTunnelBrowserEndToEnd; every API uses real handlers.
import assert from "node:assert/strict";
import { pathToFileURL } from "node:url";
let input = "";
for await (const chunk of process.stdin) input += chunk;
const fixture = JSON.parse(input);
input = "";
const report = { ok: false, stage: "launch" };
let browser;
try {
  const { chromium } = await import(pathToFileURL(process.env.PLAYWRIGHT_MODULE).href);
  browser = await chromium.launch({ headless: true, executablePath: process.env.BROWSER_EXECUTABLE });
  const context = await browser.newContext({ viewport: { width: 1440, height: 1000 }, colorScheme: "light" });
  await context.addCookies([{ ...fixture.cookie, url: fixture.url, httpOnly: true, sameSite: "Strict" }]);
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  let errors = 0;
  page.on("pageerror", () => errors++);

  const visible = (selector) => page.locator(selector).first().waitFor();
  const layout = async () =>
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 2));
  const navigate = (view) => page.locator(`[data-admin-view="${view}"]`).click();
  const nav = page.locator("[data-admin-view]");
  report.stage = "dashboard";
  await page.goto(fixture.url + "/admin/#dashboard");
  await visible("#frps-dashboard svg");
  assert.deepEqual(await nav.evaluateAll((a) => a.map((n) => n.dataset.adminView)), [
    "dashboard",
    "frp",
    "nodes",
    "probes",
  ]);
  assert.match(await page.locator("#frps-dashboard").innerText(), /在线 frpc/);
  await visible("#calendar-days button");
  await layout();
  report.stage = "registry";
  await page.locator("#frps-dashboard a").click();
  await visible("#frp-client-events li");
  assert.equal(await page.locator("#frp-client-events li").count(), 3);
  await page.waitForFunction(() => document.querySelectorAll("#frp-aggregate svg").length === 2);
  await page.locator("#frp-aggregate-window").selectOption("6h");
  await page.waitForFunction(() => document.querySelectorAll("#frp-aggregate svg").length === 2);
  const search = page.locator("#frp-live input");
  await search.fill("fixture-client");
  assert.equal(await page.locator("#frp-live .fp-line").count(), 1);
  await page.locator("#frp-live .fp-line a").click();
  report.stage = "client";
  await page.getByRole("link", { name: "browser-tcp", exact: true }).waitFor();
  await visible("#frp-client-events li");
  assert.equal(await page.locator("#frp-client-events li").count(), 1);
  await page.waitForFunction(() => document.querySelectorAll("#frp-aggregate svg").length === 2);
  assert.match(await page.locator("#frp-aggregate h2").innerText(), /frpc/);
  assert.match(await page.locator("#frp-live").innerText(), /browser-tcp/);
  await page.locator("#frp-live .fp-line a").click();
  report.stage = "proxy";
  await visible("#frp-live .fp-entries code");
  assert.match(await page.locator("#frp-live .fp-entries").innerText(), /tcp:\/\/127\.0\.0\.1:18080/);
  await page.waitForFunction(() => document.querySelectorAll("#tunnel-instance option").length === 2);
  assert.doesNotMatch(await page.locator("#tunnel-instance option:checked").innerText(), /过时|已关闭/);
  report.stage = "history";
  await page.waitForFunction(() => document.querySelectorAll("#tunnel-history svg").length === 2);
  assert.match(await page.locator("#tunnel-history").innerText(), /近似值/);
  await visible("#tunnel-events li");
  assert.match(await page.locator("#tunnel-events").innerText(), /代理登记/);
  await page.locator("#tunnel-history details").first().locator("summary").click();
  assert((await page.locator("#tunnel-history tbody tr").count()) > 0);
  await page.locator("#tunnel-history details").first().locator("summary").click();
  report.stage = "mobile";
  await page.emulateMedia({ colorScheme: "dark" });
  await page.setViewportSize({ width: 390, height: 900 });
  await layout();
  report.stage = "switch_instance";
  const old = await page
    .locator("#tunnel-instance option")
    .evaluateAll((options) => options.find((o) => o.textContent.includes("已关闭")).value);
  await page.locator("#tunnel-instance").selectOption(old);
  await page.waitForFunction(() =>
    document.querySelector("#tunnel-events")?.textContent.includes("实例关闭"),
  );
  report.stage = "window";
  const request = page.waitForResponse((r) => r.url().includes("/history?") && r.url().includes("window=7d"));
  await page.locator("#tunnel-window").selectOption("7d");
  assert.equal((await request).status(), 200);
  await page.waitForFunction(() => document.querySelectorAll("#tunnel-history svg").length === 2);
  report.stage = "history_refresh";
  // Let the actual 30 s timer refresh a previous generation. The user must
  // stay on that instance even though the current registration is different.
  const stamp = await page.locator("#frp-trends .fa-panel-heading small").innerText();
  const refreshed = await page.waitForResponse(
    (r) => r.url().includes(`/history?instance_id=${old}&window=7d`),
    { timeout: 40000 },
  );
  assert.equal(refreshed.status(), 200);
  await page.waitForFunction(
    (before) => document.querySelector("#frp-trends .fa-panel-heading small")?.innerText !== before,
    stamp,
  );
  assert.equal(await page.locator("#tunnel-instance").inputValue(), old);
  assert.equal(await page.locator("#tunnel-window").inputValue(), "7d");
  assert.match(await page.locator("#tunnel-events").innerText(), /实例关闭/);
  report.stage = "back";
  await page.goBack();
  await visible("#frp-client-events li");
  assert.equal(await page.locator("#tunnel-history").count(), 0);
  await layout();
  await navigate("frp");
  await page.getByRole("link", { name: "temporary-client", exact: true }).first().waitFor();
  await layout();
  await navigate("dashboard");
  await visible("#frps-dashboard");
  await layout();
  await page.setViewportSize({ width: 1440, height: 1000 });
  report.stage = "probes";
  await navigate("probes");
  await page.locator("#probe-add").click();
  await page.locator("#probe-rows select").selectOption("1");
  for (const [field, value] of Object.entries({
    id: "probe",
    name: "example",
    target: "example.invalid:443",
  }))
    await page.locator(`#probe-rows [name=${field}]`).fill(value);
  async function saveProbes() {
    const response = page.waitForResponse(
      (r) => r.url().endsWith("/probes") && r.request().method() === "PUT",
    );
    await page.locator("#probes-form [type=submit]").click();
    assert.equal((await response).status(), 200);
  }
  await saveProbes();
  await page.locator("#probe-rows button").click();
  await saveProbes();
  report.stage = "node_create";
  await navigate("nodes");
  await page.locator(".fa-onboard summary").click();
  assert.match(await page.locator("#agent-endpoint").innerText(), /\/agent\/v1\/ws/);
  await page.locator("#add-node").click();
  await page.locator("#node-name").fill("Disposable");
  await page.locator("#create-form [type=submit]").click();
  async function oneTime() {
    await visible("#secret-token");
    const secret = await page.locator("#secret-token").inputValue();
    assert(secret.length >= 32);
    await page.locator("#secret-clear").click();
    assert.equal(await page.locator("#secret-token").inputValue(), "");
    return secret;
  }
  const before = await oneTime();
  const created = page.getByRole("button", { name: "Disposable", exact: true });
  await created.click();
  report.stage = "node_settings";
  await page.locator("#settings-form [name=private_note]").fill("private note");
  await page.locator('[data-editor-pane="plan"]').click();
  await page.locator("#settings-plan details summary").click();
  await page.locator("#settings-plan [name=traffic_used]").fill("0");
  await page.locator("#editor-save").click();
  await page.locator("#node-panel").waitFor({ state: "hidden" });
  await created.click();
  assert.equal(await page.locator("#settings-form [name=private_note]").inputValue(), "private note");
  report.stage = "node_rotate";
  await page.locator('[data-editor-pane="access"]').click();
  await page.locator("#rotate").click();
  await page.locator("#confirm-yes").click();
  assert.notEqual(before, await oneTime());
  report.stage = "node_revoke";
  await created.click();
  await page.locator('[data-editor-pane="access"]').click();
  await page.locator("#revoke").click();
  await page.locator("#confirm-yes").click();
  await created.waitFor({ state: "detached" });
  report.stage = "logout";
  await navigate("frp");
  await visible("#frp-client-events li");
  await page.locator("#logout").click();
  await visible("#login-panel");
  for (const selector of ["#frp-live", "#frp-path", "#frps-dashboard", "#frp-history", "#node-list"])
    assert.equal(await page.locator(selector).textContent(), "");
  assert.equal(errors, 0);
  report.ok = true;
  report.stage = "complete";
} catch {
  process.exitCode = 1;
} finally {
  if (browser) await browser.close();
  process.stdout.write(JSON.stringify(report));
}
