// Optional helper for TestNetworkBrowserEndToEnd. All API and static requests
// use the real monitor handlers; no routes or timers are mocked.
import assert from "node:assert/strict";
import {pathToFileURL} from "node:url";

let input = "";
for await (const chunk of process.stdin) input += chunk;
const fixture = JSON.parse(input); input = "";
const report = {ok: false, stage: "launch", completed: [], refreshes: 0};
let browser;
try {
  const url = fixture.url ?? fixture.base_url;
  const {chromium} = await import(pathToFileURL(process.env.PLAYWRIGHT_MODULE).href);
  browser = await chromium.launch({headless: true, executablePath: process.env.BROWSER_EXECUTABLE});
  const context = await browser.newContext({viewport: {width: 1440, height: 1000}, colorScheme: "light"});
  await context.addCookies([{...fixture.cookie, url, httpOnly: true, sameSite: "Strict"}]);
  const page = await context.newPage(); page.setDefaultTimeout(15000);
  let errors = 0, writes = 0;
  page.on("pageerror", () => errors++);
  page.on("request", request => {
    const path = new URL(request.url()).pathname;
    if (path.startsWith("/api/admin/v1/") && request.method() !== "GET" && path !== "/api/admin/v1/logout") writes++;
  });
  const row = page.locator("#node-list tr").filter({has: page.getByRole("button", {name: fixture.node_name ?? "Network private node", exact: true})});
  const detail = page.locator("#node-details");
  const detailValue = label => detail.locator(".fa-detail-list > div").filter({has: page.locator("dt").getByText(label, {exact: true})}).locator("dd");
  async function layout(scope) {
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 2), false);
    assert.equal(await page.locator(scope).evaluate(root => [...root.querySelectorAll("*")].some(element => element.getClientRects().length && element.scrollWidth > element.clientWidth + 2 && getComputedStyle(element).overflowX === "visible")), false);
  }
  async function waitForRefresh() {
    const previous = await page.locator("#snapshot-at").innerText();
    const response = await page.waitForResponse(response => new URL(response.url()).pathname === "/api/admin/v1/nodes" && response.request().method() === "GET", {timeout: 15000});
    assert.equal(response.status(), 200);
    await page.waitForFunction(previous => document.querySelector("#snapshot-at").textContent !== previous, previous);
    report.refreshes++;
  }
  report.stage = "directory";
  await page.goto(url + "/admin/#nodes"); await row.waitFor();
  assert.equal(await row.locator('[data-cell="ipv4"]').innerText(), "8.8.8.8 · 公网出口");
  assert.equal(await row.locator('[data-cell="ipv4"]').getAttribute("data-state"), "fresh");
  report.completed.push("directory_public_egress");
  assert.equal(await row.locator('[data-cell="ipv6"]').innerText(), "—");
  report.completed.push("independent_family_fallback");

  report.stage = "detail";
  await row.locator('[data-node-action="settings"]').first().click();
  await page.locator('[data-editor-pane="resources"]').click();
  await detail.getByRole("heading", {name: "节点地址", exact: true}).waitFor();
  assert.equal(await detailValue("显示 IPv4").innerText(), "8.8.8.8 · 公网出口");
  assert.equal(await detailValue("本机 IPv4").innerText(), "10.0.2.2 · 内网");
  assert.equal(await detailValue("公网出口 IPv4").innerText(), "8.8.8.8 · 新鲜");
  assert.notEqual(await detailValue("IPv4 最近成功").innerText(), "—");
  assert.notEqual(await detailValue("IPv4 最近尝试").innerText(), "—");
  assert.equal(await detailValue("IPv4 查询方式 / 原因").innerText(), "HTTPS 查询 / —");
  assert.match(await detailValue("IPv6 查询方式 / 原因").innerText(), /查询失败/);
  assert.equal(await detailValue("连接来源地址").innerText(), "127.0.0.1");
  assert.equal(await detailValue("连接来源方式").innerText(), "直接连接对端");
  assert.notEqual(await detailValue("连接建立时间").innerText(), "—");
  report.completed.push("address_detail_sources");
  await layout("#editor-resources");
  await page.locator("#editor-cancel").click();

  report.stage = "search";
  const search = page.locator("#node-search");
  for (const query of ["8.8.8.8", "10.0.2.2", "127.0.0.1"]) {
    await search.fill(query); assert(await row.isVisible());
    assert.equal(await page.locator("#nodes-empty").isVisible(), false);
  }
  await search.fill("no_matching_fixture_address");
  assert.equal(await row.isVisible(), false); assert(await page.locator("#nodes-empty").isVisible());
  await search.fill("8.8.8.8"); report.completed.push("admin_address_search");

  report.stage = "refresh_focus";
  await search.focus(); await search.evaluate(input => input.setSelectionRange(2, 5));
  await waitForRefresh();
  assert.equal(await search.inputValue(), "8.8.8.8");
  assert.equal(await search.evaluate(input => document.activeElement === input && input.selectionStart === 2 && input.selectionEnd === 5), true);
  assert(await row.isVisible()); report.completed.push("refresh_preserves_focus");

  report.stage = "editor_draft";
  await row.locator('[data-node-action="settings"]').first().click();
  const name = page.locator('#settings-form [name="name"]');
  await name.fill("Unsubmitted address draft"); await name.focus();
  await waitForRefresh();
  assert.equal(await name.inputValue(), "Unsubmitted address draft");
  assert.equal(await name.evaluate(input => document.activeElement === input), true);
  assert.equal(writes, 0); report.completed.push("editor_draft_preserved");
  await page.locator('[data-editor-pane="resources"]').click(); await layout("#editor-resources");
  await page.locator("#editor-cancel").click();
  assert.equal(await row.locator('[data-cell="ipv4"]').innerText(), "8.8.8.8 · 公网出口");
  assert.equal(await page.locator(".fa-directory-scroll").evaluate(element => element.getBoundingClientRect().right > window.innerWidth + 2), false);
  report.completed.push("desktop_layout");

  report.stage = "mobile_layout";
  await page.setViewportSize({width: 390, height: 900}); await page.emulateMedia({colorScheme: "dark"});
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 2), false);
  assert.equal(await page.locator(".fa-directory-scroll").evaluate(element => element.getBoundingClientRect().right > window.innerWidth + 2), false);
  await row.locator('[data-node-action="settings"]').first().click();
  await page.locator('[data-editor-pane="resources"]').click(); await layout("#editor-resources");
  assert.equal(await page.locator("#node-panel").evaluate(element => element.getBoundingClientRect().right > window.innerWidth + 2), false);
  report.completed.push("mobile_layout");
  await page.locator("#editor-cancel").click();

  report.stage = "logout";
  await page.locator("#logout").click(); await page.locator("#login-panel").waitFor();
  assert.equal(await page.locator("#node-list").innerText(), "");
  assert.equal(await detail.innerText(), ""); assert.equal(await search.inputValue(), "");
  assert.equal(await name.inputValue(), "");
  const visible = await page.locator("body").innerText();
  for (const address of ["8.8.8.8", "10.0.2.2", "127.0.0.1"]) assert.equal(visible.includes(address), false);
  assert.equal(errors, 0); assert.equal(writes, 0); report.completed.push("logout_clears_addresses");
  report.ok = true; report.stage = "complete";
} catch {
  // Exception text can contain cookies, private DOM or request values.
  process.exitCode = 1;
} finally {
  await browser?.close(); process.stdout.write(JSON.stringify(report));
}
