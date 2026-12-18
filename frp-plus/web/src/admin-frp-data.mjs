import { bytes, cumulative } from "./format.mjs";

const keyPattern = /^[a-f0-9]{64}$/;

// A proxy page is addressed by client key and proxy name, so it stays valid
// when the proxy registers again. frpc chooses the name: it is percent-encoded
// in the hash and therefore holds no "/".
export const frpHash = (key, proxy) =>
  "#frp" + (key ? "/" + key : "") + (proxy ? "/" + encodeURIComponent(proxy) : "");
export function frpRoute(hash) {
  if (typeof hash !== "string") return {};
  const [root, key, name, extra] = hash.split("/");
  if (root !== "#frp" || !keyPattern.test(key ?? "") || extra !== undefined) return {};
  if (name === undefined) return { key };
  try {
    const proxy = decodeURIComponent(name);
    return proxy ? { key, proxy } : {};
  } catch {
    return {};
  }
}

// Outside the ready state the server sends no registry, and before the first
// response there is no snapshot at all. Views still iterate both lists.
export function serverView(raw) {
  if (raw?.state === "ready") return raw;
  return { state: raw?.state ?? "unavailable", clients: [], proxies: [] };
}

export function clientTitle(client) {
  return client ? [client.user, client.client_id].filter(Boolean).join(" / ") : "历史客户端";
}

export function endpointText(e) {
  if (!e) return "入口未知";
  if (e.kind === "visitor") return "通过 Visitor 访问";
  if (typeof e.host !== "string" || typeof e.kind !== "string") return "入口未知";
  const host = e.host.includes(":") ? `[${e.host}]` : e.host;
  if (!host || !Number.isInteger(e.port) || e.port < 1 || e.port > 65535) return "入口未知";
  return `${e.kind}://${host}:${e.port}${e.path || ""}`;
}
export function listeners(proxy) {
  if (proxy.endpoints_partial) return ["入口信息不完整"];
  const labels = Array.isArray(proxy.endpoints) ? proxy.endpoints.map(endpointText) : [];
  return labels.length ? labels : ["入口未知"];
}

export function elapsed(start, end) {
  if (!Number.isSafeInteger(start) || start <= 0 || !Number.isFinite(end) || end < start) return "—";
  const seconds = Math.floor((end - start) / 1000);
  const minutes = Math.floor(seconds / 60),
    hours = Math.floor(minutes / 60);
  if (hours >= 24) return `${Math.floor(hours / 24)} 天 ${hours % 24} 小时`;
  if (hours > 0) return `${hours} 小时 ${minutes % 60} 分`;
  return minutes ? `${minutes} 分 ${seconds % 60} 秒` : `${seconds} 秒`;
}

export const volume = (value) => bytes(cumulative(value));
export function rate(value) {
  if (!Number.isFinite(value) || value < 0) return "—";
  return value > 0 && value < 1 ? "< 1 B/s" : bytes(BigInt(Math.round(value)), true);
}

export function proxyTotals(proxy) {
  const c = proxy.counters;
  return {
    proxies: 1,
    counted: Number(c.connections_quality === "ok"),
    metered: Number(c.quality === "ok"),
    rated: Number(Number.isFinite(proxy.rx_bytes_per_second) && Number.isFinite(proxy.tx_bytes_per_second)),
    connections: c.connections_quality === "ok" ? c.connections : null,
    rx_bytes: c.quality === "ok" ? c.rx_bytes : null,
    tx_bytes: c.quality === "ok" ? c.tx_bytes : null,
    rx_bytes_per_second: proxy.rx_bytes_per_second,
    tx_bytes_per_second: proxy.tx_bytes_per_second,
  };
}

export function coverage(totals) {
  const n = totals?.proxies;
  if (!n) return "";
  const parts = [];
  if (totals.counted < n) parts.push(`连接数覆盖 ${totals.counted}/${n} 条`);
  if (totals.metered < n) parts.push(`流量覆盖 ${totals.metered}/${n} 条`);
  if (totals.rated < totals.metered) parts.push(`速率覆盖 ${totals.rated}/${n} 条`);
  return parts.join(" · ");
}

export const storageLabels = { ready: "可用", disabled: "未启用", degraded: "降级" };
export const qualityLabels = { ok: "有效", partial: "部分覆盖", unknown: "未知" };
// The shared plot's samples field is only its draw/no-draw gate. Byte sample
// counts cannot hide a valid connection mean (for example SUDP). The actual
// sample/coverage numbers remain unchanged in the response and detail table.
export function trendRows(history, series) {
  return history.points.map((p) => ({
    ...p,
    at: new Date(p.at_ms).toISOString(),
    samples: series.some((s) => s.read(p) !== null) ? 1 : 0,
  }));
}

// Samples are keyed by server time. A REST refresh and an SSE event can carry
// the same snapshot. Neither a duplicate nor a late response adds a data point.
export function appendSample(samples, server) {
  if (server.state !== "ready") return samples;
  const at = Date.parse(server.generated_at);
  const last = samples.at(-1);
  if (last?.id === server.server_id && at <= last.at) return samples;
  const kept = last?.id === server.server_id ? samples.filter((s) => at - s.at < 60000) : [];
  const t = server.totals;
  kept.push({
    at,
    id: server.server_id,
    rx: t.rx_bytes_per_second,
    tx: t.tx_bytes_per_second,
    connections: t.connections == null ? null : Number(t.connections),
  });
  return kept.slice(-60);
}
