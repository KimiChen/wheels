import {UNKNOWN, bytes, uint64, svg} from "./format.mjs";

export const windows = {"1h": "最近 1 小时", "6h": "最近 6 小时", "24h": "最近 24 小时", "7d": "最近 7 天"};
const seconds = {"1h": 3600, "6h": 21600, "24h": 86400, "7d": 604800};
export const finite = n => typeof n === "number" && Number.isFinite(n) && n >= 0 ? n : null;
export const count = n => Number.isSafeInteger(n) && n >= 0;
const validDate = raw => typeof raw === "string" && Number.isFinite(Date.parse(raw));
function usedPercent(usedText, totalText) {
  const used = uint64(usedText), total = uint64(totalText);
  return used === null || total === null || total === 0n || used > total ? null : Number(used * 10000n / total) / 100;
}
export const memoryPercent = point => usedPercent(point.mem_used, point.mem_total);
export const diskPercent = point => usedPercent(point.disk_used, point.disk_total);
export function dateText(raw, withDate = true) {
  return validDate(raw) ? new Date(raw).toLocaleString("zh-CN", {month: withDate ? "2-digit" : undefined, day: withDate ? "2-digit" : undefined, hour: "2-digit", minute: "2-digit", hour12: false}) : UNKNOWN;
}
export function coverage(raw) {
  if (finite(raw) === null) return UNKNOWN;
  return raw < 60 ? `${Math.floor(raw)} 秒` : raw < 3600 ? `${Math.floor(raw / 60)} 分钟` : `${(raw / 3600).toFixed(1)} 小时`;
}
// BigInt byte counters stay integers. Only a bounded ratio becomes a coordinate.
function fraction(value, maximum) {
  if (typeof value === "bigint") return maximum === 0n ? 0 : Number(value * 1000000n / maximum) / 1000000;
  return maximum === 0 ? 0 : value / maximum;
}
// chart() plots into a width × height area. chartFrame() insets that area in
// the view box for the public history charts and the admin trends alike.
const width = 440, height = 110;
export function chartFrame(title, count, {gridClass, seriesClass, attributes = {}}) {
  const root = svg("svg", {viewBox: `0 0 ${width + 10} ${height + 20}`, role: "img", ...attributes});
  const name = svg("title"), description = svg("desc"), area = svg("g", {transform: "translate(5 10)"});
  name.textContent = title;
  for (const y of [0, height / 2, height]) area.append(svg("line", {x1: 0, x2: width, y1: y, y2: y, class: gridClass}));
  const series = Array.from({length: count}, (_, index) => svg("g", {class: seriesClass(index)}));
  area.append(...series);
  root.append(name, description, area);
  return {root, name, description, series};
}
// A lone valid bucket stays visible as a dot even when no line can be drawn.
export function drawSeries(group, {path, dots}, radius) {
  group.replaceChildren(svg("path", {d: path}));
  for (const point of dots) group.append(svg("circle", {cx: point.x, cy: point.y, r: radius}));
}
// The default reader takes a row of the public node history: an ISO time, and
// one sample count that gates every series of the row. Other sources pass theirs.
const nodePoint = (row, s) => ({at: Date.parse(row.at), value: row.samples > 0 ? s.read(row) : null});
export function chart(rows, series, {window, generatedAt, step, ceiling = null, point = nodePoint}) {
  const end = Date.parse(generatedAt), start = end - seconds[window] * 1000;
  // A bucket is named by its start, and the first one starts on a whole minute
  // before the window does. It still holds samples of the window, so buckets
  // are chosen by overlap and that one is drawn at the left edge.
  const values = series.map(s => rows.map(row => point(row, s)).filter(p => p.at + step * 1000 > start && p.at <= end));
  const known = values.flat().filter(p => p.value !== null).map(p => p.value);
  const maximum = ceiling ?? (known.length ? known.reduce((a, b) => a > b ? a : b) : 0);
  const paths = values.map(points => {
    let previous = null, path = "";
    const dots = [];
    for (const p of points) {
      if (p.value === null) { previous = null; continue; }
      const x = ((Math.max(p.at, start) - start) / (end - start) * width).toFixed(2), y = (height - fraction(p.value, maximum) * height).toFixed(2);
      path += `${previous !== null && p.at - previous <= step * 1500 ? "L" : "M"}${x},${y} `;
      dots.push({x, y}); previous = p.at;
    }
    return {path: path.trim(), dots};
  });
  const summaries = values.map((points, index) => {
    const valid = points.filter(p => p.value !== null), fmt = series[index].format;
    if (!valid.length) return `${series[index].name}：暂无有效采样`;
    const nums = valid.map(p => p.value), min = nums.reduce((a,b) => a < b ? a : b), max = nums.reduce((a,b) => a > b ? a : b);
    return `${series[index].name}：最近有效值 ${fmt(valid.at(-1).value)}（${dateText(new Date(valid.at(-1).at).toISOString())}），范围 ${fmt(min)} – ${fmt(max)}，${valid.length} 个有效时间段`;
  });
  return {paths, summaries, maximum, empty: !known.length, start: new Date(start).toISOString(), end: generatedAt};
}
export const resourceCharts = [
  {key: "cpu", title: "CPU 使用率", ceiling: 100, series: [{name: "CPU", read: p => finite(p.cpu) !== null && p.cpu <= 100 ? p.cpu : null, format: n => `${n.toFixed(1)}%`}]},
  {key: "memory", title: "内存使用率", ceiling: 100, series: [{name: "内存", read: memoryPercent, format: n => `${n.toFixed(1)}%`}]},
  {key: "disk", title: "存储使用率", ceiling: 100, series: [{name: "存储", read: diskPercent, format: n => `${n.toFixed(1)}%`}]},
  {key: "network", title: "网络速率", series: [{name: "接收", read: p => uint64(p.net_rx), format: n => bytes(n, true)}, {name: "发送", read: p => uint64(p.net_tx), format: n => bytes(n, true)}]},
  {key: "load", title: "系统负载", series: [0,1,2].map((index) => ({name: `${[1,5,15][index]} 分钟`, read: p => Array.isArray(p.load) ? finite(p.load[index]) : null, format: n => n.toFixed(2)}))},
];
