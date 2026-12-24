import {isShadowsocks, portRegion, portUse, publicPort} from "./admin-ports.mjs";

// A line is a row of machines, the hops, that pass tunnel ports of one region
// on, the last one to the frps. The hops come from the configuration of this
// server and the ports were chosen on this page; the machines report what they
// make of it. A port has the same number on every hop, and one machine can be a
// hop of several lines.
export function linePlan(line, snapshot) {
  const region = snapshot.regions.find(item => item.id === line.region), tunnels = tunnelsByPort(region, snapshot);
  const hops = line.hops.map((hop, index) => {
    const node = snapshot.nodes.find(item => item.id === hop.node_id), frp = node?.frp;
    const next = line.hops[index + 1]?.addr ?? line.addr;
    return {
      id: hop.node_id, addr: hop.addr, next, overloaded: hop.overloaded, known: !!node, live: frp?.live === true, name: node?.name ?? `#${hop.node_id}`,
      forwards: new Map((frp?.forwards ?? []).map(item => [item.port, item])),
      check: (frp?.checks ?? []).find(item => item.target === next && item.port === region.server_port),
    };
  });
  const ports = snapshot.forwards.filter(item => item.line === line.name).map(({port}) => {
    const first = hops[0].forwards.get(port);
    // Another line can have the port on the same machine. Its figures are no
    // figures of this one.
    return {port, tunnels: tunnels.get(port) ?? [], first: first?.target === hops[0].next ? first : undefined,
      problem: carries(region, port) ? hops.map(hop => problem(hop, port)).filter(Boolean).join("；") : `不是${region.name}的端口，${left(hops)}`};
  });
  return {name: line.name, region, end: line.addr, hops, ports, tunnels, health: health(hops, region)};
}

// Another port was chosen before the configuration gave the line this end.
const carries = (region, port) => portRegion(port) === region.number && port !== region.server_port;

// Whether the machines have let go of a port that is no longer sent to them.
// Those that are away or overloaded still work with an earlier list.
function left(hops) {
  const holding = hops.filter(hop => hop.known && (!hop.live || hop.overloaded));
  return holding.length ? `请删除；${holding.map(hop => `${hop.name} ${hop.live ? "要转发的端口超过 128 个" : "离线"}`).join("、")}，可能还在转发` : "没有转发，请删除";
}

// What deleting a port does. The clients are connected to the entry, so they are
// cut off as soon as that lets go of the port.
export function stopping(plan) {
  const [entry] = plan.hops;
  return (entry.live && !entry.overloaded ? "经它连接的客户端会立即断开。" : "") + later(plan, "停止转发");
}

// What a change of the ports still waits for.
export function later(plan, what) {
  const names = test => plan.hops.filter(hop => hop.known && test(hop)).map(hop => hop.name).join("、");
  const away = names(hop => !hop.live), full = names(hop => hop.live && hop.overloaded);
  return (away && `${away} 离线，重新连上后才会${what}。`) + (full && `${full} 要转发的端口超过 128 个，降到 128 个以内才会${what}。`);
}

function tunnelsByPort(region, snapshot) {
  const found = new Map();
  for (const node of snapshot.nodes) {
    if (node.region.id !== region.id) continue;
    for (const tunnel of node.frp?.tunnels ?? []) {
      const port = publicPort(tunnel);
      if (port !== null) found.set(port, [...found.get(port) ?? [], {id: node.id, node: node.name, name: tunnel.name}]);
    }
  }
  return found;
}

function problem(hop, port) {
  if (!hop.known) return `没有节点 ${hop.name}`;
  if (!hop.live) return `${hop.name} 离线`;
  if (hop.overloaded) return `${hop.name} 要转发的端口超过 128 个，仍按原来的转发，请删掉一些`;
  const forward = hop.forwards.get(port);
  if (!forward) return `${hop.name} 还没有转发`;
  if (forward.error) return `${hop.name}：${forward.error}`;
  return forward.target === hop.next ? "" : `${hop.name} 转给了 ${forward.target}，应为 ${hop.next}`;
}

