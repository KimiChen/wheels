import {decimal} from "./format.mjs";
import {nodeGroups, sessionCounts} from "./node-data.mjs";

export const ALL_GROUPS = "all";
export const groupKey = id => `group:${id}`;

// Overview supplies one region per node. Regional monitors have no filter.
export function groupOptions(nodes) {
  const groups = new Map();
  for (const node of nodes) {
    const memberships = nodeGroups(node);
    for (const group of memberships) {
      if (!groups.has(group.id)) groups.set(group.id, {key: groupKey(group.id), name: group.name, count: 0});
      groups.get(group.id).count++;
    }
  }
  return [{key: ALL_GROUPS, name: "全部", count: nodes.length},
    ...[...groups].sort(([a], [b]) => BigInt(a) < BigInt(b) ? -1 : 1).map(([, group]) => group)];
}
export function resolveGroupSelection(selected, options) { return options.some(group => group.key === selected) ? selected : ALL_GROUPS; }
export function select(nodes, selectedGroup = ALL_GROUPS) {
  return nodes.filter(node => selectedGroup === ALL_GROUPS || nodeGroups(node).some(group => groupKey(group.id) === selectedGroup));
}
export function overview(nodes) {
  const live = nodes.filter(n => n.session === "online" && n.freshness === "fresh");
  const sum = (key, source = live) => {
    const values = source.map(n => decimal(n.metrics?.[key])).filter(v => v !== null);
    return {value: values.length ? values.reduce((a,b) => a+b, 0n) : null, count: values.length};
  };
  return {...sessionCounts(nodes), rx: sum("net_rx"), tx: sum("net_tx"), rxTotal: sum("net_rx_total", nodes), txTotal: sum("net_tx_total", nodes)};
}
