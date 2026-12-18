import { chart, chartFrame, drawSeries, windows } from "./history-data.mjs";
import {
  volume as recorded,
  rate,
  clientTitle,
  storageLabels,
  qualityLabels,
  trendRows,
} from "./admin-frp-data.mjs";
import { dateTimeText, el } from "./format.mjs";

const when = (value) => dateTimeText(value, "未知");
// A partly covered bucket still carries a usable mean; an unknown one does not.
const counted = (quality) => ["ok", "partial"].includes(quality);

// The stored side of the FRP page: the trend of the level on screen (the frps,
// one frpc or one proxy) and, above the proxy level, frpc sign-ins and sign-outs.
export function createHistoryPanel(root, { request }) {
  const button = (label, action) => {
    const node = el("button", label, "wsk-button wsk-secondary fa-small-button");
    node.type = "button";
    node.addEventListener("click", action);
    return node;
  };
  function plot(title, series, history, window) {
    const figure = el("figure", undefined, "wsk-panel fa-tunnel-chart"),
      caption = el("figcaption", title);
    const rows = trendRows(history, series);
    const result = chart(rows, series, {
      window,
      generatedAt: new Date(history.generated_at_ms).toISOString(),
      step: history.step_seconds,
    });
    figure.append(caption);
    if (result.empty) {
      figure.append(el("p", "本时段还没有可用样本。", "fa-muted"));
      return figure;
    }
    const frame = chartFrame(title, series.length, {
      gridClass: "fa-tunnel-grid",
      seriesClass: (index) => `fa-tunnel-series-${index}`,
    });
    frame.description.textContent = result.summaries.join("。") + "。缺口不连线，不补零。";
    result.paths.forEach((path, index) => drawSeries(frame.series[index], path, 1.6));
    figure.append(
      el("p", `0 至 ${series[0].format(result.maximum)}`, "fa-muted"),
      frame.root,
      el("p", `${when(Date.parse(result.start))} — ${when(history.generated_at_ms)}`, "fa-muted"),
    );
    for (const summary of result.summaries) figure.append(el("p", summary, "fa-muted"));
    return figure;
  }
  function renderHistory(box, h, window) {
    if (h.metric_storage.state === "disabled") {
      box.append(el("p", "本地域未启用时序存储。实时数据和上下线记录仍可查看。", "fa-muted"));
      return;
    }
    const scope = route.proxy
      ? "按代理名称记录，重新登记后接续同一条曲线。"
      : "按当时登记的代理汇总，速率只统计有连续计数的实例。";
    box.append(
      el(
        "p",
        `指标存储${storageLabels[h.metric_storage.state]} · 保留 ${h.metric_storage.retention_days} 天 · ${h.step_seconds} 秒一格。历史为近似值。${scope}`,
        "fa-muted",
      ),
    );
    const plots = el("div", null, "fp-plots");
    plots.append(
      plot(
        "转发速率估算",
        [
          {
            name: "服务端 → frpc",
            read: (p) => (counted(p.quality) ? p.rx_estimated_bytes_per_second : null),
            format: rate,
          },
          {
            name: "frpc → 服务端",
            read: (p) => (counted(p.quality) ? p.tx_estimated_bytes_per_second : null),
            format: rate,
          },
        ],
        h,
        window,
      ),
      plot(
        "平均连接数",
        [
          {
            name: "连接数",
            read: (p) => (counted(p.connections_quality) ? p.connections : null),
            format: (n) => Number(n).toLocaleString("zh-CN", { maximumFractionDigits: 2 }),
          },
        ],
        h,
        window,
      ),
    );
    box.append(plots);
    const partial = h.points.filter((p) => p.quality === "partial").length,
      unknown = h.points.filter((p) => p.quality === "unknown").length;
    box.append(
      el(
        "p",
        `本窗口 ${h.points.length} 个时间格，字节量部分覆盖 ${partial} 格，未知 ${unknown} 格。`,
        "fa-muted",
      ),
    );
    const samples = el("details"),
      summary = el("summary", "采样覆盖与入账明细");
    samples.append(summary);
    const table = el("table", undefined, "fa-tunnel-samples"),
      head = el("thead"),
      row = el("tr");
    for (const label of ["时间", "字节质量 / 连接质量", "样本 / 覆盖秒", "接收量 / 发送量"])
      row.append(el("th", label));
    head.append(row);
    table.append(head);
    const body = el("tbody");
    for (const p of h.points) {
      const tr = el("tr");
      for (const value of [
        when(p.at_ms),
        `${qualityLabels[p.quality]} / ${qualityLabels[p.connections_quality]}`,
        `${p.samples} / ${p.coverage_seconds}`,
        `${recorded(p.rx_recorded_bytes)} / ${recorded(p.tx_recorded_bytes)}`,
      ])
        tr.append(el("td", value));
      body.append(tr);
    }
    table.append(body);
    samples.append(table);
    box.append(samples);
  }

  let route = null,
    epoch = 0,
    sessionEvents = null,
    timer;
  const sessions = el("section", null, "wsk-panel fp-section");
  sessions.id = "frp-client-events";

  async function loadSessions(cursor = "", background = false) {
    if (!route || route.proxy) return;
    const current = ++epoch;
    const { key } = route;
    const q = new URLSearchParams({ limit: "10" });
    if (key) q.set("client_key", key);
    if (cursor) q.set("cursor", cursor);
    const old = sessions.querySelector("button");
    if (old) old.disabled = true;
    else if (!background) sessions.replaceChildren(el("p", "正在读取客户端事件…", "fa-muted"));
    try {
      const page = await request(`/api/admin/v1/frp/events?${q}`);
      if (epoch !== current) return;
      const items = cursor ? [...sessionEvents.items, ...page.items] : page.items;
      sessionEvents = { ...page, items };
      const list = el("ol", null, "fp-events");
      for (const event of items) {
        const li = el("li");
        const state = el("strong", event.online ? "上线" : "下线");
        state.dataset.online = event.online;
        const client = el("a", clientTitle(event), "fp-link");
        client.href = `#frp/${event.client_key}`;
        li.append(state, client, el("time", when(event.occurred_at_ms), "fp-caption"));
        if (event.missing)
          li.append(
            el("small", `采集窗口此前缺少 ${event.missing} 个事件，涉及的客户端未知。`, "fp-coverage"),
          );
        list.append(li);
      }
      sessions.replaceChildren(el("h2", "frpc 上下线"), list);
      if (page.event_storage.state === "degraded")
        sessions.append(el("p", "事件存储降级，记录可能不完整。", "fp-coverage"));
      if (!items.length) sessions.append(el("p", "暂时没有保留的上下线记录。", "fa-muted"));
      if (page.next_cursor && items.length < 1000)
        sessions.append(button("更早的上线与下线", () => loadSessions(page.next_cursor)));
      else if (page.next_cursor) sessions.append(el("p", "已展示最近 1000 条记录。", "fa-muted"));
    } catch {
      if (epoch !== current) return;
      if (old) old.disabled = false;
      if (!cursor) sessions.replaceChildren(el("h2", "frpc 上下线"));
      sessions.append(el("p", "客户端事件暂不可用，可刷新重试。", "fp-coverage"));
    }
  }
  function select(id, label, options, value, action) {
    const field = el("select", null, "wsk-control");
    field.setAttribute("aria-label", label);
    field.id = id;
    for (const [key, text] of options) {
      const option = el("option", text);
      option.value = key;
      field.append(option);
    }
    field.value = value ?? "";
    field.addEventListener("change", () => action(field.value));
    return field;
  }
  const aggregate = el("section", null, "wsk-panel fp-section");
  aggregate.id = "frp-aggregate";
  const metrics = el("div");
  let range = "1h",
    serial = 0;
  async function loadTrend(window, background = false) {
    if (!route) return;
    const current = ++serial;
    range = window;
    const { key, proxy } = route;
    const query = new URLSearchParams({ window });
    if (key) query.set("client_key", key);
    if (proxy) query.set("proxy", proxy);
    if (!background) metrics.replaceChildren(el("p", "正在读取趋势…", "fa-muted"));
    try {
      const history = await request(`/api/admin/v1/frp/history?${query}`);
      if (current !== serial) return;
      metrics.replaceChildren();
      renderHistory(metrics, history, window);
    } catch {
      if (current === serial) metrics.replaceChildren(el("p", "趋势暂不可用，请刷新重试。", "fp-coverage"));
    }
  }
  function clear() {
    clearInterval(timer);
    serial++;
    metrics.replaceChildren();
    aggregate.replaceChildren();
    route = null;
    epoch++;
    sessionEvents = null;
    sessions.replaceChildren();
    root.replaceChildren();
  }
  function open(next) {
    clear();
    route = next;
    timer = setInterval(() => refresh(true), 30000);
    const head = el("div", null, "fa-panel-heading");
    head.append(
      el("h2", route.proxy ? "代理趋势" : route.key ? "frpc 汇总趋势" : "frps 汇总趋势"),
      select("frp-aggregate-window", "趋势时段", Object.entries(windows), "1h", loadTrend),
    );
    aggregate.append(head, metrics);
    root.append(aggregate);
    void loadTrend("1h");
    if (!route.proxy) {
      root.append(sessions);
      void loadSessions();
    }
  }
  function refresh(background = false) {
    if (!route || (background && document.hidden)) return;
    // Avoid collapsing an expanded samples table or resetting a paged list.
    if (!background || !metrics.querySelector("details[open]")) void loadTrend(range, background);
    if (
      !background ||
      ((sessionEvents?.items.length ?? 0) <= 10 &&
        !sessions.contains(document.activeElement) &&
        !sessions.querySelector("button:disabled"))
    )
      void loadSessions("", background);
  }
  return { open, clear, refresh };
}
