import {UNKNOWN, bytes, cumulative} from "./format.mjs";

export const trafficModes = {max: "Max", total: "total", rx: "rx", tx: "tx"};
const gib = 1073741824n;

// Stored times are UTC milliseconds; null means not set, and 0 is a real time.
const validTime = raw => Number.isSafeInteger(raw) && !Number.isNaN(new Date(raw).getTime());
const pad = value => String(value).padStart(2, "0");
export function dateTime(raw) {
  return validTime(raw) ? new Date(raw).toLocaleString("zh-CN", {hour12: false}) : UNKNOWN;
}
export function dateOnly(raw) {
  if (!validTime(raw)) return UNKNOWN;
  const date = new Date(raw);
  return `${date.getFullYear()}/${date.getMonth() + 1}/${date.getDate()}`;
}
export function localDay(raw) {
  const date = new Date(raw);
  return `${String(date.getFullYear()).padStart(4, "0")}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`;
}
export function localDateInput(raw) {
  if (!validTime(raw)) return "";
  const date = new Date(raw);
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`;
}
function scaledText(value, divisor) {
  let rest = value % divisor, fraction = "";
  while (rest !== 0n && fraction.length < 40) { rest *= 10n; fraction += String(rest / divisor); rest %= divisor; }
  return `${value / divisor}${fraction ? `.${fraction}` : ""}`;
}
export function gibInput(raw) { const value = cumulative(raw); return value === null ? "" : scaledText(value, gib); }
export function gibBytes(raw) {
  const text = raw.trim();
  if (!/^(?:0|[1-9][0-9]*)(?:\.[0-9]{1,40})?$/.test(text) || text.length > 100) throw new Error("流量请填写非负数字，单位为 GiB。");
  const [whole, fraction = ""] = text.split(".");
  return String(BigInt(whole) * gib + BigInt(fraction || "0") * gib / 10n ** BigInt(fraction.length));
}
export function expiryText(raw, now = Date.now()) {
  if (!validTime(raw)) return "";
  const remaining = raw - now;
  return remaining <= 0 ? "已到期" : `${Math.ceil(remaining / 86400000)} 天后到期`;
}
// The public cards and the admin directory share one meaning of "due": within seven days.
export function expiryState(raw, now = Date.now()) {
  if (!validTime(raw)) return "unset";
  if (raw <= now) return "expired";
  return raw - now <= 7 * 86400000 ? "due" : "later";
}
export function billingText(billing) {
  if (!billing) return "";
  return `${billing.price || "费用未设置"} · ${billing.expires_at_ms == null ? "到期未设置" : `${dateTime(billing.expires_at_ms)} 到期`}`;
}
export function todayText(today) {
  return {rx: bytes(cumulative(today?.rx_bytes)), tx: bytes(cumulative(today?.tx_bytes)),
    note: today ? today.day || "日期未知" : "等待今日统计"};
}
export function planText(plan) {
  const used = cumulative(plan?.used_bytes), quota = cumulative(plan?.quota_bytes);
  const unlimited = plan?.quota_bytes === null;
  const tenths = used === null ? null : unlimited ? 0n : quota === null || quota === 0n ? null : used * 1000n / quota;
  const percent = tenths === null ? UNKNOWN : `${tenths / 10n}.${tenths % 10n}%`;
  return {used: bytes(used), quota: unlimited ? "∞" : bytes(quota), percent,
    meter: tenths === null ? null : Number(tenths > 1000n ? 1000n : tenths) / 10,
    note: plan ? `${trafficModes[plan.mode] ?? "未知类型"} · 每月 ${plan.reset_day} 日重置` : "套餐未公开"};
}

// Values are read from the form before controls are disabled by a mutation.
// Empty used input deliberately omits recalibration so polling cannot overwrite new traffic.
export function settingsRequest(values, revision) {
  if (!Number.isSafeInteger(revision) || revision < 1) throw new Error("请重新读取节点设置后保存。");
  const name = values.name.trim();
  if (!name || new TextEncoder().encode(name).length > 128) throw new Error("节点名称不能为空，且不能超过 128 字节。");
  const resetDay = Number(values.traffic_reset_day);
  if (!Object.hasOwn(trafficModes, values.traffic_mode) || !Number.isInteger(resetDay) || resetDay < 1 || resetDay > 31) throw new Error("请检查套餐类型和每月重置日期。");
  const expires = values.expires_at_ms === "" ? null : new Date(values.expires_at_ms).getTime();
  if (expires !== null && !Number.isSafeInteger(expires)) throw new Error("到期时间无效。");
  const result = {config_revision: revision, name, public_note: values.public_note, private_note: values.private_note,
    is_public: Boolean(values.is_public), publish_billing: Boolean(values.publish_billing), publish_traffic_plan: Boolean(values.publish_traffic_plan),
    price: values.price.trim(), expires_at_ms: expires, renewal_note: values.renewal_note,
    traffic_quota_bytes: values.traffic_quota.trim() === "" ? null : gibBytes(values.traffic_quota), traffic_mode: values.traffic_mode,
    traffic_reset_day: resetDay};
  if (values.traffic_used.trim() !== "") result.traffic_used_bytes = gibBytes(values.traffic_used);
  return result;
}
