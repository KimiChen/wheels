// Derived presentation data only. All configuration writes stay in adminClient.
import {expiryState, localDay} from "./node-settings.mjs";
import {sessionCounts} from "./node-data.mjs";
export function overview(snapshot, now = Date.now()) {
  const nodes = snapshot?.nodes ?? [];
  const counts = {...sessionCounts(nodes), due: 0, expired: 0};
  const attention = [];
  for (const node of nodes) {
    const expiry = expiryState(node.settings?.expires_at_ms, now), reasons = [];
    if (expiry === "due" || expiry === "expired") { counts[expiry]++; reasons.push(expiry); }
    if (node.session === "offline") reasons.push("offline");
    if (reasons.length) attention.push({node, reasons});
  }
  const priority = item => item.reasons.includes("expired") ? 0 : item.reasons.includes("offline") ? 1 : item.reasons.includes("due") ? 2 : 3;
  attention.sort((a, b) => priority(a) - priority(b) || (a.node.settings?.expires_at_ms ?? Infinity) - (b.node.settings?.expires_at_ms ?? Infinity) || a.node.name.localeCompare(b.node.name, "zh-CN"));
  return {counts, attention};
}
export function filterAdminNodes(snapshot, {query = "", state = "all", region = ""} = {}, now = Date.now()) {
  const needle = query.trim().toLocaleLowerCase();
  return (snapshot?.nodes ?? []).filter(node => {
    if (region && node.region.id !== region) return false;
    if (["online", "offline", "waiting"].includes(state) && node.session !== state) return false;
    if (["due", "expired"].includes(state) && expiryState(node.settings?.expires_at_ms, now) !== state) return false;
    return `${node.name} ${node.id} ${node.network?.ipv4 ?? ""} ${node.network?.ipv6 ?? ""}`.toLocaleLowerCase().includes(needle);
  });
}
export function expiryCalendar(nodes, year, month) {
  const start = new Date(year, month, 1), end = new Date(year, month + 1, 1), byDay = new Map();
  for (const node of nodes) {
    const at = node.settings?.expires_at_ms;
    if (!Number.isSafeInteger(at) || at < start.getTime() || at >= end.getTime()) continue;
    const key = localDay(at);
    if (!byDay.has(key)) byDay.set(key, []);
    byDay.get(key).push(node);
  }
  const days = Array.from({length: new Date(year, month + 1, 0).getDate()}, (_, index) => {
    const day = index + 1, key = localDay(new Date(year, month, day).getTime());
    return {day, key, nodes: (byDay.get(key) ?? []).sort((a, b) => a.settings.expires_at_ms - b.settings.expires_at_ms)};
  });
  return {offset: (start.getDay() + 6) % 7, days};
}
