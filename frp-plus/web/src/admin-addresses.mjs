// Private admin presentation only. Connection peers and egress observations do
// not identify a node and must not be added to the public projection.
const networkStates = new Set(["ready", "stale", "unsupported", "unavailable"]);
const observationStates = new Set(["fresh", "stale", "unavailable", "disabled", "warming_up"]);
const networkLabels = {ready: "已收到报告", stale: "报告已过期", unsupported: "Agent 不支持公网地址上报", unavailable: "等待公网地址报告"};
const observationLabels = {fresh: "新鲜", stale: "已过期", unavailable: "查询暂不可用", disabled: "未启用", warming_up: "等待首次查询"};
const errorLabels = {timeout: "查询超时", request_failed: "查询失败", http_status: "查询服务返回错误", invalid_response: "响应无效", response_too_large: "响应过大", invalid_address: "地址无效", address_family_mismatch: "地址族不符"};

function ipv4Bytes(text) {
  const parts = text.split(".");
  return parts.length === 4 && parts.every(part => /^(?:0|[1-9][0-9]{0,2})$/.test(part) && Number(part) <= 255) ? parts.map(Number) : null;
}
function ipv4Kind([a, b, c]) {
  if (a === 10 || a === 172 && b >= 16 && b <= 31 || a === 192 && b === 168 || a === 100 && b >= 64 && b <= 127) return "private";
  if (a === 0 || a === 127 || a === 169 && b === 254 || a === 192 && b === 0 && (c === 0 || c === 2) || a === 192 && b === 88 && c === 99 || a === 198 && (b === 18 || b === 19 || b === 51 && c === 100) || a === 203 && b === 0 && c === 113 || a >= 224) return "special";
  return "public";
}
function ipv6Words(text) {
  // Do not accept zones, brackets, ports, or multiple compression markers.
  if (!/^[0-9a-f:.]+$/i.test(text) || text.split("::").length > 2) return null;
  let expanded = text;
  if (text.includes(".")) {
    const at = text.lastIndexOf(":"), bytes = ipv4Bytes(text.slice(at + 1));
    if (!bytes) return null;
    expanded = `${text.slice(0, at + 1)}${((bytes[0] << 8) | bytes[1]).toString(16)}:${((bytes[2] << 8) | bytes[3]).toString(16)}`;
  }
  const sides = expanded.split("::"), parts = sides.map(side => side === "" ? [] : side.split(":"));
  if (parts.flat().some(part => !/^[0-9a-f]{1,4}$/i.test(part))) return null;
  const count = parts.flat().length;
  if (sides.length === 1 && count !== 8 || sides.length === 2 && count >= 8) return null;
  return (sides.length === 1 ? parts[0] : [...parts[0], ...Array(8 - count).fill("0"), ...parts[1]]).map(part => parseInt(part, 16));
}
export function parseIPAddress(raw) {
  if (typeof raw !== "string" || raw.length > 64) return null;
  const address = raw.trim();
  if (!address || address.length > 45) return null;
  const bytes = ipv4Bytes(address);
  if (bytes) return {address, family: "ipv4", kind: ipv4Kind(bytes)};
  const words = ipv6Words(address);
  if (!words) return null;
  if (words.slice(0, 5).every(word => word === 0) && words[5] === 0xffff) {
    const mapped = [words[6] >> 8, words[6] & 255, words[7] >> 8, words[7] & 255];
    return {address: mapped.join("."), family: "ipv4", kind: ipv4Kind(mapped)};
  }
  const [a, b, c] = words;
  const isPrivate = (a & 0xfe00) === 0xfc00;
  const special = (a & 0xe000) !== 0x2000 || a === 0x2001 && (b === 0 || b === 0x0db8 || b === 2 && c === 0 || (b & 0xfff0) === 0x0010 || (b & 0xfff0) === 0x0020) || a === 0x2002 || a === 0x3fff && (b & 0xf000) === 0;
  return {address, family: "ipv6", kind: isPrivate ? "private" : special ? "special" : "public"};
}
const timestamp = raw => typeof raw === "string" && /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/.test(raw) && Number.isFinite(Date.parse(raw)) ? raw : null;
export function addressTimeText(raw) {
  const valid = timestamp(raw);
  return valid ? new Date(valid).toLocaleString("zh-CN", {hour12: false}) : "—";
}
function observation(raw, family, networkState) {
  let state = observationStates.has(raw?.state) ? raw.state : "unavailable";
  const parsed = parseIPAddress(raw?.address), valid = parsed?.family === family && parsed.kind === "public";
  if (networkState === "unsupported" || networkState === "unavailable") state = "unavailable";
  if (state === "fresh" && networkState === "stale") state = "stale";
  if (["fresh", "stale"].includes(state) && !valid) state = "unavailable";
  const address = ["fresh", "stale"].includes(state) && valid ? parsed.address : null;
  return {state, address, lastSuccessAt: timestamp(raw?.last_success_at), lastAttemptAt: timestamp(raw?.last_attempt_at), source: raw?.source === "https" ? "HTTPS 查询" : "未记录", error: typeof raw?.error === "string" && raw.error ? errorLabels[raw.error] ?? "查询原因未知" : "—"};
}
function localAddress(node, family) {
  const candidates = family === "ipv4" ? [node?.facts?.ipv4, node?.facts?.ipv6] : [node?.facts?.ipv6];
  for (const field of candidates) {
    if (field?.quality !== "ok") continue;
    const parsed = parseIPAddress(field.value);
    if (parsed?.family === family) return parsed;
  }
  return null;
}
function selection(local, reported) {
  if (reported.state === "fresh" && reported.address) return {address: reported.address, label: "公网出口", source: "egress", state: "fresh", title: `公网出口 · 最近成功 ${addressTimeText(reported.lastSuccessAt)}`};
  if (local?.kind === "public") return {address: local.address, label: "本机公网", source: "local", state: "local", title: "本机网卡上的公网地址"};
  if (reported.state === "stale" && reported.address) return {address: reported.address, label: "公网出口已过期", source: "egress", state: "stale", title: `公网出口已过期 · 最近成功 ${addressTimeText(reported.lastSuccessAt)}`};
  if (local) return {address: local.address, label: local.kind === "private" ? "本机内网" : "本机特殊地址", source: "local", state: "local", title: "本机网卡地址"};
  return {address: null, label: "地址未知", source: "unavailable", state: "unavailable", title: "尚无可用地址"};
}
export function adminAddresses(node) {
  const state = networkStates.has(node?.network?.state) ? node.network.state : "unsupported";
  const locals = {}, observations = {}, result = {state, locals, observations};
  for (const family of ["ipv4", "ipv6"]) {
    locals[family] = localAddress(node, family);
    observations[family] = observation(node?.network?.[family], family, state);
    result[family] = selection(locals[family], observations[family]);
  }
  const raw = node?.network?.connection, parsed = parseIPAddress(raw?.address);
  const source = ["direct", "trusted_proxy"].includes(raw?.source) ? raw.source : "unavailable";
  result.connection = {address: source !== "unavailable" ? parsed?.address ?? null : null, source, observedAt: timestamp(raw?.observed_at)};
  return result;
}
export const addressSelectionText = selected => !selected.address ? "—" : selected.source === "egress" && selected.state === "fresh" ? selected.address : `${selected.address} · ${selected.label}`;
export function adminAddressSearchText(node) {
  const data = adminAddresses(node);
  return [...new Set([data.ipv4.address, data.ipv6.address, ...Object.values(data.locals).map(item => item?.address), ...Object.values(data.observations).map(item => item.address), data.connection.address].filter(Boolean))].join(" ");
}
export function adminAddressDetailRows(node) {
  const data = adminAddresses(node), rows = [["显示 IPv4", addressSelectionText(data.ipv4)], ["显示 IPv6", addressSelectionText(data.ipv6)], ["公网地址上报", networkLabels[data.state]]];
  for (const family of ["ipv4", "ipv6"]) {
    const name = family === "ipv4" ? "IPv4" : "IPv6", item = data.observations[family], local = data.locals[family];
    rows.push([`公网出口 ${name}`, `${item.address ?? "—"} · ${observationLabels[item.state]}`], [`${name} 最近成功`, addressTimeText(item.lastSuccessAt)], [`${name} 最近尝试`, addressTimeText(item.lastAttemptAt)], [`${name} 查询方式 / 原因`, `${item.source} / ${item.error}`], [`本机 ${name}`, local ? `${local.address} · ${{public: "公网", private: "内网", special: "特殊地址"}[local.kind]}` : "—"]);
  }
  rows.push(["连接来源地址", data.connection.address ?? "—"], ["连接来源方式", {direct: "直接连接对端", trusted_proxy: "可信反代转发", unavailable: "未记录"}[data.connection.source]], ["连接建立时间", addressTimeText(data.connection.observedAt)]);
  return rows;
}
