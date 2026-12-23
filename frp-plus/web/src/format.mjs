export const UNKNOWN = "—";
export function value(field) {
  return field?.quality === "ok" && field.value !== null ? field.value : null;
}
const digits = /^(0|[1-9][0-9]*)$/;
export function uint64(raw) {
  if (typeof raw !== "string" || !digits.test(raw) || raw.length > 20) return null;
  const n = BigInt(raw);
  return n <= 18446744073709551615n ? n : null;
}
// Current daily/period sums can exceed a single system counter's uint64 range.
export function cumulative(raw) {
  return typeof raw === "string" && raw.length <= 80 && digits.test(raw) ? BigInt(raw) : null;
}
export function decimal(field) { return uint64(value(field)); }

export function percent(field) {
  const n = value(field);
  return typeof n === "number" && Number.isFinite(n) && n >= 0 && n <= 100 ? n : null;
}
export function percentage(n) { return n === null ? UNKNOWN : `${n.toFixed(1)}%`; }
export function ratio(used, total) {
  const u = decimal(used), t = decimal(total);
  return u === null || t === null || t === 0n || u > t ? null : Number(u * 1000n / t) / 10;
}
export function bytes(n, rate = false) {
  if (n === null) return UNKNOWN;
  const units = ["B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"];
  let index = 0, unit = 1n;
  while (n >= unit * 1024n && index < units.length - 1) { unit *= 1024n; index++; }
  const tenths = (n * 10n + unit / 2n) / unit;
  const result = index === 0 ? n.toString() : `${tenths / 10n}.${tenths % 10n}`;
  return `${result} ${units[index]}${rate ? "/s" : ""}`;
}
export function capacity(used, total) {
  const u = decimal(used), t = decimal(total);
  return u === null || t === null ? quality(used?.quality !== "ok" ? used : total) : `${bytes(u)} / ${bytes(t)}`;
}
export function quality(field) {
  return ({warming_up: "等待差分采样", unavailable: "采集暂不可用", unsupported: "暂不支持"})[field?.quality] ?? "暂无有效采样";
}
export function loadText(field) {
  const values = value(field);
  return Array.isArray(values) && values.length === 3 && values.every(n => typeof n === "number" && Number.isFinite(n) && n >= 0)
    ? values.map(n => n.toFixed(2)).join(" / ") : UNKNOWN;
}
export function uptime(field) {
  const seconds = decimal(field);
  if (seconds === null) return UNKNOWN;
  if (seconds >= 86400n) return `${seconds / 86400n} 天 ${seconds % 86400n / 3600n} 小时`;
  if (seconds >= 3600n) return `${seconds / 3600n} 小时 ${seconds % 3600n / 60n} 分钟`;
  return `${seconds / 60n} 分钟`;
}
export function onlineUptime(field, session) {
  const seconds = decimal(field);
  if (seconds === null) return UNKNOWN;
  const days = seconds >= 86400n ? `${seconds / 86400n} 天 ` : "";
  return `${session === "online" ? "在线" : "运行"} ${days}${seconds % 86400n / 3600n} 小时`;
}
export function timeText(raw) {
  if (typeof raw !== "string") return UNKNOWN;
  const date = new Date(raw);
  return Number.isNaN(date.getTime()) ? UNKNOWN : date.toLocaleTimeString("zh-CN", {hour12: false});
}
// Full local date and time; a missing value shows the caller's placeholder.
export function dateTimeText(raw, missing = UNKNOWN) {
  return raw ? new Date(raw).toLocaleString("zh-CN", {hour12: false}) : missing;
}
export const sessionLabels = {online: "监控在线", offline: "监控离线", waiting: "等待接入"};
export const freshnessLabels = {fresh: "新鲜", stale: "已过期", waiting: "等待报告"};

// DOM helpers shared by every page. Text only ever reaches the page through textContent.
export function el(tag, text, className) {
  const node = document.createElement(tag);
  if (text != null) node.textContent = text;
  if (className) node.className = className;
  return node;
}
// Redraws a list without taking the focus or the scroll position away.
export function replaceList(box, children) {
  const focusKey = box.contains(document.activeElement) ? document.activeElement.dataset.focusKey : null;
  const scrollTop = box.scrollTop;
  box.replaceChildren(...children); box.scrollTop = scrollTop;
  if (focusKey) [...box.querySelectorAll("[data-focus-key]")].find(button => button.dataset.focusKey === focusKey)?.focus({preventScroll: true});
}
export function svg(tag, attributes = {}) {
  const node = document.createElementNS("http://www.w3.org/2000/svg", tag);
  for (const [name, setting] of Object.entries(attributes)) node.setAttribute(name, setting);
  return node;
}
// Live updates rewrite a node only when its text really changed.
export function write(node, text) {
  const next = String(text ?? UNKNOWN);
  if (node.textContent !== next) node.textContent = next;
}
