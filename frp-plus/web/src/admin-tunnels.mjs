import {
  createTunnelController,
  readFRPSHistory,
  tunnelWindows,
  storageLabels,
  qualityLabels,
  stateLabels,
  eventLabels,
  accountingLabels,
  scopeLabels,
  tunnelChartRows,
} from "./admin-tunnels-data.mjs";
import { chart } from "./history-data.mjs";
import { volume as recorded, rate, readClientEvents, clientTitle } from "./admin-frp-data.mjs";

const when = (value) => (value ? new Date(value).toLocaleString("zh-CN", { hour12: false }) : "未知");

export function createTunnelPanel(root, { request }) {
  const document = root.ownerDocument;
  const el = (tag, text, className) => {
    const node = document.createElement(tag);
    if (text !== undefined) node.textContent = text;
    if (className) node.className = className;
    return node;
  };
  const svg = (tag, attrs = {}) => {
    const node = document.createElementNS("http://www.w3.org/2000/svg", tag);
    for (const [key, value] of Object.entries(attrs)) node.setAttribute(key, value);
    return node;
  };
  const controller = createTunnelController({ request, onChange: render });
  const button = (label, action) => {
    const node = el("button", label, "wsk-button wsk-secondary fa-small-button");
    node.type = "button";
    node.addEventListener("click", action);
    return node;
  };
  function plot(title, series, history, window) {
    const figure = el("figure", undefined, "wsk-panel fa-tunnel-chart"),
      caption = el("figcaption", title);
    const rows = tunnelChartRows(history, series);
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
    const drawing = svg("svg", { viewBox: "0 0 450 130", role: "img" }),
      name = svg("title"),
      description = svg("desc"),
      group = svg("g", { transform: "translate(5 10)" });
    name.textContent = title;
    description.textContent = result.summaries.join("。") + "。缺口不连线，不补零。";
    drawing.append(name, description, group);
    for (const y of [0, 55, 110])
      group.append(svg("line", { x1: 0, x2: 440, y1: y, y2: y, class: "fa-tunnel-grid" }));
    result.paths.forEach((path, index) => {
      const line = svg("g", { class: `fa-tunnel-series-${index}` });
      line.append(svg("path", { d: path.path }));
      for (const point of path.dots) line.append(svg("circle", { cx: point.x, cy: point.y, r: 1.6 }));
      group.append(line);
    });
    figure.append(
      el("p", `0 至 ${series[0].format(result.maximum)}`, "fa-muted"),
      drawing,
      el("p", `${when(Date.parse(result.start))} — ${when(history.generated_at_ms)}`, "fa-muted"),
    );
    for (const summary of result.summaries) figure.append(el("p", summary, "fa-muted"));
    return figure;
  }
  function renderHistory(box, s = controller.state) {
    if (!s.history) {
      box.append(el("p", s.historyPending ? "正在读取趋势…" : "选择实例后读取趋势。", "fa-muted"));
      return;
    }
    const h = s.history;
    if (h.metric_storage.state === "disabled") {
      box.append(el("p", "本地域未启用时序存储。实时数据和上下线记录仍可查看。", "fa-muted"));
      return;
    }
    const scope = h.accounting
      ? `${accountingLabels[h.accounting]}，${scopeLabels[h.byte_scope]}。`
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
            read: (p) => (["ok", "partial"].includes(p.quality) ? p.rx_estimated_bytes_per_second : null),
            format: rate,
          },
          {
            name: "frpc → 服务端",
            read: (p) => (["ok", "partial"].includes(p.quality) ? p.tx_estimated_bytes_per_second : null),
            format: rate,
          },
        ],
        h,
        s.window,
      ),
      plot(
        "平均连接数",
        [
          {
            name: "连接数",
            read: (p) => (["ok", "partial"].includes(p.connections_quality) ? p.connections : null),
            format: (n) => Number(n).toLocaleString("zh-CN", { maximumFractionDigits: 2 }),
          },
        ],
        h,
        s.window,
      ),
    );
    box.append(plots);
    const partial = h.points.filter((p) => p.quality === "partial").length,
      unknown = h.points.filter((p) => p.quality === "unknown").length;
    box.append(
      el(
        "p",
        `本窗口 ${h.points.length} 个时间格，字节量部分覆盖 ${partial} 格，未知 ${unknown} 格。缺口字节量单列，不分摊到最后一个时间格。`,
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
    if (h.gap_intervals.length) {
      const gaps = el("details");
      gaps.append(el("summary", `缺失与重置区间（${h.gap_intervals.length}）`));
      const labels = {
        collection_gap: "采样间隔缺失",
        counter_reset: "计数重置",
        collector_gap: "采集器缺失",
        invalid_sample: "无效样本",
      };
      for (const gap of h.gap_intervals)
        gaps.append(
          el(
            "p",
            `${when(gap.from_ms)} — ${when(gap.to_ms)} · ${labels[gap.reason]} · ${qualityLabels[gap.quality]} · 期间已记账 ${recorded(gap.rx_recorded_bytes)} / ${recorded(gap.tx_recorded_bytes)}`,
          ),
        );
      box.append(gaps);
    }
  }

  let route = null,
    epoch = 0,
    sessionEvents = null,
    timer;
  const sessions = el("section", null, "wsk-panel fp-section");
  sessions.id = "frp-client-events";
  const trends = el("section", null, "wsk-panel fp-section");
  trends.id = "frp-trends";

  async function loadSessions(cursor = "", background = false) {
    if (!route || route.instance) return;
    const current = ++epoch;
    const { key } = route;
    const q = new URLSearchParams({ limit: "10" });
    if (key) q.set("client_key", key);
    if (cursor) q.set("cursor", cursor);
    const old = sessions.querySelector("button");
    if (old) old.disabled = true;
    else if (!background) sessions.replaceChildren(el("p", "正在读取客户端事件…", "fa-muted"));
    try {
      const page = readClientEvents(await request(`/api/admin/v1/frp/events?${q}`), key);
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
      if (page.event_storage?.state === "degraded")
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
  function render() {
    if (!route) return;
    const active = trends.contains(document.activeElement) ? document.activeElement.id : null;
    const s = controller.state;
    const title = el("div", null, "fa-panel-heading");
    title.append(el("h2", route.instance ? "代理流量与连接趋势" : "按代理查询历史"));
    if (s.list)
      title.append(
        el("small", `更新于 ${when(s.history?.generated_at_ms ?? s.list.generated_at_ms)}`, "fp-caption"),
      );
    const body = el("div");
    if (s.message) body.append(el("p", s.message, "fp-coverage"));
    if (!s.list) {
      if (s.pending) body.append(el("p", "正在读取代理记录…", "fa-muted"));
    } else if (!s.list.items.length) {
      body.append(el("p", "还没有匹配的历史实例，请在下次采样后刷新。", "fa-muted"));
    } else {
      if (!route.instance) {
        const bar = el("div", null, "fa-actions fp-options");
        const options = [
          ["", "选择代理查看趋势与事件"],
          ...s.list.items.map((t) => [
            t.tunnel_id,
            [t.raw_name, t.user, t.raw_client_id || "临时标识", `#${t.tunnel_id}`]
              .filter(Boolean)
              .join(" · "),
          ]),
        ];
        const field = select("tunnel-choice", "历史代理", options, s.selected?.tunnel_id, (value) =>
          controller.select(value),
        );
        field.options[0].disabled = true;
        bar.append(field);
        if (s.pageIndex > 0) bar.append(button("上一页", controller.previous));
        if (s.list.next_cursor) bar.append(button("下一页", controller.next));
        body.append(bar);
      }
      if (s.selected) {
        const controls = el("div", null, "fa-actions fp-options");
        if (s.instances.length) {
          const instance = select(
            "tunnel-instance",
            "代理实例",
            s.instances.map((i) => [
              i.instance_id,
              `第 ${i.generation} 代 · ${i.protocol.toUpperCase()} · ${stateLabels[i.state.status]}${i.freshness === "stale" && !i.closed_at_ms ? "（已过时）" : ""} · ${when(i.created_at_ms)}`,
            ]),
            s.instanceID,
            controller.selectInstance,
          );
          controls.append(instance);
          if (s.instanceCursor) controls.append(button("更早的实例", controller.moreInstances));
          controls.append(
            select(
              "tunnel-window",
              "趋势时段",
              Object.entries(tunnelWindows),
              s.window,
              controller.setWindow,
            ),
          );
        }
        body.append(controls);
        if (!s.instanceID)
          body.append(el("p", s.detailPending ? "正在读取代理实例…" : "请选择要查询的实例。", "fa-muted"));
        else {
          const history = el("div");
          history.id = "tunnel-history";
          renderHistory(history);
          body.append(history, el("h3", "代理登记与关闭事件"));
          if (s.events) {
            const events = s.events;
            body.append(
              el(
                "p",
                `事件存储${storageLabels[events.event_storage.state]} · 保留 ${events.event_storage.retention_days} 天${events.events_pruned ? " · 部分旧记录已清理" : ""}`,
                "fa-muted",
              ),
            );
            const list = el("ol", null, "fp-events");
            list.id = "tunnel-events";
            for (const event of events.items) {
              const li = el("li");
              li.append(
                el("strong", eventLabels[event.code]),
                el("span", event.state ? stateLabels[event.state.status] : "—"),
                el(
                  "time",
                  event.time_basis === "native"
                    ? when(event.occurred_at_ms)
                    : `观察于 ${when(event.received_at_ms)}`,
                  "fp-caption",
                ),
              );
              list.append(li);
            }
            body.append(list);
            if (!events.items.length) body.append(el("p", "此实例暂无保留事件。", "fa-muted"));
            if (events.next_cursor) body.append(button("更早的代理事件", controller.moreEvents));
          } else if (s.detailPending) body.append(el("p", "正在读取事件…", "fa-muted"));
        }
      }
    }
    trends.replaceChildren(title, body);
    if (active) trends.querySelector(`#${active}`)?.focus({ preventScroll: true });
  }
  const aggregate = el("section", null, "wsk-panel fp-section");
  aggregate.id = "frp-aggregate";
  const metrics = el("div");
  let range = "1h",
    serial = 0;
  async function aggregateHistory(window, background = false) {
    if (!route || route.instance) return;
    const current = ++serial;
    range = window;
    const { key } = route;
    const query = new URLSearchParams({ window });
    if (key) query.set("client_key", key);
    if (!background) metrics.replaceChildren(el("p", "正在读取汇总趋势…", "fa-muted"));
    try {
      const history = readFRPSHistory(await request(`/api/admin/v1/frp/history?${query}`), key);
      if (current !== serial) return;
      metrics.replaceChildren();
      renderHistory(metrics, { history, window });
    } catch {
      if (current === serial)
        metrics.replaceChildren(el("p", "汇总趋势暂不可用，请刷新重试。", "fp-coverage"));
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
    controller.clear();
    sessions.replaceChildren();
    trends.replaceChildren();
    root.replaceChildren();
  }
  function open(next) {
    clear();
    route = next;
    timer = setInterval(() => refresh(true), 30000);
    if (!route.instance) {
      const head = el("div", null, "fa-panel-heading");
      head.append(
        el("h2", route.key ? "frpc 汇总趋势" : "frps 汇总趋势"),
        select("frp-aggregate-window", "汇总时段", Object.entries(tunnelWindows), "1h", aggregateHistory),
      );
      aggregate.append(head, metrics);
      root.append(aggregate, sessions);
      void aggregateHistory("1h");
      void loadSessions();
    }
    root.append(trends);
    void controller.search({ client_key: route.key, native_instance_id: route.instance });
  }
  function refresh(background = false) {
    if (!route || (background && document.hidden)) return;
    // Avoid collapsing an expanded samples table or resetting a paged list.
    if (!background || !metrics.querySelector("details[open]")) void aggregateHistory(range, background);
    if (
      !background ||
      ((sessionEvents?.items.length ?? 0) <= 10 &&
        !sessions.contains(document.activeElement) &&
        !sessions.querySelector("button:disabled"))
    )
      void loadSessions("", background);
    if (!background || !trends.querySelector("details[open]")) void controller.refresh(background);
  }
  return { open, clear, refresh };
}
