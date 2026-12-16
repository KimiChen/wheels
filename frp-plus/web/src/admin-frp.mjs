import {
  frpRoute,
  serverView,
  clientTitle,
  listeners,
  endpointText,
  elapsed,
  volume,
  rate,
  proxyTotals,
  coverage,
  appendSample,
} from "./admin-frp-data.mjs";
import { createTunnelPanel } from "./admin-tunnels.mjs";

const $ = (id) => document.getElementById(id);
function el(tag, text, cls) {
  const n = document.createElement(tag);
  if (text != null) n.textContent = text;
  if (cls) n.className = cls;
  return n;
}
function svg(tag, attrs) {
  const n = document.createElementNS("http://www.w3.org/2000/svg", tag);
  for (const [k, v] of Object.entries(attrs)) n.setAttribute(k, v);
  return n;
}
function link(text, hash, cls = "fp-link") {
  const a = el("a", text, cls);
  a.href = hash;
  return a;
}
function metric(label, value, note, cls = "") {
  const div = el("div", null, cls);
  div.append(el("dt", label), el("dd", value ?? "—"));
  if (note) div.append(el("dd", note, "fp-caption"));
  return div;
}
const time = (ms) => (ms ? new Date(ms).toLocaleString("zh-CN", { hour12: false }) : "—");
const hashFor = (key, id) => "#frp" + (key ? "/" + key : "") + (id ? "/" + id : "");
function replace(root, ...children) {
  const active = root.contains(document.activeElement) ? document.activeElement : null;
  root.replaceChildren(...children);
  // Keep keyboard navigation stable while samples arrive.
  if (active)
    [...root.querySelectorAll("a,button")]
      .find((n) => (active.href ? n.href === active.href : n.dataset.page === active.dataset.page))
      ?.focus({ preventScroll: true });
}
function liveChart(samples) {
  const chart = el("figure", null, "fp-trace");
  const caption = el("figcaption", "最近 60 秒 · 转发速率");
  chart.append(caption);
  if (!samples.some((p) => p.rx != null || p.tx != null)) {
    chart.append(el("p", "等待同一代理实例的连续计数", "fa-muted"));
    return chart;
  }
  const maximum = Math.max(0, ...samples.flatMap((p) => [p.rx ?? 0, p.tx ?? 0]));
  caption.append(el("span", `峰值 ${rate(maximum)}`));
  const graph = svg("svg", {
    viewBox: "0 0 480 92",
    role: "img",
    "aria-label": "从左到右为最近一分钟的收发速率，缺少样本时断开",
  });
  for (const y of [6, 45, 84])
    graph.append(svg("line", { x1: 2, x2: 478, y1: y, y2: y, class: "fa-tunnel-grid" }));
  for (const key of ["rx", "tx"]) {
    let d = "",
      last = null;
    const group = svg("g", { class: `fp-${key}` });
    const end = samples.at(-1).at;
    for (const p of samples) {
      if (!Number.isFinite(p[key])) {
        last = null;
        continue;
      }
      const x = 478 - ((end - p.at) * 476) / 60000,
        y = 84 - (78 * p[key]) / (maximum || 1);
      const contiguous = last !== null && p.at - last <= 5000;
      d += (contiguous ? "L" : "M") + x + " " + y;
      if (!contiguous || p.at === end) group.append(svg("circle", { cx: x, cy: y, r: 2.4 }));
      last = p.at;
    }
    group.append(svg("path", { d }));
    graph.append(group);
  }
  chart.append(graph);
  return chart;
}

