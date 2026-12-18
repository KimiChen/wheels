import {UNKNOWN, bytes, decimal, percent, percentage, ratio, onlineUptime, timeText, sessionLabels, freshnessLabels, write} from "./format.mjs";
import {overview, groupOptions, resolveGroupSelection, ALL_GROUPS} from "./store.mjs";
import {normalizeHomeFilters, expiresSoon, expiryUrgent, filterHomeNodes} from "./home-data.mjs";
import {connect, SNAPSHOT_REFRESH_SECONDS} from "./transport.mjs";
import {createConnectionStatus} from "./connection-status.mjs";
import {planText, expiryText, dateTime} from "./node-settings.mjs";
import {nodeURL, cardHardwareText, cpuCores, groupText} from "./node-data.mjs";

const byID = id => document.getElementById(id);
const put = (id, text) => write(byID(id), text);
put("snapshot-refresh-seconds", SNAPSHOT_REFRESH_SECONDS);
const list = byID("node-list"), cards = new Map();
const statusButtons = [...document.querySelectorAll("[data-status-filter]")];
const expiryFilter = byID("expiry-filter"), filterStorageKey = "frp-monitor-public-filters";
const groupBar = byID("node-group-filter"), groupButtons = new Map(), groupStorageKey = "frp-monitor-overview-region";
const connectionStatus = createConnectionStatus({notice: byID("connection-notice")});
let current = null, selectedGroup = ALL_GROUPS;
let filters = normalizeHomeFilters(null);
try { selectedGroup = sessionStorage.getItem(groupStorageKey) ?? ALL_GROUPS; } catch { /* Storage is optional. */ }
try { filters = normalizeHomeFilters(JSON.parse(sessionStorage.getItem(filterStorageKey))); } catch { /* Storage is optional. */ }
function rememberFilters() {
  try { sessionStorage.setItem(filterStorageKey, JSON.stringify(filters)); } catch { /* Storage is optional. */ }
}
function syncFilters() {
  for (const button of statusButtons) button.setAttribute("aria-pressed", String(button.dataset.statusFilter === filters.status));
  expiryFilter.setAttribute("aria-pressed", String(filters.expiring));
  byID("clear-filters").hidden = selectedGroup === ALL_GROUPS && filters.status === "all" && !filters.expiring;
}
function rememberGroup() {
  try {
    if (selectedGroup === ALL_GROUPS) sessionStorage.removeItem(groupStorageKey);
    else sessionStorage.setItem(groupStorageKey, selectedGroup);
  } catch { /* Storage is optional. */ }
}
function syncGroups(nodes) {
  const options = groupOptions(nodes), valid = new Set(options.map(group => group.key));
  groupBar.hidden = options.length < 2;
  const next = resolveGroupSelection(selectedGroup, options);
  if (next !== selectedGroup) { selectedGroup = next; rememberGroup(); }
  for (const [key, button] of groupButtons) if (!valid.has(key)) { button.remove(); groupButtons.delete(key); }
  options.forEach((group, index) => {
    let button = groupButtons.get(group.key);
    if (!button) {
      button = document.createElement("button"); button.type = "button"; button.className = "wsk-button wsk-quiet fm-group-button";
      button.append(document.createElement("span"));
      button.addEventListener("click", () => { selectedGroup = group.key; rememberGroup(); render(); });
      groupButtons.set(group.key, button);
    }
    write(button.firstElementChild, group.key === ALL_GROUPS ? "全部" : group.name);
    button.title = `${group.name} · ${group.count} 个节点`;
    const selected = group.key === selectedGroup;
    button.setAttribute("aria-pressed", String(selected)); button.classList.toggle("wsk-is-active", selected);
    button.setAttribute("aria-label", `${group.key === ALL_GROUPS ? "全部节点" : `地域 ${group.name}`}，${group.count} 个公开节点`);
    if (groupBar.children[index] !== button) groupBar.insertBefore(button, groupBar.children[index] ?? null);
  });
}
function createCard(node) {
  const element = byID("node-template").content.firstElementChild.cloneNode(true);
  const labels = new Map(), meters = new Map();
  for (const el of element.querySelectorAll("[data-value]")) labels.set(el.dataset.value, el);
  for (const el of element.querySelectorAll("[data-meter]")) meters.set(el.dataset.meter, el);
  const links = [...element.querySelectorAll("a")], url = nodeURL(node.id);
  for (const link of links) if (url) link.href = url;
  return {element, labels, meters, links};
}
function patchCard(card, node, now) {
  const label = key => card.labels.get(key);
  const text = (key, next) => write(label(key), next);
  const state = (key, next) => { label(key).dataset.state = next; };
  const title = (key, next) => { label(key).title = next; };
  const metric = node.metrics ?? {};
  const meter = (key, n) => {
    const el = card.meters.get(key);
    el.hidden = n === null;
    if (n === null) el.removeAttribute("value");
    else if (!el.hasAttribute("value") || el.value !== n) el.value = n;
  };
  text("name", node.name);
  const groups = groupText(node);
  text("groups", groups); label("groups").hidden = !groups;
  for (const link of card.links) link.setAttribute("aria-label", `${node.name} · 节点详情`);
  const hardware = cardHardwareText(node.hardware);
  text("hardware-short", hardware); title("hardware-short", hardware);
  const cores = cpuCores(node.hardware);
  text("cpu-capacity", cores === null ? UNKNOWN : `${cores} 核`);
  card.element.dataset.state = node.session;
  text("status", sessionLabels[node.session]); state("status", node.session);
  title("status", sessionLabels[node.session]);
  text("freshness", freshnessLabels[node.freshness]); state("freshness", node.freshness);
  const cpu = percent(metric.cpu), mem = ratio(metric.mem_used, metric.mem_total), disk = ratio(metric.disk_used, metric.disk_total);
  text("cpu", percentage(cpu)); text("mem", percentage(mem)); text("disk", percentage(disk));
  meter("cpu", cpu); meter("mem", mem); meter("disk", disk);
  text("mem-capacity", bytes(decimal(metric.mem_total)));
  text("disk-capacity", bytes(decimal(metric.disk_total)));
  text("rx", bytes(decimal(metric.net_rx), true)); text("tx", bytes(decimal(metric.net_tx), true));
  const plan = planText(node.traffic_plan);
  text("traffic-capacity", plan.quota); text("traffic", plan.percent); meter("traffic", plan.meter);
  const planTitle = node.traffic_plan ? `周期已用 ${plan.used} / ${plan.quota}` : "套餐未公开";
  for (const key of ["traffic", "traffic-capacity"]) title(key, planTitle);
  const expiry = expiryText(node.billing?.expires_at_ms, now), expiryLabel = label("expiry");
  text("expiry", expiry);
  expiryLabel.hidden = !expiry;
  expiryLabel.title = expiry ? `到期时间：${dateTime(node.billing.expires_at_ms)}` : "";
  expiryLabel.dataset.urgent = String(expiryUrgent(node, now));
  text("uptime", onlineUptime(metric.uptime, node.session)); state("uptime", node.session);
  title("freshness", node.metrics_at ? `资源采样于 ${timeText(node.metrics_at)}` : "尚未收到资源报告");
  title("uptime", "系统运行时间，不代表监控连续在线时长");
}
function render() {
  if (!current) return;
  const nodes = current.nodes, summary = overview(nodes), now = Date.now();
  syncGroups(nodes);
  syncFilters();
  put("stat-online", summary.online); put("stat-total", summary.total);
  put("stat-offline", summary.offline); put("stat-waiting", summary.waiting);
  put("stat-expiring", nodes.filter(node => expiresSoon(node, now)).length);
  put("fleet-rx", bytes(summary.rx.value, true)); put("fleet-tx", bytes(summary.tx.value, true));
  byID("fleet-network-rates").title = `仅汇总在线且新鲜的有效采样：发送 ${summary.tx.count} / 接收 ${summary.rx.count} 个节点`;
  put("stat-rx-total", bytes(summary.rxTotal.value)); put("stat-tx-total", bytes(summary.txTotal.value));
  byID("fleet-network-totals").title = `系统累计流量（节点重启可能归零），含离线节点最后有效采样：上传 ${summary.txTotal.count} / 下载 ${summary.rxTotal.count} 个节点`;

  const focused = list.contains(document.activeElement) ? document.activeElement : null;
  const existing = new Set(nodes.map(n => n.id));
  for (const [id, card] of cards) if (!existing.has(id)) {
    card.element.remove(); cards.delete(id);
  }
  for (const node of nodes) {
    if (!cards.has(node.id)) cards.set(node.id, createCard(node));
    patchCard(cards.get(node.id), node, now);
  }
  const shown = filterHomeNodes(nodes, {group: selectedGroup, ...filters}, now), visible = new Set(shown.map(n => n.id));
  for (const [id, card] of cards) card.element.hidden = !visible.has(id);
  // Cards follow snapshot order and keep focus when nodes move.
  nodes.forEach((node, index) => {
    const element = cards.get(node.id).element, before = list.children[index] ?? null;
    if (before !== element) list.insertBefore(element, before);
  });
  if (focused?.isConnected && !focused.closest(".fm-node-card")?.hidden && document.activeElement !== focused) focused.focus({preventScroll: true});
  byID("empty-state").hidden = shown.length !== 0;
  if (!nodes.length) { put("empty-title", "还没有监控节点"); put("empty-copy", "节点接入后，资源和连接状态会自动出现在这里。"); }
  else { put("empty-title", "没有匹配的节点"); put("empty-copy", "请调整地域、状态或到期筛选，也可以重置筛选查看全部节点。"); }
  put("list-summary", `显示 ${shown.length} / ${nodes.length} 个节点${filters.status === "all" ? "" : ` · ${sessionLabels[filters.status]}`}${filters.expiring ? " · 7 天内到期" : ""}`);
}
function onState(next) {
  connectionStatus.update(next, current ? "浏览器实时连接已中断，正在自动重连。以下为最近一次快照，不代表节点的当前状态。" : "暂时无法连接监控服务，正在自动重试。尚未获取节点状态。");
  if (!current && next === "error") { byID("empty-state").hidden = false; put("empty-title", "暂时无法读取节点"); put("empty-copy", "监控服务恢复后页面会自动重新同步，也可以点击刷新重试。"); }
}
for (const button of statusButtons) button.addEventListener("click", () => {
  filters.status = button.dataset.statusFilter; rememberFilters(); syncFilters(); render();
});
expiryFilter.addEventListener("click", () => {
  filters.expiring = !filters.expiring; rememberFilters(); syncFilters(); render();
});
byID("clear-filters").addEventListener("click", () => {
  // The button hides itself, so focus moves to the filter that is now active.
  selectedGroup = ALL_GROUPS; filters = normalizeHomeFilters(null);
  rememberGroup(); rememberFilters(); syncFilters(); render(); statusButtons[0].focus();
});
syncFilters();
const connection = connect({onSnapshot(data) { current = data; render(); }, onState});
byID("retry").addEventListener("click", () => connection.refresh());
window.addEventListener("pagehide", () => connection.stop());
window.addEventListener("pageshow", event => { if (event.persisted) window.location.reload(); });
