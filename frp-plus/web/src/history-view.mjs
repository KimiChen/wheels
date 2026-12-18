import {UNKNOWN, bytes, decimal, percent, percentage, ratio, capacity, loadText, el, write} from "./format.mjs";
import {windows, count, dateText, coverage, chart, chartFrame, drawSeries, resourceCharts} from "./history-data.mjs";
import {connectHistory, HISTORY_REFRESH_SECONDS} from "./history-transport.mjs";

function createChart(spec) {
  const element = el("figure", null, "wsk-panel fm-history-chart"), heading = el("figcaption", null, "fm-chart-heading");
  if (spec.key) element.dataset.metric = spec.key;
  const current = el("strong", UNKNOWN, "fm-chart-current"), liveNote = el("p", "等待实时采样", "fm-chart-live-note");
  current.hidden = !spec.key; liveNote.hidden = !spec.key;
  heading.append(el("span", spec.title), current);
  const plotWrap = el("div", null, "fm-chart-plot"), axis = el("div", null, "fm-chart-axis");
  axis.setAttribute("aria-hidden", "true");
  const frame = chartFrame(spec.title, spec.series.length, {gridClass: "fm-chart-grid", seriesClass: index => `fm-chart-series fm-chart-series-${index}`, attributes: {preserveAspectRatio: "none"}});
  plotWrap.hidden = true;
  const ticks = Array.from({length: 3}, () => el("span"));
  axis.append(...ticks); plotWrap.append(axis, frame.root);
  const empty = el("p", "暂无有效采样", "wsk-empty-state fm-chart-empty"), labels = el("div", null, "fm-chart-times");
  const from = el("time"), to = el("time"); labels.append(from, to);
  const legend = el("ul", null, "fm-chart-legend"); legend.hidden = spec.series.length < 2;
  spec.series.forEach((series, index) => legend.append(el("li", series.name, `fm-series-label-${index}`)));
  element.append(heading, liveNote, plotWrap, empty, labels, legend);
  return {element, live(value, note) { write(current, value); write(liveNote, note); }, update(rows, data) {
    const result = chart(rows, spec.series, {window: data.window, generatedAt: data.generated_at, step: data.step_seconds, ceiling: spec.ceiling});
    plotWrap.hidden = result.empty;
    empty.hidden = !result.empty;
    const ceiling = result.empty ? UNKNOWN : spec.series[0].format(result.maximum);
    const maximum = result.maximum, middle = typeof maximum === "bigint" ? maximum / 2n : maximum / 2, zero = typeof maximum === "bigint" ? 0n : 0;
    [maximum, middle, zero].forEach((value, index) => { ticks[index].textContent = result.empty ? UNKNOWN : spec.series[0].format(value); });
    frame.name.textContent = `${spec.title}，纵轴 0 至 ${ceiling}`;
    frame.description.textContent = `${windows[data.window]}。${result.summaries.join("；")}。缺失时间段留白，不补零。`;
    frame.series.forEach((group, index) => drawSeries(group, result.paths[index], 1.7));
    write(from, dateText(result.start)); from.dateTime = result.start;
    write(to, dateText(result.end)); to.dateTime = result.end;
  }};
}

