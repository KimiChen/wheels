// Derived presentation data only. All configuration writes stay in adminClient.
import {adminAddressSearchText} from "./admin-addresses.mjs";
const dayMS = 86400000;
export function expiryState(node, now = Date.now()) {
  const at = node.settings?.expires_at_ms;
  if (!Number.isSafeInteger(at) || !Number.isFinite(new Date(at).getTime())) return "unset";
  if (at <= now) return "expired";
  return at - now <= 7 * dayMS ? "due" : "later";
}
export function overview(snapshot, now = Date.now()) {
  const nodes = snapshot?.nodes ?? [];
  const counts = {total: nodes.length, online: 0, offline: 0, waiting: 0, due: 0, expired: 0};
  const attention = [];
  for (const node of nodes) {
    if (["online", "offline", "waiting"].includes(node.session)) counts[node.session]++;
    const expiry = expiryState(node, now), reasons = [];
    if (expiry === "due" || expiry === "expired") { counts[expiry]++; reasons.push(expiry); }
    if (node.session === "offline") reasons.push("offline");
    if (reasons.length) attention.push({node, reasons});
  }
  const priority = item => item.reasons.includes("expired") ? 0 : item.reasons.includes("offline") ? 1 : item.reasons.includes("due") ? 2 : 3;
  attention.sort((a, b) => priority(a) - priority(b) || (a.node.settings?.expires_at_ms ?? Infinity) - (b.node.settings?.expires_at_ms ?? Infinity) || a.node.name.localeCompare(b.node.name, "zh-CN"));
  return {counts, attention};
}
export function filterAdminNodes(snapshot, {query = "", state = "all"} = {}, now = Date.now()) {
  const needle = query.trim().toLocaleLowerCase();
  return (snapshot?.nodes ?? []).filter(node => {
    if (["online", "offline", "waiting"].includes(state) && node.session !== state) return false;
    if (["due", "expired"].includes(state) && expiryState(node, now) !== state) return false;
    return `${node.name} ${node.id} ${adminAddressSearchText(node)}`.toLocaleLowerCase().includes(needle);
  });
}
export function localDayKey(timestamp) {
  const date = new Date(timestamp);
  return `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, "0")}-${String(date.getDate()).padStart(2, "0")}`;
}
export function expiryCalendar(nodes, year, month) {
  const start = new Date(year, month, 1), end = new Date(year, month + 1, 1), byDay = new Map();
  for (const node of nodes) {
    const at = node.settings?.expires_at_ms;
    if (!Number.isSafeInteger(at) || at < start.getTime() || at >= end.getTime()) continue;
    const key = localDayKey(at);
    if (!byDay.has(key)) byDay.set(key, []);
    byDay.get(key).push(node);
  }
  const days = Array.from({length: new Date(year, month + 1, 0).getDate()}, (_, index) => {
    const day = index + 1, key = localDayKey(new Date(year, month, day).getTime());
    return {day, key, nodes: (byDay.get(key) ?? []).sort((a, b) => a.settings.expires_at_ms - b.settings.expires_at_ms)};
  });
  return {offset: (start.getDay() + 6) % 7, days};
}
