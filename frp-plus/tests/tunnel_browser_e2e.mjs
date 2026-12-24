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
  report.stage = "public_regions";
  await page.goto(fixture.url + "/");
  const regions = page.locator("#node-region-filter");
  await regions.getByRole("button", { name: /地域 东京/ }).waitFor();
  assert.deepEqual(await regions.locator("button").allTextContents(), ["全部", "香港", "东京"]);
  const names = page.locator("#node-list a[data-value=name]:visible");
  assert.deepEqual(await names.allTextContents(), ["Tunnel browser fixture", "Gone node"]);
  await regions.getByRole("button", { name: /地域 东京/ }).click();
  assert.deepEqual(await names.allTextContents(), ["Gone node"]);
  await page.reload();
  await page.locator("#node-list a[data-value=name]:visible", { hasText: "Gone node" }).waitFor();
  assert.equal(await names.count(), 1);
  assert(!(await page.content()).includes("left-behind"));
  await names.click();
  await page.locator("#node-detail [data-value=region]", { hasText: "东京" }).waitFor();
  streams = 0;
  report.stage = "dashboard";
  await page.goto(fixture.url + "/admin/#dashboard");
  await visible("#tunnel-dashboard svg");
  assert.deepEqual(await nav.evaluateAll((a) => a.map((n) => n.dataset.adminView)), [
    "dashboard",
    "tunnels",
    "lines",
    "nodes",
  ]);
  assert.match(await page.locator("#tunnel-dashboard").innerText(), /已连主控的节点\s+1 \/ 2/);
  await visible("#calendar-days button");
  await layout();
  report.stage = "live_refresh";
  // The page reads as often as the nodes report, once a second here: three
  // joined points need three reads in a row.
  await page.waitForFunction(
    () => (document.querySelector("#tunnel-dashboard .fp-rx path")?.getAttribute("d").match(/L/g) || []).length >= 2,
  );
  assert(reads >= 3);
  const lines = page.locator("#tunnel-live .fp-line"),
    events = page.locator("#tunnel-events li"),
    trends = () => page.waitForFunction(() => document.querySelectorAll("#tunnel-trend svg").length === 2),
    heading = () => page.locator("#tunnel-trend h2").innerText();
  report.stage = "regions";
  await page.locator("#tunnel-dashboard a").click();
  await visible("#tunnel-events li");
  assert.deepEqual(await page.locator("#tunnel-live .fp-line a").allTextContents(), ["香港", "东京"]);
  // Both nodes came up with their frpc, one of them left again.
  assert.equal(await events.count(), 5);
  await trends();
  assert.match(await heading(), /全部地域/);
  await page.locator("#tunnel-trend-window").selectOption("6h");
  await trends();
  await page.locator("#tunnel-live .fp-line a", { hasText: "香港" }).click();
  report.stage = "region";
  await page.locator("#tunnel-live .fp-line a", { hasText: "Tunnel browser fixture" }).waitFor();
  assert.equal(await lines.count(), 1);
  assert.match(page.url(), /#tunnels\/region\/hk$/);
  await visible("#tunnel-events li");
  assert.equal(await events.count(), 2);
  await trends();
  assert.match(await heading(), /地域趋势/);
  assert.match(await lines.first().innerText(), /已连主控/);
  await lines.first().locator("a").click();
  report.stage = "node";
  await page.getByRole("link", { name: "browser-tcp", exact: true }).waitFor();
  assert.equal(await lines.count(), 3);
  assert.match(await lines.filter({ hasText: "broken" }).innerText(), /失败[\s\S]*port already used/);
  // Node 1 of region 1 owns 21010 to 21019.
  assert.match(await lines.filter({ hasText: "browser-tcp" }).innerText(), /端口 6000 不在本节点的号段 21010–21019 内/);
  assert.doesNotMatch(await lines.filter({ hasText: "dns" }).innerText(), /号段/);
  const search = page.locator("#tunnel-live input");
  await search.fill("browser");
  assert.equal(await lines.count(), 1);
  await visible("#tunnel-events li");
  await trends();
  assert.match(await heading(), /节点趋势/);
  await lines.first().locator("a").click();
  report.stage = "tunnel";
  await visible("#tunnel-live .fp-entries code");
  assert.equal(await page.locator("#tunnel-live .fp-entries code").innerText(), "tcp://hk.example.invalid:6000");
  assert.match(page.url(), /#tunnels\/node\/1\/browser-tcp$/);
  report.stage = "history";
  await trends();
  assert.match(await heading(), /隧道趋势/);
  assert.match(await page.locator("#tunnel-trend").innerText(), /近似值/);
  assert.equal(await page.locator("#tunnel-events").count(), 0);
  await page.locator("#tunnel-trend details").first().locator("summary").click();
  assert((await page.locator("#tunnel-trend tbody tr").count()) > 0);
  await page.locator("#tunnel-trend details").first().locator("summary").click();
  report.stage = "mobile";
  await page.emulateMedia({ colorScheme: "dark" });
  await page.setViewportSize({ width: 390, height: 900 });
  await layout();
  report.stage = "window";
  const trend = (r) =>
    r.url().includes("/tunnels/history?") && r.url().includes("window=7d") && r.url().includes("node_id=1&tunnel=browser-tcp");
  const request = page.waitForResponse(trend);
  await page.locator("#tunnel-trend-window").selectOption("7d");
  assert.equal((await request).status(), 200);
  await trends();
  report.stage = "history_refresh";
  // Let the actual 30 s timer refresh the trend. The tunnel and the chosen
  // window must stay as they are.
  assert.equal((await page.waitForResponse(trend, { timeout: 40000 })).status(), 200);
  await trends();
  assert.equal(await page.locator("#tunnel-trend-window").inputValue(), "7d");
  report.stage = "absent_tunnel";
  // A name the node no longer has still has its page and its trend.
  await page.evaluate(() => {
    location.hash = location.hash.replace(/[^/]+$/, "retired-tunnel");
  });
  await page.getByText("节点当前没有这条隧道").waitFor();
  await page.getByText("本时段还没有可用样本").first().waitFor();
  await page.goBack();
  await visible("#tunnel-live .fp-entries code");
  report.stage = "back";
  await page.goBack();
  await visible("#tunnel-events li");
  assert.match(await heading(), /节点趋势/);
  await layout();
  await navigate("tunnels");
  report.stage = "gone_node";
  await page.locator("#tunnel-live .fp-line a", { hasText: "东京" }).click();
  await page.locator("#tunnel-live .fp-line a", { hasText: "Gone node" }).click();
  await page.getByRole("link", { name: "left-behind", exact: true }).waitFor();
  assert.match(await page.locator("#tunnel-live").innerText(), /节点离线，显示最后一次上报/);
  assert.match(await lines.first().innerText(), /4\.0 KiB[\s\S]*未知/);
  await layout();
  report.stage = "lines";
  await navigate("lines");
  const card = (name) => page.locator("#line-list > .fp-section", { has: page.getByRole("heading", { name, exact: true }) }),
    short = card("Short line"),
    long = card("Long line"),
    adding = card("添加转发"),
    listed = card("已有转发").locator("tbody tr"),
    add = adding.getByRole("button", { name: "添加并生效" });
  await short.waitFor();
  await layout();
  // The lines are watched before they carry anything.
  assert.match(await short.innerText(), /线路正常 · 45 ms[\s\S]*到主控 45 ms[\s\S]*已持续 10 分/);
  assert.match(await long.innerText(), /Gone node 离线/);
  assert.match(await card("已有转发").innerText(), /还没有转发/);
  assert.equal(await add.count(), 0);
  // Behind this entry every step has one choice, down to the port.
  await adding.getByRole("button", { name: "Tunnel browser fixture" }).click();
  assert.deepEqual(await adding.locator('[aria-pressed="true"]').allTextContents(), ["Tunnel browser fixture", "直达主控", "东京", "Gone node"]);
  assert(await adding.getByRole("checkbox", { name: "left-behind 22025" }).isChecked());
  assert.match(await adding.innerText(), /Tunnel browser fixture → 东京主控 → Gone node\s+线路正常/);
  await adding.getByRole("checkbox").uncheck();
  assert.equal(await add.isVisible(), false);
  await adding.getByRole("checkbox").check();
  await layout();
  await add.click();
  await listed.filter({ hasText: "已生效" }).waitFor();
  assert.match(await listed.innerText(), /192\.0\.2\.10:22025\s+Short line[\s\S]*Gone node · left-behind[\s\S]*2\.0 MiB[\s\S]*已生效/);
  assert.match(await adding.innerText(), /left-behind 22025\s*已转发/);
  await layout();
  // The other entry is away: the order stands and waits for it.
  await adding.getByRole("button", { name: "Gone node" }).first().click();
  assert(await adding.getByRole("checkbox", { name: "Shadowsocks 21018" }).isChecked());
  await add.click();
  await page.getByText("已添加，几秒内生效。Gone node 离线，重新连上后才会生效。").waitFor();
  await listed.filter({ hasText: "Gone node 离线" }).waitFor();
  assert.equal(await listed.count(), 2);
  const remove = page.getByRole("button", { name: "删除 Long line 的端口 21018" });
  let question = "";
  page.once("dialog", (dialog) => { question = dialog.message(); return dialog.dismiss(); });
  await remove.click();
  assert.equal(question, "停止在「Long line」上转发 21018？Gone node 离线，重新连上后才会停止转发。");
  assert.equal(await listed.count(), 2);
  page.once("dialog", (dialog) => dialog.accept());
  await remove.click();
  await remove.waitFor({ state: "detached" });
  assert.equal(await listed.count(), 1);
  const history = short.locator("details", { hasText: "历史趋势" });
  await history.locator("summary").first().click();
  await history.getByText(/中断 1 次，共 1 分 0 秒/).waitFor();
  assert.equal(await history.locator("figure svg").count(), 3);
  assert.match(await history.innerText(), /到主控的延迟[\s\S]*最近有效值 4\d ms/);
  const week = page.waitForResponse((r) => r.url().includes("node_id=1&line=Short+line&window=7d"));
  await history.getByLabel("趋势时段").selectOption("7d");
  assert.equal((await week).status(), 200);
  await history.getByText(/中断 1 次/).waitFor();
  await layout();
  // The figures move on.
  const moving = await listed.innerText();
  await page.waitForFunction((old) => document.querySelector("#line-list tbody tr").innerText !== old, moving);
  await page.evaluate(() => {
    location.hash = "#tunnels/node/2/left-behind";
  });
  await visible("#tunnel-live .fp-entries code");
  assert.deepEqual(await page.locator("#tunnel-live .fp-entries code").allTextContents(), ["tcp://192.0.2.2:22025", "tcp://192.0.2.10:22025（Short line）"]);
  await navigate("dashboard");
  await visible("#tunnel-dashboard svg");
  await layout();
  await page.setViewportSize({ width: 1440, height: 1000 });
  report.stage = "node_create";
  await navigate("nodes");
  // Away from the live figures the page falls back to its ten-second pace.
  const settled = reads;
  await page.waitForTimeout(2500);
  assert(reads - settled <= 1);
  const rows = page.locator("#node-list tr:visible");
  assert.equal(await rows.count(), 2);
  report.stage = "node_ports";
  await page.getByRole("button", { name: "Tunnel browser fixture", exact: true }).click();
  await page.locator('#editor-tools [data-editor-pane="ports"]').click();
  const ports = page.locator("#ports-table tbody tr");
  assert.equal(await ports.count(), 10);
  assert.match(await ports.nth(8).innerText(), /21018\s+Shadowsocks\s+dns（UDP）/);
  assert.match(await page.locator("#ports-outside").innerText(), /browser-tcp（TCP）使用 6000/);
  assert.equal(await page.locator("#ports-result").isVisible(), false);
  await ports.nth(2).getByRole("button").click();
  const config = await page.locator("#ports-config").inputValue();
  assert.match(config, /user = "node-1"[\s\S]*name = "ssh"[\s\S]*localPort = 22\nremotePort = 21012/);
  await page.setViewportSize({ width: 390, height: 900 });
  await layout();
  await page.setViewportSize({ width: 1440, height: 1000 });
  // The table follows the snapshot, the lines being copied stay.
  await page.waitForResponse((r) => r.url().endsWith("/api/admin/v1/nodes") && r.ok(), { timeout: 15000 });
  assert.equal(await page.locator("#ports-config").inputValue(), config);
  await page.locator("#node-panel [data-close-dialog]").first().click();
  await page.waitForFunction(() => document.querySelector("#ports-config").value === "");
  // Shadowsocks comes with the key of the monitor's configuration, twice.
  await page.getByRole("button", { name: "Gone node", exact: true }).click();
  await page.locator('#editor-tools [data-editor-pane="ports"]').click();
  await ports.nth(8).getByRole("button").click();
  await visible("#ports-result");
  const keys = [...(await page.locator("#ports-config").inputValue()).matchAll(/^password = "(.*)"$/gm)].map((match) => match[1]);
  assert.deepEqual(keys, ["B".repeat(43) + "=", "B".repeat(43) + "="]);
  await page.locator("#node-panel [data-close-dialog]").first().click();
  await page.waitForFunction(() => document.querySelector("#ports-config").value === "");
  report.stage = "node_create";
  await page.locator("#node-region").selectOption("tyo");
  assert.equal(await rows.count(), 1);
  assert.match(await rows.first().innerText(), /Gone node[\s\S]*东京/);
  await page.locator(".fa-onboard summary").click();
  await page.locator("#install-node").click();
  // The dialog starts in the region the list shows.
  assert.equal(await page.locator("#install-region").inputValue(), "tyo");
  await page.locator("#install-region").selectOption("hk");
  assert.equal(await page.locator("#install-command").inputValue(), "");
  assert.match(await page.locator("#install-state").innerText(), /香港还没有安装密钥/);
  await page.locator("#install-generate").click();
  // The notice appears once the page has read the snapshot again and is no
  // longer busy; closing the dialog is ignored before that.
  await page.waitForFunction(() =>
    document.querySelector("#install-dialog [data-dialog-notice]").textContent.includes("安装命令已生成"),
  );
  const command = (await page.locator("#install-command").inputValue()).match(
    /^curl -fsSL (\S+)\/install\/agent\.sh \| sh -s -- (\S+) ([A-Za-z0-9_-]{43})$/,
  );
  assert(command && command[1] === fixture.url && command[2] === fixture.url);
  assert.match(await page.locator("#install-state").innerText(), /香港的安装密钥生成于/);
  // The machine that runs the command registers itself; this is the request
  // its install script sends.
  const registration = await fetch(fixture.url + "/agent/v1/enroll", {
    method: "POST",
    headers: { Authorization: `Bearer ${command[3]}`, "Content-Type": "application/x-www-form-urlencoded" },
    body: "name=Disposable",
  });
  assert.equal(registration.status, 201);
  const answer = await registration.text();
  assert.match(answer, /^frp_addr=hk\.example\.invalid$/m);
  const before = answer.match(/^token=(.+)$/m)[1];
  // A command on screen belongs to the region it was generated for.
  await page.locator("#install-region").selectOption("relay");
  assert.equal(await page.locator("#install-command").inputValue(), "");
  assert.match(await page.locator("#install-intro").innerText(), /不连接主控/);
  assert.match(await page.locator("#install-state").innerText(), /转发机还没有安装密钥/);
  await page.locator("#install-generate").click();
  await page.waitForFunction(() => document.querySelector("#install-command").value !== "" && !document.querySelector("#install-generate").disabled);
  assert.match(await page.locator("#install-state").innerText(), /转发机的安装密钥生成于/);
  const relay = await fetch(fixture.url + "/agent/v1/enroll", {
    method: "POST",
    headers: { Authorization: `Bearer ${(await page.locator("#install-command").inputValue()).split(" ").at(-1)}`, "Content-Type": "application/x-www-form-urlencoded" },
    body: "name=Front",
  });
  assert.equal(relay.status, 201);
  assert.doesNotMatch(await relay.text(), /frp_/);
  await page.locator("#install-region").selectOption("tyo");
  assert.equal(await page.locator("#install-command").inputValue(), "");
  await page.locator("#install-dialog [data-close-dialog]").click();
  // The dialog's close event, which clears the command, fires after the click returns.
  await page.waitForFunction(() => document.querySelector("#install-command").value === "");
  await page.locator("#node-region").selectOption("relay");
  await page.locator("#refresh").click();
  const front = page.getByRole("button", { name: "Front", exact: true });
  await front.click();
  assert.equal(await rows.count(), 1);
  assert.match(await rows.first().innerText(), /转发机[\s\S]*隐藏/);
  // It has no ports of its own.
  assert.equal(await page.locator('[data-editor-pane="ports"]').isVisible(), false);
  await page.locator('[data-editor-pane="resources"]').click();
  assert.match(await page.locator("#node-details").innerText(), /类型\s+转发机/);
  await page.locator("#node-panel [data-close-dialog]").first().click();
  await page.locator("#node-region").selectOption("");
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
  assert.match(await page.locator("#install-intro").innerText(), /仍是香港的「Disposable」/);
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
  await navigate("tunnels");
  await visible("#tunnel-events li");
  await page.locator("#logout").click();
  await visible("#login-panel");
  for (const selector of ["#tunnel-live", "#tunnel-path", "#tunnel-dashboard", "#tunnel-history", "#node-list"])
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
