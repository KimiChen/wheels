import {publicPort, portRegion} from "./admin-ports.mjs";

// A line is a row of machines, the hops, that pass tunnel ports of one region
// on, the last one to the frps. The order comes from the configuration of this
// server, the rest is what the machines report. A port has the same number on
// every hop, and one machine can be a hop of several lines.
export function linePlan(line, snapshot) {
  const region = snapshot.regions.find(item => item.id === line.region), tunnels = tunnelsByPort(region, snapshot);
  const hops = line.hops.map((hop, index) => {
    const node = snapshot.nodes.find(item => item.id === hop.node_id), frp = node?.frp;
    const next = line.hops[index + 1]?.addr ?? line.addr;
    // A machine passes ports of other lines on as well. A port belongs to the
    // region its number says, or else to the line that shares its way.
    const mine = item => item.port !== region.server_port && (tunnels.has(item.port) || (portRegion(item.port) ?? (item.target === next ? region.number : null)) === region.number);
    return {
      id: hop.node_id, addr: hop.addr, next, known: !!node, live: frp?.live === true, name: node?.name ?? `#${hop.node_id}`,
      forwards: new Map((frp?.forwards ?? []).filter(mine).map(item => [item.port, item])),
      check: (frp?.checks ?? []).find(item => item.target === next && item.port === region.server_port),
    };
  });
  const ports = [...new Set(hops.flatMap(hop => [...hop.forwards.keys()]))].sort((a, b) => a - b).map(port => ({
    port, tunnels: tunnels.get(port) ?? [], first: hops[0].forwards.get(port),
    problem: hops.map(hop => problem(hop, port)).filter(Boolean).join("；"),
  }));
  return {name: line.name, region, end: line.addr, hops, ports, tunnels, health: health(hops, region)};
}

function tunnelsByPort(region, snapshot) {
  const found = new Map();
  for (const node of snapshot.nodes) {
    if (node.region.id !== region.id) continue;
    for (const tunnel of node.frp?.tunnels ?? []) {
      const port = publicPort(tunnel);
      if (port !== null) found.set(port, [...found.get(port) ?? [], {node: node.name, name: tunnel.name}]);
    }
  }
  return found;
}

function problem(hop, port) {
  const forward = hop.forwards.get(port);
  if (!forward) return `${hop.name} 没有转发`;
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

// What can be put on the line: every public port of the region, and what is on
// it already even if no tunnel uses it now.
export function linePorts(plan) {
  const on = new Set(plan.ports.map(item => item.port));
  return [...new Set([...on, ...plan.tunnels.keys()])].sort((a, b) => a - b)
    .map(port => ({port, on: on.has(port), tunnels: plan.tunnels.get(port) ?? []}));
}

// The forwards of every machine for its frp-plus-agent.toml, from the ports
// chosen for each line. One file serves all lines of a machine, so it is
// written as a whole. Machines that already work like this are left out.
export function machineConfigs(snapshot, chosen) {
  const machines = new Map();
  for (const line of snapshot.lines) {
    const plan = linePlan(line, snapshot), ports = chosen.get(line.name) ?? [], control = plan.region.server_port;
    plan.hops.forEach((hop, index) => {
      const frp = snapshot.nodes.find(node => node.id === hop.id)?.frp;
      if (!machines.has(hop.id)) machines.set(hop.id, {
        id: hop.id, name: hop.name, wanted: [],
        // What no line accounts for was written by hand and stays.
        rest: new Map((frp?.forwards ?? []).map(item => [item.port, item])), checks: frp?.checks ?? [],
        now: [...(frp?.forwards ?? []).map(item => `${item.port} ${item.target}`), ...(frp?.checks ?? []).map(item => `check ${item.port} ${item.target}`)],
      });
      const machine = machines.get(hop.id);
      for (const port of hop.forwards.keys()) machine.rest.delete(port);
      if (index && machine.rest.get(control)?.target === hop.next) machine.rest.delete(control);
      if (ports.length) machine.wanted.push({target: hop.next, ports: index ? [control, ...ports] : ports, check: control});
    });
  }
  return [...machines.values()].flatMap(({id, name, wanted, rest, checks, now}) => {
    // Lines to different regions can share the next hop. Each looks for its own
    // frps at the end, so each has a block.
    const blocks = [];
    const add = (target, ports, check) => {
      let block = blocks.find(item => item.target === target && item.check === check);
      if (!block) blocks.push(block = {target, check, ports: new Set()});
      for (const port of ports) block.ports.add(port);
    };
    for (const {target, ports, check} of wanted) add(target, ports, check);
    for (const {target, port} of rest.values()) add(target, [port], blocks.find(item => item.target === target)?.check ?? checks.find(item => item.target === target)?.port);
    const next = blocks.flatMap(({target, ports, check}) => [...[...ports].map(port => `${port} ${target}`), ...check ? [`check ${check} ${target}`] : []]);
    if (same(now, next)) return [];
    const text = blocks.map(({target, ports, check}) => `[[forwards]]\ntarget = "${target}"\nports = [${[...ports].sort((a, b) => a - b).join(", ")}]${check ? `\ncheck = ${check}` : ""}`);
    return [{id, name, text: [`# ${name} 的全部转发，替换原来的 [[forwards]]`, ...text].join("\n\n")}];
  });
}
const same = (a, b) => { const left = new Set(a), right = new Set(b); return left.size === right.size && [...left].every(item => right.has(item)); };

// Where else a tunnel can be reached.
export function lineEntries(tunnel, regionID, snapshot) {
  const port = publicPort(tunnel);
  if (port === null) return [];
  return snapshot.lines.filter(line => line.region === regionID).map(line => linePlan(line, snapshot))
    .filter(plan => plan.ports.some(item => item.port === port && !item.problem))
    .map(plan => `${tunnel.type}://${hostText(plan.hops[0].addr)}:${port}（${plan.name}）`);
}

// The outages of a trend, the latest first. A reading comes with every report,
// so one that is not older than the slowest pace still goes on.
export function outageList(history) {
  const list = (history.outages ?? []).map(({from_ms: from, to_ms: to}) => ({from, to, open: history.generated_at_ms - to < 90000}));
  return {list: list.toReversed(), total: list.reduce((sum, item) => sum + item.to - item.from, 0)};
}

export const hostText = address => address.includes(":") ? `[${address}]` : address;
