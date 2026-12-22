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
  // The admin page reads the node snapshot on a timer and opens no event stream.
  let reads = 0,
    streams = 0;
  page.on("request", (r) => {
    const path = new URL(r.url()).pathname;
    if (path === "/api/admin/v1/nodes" && r.method() === "GET") reads++;
    if (path.startsWith("/events/")) streams++;
  });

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
  ]);
  assert.match(await page.locator("#frps-dashboard").innerText(), /在线 frpc/);
  await visible("#calendar-days button");
  await layout();
  report.stage = "live_refresh";
  // One sample a second reaches the 60-second trace: three joined points need
  // three reads in a row.
  await page.waitForFunction(
    () => (document.querySelector("#frps-dashboard .fp-rx path")?.getAttribute("d").match(/L/g) || []).length >= 2,
  );
  assert(reads >= 3);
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
  assert.match(page.url(), /#frp\/[a-f0-9]{64}\/browser-tcp$/);
  report.stage = "history";
  await page.waitForFunction(() => document.querySelectorAll("#frp-aggregate svg").length === 2);
  assert.match(await page.locator("#frp-aggregate h2").innerText(), /代理趋势/);
  assert.match(await page.locator("#frp-aggregate").innerText(), /近似值/);
  assert.equal(await page.locator("#frp-client-events").count(), 0);
  await page.locator("#frp-aggregate details").first().locator("summary").click();
  assert((await page.locator("#frp-aggregate tbody tr").count()) > 0);
  await page.locator("#frp-aggregate details").first().locator("summary").click();
  report.stage = "mobile";
  await page.emulateMedia({ colorScheme: "dark" });
  await page.setViewportSize({ width: 390, height: 900 });
  await layout();
  report.stage = "window";
  const trend = (r) =>
    r.url().includes("/frp/history?") && r.url().includes("window=7d") && r.url().includes("proxy=browser-tcp");
  const request = page.waitForResponse(trend);
  await page.locator("#frp-aggregate-window").selectOption("7d");
  assert.equal((await request).status(), 200);
  await page.waitForFunction(() => document.querySelectorAll("#frp-aggregate svg").length === 2);
  report.stage = "history_refresh";
  // Let the actual 30 s timer refresh the trend. The proxy and the chosen
  // window must stay as they are.
  assert.equal((await page.waitForResponse(trend, { timeout: 40000 })).status(), 200);
  await page.waitForFunction(() => document.querySelectorAll("#frp-aggregate svg").length === 2);
  assert.equal(await page.locator("#frp-aggregate-window").inputValue(), "7d");
  report.stage = "absent_proxy";
  // A name without a current registration still has its page and its trend.
  await page.evaluate(() => {
    location.hash = location.hash.replace(/[^/]+$/, "retired-proxy");
  });
  await page.getByText("此代理当前没有登记").waitFor();
  await page.getByText("本时段还没有可用样本").first().waitFor();
  await page.goBack();
  await visible("#frp-live .fp-entries code");
  report.stage = "back";
  await page.goBack();
  await visible("#frp-client-events li");
  assert.match(await page.locator("#frp-aggregate h2").innerText(), /frpc/);
  await layout();
  await navigate("frp");
  await page.getByRole("link", { name: "temporary-client", exact: true }).first().waitFor();
  await layout();
  await navigate("dashboard");
  await visible("#frps-dashboard");
  await layout();
  await page.setViewportSize({ width: 1440, height: 1000 });
  report.stage = "node_create";
  await navigate("nodes");
  // Away from the live figures the page falls back to its ten-second pace.
  const settled = reads;
  await page.waitForTimeout(2500);
  assert(reads - settled <= 1);
  await page.locator(".fa-onboard summary").click();
  await page.locator("#install-node").click();
  assert.equal(await page.locator("#install-command").inputValue(), "");
  assert.match(await page.locator("#install-state").innerText(), /还没有安装密钥/);
  await page.locator("#install-generate").click();
  // The notice appears once the page has read the snapshot again and is no
  // longer busy; closing the dialog is ignored before that.
  await page.waitForFunction(() =>
    document.querySelector("#install-dialog [data-dialog-notice]").textContent.includes("安装命令已生成"),
  );
  const command = (await page.locator("#install-command").inputValue()).match(
    /^curl -fsSL (\S+)\/install\/agent\.sh \| sudo sh -s -- (\S+) ([A-Za-z0-9_-]{43})$/,
  );
  assert(command && command[1] === fixture.url && command[2] === fixture.url);
  assert.match(await page.locator("#install-state").innerText(), /安装密钥生成于/);
  // The machine that runs the command registers itself; this is the request
  // its install script sends.
  const registration = await fetch(fixture.url + "/agent/v1/enroll", {
    method: "POST",
    headers: { Authorization: `Bearer ${command[3]}`, "Content-Type": "application/x-www-form-urlencoded" },
    body: "name=Disposable",
  });
  assert.equal(registration.status, 201);
  const before = (await registration.text()).match(/^token=(.+)$/m)[1];
  await page.locator("#install-dialog [data-close-dialog]").click();
  // The dialog's close event, which clears the command, fires after the click returns.
  await page.waitForFunction(() => document.querySelector("#install-command").value === "");
  await page.locator("#refresh").click();
  async function oneTime() {
    await visible("#secret-token");
    const secret = await page.locator("#secret-token").inputValue();
    assert(secret.length >= 32);
    await page.locator("#secret-clear").click();
    assert.equal(await page.locator("#secret-token").inputValue(), "");
    return secret;
  }
  const created = page.getByRole("button", { name: "Disposable", exact: true });
  await created.click();
  report.stage = "node_settings";
  await page.locator("#settings-form [name=private_note]").fill("private note");
  await page.locator('[data-editor-pane="plan"]').click();
  await page.locator("#settings-plan [name=price]").fill("88 CNY / 年");
  await page.locator("#settings-plan details summary").click();
  await page.locator("#settings-plan [name=traffic_used]").fill("0");
  await page.locator("#editor-save").click();
  await page.locator("#node-panel").waitFor({ state: "hidden" });
  await created.click();
  assert.equal(await page.locator("#settings-form [name=private_note]").inputValue(), "private note");
  assert.equal(await page.locator("#settings-form [name=price]").inputValue(), "88 CNY / 年");
  report.stage = "node_rotate";
  await page.locator('[data-editor-pane="access"]').click();
  await page.locator("#rotate").click();
  await page.locator("#confirm-yes").click();
  assert.notEqual(before, await oneTime());
  report.stage = "node_reinstall";
  await created.click();
  const number = await page.locator("#node-id").innerText();
  await page.locator('[data-editor-pane="access"]').click();
  await layout();
  await page.locator("#reinstall").click();
  await page.locator("#node-panel").waitFor({ state: "hidden" });
  assert.equal(await page.locator("#install-title").innerText(), `重新安装节点 #${number}`);
  assert.match(await page.locator("#install-intro").innerText(), /仍是「Disposable」/);
  assert.equal(await page.locator("#install-command").inputValue(), "");
  await page.locator("#install-generate").click();
  await page.waitForFunction(() =>
    document.querySelector("#install-dialog [data-dialog-notice]").textContent.includes("安装命令已生成"),
  );
  assert.match(await page.locator("#install-state").innerText(), /只能用一次，有效到/);
  const reinstall = (await page.locator("#install-command").inputValue()).match(/ ([A-Za-z0-9_-]{43})$/)[1];
  assert.notEqual(reinstall, command[3]);
  await layout();
  const machine = {
    method: "POST",
    headers: { Authorization: `Bearer ${reinstall}`, "Content-Type": "application/x-www-form-urlencoded" },
    body: "name=another-host",
  };
  const back = await fetch(fixture.url + "/agent/v1/enroll", machine);
  assert.equal(back.status, 201);
  assert.match(await back.text(), new RegExp(`^id=${number}$`, "m"));
  assert.equal((await fetch(fixture.url + "/agent/v1/enroll", machine)).status, 401);
  await page.locator("#install-dialog [data-close-dialog]").click();
  await page.waitForFunction(() => document.querySelector("#install-command").value === "");
  assert.equal(await page.locator("#install-title").textContent(), "接入节点");
  await page.locator("#refresh").click();
  await created.click();
  assert.equal(await page.locator("#node-id").innerText(), number);
  assert.equal(await page.locator("#settings-form [name=private_note]").inputValue(), "private note");
  await page.locator("#node-panel [data-close-dialog]").first().click();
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
  assert.equal(streams, 0);
  report.ok = true;
  report.stage = "complete";
} catch {
  process.exitCode = 1;
} finally {
  if (browser) await browser.close();
  process.stdout.write(JSON.stringify(report));
}
