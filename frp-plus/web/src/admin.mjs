import {adminClient, errorText, fieldText} from "./admin-data.mjs";
import {settingsRequest, gibInput, localDateInput, localDay, todayText, planText, dateTime} from "./node-settings.mjs";
import {sessionLabels, freshnessLabels, bytes, decimal, percent, percentage, capacity, timeText, dateTimeText, el} from "./format.mjs";
import {overview, filterAdminNodes, expiryCalendar} from "./admin-overview.mjs";
import {directoryRow} from "./admin-directory.mjs";
import {RELAY, isRelay} from "./node-data.mjs";
import {saveNodeChanges, retainAcknowledgedSettings} from "./admin-editor.mjs";
import {createTunnelView} from "./admin-tunnels.mjs";
import {frpState} from "./admin-tunnels-data.mjs";
import {isShadowsocks, portPlan, range, tunnelConfig} from "./admin-ports.mjs";
import {createLineView} from "./admin-lines.mjs";

const $ = id => document.getElementById(id);
const client = adminClient({onExpired: () => locked("管理会话已失效，请重新登录。")});
let loggedIn = false, busy = false, snapshot = null, selectedID = null, poll = null, pendingAction = null, refreshing = false, snapshotEpoch = 0, settingsRevision = null, settingsDirty = false;
let liveView = false, renderedAt = 0;
const cards = new Map();
let calendarMonth = new Date(new Date().getFullYear(), new Date().getMonth(), 1), calendarDay = null;
let settingsNeedsReload = false;
// The node whose reinstall command the install dialog generates, null while the
// dialog adds a new node. expiresAt is set once its command has been generated.
let reinstall = null;
const acknowledgedSettings = new Map();
const tunnels = createTunnelView({request: client.request});
const lines = createLineView($("line-list"), {copy: copyConfig, request: client.request});
const safe = raw => typeof raw === "string" || (typeof raw === "number" && Number.isFinite(raw)) ? String(raw) : "—";
function notice(text, state = "ready") {
  for (const box of [$("notice"), ...document.querySelectorAll("[data-dialog-notice]")]) { box.hidden = true; box.textContent = ""; }
  const dialog = [...document.querySelectorAll("dialog[open]")].at(-1);
  const box = dialog?.querySelector("[data-dialog-notice]") ?? $("notice");
  box.textContent = text; box.dataset.state = state; box.hidden = !text;
}
function openDialog(id) { const dialog = $(id); dialog.hidden = false; if (!dialog.open) dialog.showModal(); }
function clearSecret() { $("secret-id").value = ""; $("secret-token").value = ""; $("credential-result").close(); $("credential-result").hidden = true; }
function showSecret(data) {
  closeNodeEditor();
  $("secret-id").value = data.id; $("secret-token").value = data.token; openDialog("credential-result");
  $("secret-token").focus(); $("secret-token").select();
}
// The command carries a key the server shows once: it leaves the page as soon
// as the dialog closes, and so does the node name.
function clearInstall() { $("install-command").value = ""; reinstall = null; renderInstall(); }
function openInstall(node = null) {
  clearInstall(); reinstall = node && {id: node.id, name: node.name, region: isRelay(node) ? node.region.name : `${node.region.name}的`, expiresAt: null};
  // Adding a node starts in the region the list is filtered by.
  if ($("node-region").value) $("install-region").value = $("node-region").value;
  renderInstall(); openDialog("install-dialog"); $(node ? "install-generate" : "install-region").focus();
}
// The options follow the configuration of the server and keep what is chosen.
function syncRegions() {
  const regions = snapshot?.regions ?? [];
  for (const [id, first] of [["node-region", [["", "全部地域"]]], ["install-region", []]]) {
    const field = $(id), options = [...first, ...regions.map(region => [region.id, region.name]), [RELAY, "转发机"]];
    if (field.options.length === options.length && options.every(([value, text], index) => field.options[index].value === value && field.options[index].text === text)) continue;
    const selected = field.value;
    field.replaceChildren(...options.map(([value, text]) => new Option(text, value)));
    field.value = options.some(([value]) => value === selected) ? selected : options[0]?.[0] ?? "";
  }
}
function renderInstall() {
  const relay = !reinstall && $("install-region").value === RELAY;
  $("install-title").textContent = reinstall ? `重新安装节点 #${reinstall.id}` : "接入节点";
  $("install-intro").textContent = reinstall
    ? `在要安装的 Linux 机器或 Apple 芯片的 Mac 上执行，需要 root 或 sudo 权限。装好后仍是${reinstall.region}「${reinstall.name}」，原来的令牌同时失效。机器上还装着节点程序的，先卸载。`
    : `在要接入的 Linux 机器或 Apple 芯片的 Mac 上执行安装命令，需要 root 或 sudo 权限。${relay
      ? "转发机只为线路转发端口，不连接主控，没有隧道。装好后自动出现在列表里，名称先用主机名，默认不公开。"
      : "装好后节点自动出现在列表里，名称先用主机名，默认公开。"}`;
  $("install-region-field").hidden = !!reinstall;
  if (reinstall) {
    const until = reinstall.expiresAt;
    $("install-state").textContent = until ? `命令只能用一次，有效到 ${dateTimeText(until)}。` : "命令只能用一次，一小时内有效。执行之前，节点现有的连接不受影响。";
    $("install-generate").textContent = until ? "重新生成，旧命令失效" : "生成重装命令";
    return;
  }
  const region = relay ? {name: "转发机", enrollment_at: snapshot?.relay_enrollment_at} : snapshot?.regions.find(item => item.id === $("install-region").value);
  const at = region?.enrollment_at;
  $("install-state").textContent = at ? `${region.name}的安装密钥生成于 ${dateTimeText(at)}。重新生成后旧命令立即失效，已装好的节点不受影响。` : region ? `${region.name}还没有安装密钥。` : "";
  $("install-generate").textContent = at ? "重新生成，旧命令失效" : "生成安装命令";
}
function locked(message = "请使用 GitHub 登录。", disabled = false) {
  for (const dialog of document.querySelectorAll("dialog[open]")) dialog.close();
  client.clear(); loggedIn = false; refreshing = false; clearTimeout(poll);
  snapshotEpoch++; snapshot = null; selectedID = null; pendingAction = null; renderedAt = 0;
  tunnels.clear(); lines.clear();
  $("admin-login").textContent = "GitHub";
  clearSecret(); clearInstall(); cards.clear(); $("node-list").replaceChildren(); $("node-details").replaceChildren();
  $("settings-form").reset(); settingsRevision = null; settingsDirty = false; $("node-search").value = "";
  $("node-region").value = "";
  settingsNeedsReload = false; acknowledgedSettings.clear(); $("node-filter").value = "all";
  syncDirectoryFilters();
  for (const id of ["attention-list", "calendar-days", "calendar-events"]) $(id).replaceChildren();
  for (const count of document.querySelectorAll("[data-overview-count]")) count.textContent = "—";
  for (const id of ["nav-node-count", "node-filter-count", "overview-updated", "attention-count", "expiry-task-copy", "calendar-caption", "calendar-month"]) $(id).textContent = "";
  calendarDay = null;
  $("expired-shortcut").hidden = true; $("expired-shortcut").textContent = "已到期";
  $("node-name-label").textContent = ""; $("node-id").textContent = ""; $("node-session").textContent = "";
  for (const id of ["settings-current", "settings-status", "snapshot-at", "node-count", "confirm-copy"]) $(id).textContent = "";
  $("node-panel").hidden = true; $("confirm-action").hidden = true; $("workspace").hidden = true; $("logout").hidden = true; $("login-panel").hidden = false; $("github-login").hidden = disabled;
  notice(message, disabled ? "error" : "ready");
}
async function unlocked() {
  loggedIn = true; $("login-panel").hidden = true; $("workspace").hidden = false; $("logout").hidden = false;
  notice("已登录，正在获取私有快照…");
  await refreshNodes();
  if (loggedIn) showView();
}
// The dashboard and the tunnel page show live rates, so while one of them is on
// screen the snapshot is read as often as the nodes report, otherwise every ten
// seconds.
function schedule() {
  clearTimeout(poll);
  if (loggedIn) poll = setTimeout(() => refreshNodes(false, true), liveView && !document.hidden ? Math.min(10, snapshot?.interval_seconds ?? 5) * 1000 : 10000);
}
async function refreshNodes(force = false, timed = false) {
  if (!loggedIn || (refreshing && !force)) return;
  const generation = ++snapshotEpoch;
  refreshing = true; clearTimeout(poll);
  try {
    const raw = await client.request("/api/admin/v1/nodes");
    if (!loggedIn || generation !== snapshotEpoch) return;
    tunnels.update(raw); lines.update(raw);
    // A timed read between two redraws only moves the tunnel figures. Node cards,
    // reminders and the calendar keep their ten-second pace.
    if (timed && Date.now() - renderedAt < 10000) return;
    const next = retainAcknowledgedSettings(raw, acknowledgedSettings);
    renderedAt = Date.now();
    snapshot = next;
    syncRegions(); renderNodes(); renderInstall();
    if (next.credentials_state === "degraded") notice("节点配置暂不可用，请检查服务端后再操作。", "error");
    else if (!document.querySelector("dialog[open]")) notice("");
    return next;
  } catch (error) {
    // The next successful read redraws everything, which also clears this notice.
    if (loggedIn && generation === snapshotEpoch) { renderedAt = 0; notice(`${errorText(error)}${snapshot ? " 当前显示上次成功快照。" : " 尚无可用快照。"}`, "error"); }
  }
  finally { if (generation === snapshotEpoch) { refreshing = false; schedule(); } }
}
function rowList(items) {
  const dl = el("dl", undefined, "fa-detail-list");
  for (const [label, text] of items) { const row = el("div"); row.append(el("dt", label), el("dd", safe(text))); dl.append(row); }
  return dl;
}
function renderNodes() {
  const nodes = snapshot.nodes, known = new Set(nodes.map(node => node.id));
  for (const [id, card] of cards) if (!known.has(id)) { card.remove(); cards.delete(id); }
  for (const node of nodes) {
    let row = cards.get(node.id);
    if (!row) {
      row = $("admin-node-row").content.firstElementChild.cloneNode(true);
      for (const button of row.querySelectorAll("[data-node-action]")) button.addEventListener("click", () => selectNode(node.id, button.dataset.nodeAction));
      cards.set(node.id, row); $("node-list").append(row);
    }
    const put = (key, value) => { row.querySelector(`[data-cell="${key}"]`).textContent = value; };
    const data = directoryRow(node);
    put("name", node.name); put("summary", data.summary);
    put("ipv4", data.ipv4); put("ipv6", data.ipv6);
    put("session", data.session);
    const session = row.querySelector('[data-cell="session"]'); session.dataset.state = node.session;
    session.title = `${sessionLabels[node.session]} · ${freshnessLabels[node.freshness]}`;
    put("plan", data.plan.text); row.querySelector('[data-cell="plan"]').title = data.plan.title;
    const meter = row.querySelector("[data-plan-meter]");
    meter.max = 100; meter.hidden = data.plan.meter === null; meter.title = data.plan.title;
    meter.setAttribute("aria-label", `${node.name} · 套餐用量`);
    if (data.plan.meter === null) { meter.removeAttribute("value"); meter.removeAttribute("aria-valuetext"); }
    else { meter.value = data.plan.meter; meter.setAttribute("aria-valuetext", data.plan.text); }
    put("expires", data.expires.text);
    const expires = row.querySelector('[data-cell="expires"]'); expires.title = data.expires.title; expires.dataset.state = data.expires.state;
    for (const button of row.querySelectorAll("button")) {
      button.disabled = busy;
      if (button.title) button.setAttribute("aria-label", `${node.name} · ${button.title}`);
    }
  }
  $("node-count").textContent = nodes.length;
  $("nav-node-count").textContent = nodes.length;
  $("snapshot-at").textContent = `更新于 ${timeText(snapshot.generated_at)} · 每 10 秒同步`;
  if (selectedID && !known.has(selectedID)) selectNode(null); else renderDetail();
  filterNodes(); renderOverview();
}
function filterNodes() {
  const visible = new Set(filterAdminNodes(snapshot, {query: $("node-search").value, state: $("node-filter").value, region: $("node-region").value}).map(node => node.id)), count = visible.size;
  for (const [id, row] of cards) row.hidden = !visible.has(id);
  $("node-filter-count").textContent = `${count} / ${snapshot?.nodes.length ?? 0} 台节点`;
  syncDirectoryFilters();
  $("nodes-empty").hidden = count > 0;
  $("nodes-empty").textContent = snapshot?.nodes.length ? "没有匹配的节点，请调整地域、状态或搜索条件。" : "尚无节点，创建凭据后即可接入。";
}
function syncDirectoryFilters() {
  const current = $("node-filter").value;
  for (const button of document.querySelectorAll("[data-directory-filter]")) {
    const selected = button.dataset.directoryFilter === current;
    button.setAttribute("aria-pressed", String(selected));
    button.hidden = ["expired"].includes(button.dataset.directoryFilter) && !selected;
  }
}
function openNodeFilter(state) {
  $("node-filter").value = state; $("node-search").value = ""; $("node-region").value = "";
  filterNodes(); location.hash = "nodes"; showView();
}
function replaceList(box, children) {
  const focusKey = box.contains(document.activeElement) ? document.activeElement.dataset.focusKey : null;
  const scrollTop = box.scrollTop;
  box.replaceChildren(...children); box.scrollTop = scrollTop;
  if (focusKey) [...box.querySelectorAll("[data-focus-key]")].find(button => button.dataset.focusKey === focusKey)?.focus({preventScroll: true});
}
function nodeButton(node, pane = "settings", text = node.name, className = "fa-name") {
  const button = el("button", text, className); button.type = "button"; button.disabled = busy;
  button.dataset.focusKey = `${node.id}-${pane}`;
  button.addEventListener("click", () => selectNode(node.id, pane)); return button;
}
function renderOverview() {
  if (!snapshot) return;
  const summary = overview(snapshot), {counts} = summary;
  for (const count of document.querySelectorAll("[data-overview-count]")) count.textContent = counts[count.dataset.overviewCount] ?? "—";
  $("overview-updated").textContent = `更新于 ${timeText(snapshot.generated_at)} · 主机每 10 秒同步`;
  $("expiry-task-copy").textContent = counts.expired ? `另有 ${counts.expired} 个已到期，见下方需关注列表` : "检查续费时间";
  $("expired-shortcut").hidden = counts.expired === 0;
  $("expired-shortcut").textContent = `已到期 ${counts.expired}`;
  $("attention-count").textContent = `${summary.attention.length} 个节点`;
  const labels = {expired: "已到期", due: "7 天内到期", offline: "监控离线"};
  replaceList($("attention-list"), summary.attention.map(({node, reasons}) => {
    const row = el("div", undefined, "fa-attention-row"), content = el("div", undefined, "fa-attention-summary");
    content.append(nodeButton(node, "resources"));
    const details = [];
    if (reasons.includes("expired") || reasons.includes("due")) details.push(`${dateTime(node.settings.expires_at_ms)} 到期`);
    if (!details.length) details.push(`最近活动 ${dateTimeText(node.last_seen, "尚无报告")}`);
    content.append(el("small", details.join(" · ")));
    const badges = el("div", undefined, "fa-attention-reasons");
    for (const reason of reasons) { const badge = el("span", labels[reason], "wsk-badge"); badge.dataset.reason = reason; badges.append(badge); }
    content.append(badges); row.append(content, nodeButton(node, "settings", "查看", "wsk-button wsk-secondary fa-small-button"));
    return row;
  }));
  $("attention-empty").hidden = summary.attention.length > 0;
  $("attention-empty").textContent = counts.total === 0 ? "添加首个节点，开始查看运行状态与续费时间。" : "暂无离线或临近到期的节点。";
  renderCalendar();
}
function renderCalendar() {
  if (!snapshot) return;
  const year = calendarMonth.getFullYear(), month = calendarMonth.getMonth(), calendar = expiryCalendar(snapshot.nodes, year, month);
  const today = localDay(Date.now()), cells = [];
  $("calendar-month").textContent = `${year} 年 ${month + 1} 月`;
  for (let index = 0; index < calendar.offset; index++) cells.push(el("span"));
  for (const day of calendar.days) {
    const button = el("button", day.day, "fa-calendar-day"); button.type = "button"; button.disabled = busy;
    button.dataset.events = String(day.nodes.length > 0); button.dataset.focusKey = day.key;
    button.setAttribute("aria-label", `${year} 年 ${month + 1} 月 ${day.day} 日，${day.nodes.length} 个节点到期`);
    button.setAttribute("aria-pressed", String(calendarDay === day.key));
    if (day.key === today) button.setAttribute("aria-current", "date");
    button.addEventListener("click", () => { calendarDay = calendarDay === day.key ? null : day.key; renderCalendar(); }); cells.push(button);
  }
  replaceList($("calendar-days"), cells);
  const days = calendarDay ? calendar.days.filter(day => day.key === calendarDay) : calendar.days;
  const nodes = days.flatMap(day => day.nodes);
  $("calendar-caption").textContent = `${calendarDay ? `${Number(calendarDay.slice(-2))} 日` : "本月"} ${nodes.length} 个节点到期 · 浏览器时区`;
  replaceList($("calendar-events"), nodes.length ? nodes.map(node => {
    const row = el("div", undefined, "fa-calendar-event");
    row.append(nodeButton(node), el("small", new Date(node.settings.expires_at_ms).toLocaleString("zh-CN", {month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", hour12: false}))); return row;
  }) : [el("p", calendarDay ? "这一天没有已设置的到期时间。" : "本月没有已设置的到期时间。", "fa-muted")]);
}
function selectNode(id, pane = "settings") {
  const changed = selectedID !== id;
  selectedID = id; pendingAction = null; $("confirm-action").hidden = true;
  const node = snapshot?.nodes.find(item => item.id === id);
  $("node-panel").hidden = !node;
  if (!node) { closeNodeEditor(); return; }
  if (changed || !settingsDirty) loadSettings(node);
  if (changed) clearPorts();
  renderDetail(); showEditorPane(pane); openDialog("node-panel");
}
function discardNodeEditor() {
  selectedID = null; pendingAction = null; settingsRevision = null; settingsDirty = false; settingsNeedsReload = false;
  $("settings-form").reset(); $("node-details").replaceChildren(); $("confirm-action").hidden = true;
  clearPorts(); for (const id of ["ports-intro", "ports-table", "ports-outside"]) $(id).replaceChildren();
  for (const id of ["node-name-label", "node-id", "node-session", "settings-current", "settings-status", "confirm-copy"]) $(id).textContent = "";
  $("node-panel").hidden = true;
  for (const details of $("node-panel").querySelectorAll("details")) details.open = false;
}
function closeNodeEditor() { $("node-panel").close(); discardNodeEditor(); }
function showEditorPane(pane) {
  const settingsPane = pane === "settings" || pane === "plan";
  for (const panel of document.querySelectorAll("[data-editor-panel]")) panel.hidden = panel.dataset.editorPanel !== (settingsPane ? "settings" : pane);
  for (const fieldset of document.querySelectorAll("[data-settings-pane]")) fieldset.hidden = fieldset.dataset.settingsPane !== pane;
  for (const button of document.querySelectorAll("[data-editor-pane]")) {
    const selected = button.dataset.editorPane === pane;
    button.setAttribute("aria-pressed", String(selected)); button.classList.toggle("wsk-is-active", selected);
  }
  $("editor-save").hidden = !settingsPane;
}
function showView() {
  const view = location.hash.slice(1).split("/")[0];
  const key = ["dashboard", "nodes", "tunnels", "lines"].includes(view) ? view : "dashboard";
  for (const panel of document.querySelectorAll("[data-admin-panel]")) panel.hidden = panel.dataset.adminPanel !== key;
  for (const link of document.querySelectorAll("[data-admin-view]")) {
    const selected = link.dataset.adminView === key;
    if (selected) link.setAttribute("aria-current", "page"); else link.removeAttribute("aria-current");
    link.classList.toggle("wsk-active", selected);
  }
  liveView = key !== "nodes";
  if (loggedIn) { tunnels.show(key); if (!busy) schedule(); }
}
function renderDetail() {
  const node = snapshot?.nodes.find(item => item.id === selectedID); if (!node) return;
  $("node-name-label").textContent = node.name; $("node-id").textContent = node.id;
  $("node-session").textContent = sessionLabels[node.session]; $("node-session").dataset.state = node.session;
  const today = todayText(node.traffic_today), plan = planText(node.traffic_plan);
  $("settings-current").textContent = `${plan.used} / ${plan.quota} · ${plan.note}`;
  if (node.settings?.config_revision !== settingsRevision) $("settings-status").textContent = "设置已被其他操作更新，请重新读取后保存。";
  const box = $("node-details"); box.replaceChildren();
  box.append(rowList([["今日接收 / 发送", `${today.rx} / ${today.tx}`], ["今日统计范围", today.note], ["套餐已用 / 额度", `${plan.used} / ${plan.quota}`], ["套餐计费", plan.note]]));
  // While the control database refuses writes, reports are not being counted.
  if (node.accounting_state === "degraded") box.append(el("p", "流量记账暂时无法写入，今日和套餐用量可能偏小。", "fa-muted"));
  box.append(rowList(isRelay(node) ? [["类型", node.region.name], ["线路", frpState(node)]] : [["地域", node.region.name], ["隧道", frpState(node)]]));
  box.append(rowList([["资源新鲜度", freshnessLabels[node.freshness]], ["最近资源报告", timeText(node.metrics_at)], ["监控最近活动", timeText(node.last_seen)]]));
  box.append(el("h3", "主机资源"));
  if (node.metrics) box.append(rowList([["CPU 使用率", percentage(percent(node.metrics.cpu))], ["内存用量", capacity(node.metrics.mem_used, node.metrics.mem_total)], ["硬盘用量", capacity(node.metrics.disk_used, node.metrics.disk_total)], ["主机接收速率", bytes(decimal(node.metrics.net_rx), true)], ["主机发送速率", bytes(decimal(node.metrics.net_tx), true)]]));
  else box.append(el("p", "尚未收到主机资源报告。", "fa-muted"));
  if (node.facts) box.append(rowList([["主机名", fieldText(node.facts.hostname)], ["系统 / 架构", `${fieldText(node.facts.os)} / ${fieldText(node.facts.arch)}`], ["内核", fieldText(node.facts.kernel)], ["CPU", fieldText(node.facts.cpu_name)], ["核心数", fieldText(node.facts.cpu_cores)], ["虚拟化", fieldText(node.facts.virt)], ["Agent 版本", fieldText(node.facts.agent_version)]]));
  else box.append(el("p", "主机详情将在节点首次报告后显示。", "fa-muted"));
  box.append(el("h3", "节点地址"), rowList([["出口 IPv4", node.network?.ipv4 ?? "—"], ["出口 IPv6", node.network?.ipv6 ?? "—"]]), el("p", "出口地址由节点向外部服务查询得到，需在节点配置中启用。", "fa-detail-note"));
  if (node.metrics) box.append(rowList([
    ["系统累计接收", bytes(decimal(node.metrics.net_rx_total))],
    ["系统累计发送", bytes(decimal(node.metrics.net_tx_total))]
  ]));
  renderPorts(node);
}
function renderPorts(node) {
  // The ports of a relay are those of the lines.
  document.querySelector('[data-editor-pane="ports"]').hidden = isRelay(node);
  const plan = portPlan(node, snapshot.regions.find(region => region.id === node.region.id));
  $("ports-table").hidden = $("ports-outside").hidden = !plan;
  if (!plan) {
    $("ports-intro").textContent = "这个节点没有号段：编号超过 99，或配置里已没有它的地域。";
    clearPorts(); return;
  }
  // What an frpc that has not reported uses is not known.
  const known = node.frp ? node.frp.live ? "" : "节点离线，占用情况是最后一次上报的。" : "节点还没有上报隧道，占用情况未知。";
  $("ports-intro").textContent = `${node.region.name}的节点 #${node.id} 使用 ${range(plan.first)}，每个端口 TCP 和 UDP 都可以用。${known}`;
  const table = el("table", undefined, "wsk-table fa-table fa-ports-table"), head = el("tr"), body = el("tbody");
  for (const title of ["端口", "用途", "隧道"]) { const cell = el("th", title); cell.scope = "col"; head.append(cell); }
  for (const {port, use, tunnels: used} of plan.ports) {
    const row = el("tr"), cell = el("td");
    if (used.length) cell.textContent = used.map(tunnel => `${tunnel.name}（${tunnel.type.toUpperCase()}）`).join("、");
    else {
      const button = el("button", "生成配置", "wsk-button wsk-secondary fa-small-button");
      button.type = "button"; button.disabled = busy; button.dataset.focusKey = String(port);
      button.setAttribute("aria-label", `为端口 ${port} 生成配置`);
      button.addEventListener("click", () => showTunnelConfig(port));
      cell.append(button);
    }
    row.append(el("td", port), el("td", use), cell); body.append(row);
  }
  const top = el("thead"); top.append(head); table.append(top, body);
  replaceList($("ports-table"), [table]);
  $("ports-outside").replaceChildren(...plan.outside.map(tunnel => el("li", `${tunnel.name}（${tunnel.type.toUpperCase()}）使用 ${tunnel.port}，不在本节点的号段内。`)));
}
async function showTunnelConfig(port) {
  const id = selectedID, field = $("ports-config");
  let key = "";
  if (isShadowsocks(port)) {
    try { key = (await client.request("/api/admin/v1/shadowsocks")).password; }
    catch (error) { if (loggedIn) notice(errorText(error), "error"); return; }
    if (selectedID !== id) return;
  }
  field.value = tunnelConfig(port, key); field.rows = field.value.split("\n").length;
  $("ports-result").hidden = false; field.focus(); field.select();
}
function clearPorts() { $("ports-config").value = ""; $("ports-result").hidden = true; }
function setBusy(value) {
  busy = value;
  for (const node of document.querySelectorAll("#workspace button, #workspace input, #workspace select, #workspace textarea, #github-login")) node.disabled = value;
  $("logout").disabled = value;
}
async function mutation(action, success) {
  if (busy) return; setBusy(true); clearTimeout(poll);
  try { await action(); if (loggedIn && success) notice(success); }
  catch (error) { if (loggedIn) notice(error.userMessage || errorText(error), "error"); }
  finally { setBusy(false); schedule(); }
}
function requestConfirmation(kind) {
  const node = snapshot?.nodes.find(item => item.id === selectedID); if (!node) return;
  pendingAction = {kind, id: node.id, name: node.name}; $("confirm-action").hidden = false;
  $("confirm-copy").textContent = kind === "rotate" ? `确认轮换「${node.name}」的令牌？旧令牌立即失效，需把新令牌填到节点的 frp-plus-agent.toml 并重启服务。` : `确认撤销「${node.name}」？将删除该节点的资料和账本，之后只能作为新节点接入。只是重装机器时，请改用重装命令。`;
  $("confirm-yes").textContent = kind === "rotate" ? "确认轮换" : "确认撤销"; $("confirm-yes").focus();
}
function loadSettings(node) {
  const form = $("settings-form"); form.reset(); settingsDirty = false;
  const settings = node?.settings; settingsRevision = settings?.config_revision ?? null;
  settingsNeedsReload = false;
  $("settings-status").textContent = "";
  if (!settings) return;
  for (const key of ["name", "public_note", "private_note", "price", "renewal_note", "traffic_mode", "traffic_reset_day"]) form.elements[key].value = settings[key] ?? "";
  form.elements.is_public.checked = settings.is_public === true;
  form.elements.expires_at_ms.value = localDateInput(settings.expires_at_ms);
  form.elements.traffic_quota.value = gibInput(settings.traffic_quota_bytes);
  form.elements.traffic_used.value = "";
}
function acceptEditorSettings(id, saved) {
  acknowledgedSettings.set(id, saved);
  const node = snapshot?.nodes.find(item => item.id === id);
  if (node) { node.settings = saved; node.name = saved.name; }
  settingsRevision = saved.config_revision; settingsDirty = false; settingsNeedsReload = false;
  $("settings-form").elements.traffic_used.value = "";
  $("settings-form").elements.name.value = saved.name;
  $("settings-status").textContent = "节点设置已保存。";
  if (snapshot) renderNodes();
}
function revealInvalid(control, pane) {
  showEditorPane(control.closest("[data-settings-pane]")?.dataset.settingsPane || pane);
  for (let parent = control.parentElement; parent; parent = parent.parentElement) if (parent.tagName === "DETAILS") parent.open = true;
  control.focus(); control.reportValidity();
}
function validateEditorForm(form, pane) {
  const invalid = [...form.elements].find(control => control.willValidate && !control.validity.valid);
  if (!invalid) return true;
  revealInvalid(invalid, pane); return false;
}
function submitNodeEditor(event) {
  event.preventDefault(); const id = selectedID;
  if (!id || busy) return;
  if (settingsNeedsReload) { $("settings-status").textContent = "配置已变更或上次保存结果待确认，请重新读取后再编辑。"; return; }
  if (!validateEditorForm($("settings-form"), "settings")) return;
  let body = null;
  try {
    if (settingsDirty) {
      const values = Object.fromEntries([...$("settings-form").elements].filter(field => field.name).map(field => [field.name, field.type === "checkbox" ? field.checked : field.value]));
      body = settingsRequest(values, settingsRevision);
    }
  } catch (error) {
    showEditorPane(error.message.includes("节点名称") ? "settings" : "plan");
    if ($("settings-form").elements.traffic_used.value.trim()) $("settings-plan").querySelector("details").open = true;
    $("settings-status").textContent = error.message; return;
  }
  if (!body) { closeNodeEditor(); return; }
  mutation(async () => {
    try {
      const saved = await saveNodeChanges({nodeID: id, settings: body, request: client.request});
      if (!loggedIn || selectedID !== id) return;
      acceptEditorSettings(id, saved);
      closeNodeEditor();
      const refreshed = await refreshNodes(true);
      if (loggedIn) notice(refreshed ? "节点修改已保存。" : "节点修改已保存。列表刷新失败，请稍后重新读取。", refreshed ? "ready" : "error");
    } catch (error) {
      if (loggedIn && selectedID === id) {
        if (error.needsReload) settingsNeedsReload = true;
        $("settings-status").textContent = error.userMessage || errorText(error);
      }
      throw error;
    }
  });
}
$("settings-form").addEventListener("input", () => {
  settingsDirty = true;
  $("settings-status").textContent = "有未保存的修改。";
});
$("settings-form").addEventListener("submit", submitNodeEditor);
$("settings-reload").addEventListener("click", () => mutation(async () => {
  const id = selectedID, next = await refreshNodes(true);
  if (!loggedIn || selectedID !== id) return;
  const node = next?.nodes.find(item => item.id === id);
  if (!node?.settings || next.credentials_state !== "ready") throw Object.assign(new Error("reload_failed"), {userMessage: "重新读取未完成，编辑内容已保留，请稍后重试。"});
  loadSettings(node); renderDetail();
}, "已重新读取，未保存的编辑已放弃。"));
$("traffic-reset").addEventListener("click", () => {
  const id = selectedID; if (!id) return;
  if (settingsDirty) { $("settings-status").textContent = "请先保存或重新读取设置，再重置套餐周期。"; return; }
  if (settingsNeedsReload) { $("settings-status").textContent = "请先重新读取设置，再重置套餐周期。"; return; }
  if (!window.confirm("确认重置本周期已用流量？系统累计和今日用量会保留。")) return;
  mutation(async () => {
    const saved = await client.request(`/api/admin/v1/nodes/${id}/reset-traffic`, {method: "POST", body: {config_revision: settingsRevision}});
    if (loggedIn && selectedID === id) acceptEditorSettings(id, saved);
    await refreshNodes(true);
  }, "当前套餐周期已重置，今日与系统累计流量保留。");
});
$("logout").addEventListener("click", async () => {
  if (busy) return; setBusy(true); let message = "已退出管理工作台。";
  try { await client.logout(); } catch { message = "已清除本页私有数据。退出请求失败，服务端会话可能仍有效。请重试登录后退出或关闭浏览器。"; }
  finally { locked(message); setBusy(false); }
});
$("install-generate").addEventListener("click", () => mutation(async () => {
  const target = reinstall;
  const result = await client.request(target ? `/api/admin/v1/nodes/${encodeURIComponent(target.id)}/reinstall` : "/api/admin/v1/enrollment", target ? {method: "POST"} : {method: "POST", body: {region: $("install-region").value}});
  if (target) target.expiresAt = result.expires_at;
  $("install-command").value = `curl -fsSL ${location.origin}/install/agent.sh | sh -s -- ${location.origin} ${result.token}`;
  await refreshNodes(true);
  $("install-command").focus(); $("install-command").select();
}, "安装命令已生成，只显示这一次，请复制保存。"));
$("install-copy").addEventListener("click", async () => {
  if (!$("install-command").value) return;
  try { await navigator.clipboard.writeText($("install-command").value); notice("安装命令已复制。"); }
  catch { $("install-command").focus(); $("install-command").select(); notice("浏览器不允许自动复制，请复制已选中的命令。", "error"); }
});
async function copyConfig(field) {
  try { await navigator.clipboard.writeText(field.value); notice("配置已复制。"); }
  catch { field.focus(); field.select(); notice("浏览器不允许自动复制，请复制已选中的配置。", "error"); }
}
$("ports-copy").addEventListener("click", () => copyConfig($("ports-config")));
$("install-dialog").addEventListener("close", clearInstall);
$("reinstall").addEventListener("click", () => {
  const node = snapshot?.nodes.find(item => item.id === selectedID); if (!node || busy) return;
  if (settingsDirty) { $("settings-status").textContent = "请先保存或重新读取设置，再生成重装命令。"; return; }
  closeNodeEditor(); openInstall(node);
});
$("rotate").addEventListener("click", () => requestConfirmation("rotate"));
$("revoke").addEventListener("click", () => requestConfirmation("revoke"));
$("confirm-no").addEventListener("click", () => { pendingAction = null; $("confirm-action").hidden = true; $("rotate").focus(); });
$("confirm-yes").addEventListener("click", () => {
  const action = pendingAction; if (!action) return;
  mutation(async () => {
    clearSecret(); const result = await client.request(`/api/admin/v1/nodes/${encodeURIComponent(action.id)}${action.kind === "rotate" ? "/rotate" : ""}`, {method: action.kind === "rotate" ? "POST" : "DELETE"});
    pendingAction = null; $("confirm-action").hidden = true;
    if (action.kind === "rotate") showSecret(result);
    await refreshNodes(true);
  }, action.kind === "rotate" ? "令牌已轮换。请保存上方新令牌并更新节点。" : "节点接入权限已撤销。");
});
$("secret-clear").addEventListener("click", () => { clearSecret(); if ($("node-panel").open) $("rotate").focus(); else $("install-node").focus(); });
$("secret-copy").addEventListener("click", async () => {
  try { await navigator.clipboard.writeText($("secret-token").value); notice("令牌已复制。保存到私有文件后请清除显示。"); }
  catch { $("secret-token").focus(); $("secret-token").select(); notice("浏览器不允许自动复制，请复制已选中的令牌。", "error"); }
});
$("refresh").addEventListener("click", () => refreshNodes());
for (const button of document.querySelectorAll("[data-refresh]")) button.addEventListener("click", () => { tunnels.refresh(); lines.refresh(); void refreshNodes(); });
for (const button of document.querySelectorAll("#install-node, [data-install-node]")) button.addEventListener("click", () => openInstall());
for (const button of document.querySelectorAll("[data-node-filter]")) button.addEventListener("click", () => openNodeFilter(button.dataset.nodeFilter));
for (const button of document.querySelectorAll("[data-directory-filter]")) button.addEventListener("click", () => { $("node-filter").value = button.dataset.directoryFilter; filterNodes(); });
for (const [id, delta] of [["calendar-prev", -1], ["calendar-next", 1]]) $(id).addEventListener("click", () => {
  calendarMonth = new Date(calendarMonth.getFullYear(), calendarMonth.getMonth() + delta, 1); calendarDay = null; renderCalendar();
});
$("calendar-today").addEventListener("click", () => { const now = new Date(); calendarMonth = new Date(now.getFullYear(), now.getMonth(), 1); calendarDay = null; renderCalendar(); });
for (const button of document.querySelectorAll("[data-close-dialog]")) button.addEventListener("click", () => { if (!busy) { const dialog = button.closest("dialog"); if (dialog.id === "node-panel") closeNodeEditor(); else dialog.close(); } });
for (const dialog of document.querySelectorAll("dialog")) dialog.addEventListener("cancel", event => { if (busy) event.preventDefault(); else if (dialog.id === "node-panel") { event.preventDefault(); closeNodeEditor(); } });
$("node-panel").addEventListener("close", () => { if (!$("node-panel").open) discardNodeEditor(); });
$("credential-result").addEventListener("close", () => { $("secret-id").value = ""; $("secret-token").value = ""; });
for (const button of document.querySelectorAll("[data-editor-pane]")) button.addEventListener("click", () => showEditorPane(button.dataset.editorPane));
window.addEventListener("hashchange", showView); showView();
$("node-search").addEventListener("input", filterNodes);
$("node-filter").addEventListener("change", filterNodes);
$("node-region").addEventListener("change", filterNodes);
// A command that is on screen belongs to the region chosen before.
$("install-region").addEventListener("change", () => { $("install-command").value = ""; renderInstall(); });
window.addEventListener("pagehide", () => locked());
window.addEventListener("pageshow", event => { if (event.persisted) boot(); });
document.addEventListener("visibilitychange", () => { if (!document.hidden && loggedIn) refreshNodes(); });
async function boot() {
  const authError = new URLSearchParams(window.location.search).get("auth_error");
  const authMessage = {access_denied: "此 GitHub 账号未获管理权限，请切换已授权账号。", failed: "GitHub 登录未完成，请重试。"}[authError];
  try { const session = await client.session(); $("admin-login").textContent = session.login || "GitHub"; await unlocked(); }
  catch (error) {
    if (![401, 404].includes(error.status)) { locked(errorText(error)); return; }
    try {
      const auth = await client.request("/api/admin/v1/auth");
      const enabled = auth?.provider === "github" && auth.enabled === true;
      locked(enabled ? authMessage || "请使用已授权的 GitHub 账号登录。" : "管理员 GitHub 登录尚未配置，请先完成服务端设置。", !enabled);
    } catch { locked("暂时无法读取 GitHub 登录配置，请稍后刷新。", true); }
  }
}
boot();
