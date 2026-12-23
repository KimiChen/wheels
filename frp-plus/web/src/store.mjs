import {decimal} from "./format.mjs";
import {sessionCounts} from "./node-data.mjs";

export const ALL_REGIONS = "all";
export const regionKey = id => `region:${id}`;

// The server sorts the nodes by region, in the order of its configuration. The
// buttons keep that order and only name regions that have a public node.
export function regionOptions(nodes) {
  const regions = new Map();
  for (const {region} of nodes) {
    if (!regions.has(region.id)) regions.set(region.id, {key: regionKey(region.id), name: region.name, count: 0});
    regions.get(region.id).count++;
  }
  return [{key: ALL_REGIONS, name: "全部", count: nodes.length}, ...regions.values()];
}
export function resolveRegion(selected, options) { return options.some(region => region.key === selected) ? selected : ALL_REGIONS; }
export function select(nodes, selected = ALL_REGIONS) {
  return nodes.filter(node => selected === ALL_REGIONS || regionKey(node.region.id) === selected);
}
export function overview(nodes) {
  const live = nodes.filter(n => n.session === "online" && n.freshness === "fresh");
  const sum = (key, source = live) => {
    const values = source.map(n => decimal(n.metrics?.[key])).filter(v => v !== null);
    return {value: values.length ? values.reduce((a,b) => a+b, 0n) : null, count: values.length};
  };
  return {...sessionCounts(nodes), rx: sum("net_rx"), tx: sum("net_tx"), rxTotal: sum("net_rx_total", nodes), txTotal: sum("net_tx_total", nodes)};
}
