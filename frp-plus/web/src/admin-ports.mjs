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
    ports: Array.from({length: NODE}, (_, digit) => ({port: first + digit, use: uses[digit]?.label ?? "自由使用", tunnels: used.filter(tunnel => tunnel.port === first + digit)})),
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
// name, whichever node it comes from, so the name carries the port.
export function tunnelConfig(port) {
  const use = uses[port % NODE] ?? {name: "tunnel", port: 8080};
  if (use === uses[8]) return shadowsocksConfig(port);
  const hint = uses[port % NODE] ? "" : "  # 改成本机服务的端口";
  return `[[proxies]]
name = "${use.name}-${port}"
type = "tcp"
localPort = ${use.port}${hint}
remotePort = ${port}`;
}

// The node program serves Shadowsocks itself, there is no local port. The key
// is made on the node and never passes through this page. The node refuses to
// start while it is empty, so it cannot be forgotten.
// A program from before the plugin refuses the file as well, and then none of
// the node's tunnels run: the first line says so.
function shadowsocksConfig(port) {
  return "# 节点程序要带 shadowsocks 插件；旧版本先重装，否则服务起不来\n" + ["tcp", "udp"].map(type => `[[proxies]]
name = "ss-${port}-${type}"
type = "${type}"
remotePort = ${port}
[proxies.plugin]
type = "shadowsocks"
method = "2022-blake3-aes-256-gcm"
password = ""  # 填 openssl rand -base64 32 的输出，两处相同`).join("\n\n");
}
