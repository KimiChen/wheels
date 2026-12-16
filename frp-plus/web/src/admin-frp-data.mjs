import { bytes, cumulative } from "./format.mjs";

const keyPattern = /^[a-f0-9]{64}$/;
const instancePattern = /^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$/;

export function frpRoute(hash) {
  if (typeof hash !== "string") return {};
  const [root, key, instance, extra] = hash.split("/");
  if (root !== "#frp" || !keyPattern.test(key ?? "") || extra !== undefined) return {};
  if (instance !== undefined && !instancePattern.test(instance)) return {};
  return { key, instance };
}

const nonnegative = (n) => Number.isSafeInteger(n) && n >= 0;
const validRate = (n) => n === null || (Number.isFinite(n) && n >= 0);
const validCount = (v) => v === null || cumulative(v) !== null;
function validTotals(t) {
  return (
    !!t &&
    [t.proxies, t.metered, t.counted, t.rated].every(nonnegative) &&
    t.counted <= t.proxies &&
    t.metered <= t.proxies &&
    t.rated <= t.metered &&
    [t.connections, t.rx_bytes, t.tx_bytes].every(validCount) &&
    [t.rx_bytes_per_second, t.tx_bytes_per_second].every(validRate)
  );
}

export function serverView(raw) {
  const fallback = { state: "unavailable", clients: [], proxies: [] };
  if (!raw || raw.state !== "ready")
    return ["busy", "truncated"].includes(raw?.state) ? { ...fallback, state: raw.state } : fallback;
  if (
    !Array.isArray(raw.clients) ||
    !Array.isArray(raw.proxies) ||
    !validTotals(raw.totals) ||
    raw.totals.proxies !== raw.proxies.length ||
    typeof raw.server_id !== "string" ||
    !raw.server_id ||
    typeof raw.generated_at !== "string" ||
    !Number.isFinite(Date.parse(raw.generated_at)) ||
    raw.clients.length > 4096 ||
    raw.proxies.length > 32768
  )
    return fallback;
  const seen = new Set();
  for (const client of raw.clients) {
    if (
      typeof client?.key !== "string" ||
      !keyPattern.test(client.key) ||
      seen.has(client.key) ||
      typeof client.online !== "boolean" ||
      typeof client.client_id !== "string" ||
      !validTotals(client.totals)
    )
      return fallback;
    seen.add(client.key);
  }
  const instances = new Set();
  for (const row of raw.proxies) {
    if (
      typeof row?.client_key !== "string" ||
      !keyPattern.test(row.client_key) ||
      typeof row.name !== "string" ||
      typeof row.type !== "string" ||
      !row.counters ||
      ![row.rx_bytes_per_second, row.tx_bytes_per_second].every(validRate) ||
      ![row.counters.connections, row.counters.rx_bytes, row.counters.tx_bytes].every(validCount) ||
      (row.instance_id != null &&
        (typeof row.instance_id !== "string" ||
          !instancePattern.test(row.instance_id) ||
          instances.has(row.instance_id)))
    )
      return fallback;
    if (row.instance_id) instances.add(row.instance_id);
  }
  return raw;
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

export function readClientEvents(raw, key) {
  const bad = () => {
    throw new Error("invalid_client_events");
  };
  if (
    !raw ||
    !Array.isArray(raw.items) ||
    raw.items.length > 100 ||
    typeof raw.next_cursor !== "string" ||
    raw.next_cursor.length > 2048
  )
    return bad();
  const seen = new Set();
  for (const row of raw.items) {
    if (
      !row ||
      typeof row.id !== "string" ||
      typeof row.client_key !== "string" ||
      !/^[1-9][0-9]{0,18}$/.test(row.id) ||
      seen.has(row.id) ||
      !keyPattern.test(row.client_key) ||
      (key && row.client_key !== key) ||
      typeof row.user !== "string" ||
      typeof row.client_id !== "string" ||
      typeof row.temporary !== "boolean" ||
      typeof row.online !== "boolean" ||
      !Number.isSafeInteger(row.occurred_at_ms) ||
      row.occurred_at_ms <= 0 ||
      (row.missing != null && (!Number.isSafeInteger(row.missing) || row.missing < 0))
    )
      return bad();
    seen.add(row.id);
  }
  return raw;
}
