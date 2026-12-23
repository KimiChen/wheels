import { chart, chartFrame, drawSeries, windows } from "./history-data.mjs";
import {
  volume as recorded,
  rate,
  tunnelHash,
  storageLabels,
  qualityLabels,
  trendPoint,
} from "./admin-tunnels-data.mjs";
import { dateTimeText, el } from "./format.mjs";

const when = (value) => dateTimeText(value, "未知");
const eventLabels = {
  node: { true: "节点上线", false: "节点离线" },
  frp: { true: "连上主控", false: "断开主控" },
};

// The stored side of the tunnel page: the trend of the level on screen and,
// above a single tunnel, when its nodes went up and down.
export function createHistoryPanel(root, { request, nodeName }) {
  const button = (label, action) => {
    const node = el("button", label, "wsk-button wsk-secondary fa-small-button");
    node.type = "button";
    node.addEventListener("click", action);
    return node;
  };
  function plot(title, series, history, window) {
    const figure = el("figure", undefined, "wsk-panel fa-tunnel-chart"),
      caption = el("figcaption", title);
    const result = chart(history.points, series, {
      window,
      generatedAt: new Date(history.generated_at_ms).toISOString(),
      step: history.step_seconds,
      point: trendPoint,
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
    if (h.storage.state === "disabled") {
      box.append(el("p", "没有启用历史存储。实时数据和上下线记录仍可查看。", "fa-muted"));
      return;
    }
    const scope = route.tunnel ? "按隧道名称记录，隧道停用再启用后接续同一条曲线。" : "按当时在线的节点汇总。";
    box.append(
      el(
        "p",
        `历史存储${storageLabels[h.storage.state]} · 保留 ${h.storage.retention_days} 天 · ${h.step_seconds} 秒一格。历史为近似值。${scope}`,
        "fa-muted",
      ),
    );
    const plots = el("div", null, "fp-plots");
    plots.append(
      plot(
        "转发速率估算",
        [
          {
            name: "接收",
            read: (p) => p.rx_bytes_per_second,
            format: rate,
          },
          {
            name: "发送",
            read: (p) => p.tx_bytes_per_second,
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
            read: (p) => p.connections,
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
    for (const label of ["时间", "质量 / 平均连接", "样本 / 覆盖秒", "接收量 / 发送量"])
      row.append(el("th", label));
    head.append(row);
    table.append(head);
    const body = el("tbody");
    for (const p of h.points) {
      const tr = el("tr");
      for (const value of [
        when(p.at_ms),
        `${qualityLabels[p.quality]} / ${p.connections == null ? "—" : Math.round(p.connections * 100) / 100}`,
        `${p.samples} / ${Math.round(p.coverage_seconds)}`,
        `${recorded(p.rx_bytes)} / ${recorded(p.tx_bytes)}`,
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
  sessions.id = "tunnel-events";
  const scopeQuery = (values) => {
    const q = new URLSearchParams(values);
    if (route.node) q.set("node_id", route.node);
    else if (route.region) q.set("region", route.region);
    return q;
  };

  async function loadSessions(cursor = "", background = false) {
    if (!route || route.tunnel) return;
    const current = ++epoch;
    const q = scopeQuery({ limit: "10" });
    if (cursor) q.set("cursor", cursor);
    const old = sessions.querySelector("button");
    if (old) old.disabled = true;
    else if (!background) sessions.replaceChildren(el("p", "正在读取上下线记录…", "fa-muted"));
    try {
      const page = await request(`/api/admin/v1/events?${q}`);
      if (epoch !== current) return;
      const items = cursor ? [...sessionEvents.items, ...page.items] : page.items;
      sessionEvents = { ...page, items };
      const list = el("ol", null, "fp-events");
      for (const event of items) {
        const li = el("li");
        const state = el("strong", eventLabels[event.kind][event.online]);
        state.dataset.online = event.online;
        const node = el("a", nodeName(event.node_id), "fp-link");
        node.href = tunnelHash({ node: event.node_id });
        li.append(state, node, el("time", when(event.occurred_at_ms), "fp-caption"));
        list.append(li);
      }
      sessions.replaceChildren(el("h2", "上下线记录"), list);
      if (!items.length) sessions.append(el("p", "暂时没有保留的记录。", "fa-muted"));
      if (page.next_cursor && items.length < 1000)
        sessions.append(button("更早的记录", () => loadSessions(page.next_cursor)));
      else if (page.next_cursor) sessions.append(el("p", "已展示最近 1000 条记录。", "fa-muted"));
    } catch {
      if (epoch !== current) return;
      if (old) old.disabled = false;
      if (!cursor) sessions.replaceChildren(el("h2", "上下线记录"));
      sessions.append(el("p", "上下线记录暂不可用，可刷新重试。", "fp-coverage"));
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
  aggregate.id = "tunnel-trend";
  const metrics = el("div");
  let range = "1h",
    serial = 0;
  async function loadTrend(window, background = false) {
    if (!route) return;
    const current = ++serial;
    range = window;
    const query = scopeQuery({ window });
    if (route.tunnel) query.set("tunnel", route.tunnel);
    if (!background) metrics.replaceChildren(el("p", "正在读取趋势…", "fa-muted"));
    try {
      const history = await request(`/api/admin/v1/tunnels/history?${query}`);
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
      el("h2", route.tunnel ? "隧道趋势" : route.node ? "节点趋势" : route.region ? "地域趋势" : "全部地域趋势"),
      select("tunnel-trend-window", "趋势时段", Object.entries(windows), "1h", loadTrend),
    );
    aggregate.append(head, metrics);
    root.append(aggregate);
    void loadTrend("1h");
    if (!route.tunnel) {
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