function summary(title, totals, { subtitle, hash, extra, samples } = {}) {
  const card = el("section", null, "wsk-panel fp-summary");
  const header = el("div", null, "fa-panel-heading");
  header.append(el("h2", title));
  if (hash) header.append(link("查看连接 →", hash));
  const body = el("div", null, "fp-summary-body");
  const metrics = el("dl", null, "fp-metrics");
  metrics.append(
    metric("接收速率", rate(totals.rx_bytes_per_second), `累计 ${volume(totals.rx_bytes)}`, "fp-rx"),
    metric("发送速率", rate(totals.tx_bytes_per_second), `累计 ${volume(totals.tx_bytes)}`, "fp-tx"),
    metric("当前连接", totals.connections),
    extra ?? metric("已登记代理", totals.proxies),
  );
  body.append(metrics);
  if (samples) body.append(liveChart(samples));
  card.append(header, body);
  if (subtitle) card.append(el("p", subtitle, "fp-caption"));
  card.append(el("p", "按 frpc 方向统计当前实例的转发量，代理重建后重新计数。", "fp-caption"));
  if (coverage(totals)) card.append(el("p", coverage(totals), "fp-coverage"));
  return card;
}
function serverSummary(server, samples, dashboard) {
  const online = server.clients.filter((c) => c.online).length;
  const entry = endpointText({ kind: "tcp", host: server.bind_addr, port: server.bind_port });
  const subtitle = [
    server.server_id,
    entry,
    `运行 ${elapsed(server.started_at_ms, Date.parse(server.generated_at))}`,
    `采样 ${time(Date.parse(server.generated_at))}`,
  ]
    .filter(Boolean)
    .join(" · ");
  return summary("frps 流量与连接", server.totals, {
    subtitle,
    hash: dashboard ? "#frp" : null,
    extra: metric("在线 frpc", online, `${server.totals.proxies} 条代理`),
    samples,
  });
}
function statsRow(row, { title, description, href, status, totals, duration }) {
  const header = el("div", null, "fp-identity");
  header.append(href ? link(title, href) : el("strong", title), el("small", description, "fp-caption"));
  const stats = el("dl", null, "fp-row-metrics");
  stats.append(
    metric("接收", volume(totals.rx_bytes), rate(totals.rx_bytes_per_second), "fp-rx"),
    metric("发送", volume(totals.tx_bytes), rate(totals.tx_bytes_per_second), "fp-tx"),
    metric("连接", totals.connections),
    metric(status, duration),
  );
  row.append(header, stats);
  if (coverage(totals)) row.append(el("small", coverage(totals), "fp-coverage"));
}
function clientRow(c, now) {
  const row = el("li", null, "fp-line");
  row.dataset.online = c.online;
  statsRow(row, {
    title: clientTitle(c),
    description: [
      c.online ? "在线" : "离线",
      c.raw_client_id == null ? "临时标识" : "",
      c.ip,
      `${c.totals.proxies} 条代理`,
    ]
      .filter(Boolean)
      .join(" · "),
    href: hashFor(c.key),
    status: c.online ? "在线时长" : "上次在线",
    duration: elapsed(c.connected_at_ms, c.online ? now : c.disconnected_at_ms),
    totals: c.totals,
  });
  return row;
}
function proxyRow(p, now) {
  const row = el("li", null, "fp-line");
  const endpoints = listeners(p);
  statsRow(row, {
    title: p.name,
    description: `${p.type.toUpperCase()} · ${endpoints[0]}${endpoints.length > 1 ? " 等 " + endpoints.length + " 个入口" : ""}`,
    href: p.instance_id ? hashFor(p.client_key, p.instance_id) : null,
    status: "在线时长",
    duration: elapsed(p.created_at_ms, now),
    totals: proxyTotals(p),
  });
  return row;
}

