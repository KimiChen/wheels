import { bytes, cumulative } from "./format.mjs";
import { isRelay } from "./node-data.mjs";

const regionPattern = /^[a-z0-9][a-z0-9-]{0,31}$/, nodePattern = /^[1-9][0-9]{0,18}$/;

// The page has four levels: everything, one region, one node, one tunnel. A
// tunnel is addressed by node and name, so its page stays valid while the
// tunnel is down. The node's owner chooses the name: it is percent-encoded in
// the hash and therefore holds no "/".
export function tunnelHash({ region, node, tunnel } = {}) {
  if (node) return `#tunnels/node/${node}` + (tunnel ? `/${encodeURIComponent(tunnel)}` : "");
  return "#tunnels" + (region ? `/region/${region}` : "");
}
export function tunnelRoute(hash) {
  if (typeof hash !== "string") return {};
  const [root, level, id, name, extra] = hash.split("/");
  if (root !== "#tunnels" || extra !== undefined) return {};
  if (level === "region") return name === undefined && regionPattern.test(id ?? "") ? { region: id } : {};
  if (level !== "node" || !nodePattern.test(id ?? "")) return {};
  if (name === undefined) return { node: id };
  try {
    const tunnel = decodeURIComponent(name);
    return tunnel ? { node: id, tunnel } : {};
  } catch {
    return {};
  }
}

export const tunnelStates = {
  running: "运行中",
  starting: "启动中",
  failed: "失败",
  unhealthy: "本地服务异常",
  stopped: "未连接",
};

// What a node says about its frpc, in one phrase. While the node itself does
// not report, nothing is known about its tunnels.
export function frpState(node) {
  if (node.session === "waiting") return "等待接入";
  if (!node.frp) return node.session === "online" ? "没有隧道信息" : "节点离线";
  if (!node.frp.live) return "节点离线，显示最后一次上报";
  if (isRelay(node)) return `转发 ${node.frp.forwards.length} 个端口`;
  return node.frp.connected_at_ms ? "已连主控" : "未连主控";
}

// frps names an entry on itself by the port alone. The address in front of it
// is the one the node was given for its region.
export function entries(tunnel, region) {
  if (["stcp", "sudp", "xtcp"].includes(tunnel.type)) return ["通过 Visitor 访问"];
  const parts = (tunnel.remote_addr ?? "").split(",").map((part) => part.trim()).filter(Boolean);
  if (!parts.length) return ["入口未知"];
  const address = region?.server_addr ?? "";
  const host = address.includes(":") ? `[${address}]` : address;
  return parts.map((part) => `${tunnel.type}://${part.startsWith(":") ? host : ""}${part}`);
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

export const storageLabels = { ready: "可用", disabled: "未启用", degraded: "降级" };
export const qualityLabels = { ok: "有效", partial: "部分覆盖", unknown: "未知" };
// The reader chart() uses for a trend row. Connections and bytes are separate
// series: a bucket can have a connection count without a comparable byte count.
export const trendPoint = (row, series) => ({ at: row.at_ms, value: series.read(row) });

// Samples are keyed by server time. A repeated or late response adds no point.
export function appendSample(samples, snapshot) {
  const at = Date.parse(snapshot?.generated_at),
    t = snapshot?.totals;
  if (!Number.isFinite(at) || !t || at <= (samples.at(-1)?.at ?? -Infinity)) return samples;
  return [
    ...samples.filter((s) => at - s.at < 60000),
    { at, rx: t.rx_bytes_per_second, tx: t.tx_bytes_per_second },
  ].slice(-60);
}
