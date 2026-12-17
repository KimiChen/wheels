import {decimal} from "./format.mjs";
import {nodeGroups} from "./node-data.mjs";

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
export function select(nodes, query = "", selectedGroup = ALL_GROUPS) {
  const text = query.trim().toLocaleLowerCase("zh-CN");
  return nodes.filter(node => {
    if (!node.name.toLocaleLowerCase("zh-CN").includes(text)) return false;
    if (selectedGroup === ALL_GROUPS) return true;
    const groups = nodeGroups(node);
    return groups.some(group => groupKey(group.id) === selectedGroup);
  });
}
export function overview(nodes) {
  const live = nodes.filter(n => n.session === "online" && n.freshness === "fresh");
  const sum = (key, source = live) => {
    const values = source.map(n => decimal(n.metrics?.[key])).filter(v => v !== null);
    return {value: values.length ? values.reduce((a,b) => a+b, 0n) : null, count: values.length};
  };
  return {total: nodes.length, online: nodes.filter(n => n.session === "online").length,
    offline: nodes.filter(n => n.session === "offline").length, waiting: nodes.filter(n => n.session === "waiting").length,
    rx: sum("net_rx"), tx: sum("net_tx"), rxTotal: sum("net_rx_total", nodes), txTotal: sum("net_tx_total", nodes)};
}