// Every hop looks to the end of the line. The last one that cannot see it is
// the one in front of the break.
function health(hops, region) {
  const missing = hops.find(hop => !hop.known), away = hops.find(hop => !hop.live), first = hops[0].check;
  if (missing) return {state: "danger", text: `没有节点 ${missing.name}`};
  if (away) return {state: "danger", text: `${away.name} 离线`};
  if (!first) return {state: "warning", text: "没有启用线路检查"};
  if (first.since_ms === 0) return {state: "warning", text: "正在检查线路"};
  if (!first.error) return {state: "success", text: `线路正常 · ${first.latency_ms} ms`, since: first.since_ms};
  const at = hops.findLastIndex(hop => hop.check?.error);
  return {state: "danger", since: first.since_ms, text: at === hops.length - 1 ? `${hops[at].name} 连不上${region.name}主控` : `${hops[at].name} 到 ${hops[at + 1].name} 不通`};
}

// The steps to a new forward, in the order of the way: entry, exchange, frps,
// node, ports. Every step offers what the one before leaves, and one that leaves
// a single choice is taken. An option without a value cannot be chosen, its note
// says why.
export function picker(snapshot, picked = {}) {
  const plans = snapshot.lines.map(line => linePlan(line, snapshot)), steps = [];
  const step = (key, title, options) => {
    const free = options.filter(option => option.value !== null);
    const value = free.length === 1 ? free[0].value : free.some(option => option.value === picked[key]) ? picked[key] : null;
    steps.push({key, title, options, value});
    return value;
  };
  const once = options => options.filter((option, index) => options.findIndex(other => other.value === option.value) === index);
  const entry = step("entry", "入口", once(plans.map(({hops: [hop]}) => ({value: hop.id, text: hop.name}))));
  const behind = plans.filter(plan => plan.hops[0].id === entry), second = plan => plan.hops[1]?.id ?? "direct";
  const exchange = step("exchange", "IX", once(behind.map(plan => ({value: second(plan), text: plan.hops[1]?.name ?? "直达主控"}))));
  const ends = behind.filter(plan => second(plan) === exchange);
  const line = step("line", "主控", ends.map(plan => ({value: plan.name, text: plan.region.name,
    note: [...plan.hops.slice(2).map(hop => `经 ${hop.name}`), ...ends.filter(other => other.region.id === plan.region.id).length > 1 ? [plan.name] : []].join("，")})));
  const plan = ends.find(item => item.name === line);
  const nodes = plan ? snapshot.nodes.filter(node => node.region.id === plan.region.id) : [];
  const offer = id => [...plan.tunnels].filter(([port, tunnels]) => carries(plan.region, port) && tunnels.some(tunnel => tunnel.id === id)).sort(([a], [b]) => a - b);
  const node = step("node", "节点", nodes.map(item => offer(item.id).length ? {value: item.id, text: item.name} : {value: null, text: item.name, note: "没有可转发的隧道"}));
  // One port of the entry leads one way.
  const taken = port => snapshot.forwards.find(item => item.port === port && plans.some(other => other.name === item.line && other.region.id === plan.region.id && other.hops[0].id === entry))?.line ?? null;
  const ports = node === null ? [] : offer(node).map(([port, tunnels]) => ({port, taken: taken(port),
    text: `${portUse(port) ?? tunnels.filter(tunnel => tunnel.id === node).map(tunnel => tunnel.name).join("、")} ${port}`}));
  return {steps, plan, node: nodes.find(item => item.id === node), ports};
}

// What is ticked at first: Shadowsocks, or the only port there is. Anything else,
// such as SSH, is opened to the public on purpose alone.
export const firstPorts = ports => ports.filter(item => !item.taken && (isShadowsocks(item.port) || ports.length === 1)).map(item => item.port);

// Where else a tunnel can be reached.
export function lineEntries(tunnel, regionID, snapshot) {
  const port = publicPort(tunnel);
  if (port === null) return [];
  return snapshot.lines.filter(line => line.region === regionID).map(line => linePlan(line, snapshot))
    .filter(plan => plan.ports.some(item => item.port === port && !item.problem))
    .map(plan => `${tunnel.type}://${hostText(plan.hops[0].addr)}:${port}（${plan.name}）`);
}

// The outages of a trend, the latest first. A reading comes with every report,
// so one that has not ended still goes on if the last reading is not older than
// the slowest pace. After that nobody knows: the machine reports no more.
export function outageList(history) {
  const list = (history.outages ?? []).map(({from_ms: from, to_ms: to, ongoing}) => ({from, to, state: !ongoing ? "over" : history.generated_at_ms - to < 90000 ? "open" : "unknown"}));
  return {list: list.toReversed(), total: list.reduce((sum, item) => sum + item.to - item.from, 0)};
}

export const hostText = address => address.includes(":") ? `[${address}]` : address;