export function createFRPView({ request, checkSession }) {
  const dashboard = $("frps-dashboard"),
    live = $("frp-live"),
    path = $("frp-path"),
    context = $("frp-context");
  const history = createTunnelPanel($("frp-history"), { request });
  let view = "",
    route = {},
    server = serverView(null),
    samples = [],
    source = null,
    retry = null,
    expiry = null,
    page = 0;
  const pageSize = 25;
  const search = el("input", null, "wsk-control");
  search.type = "search";
  search.maxLength = 128;
  search.addEventListener("input", () => {
    page = 0;
    render();
  });
  const results = el("div");
  const directory = el("section", null, "wsk-panel fp-section");
  const bar = el("div", null, "fa-panel-heading");
  const heading = el("h2");
  bar.append(heading, search);
  directory.append(bar, results);
  function list(items, title, row, match) {
    const query = search.value.trim().toLowerCase();
    const records = query ? items.filter((item) => match(item).toLowerCase().includes(query)) : items;
    page = Math.min(page, Math.max(0, Math.ceil(records.length / pageSize) - 1));
    const start = page * pageSize;
    heading.textContent = `${title} · ${records.length}`;
    search.placeholder = route.key ? "搜索代理名或类型" : "搜索用户、客户端或 IP";
    search.setAttribute("aria-label", search.placeholder);
    const ul = el("ul", null, "fp-list");
    if (records.length === 0) ul.append(el("li", query ? "没有匹配项。" : `当前没有${title}。`, "fa-muted"));
    for (const item of records.slice(start, start + pageSize))
      ul.append(row(item, Date.parse(server.generated_at)));
    const pager = el("div", null, "fa-actions fp-pager");
    if (records.length > pageSize) {
      for (const step of [-1, 1]) {
        const btn = el("button", step < 0 ? "上一页" : "下一页", "wsk-button wsk-secondary fa-small-button");
        btn.type = "button";
        btn.dataset.page = String(step);
        btn.disabled = step < 0 ? !page : start + pageSize >= records.length;
        btn.addEventListener("click", () => {
          page += step;
          render();
        });
        pager.append(btn);
      }
    }
    replace(results, ul, pager);
    return directory;
  }

  function render() {
    if (!["dashboard", "frp"].includes(view)) return;
    const ready = server.state === "ready",
      now = Date.parse(server.generated_at);
    const unavailable = el(
      "p",
      server.state === "busy"
        ? "frps 正忙，等待下次采样。"
        : server.state === "truncated"
          ? "登记数量超过采样上限。"
          : "frps 实时数据暂不可用。",
      "wsk-panel fp-section",
    );
    if (view === "dashboard") {
      if (!ready) unavailable.append(" ", link("查看连接记录 →", "#frp"));
      replace(dashboard, ready ? serverSummary(server, samples, true) : unavailable);
      return;
    }
    const { key, instance } = route;
    const client = server.clients.find((c) => c.key === key);
    const proxies = key ? server.proxies.filter((p) => p.client_key === key) : [];
    const proxy = instance ? proxies.find((p) => p.instance_id === instance) : null;
    const crumbs = [link("frps", "#frp")];
    if (key) crumbs.push(" / ", link(clientTitle(client), hashFor(key)));
    if (instance) crumbs.push(" / ", el("span", proxy?.name ?? "历史代理"));
    replace(path, ...crumbs);
    context.textContent = ready ? `本地域 frps 实际登记 · ${time(now)}` : "保留的历史记录仍可查询";
    if (!ready) {
      replace(live, unavailable);
      return;
    }
    if (instance) {
      if (!proxy) {
        replace(live, el("p", "本次登记已结束或暂未采集到，历史按实例保留。", "fp-section wsk-panel"));
        return;
      }
      const card = summary(proxy.name, proxyTotals(proxy), {
        extra: metric("在线时长", elapsed(proxy.created_at_ms, now)),
        subtitle: `${proxy.type.toUpperCase()} · 登记于 ${time(proxy.created_at_ms)}`,
      });
      const entries = el("div", null, "fp-entries");
      entries.append(el("strong", "监听入口"));
      for (const addr of listeners(proxy)) entries.append(el("code", addr));
      card.append(entries, el("p", "监听地址由 frps 报告，外网可达性取决于实际网络。", "fp-caption"));
      replace(live, card);
      return;
    }
    let card, table;
    if (key) {
      if (client) {
        const duration = elapsed(client.connected_at_ms, client.online ? now : client.disconnected_at_ms);
        const subtitle = [
          client.online
            ? `已在线 ${duration}`
            : `${time(client.disconnected_at_ms)} 离线，上次在线 ${duration}`,
          client.raw_client_id == null ? "临时连接标识" : "",
          client.hostname,
          client.ip,
          client.version,
          client.wire_protocol,
        ]
          .filter(Boolean)
          .join(" · ");
        card = summary(clientTitle(client), client.totals, { subtitle });
      } else card = el("p", "当前登记表中没有此客户端，仍可查看保留的历史。", "fp-section wsk-panel");
      table = list(proxies, "已登记代理", proxyRow, (p) => p.name + " " + p.type);
    } else {
      card = serverSummary(server, samples, false);
      table = list(server.clients, "已登记客户端", clientRow, (c) =>
        [c.user, c.client_id, c.hostname, c.ip].join(" "),
      );
    }
    // Leave the search field in the DOM across live updates.
    if (live.lastElementChild === table) live.firstElementChild.replaceWith(card);
    else replace(live, card, table);
  }
  function update(raw) {
    const next = serverView(raw);
    if (
      server.state === "ready" &&
      next.state === "ready" &&
      next.server_id === server.server_id &&
      Date.parse(next.generated_at) < Date.parse(server.generated_at)
    )
      return;
    samples = appendSample(samples, next);
    server = next;
    clearTimeout(expiry);
    // Even if a disconnected tab has no further REST responses, old readings expire.
    if (next.state === "ready")
      expiry = setTimeout(() => {
        server = serverView(null);
        render();
      }, 15000);
    render();
  }
  function stop() {
    clearTimeout(retry);
    source?.close();
    source = null;
  }
  function connect() {
    stop();
    if (document.hidden || !["dashboard", "frp"].includes(view) || !globalThis.EventSource) return;
    const stream = new EventSource("/events/admin");
    source = stream;
    stream.addEventListener("snapshot", (event) => {
      if (source !== stream) return;
      try {
        update(JSON.parse(event.data).frp);
      } catch {
        update(null);
      }
    });
    stream.onerror = () => {
      if (source !== stream) return;
      stop();
      retry = setTimeout(connect, 5000);
      void checkSession();
    };
  }
  document.addEventListener("visibilitychange", connect);
  window.addEventListener("pagehide", stop);
  window.addEventListener("pageshow", connect);
  return {
    update,
    show(next) {
      const previous = view;
      view = next;
      const changed = previous !== view || location.hash !== route.hash;
      if (changed) {
        route = { ...frpRoute(location.hash), hash: location.hash };
        page = 0;
        search.value = "";
        if (view === "frp") history.open(route);
        else history.clear();
      }
      render();
      if (previous !== view) connect();
    },
    refresh() {
      if (view === "frp") history.refresh();
    },
    clear() {
      view = "";
      route = {};
      stop();
      clearTimeout(expiry);
      samples = [];
      server = serverView(null);
      search.value = "";
      for (const root of [dashboard, live, path, context, results]) root.replaceChildren();
      history.clear();
    },
  };
}
