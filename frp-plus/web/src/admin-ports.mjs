// The public port of a tunnel tells where it leads: 21072 is 2, region 1,
// node 07, use 2. Every node has ten ports, each for TCP and UDP. The rule is
// a convention: frps does not know it, so the page only shows what departs
// from it.
const FIRST = 20000, REGION = 1000, NODE = 10;

// The last digit is that of the usual port of the service. The other digits
// are free.
const uses = {
  0: {label: "HTTP", name: "http", port: 80},
  2: {label: "SSH", name: "ssh", port: 22},
  3: {label: "HTTPS", name: "https", port: 443},
  8: {label: "Shadowsocks", name: "ss"},
  9: {label: "远程桌面", name: "rdp", port: 3389},
};

// The first of a node's ten ports. Node numbers are never used again, and from
// 100 on they would run into the ports of the next region: null.
function firstPort(node, region) {
  const id = Number(node.id);
  return region?.number && id < REGION / NODE ? FIRST + region.number * REGION + id * NODE : null;
}
// The number of the region a port belongs to, null outside of the scheme.
export const portRegion = port => port >= FIRST + REGION && port < FIRST + 10 * REGION ? Math.floor((port - FIRST) / REGION) : null;
// What a port is meant for, undefined where that is free.
export const portUse = port => uses[port % NODE]?.label;
export const range = first => `${first}–${first + NODE - 1}`;

// The port on the frps itself. Other types share a port or have none.
export function publicPort(tunnel) {
  const match = ["tcp", "udp"].includes(tunnel.type) && /^:(\d+)$/.exec(tunnel.remote_addr ?? "");
  return match ? Number(match[1]) : null;
}

export function portPlan(node, region) {
  const first = firstPort(node, region);
  if (first === null) return null;
  const used = (node.frp?.tunnels ?? []).map(tunnel => ({name: tunnel.name, type: tunnel.type, port: publicPort(tunnel)})).filter(tunnel => tunnel.port !== null);
  return {
    first,
    ports: Array.from({length: NODE}, (_, digit) => ({port: first + digit, use: portUse(digit) ?? "自由使用", tunnels: used.filter(tunnel => tunnel.port === first + digit)})),
    outside: used.filter(tunnel => tunnel.port < first || tunnel.port >= first + NODE),
  };
}

// What a tunnel's row says when its port is not one of its node's.
export function portNote(tunnel, node, region) {
  const first = firstPort(node, region), port = publicPort(tunnel);
  if (first === null || port === null || (port >= first && port < first + NODE)) return "";
  return `端口 ${port} 不在本节点的号段 ${range(first)} 内`;
}

// The lines for the node's frpc.toml. frps refuses a second tunnel of the same
// name, whichever node it comes from. The user in that file, which the
// installation writes, goes in front of every name on the way to the frps, so a
// name only has to be unique on its node. The ports without a fixed use can be
// several of a kind and keep their number.
export const isShadowsocks = port => port % NODE === 8;
export function tunnelConfig(node, port, key) {
  const head = `# frpc.toml 开头要有 user = "node-${node.id}"，没有就补上，否则会和别的节点重名\n`;
  if (isShadowsocks(port)) return head + shadowsocksConfig(port, key);
  const use = uses[port % NODE] ?? {name: `tunnel-${port}`, port: 8080};
  const hint = uses[port % NODE] ? "" : "  # 改成本机服务的端口";
  return `${head}[[proxies]]
name = "${use.name}"
type = "tcp"
localPort = ${use.port}${hint}
remotePort = ${port}`;
}

// The node program serves Shadowsocks itself, there is no local port. The key
// is the one in the configuration of the monitor. Without it the browser makes
// a new one every time and sends it nowhere: a fixed one in this file would be
// known to everybody.
// A program from before the plugin refuses the file as well, and then none of
// the node's tunnels run: the comment says so.
// Left to the system, TCP prefers IPv6 and UDP IPv4, and one site sees two
// addresses. Every node has IPv4, so both use that one.
function shadowsocksConfig(port, configured) {
  const key = configured || btoa(String.fromCharCode(...crypto.getRandomValues(new Uint8Array(32))));
  return `# 节点程序要带 shadowsocks 插件；旧版本先重装，否则服务起不来
# ${configured ? "密钥取自汇总机的配置，各节点共用" : "密钥已随机生成，每次点都不同"}。要更换就运行 openssl rand -base64 32，两处 password 一起改
` + ["tcp", "udp"].map(type => `[[proxies]]
name = "ss-${type}"
type = "${type}"
remotePort = ${port}
[proxies.plugin]
type = "shadowsocks"
method = "2022-blake3-aes-256-gcm"
password = "${key}"
ipVersion = 4`).join("\n\n");
}