export function createHistoryPanel(body, nodeID) {
  const toolbar = el("div", null, "fm-history-toolbar");
  const refreshInfo = el("p", null, "fm-refresh-info");
  refreshInfo.append(el("strong", `${HISTORY_REFRESH_SECONDS} 秒`), "刷新");
  refreshInfo.title = "页面可见期间自动刷新历史数据";
  const title = el("h2", "历史趋势", "fm-history-title"), rangeSwitch = el("div", null, "wsk-view-switch fm-history-ranges");
  rangeSwitch.setAttribute("role", "group"); rangeSwitch.setAttribute("aria-label", "历史时间范围");
  let selected = "1h", last = null, stopped = false;
  const rangeButtons = new Map();
  for (const [key, name] of Object.entries(windows)) {
    const button = el("button", {"1h": "1 小时", "6h": "6 小时", "24h": "1 天", "7d": "7 天"}[key], "fm-history-range"); button.type = "button";
    button.setAttribute("aria-label", name); button.setAttribute("aria-pressed", String(selected === key)); button.classList.toggle("wsk-is-active", selected === key); rangeSwitch.append(button); rangeButtons.set(key, button);
    button.addEventListener("click", () => {
      selected = key;
      for (const [value, item] of rangeButtons) { item.setAttribute("aria-pressed", String(value === selected)); item.classList.toggle("wsk-is-active", value === selected); }
      connection.select(key);
    });
  }
  const controls = el("div", null, "fm-history-controls"); controls.append(rangeSwitch, refreshInfo);
  toolbar.append(title, controls);
  const status = el("p", "正在准备历史记录…", "fm-history-status"); status.setAttribute("role", "status");
  const storage = el("p", null, "wsk-alert wsk-info fm-history-storage"), content = el("div", null, "fm-history-content"); storage.hidden = true;
  const chartNote = el("p", null, "fm-history-note");
  const charts = el("div", null, "fm-history-charts"), graphs = resourceCharts.map(createChart); charts.append(...graphs.map(g => g.element));
  content.append(chartNote, charts); body.append(toolbar, storage, content, status);
  function onState(state) {
    const stamp = last ? `${windows[last.window]} · 更新于 ${dateText(last.generated_at)}` : "";
    status.dataset.state = state;
    body.setAttribute("aria-busy", state === "loading" ? "true" : "false");
    write(status, state === "loading" ? (last ? `正在读取；当前保留上次成功结果（${stamp}）。` : "正在读取历史记录…") : state === "error" ? (last ? `历史更新失败，${HISTORY_REFRESH_SECONDS} 秒后重试。以下为上次成功结果（${stamp}），可能已过期。` : `暂时无法读取历史记录，${HISTORY_REFRESH_SECONDS} 秒后重试。`) : `${stamp} · 页面可见期间每 ${HISTORY_REFRESH_SECONDS} 秒更新`);
  }
  function onData(data) {
    last = data;
    const state = data.storage.state, dropped = count(data.storage.dropped) ? data.storage.dropped : null;
    storage.dataset.state = state;
    storage.hidden = state === "ready";
    write(storage, state === "disabled" ? "指标历史未启用，暂无历史曲线；今日与套餐流量正常累计。" : state === "degraded" ? `指标历史暂不可用，曲线记录可能不完整${dropped ? `；已丢弃 ${dropped} 条记录` : ""}。缺失数据不会补成 0。` : "历史按分钟归档，最新记录可能延迟约 1 分钟；图表缺口表示没有有效采样。");
    write(chartNote, `${windows[data.window]} · 每个时间段 ${coverage(data.step_seconds)}。数值仅汇总有效采样；缺失时段留白。`);
    for (const graph of graphs) graph.update(data.points, data);
  }
  const connection = connectHistory({nodeID, onData, onState});
  return {
    updateMetrics(metrics) {
      const current = {
        cpu: [percentage(percent(metrics.cpu)), "当前使用率"],
        memory: [percentage(ratio(metrics.mem_used, metrics.mem_total)), capacity(metrics.mem_used, metrics.mem_total)],
        disk: [percentage(ratio(metrics.disk_used, metrics.disk_total)), capacity(metrics.disk_used, metrics.disk_total)],
        network: [`↓ ${bytes(decimal(metrics.net_rx), true)} · ↑ ${bytes(decimal(metrics.net_tx), true)}`, "接收 / 发送 · 当前速率"],
        load: [loadText(metrics.load), "1 / 5 / 15 分钟"],
      };
      graphs.forEach((graph, index) => graph.live(...current[resourceCharts[index].key]));
    },
    setVisible(next) { if (!stopped) connection.activate(next); },
    stop() { stopped = true; connection.stop(); },
  };
}
