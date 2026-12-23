import {
  tunnelHash,
  tunnelRoute,
  tunnelStates,
  frpState,
  entries,
  elapsed,
  volume,
  rate,
  appendSample,
} from "./admin-tunnels-data.mjs";
import { createHistoryPanel } from "./admin-tunnels-history.mjs";
import { portNote } from "./admin-ports.mjs";
import { lineEntries } from "./admin-lines-data.mjs";
import { RELAY } from "./node-data.mjs";
import { dateTimeText, el, svg } from "./format.mjs";

const $ = (id) => document.getElementById(id);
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
function replace(root, ...children) {
  const active = root.contains(document.activeElement) ? document.activeElement : null;
  root.replaceChildren(...children);
  // Keep keyboard navigation stable while samples arrive.
  if (active)
    [...root.querySelectorAll("a,button")]
      .find((n) => (active.href ? n.href === active.href : n.dataset.page === active.dataset.page))
      ?.focus({ preventScroll: true });
}
function liveChart(samples, gap) {
  const chart = el("figure", null, "fp-trace");
  const caption = el("figcaption", "最近 60 秒 · 转发速率");
  chart.append(caption);
  if (!samples.some((p) => p.rx != null || p.tx != null)) {
    chart.append(el("p", "等待节点连续上报", "fa-muted"));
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
      const contiguous = last !== null && p.at - last <= gap;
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

const counts = (t) => `${t.running} / ${t.tunnels} 条隧道运行中`;
function summary(title, totals, { subtitle, hash, extra, trace } = {}) {
  const card = el("section", null, "wsk-panel fp-summary");
  const header = el("div", null, "fa-panel-heading");
  header.append(el("h2", title));
  if (hash) header.append(link("查看隧道 →", hash));
  const body = el("div", null, "fp-summary-body");
  const metrics = el("dl", null, "fp-metrics");
  metrics.append(
    metric("接收速率", rate(totals.rx_bytes_per_second), `累计 ${volume(totals.rx_bytes)}`, "fp-rx"),
    metric("发送速率", rate(totals.tx_bytes_per_second), `累计 ${volume(totals.tx_bytes)}`, "fp-tx"),
    metric("当前连接", totals.connections, "不含 UDP"),
    extra ?? metric("已连主控的节点", `${totals.connected} / ${totals.nodes}`, counts(totals)),
  );
  body.append(metrics);
  if (trace) body.append(trace);
  card.append(header, body);
  if (subtitle) card.append(el("p", subtitle, "fp-caption"));
  card.append(el("p", "接收是主控发往节点的数据，发送是节点发回的数据。累计从节点程序启动时算起。", "fp-caption"));
  return card;
}
function statsRow({ title, description, href, status, duration, totals, error }) {
  const row = el("li", null, "fp-line");
  const header = el("div", null, "fp-identity");
  header.append(link(title, href), el("small", description, "fp-caption"));
  const stats = el("dl", null, "fp-row-metrics");
  stats.append(
    metric("接收", volume(totals.rx_bytes), rate(totals.rx_bytes_per_second), "fp-rx"),
    metric("发送", volume(totals.tx_bytes), rate(totals.tx_bytes_per_second), "fp-tx"),
    metric("连接", totals.connections),
    metric(status, duration),
  );
  row.append(header, stats);
  if (error) row.append(el("small", error, "fp-coverage"));
  return row;
}
const regionRow = (region) =>
  statsRow({
    title: region.name,
    description: region.server_addr ? `${region.server_addr}:${region.server_port}` : "配置中已没有这个地域",
    href: tunnelHash({ region: region.id }),
    status: "已连主控",
    duration: `${region.totals.connected} / ${region.totals.nodes} 台`,
    totals: region.totals,
  });
const empty = {
  nodes: 1,
  connected: 0,
  tunnels: 0,
  running: 0,
  connections: null,
  rx_bytes: null,
  tx_bytes: null,
  rx_bytes_per_second: null,
  tx_bytes_per_second: null,
};
function nodeRow(node, now) {
  const totals = node.frp?.totals ?? empty;
  return statsRow({
    title: node.name,
    description: `${frpState(node)} · ${counts(totals)}`,
    href: tunnelHash({ node: node.id }),
    status: "已连接",
    duration: node.frp?.live ? elapsed(node.frp.connected_at_ms, now) : "—",
    totals,
  });
}
const tunnelRow = (tunnel, node, region) => {
  const addresses = entries(tunnel, region);
  return statsRow({
    title: tunnel.name,
    description: `${tunnel.type.toUpperCase()} · ${addresses[0]}${addresses.length > 1 ? ` 等 ${addresses.length} 个入口` : ""}`,
    href: tunnelHash({ node: node.id, tunnel: tunnel.name }),
    status: "状态",
    duration: node.frp.live ? tunnelStates[tunnel.state] : "未知",
    totals: tunnel,
    error: tunnel.error || portNote(tunnel, node, region),
  });
};

export function createTunnelView({ request }) {
  const dashboard = $("tunnel-dashboard"),
    live = $("tunnel-live"),
    path = $("tunnel-path"),
    context = $("tunnel-context");
  let view = "",
    route = {},
    snapshot = null,
    samples = [],
    expiry = null,
    page = 0;
  const findNode = (id) => snapshot?.nodes.find((n) => n.id === id);
  const history = createHistoryPanel($("tunnel-history"), {
    request,
    nodeName: (id) => findNode(id)?.name ?? `#${id}`,
  });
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
  function list(items, title, hint, row, match) {
    const query = search.value.trim().toLowerCase();
    const records = query ? items.filter((item) => match(item).toLowerCase().includes(query)) : items;
    page = Math.min(page, Math.max(0, Math.ceil(records.length / pageSize) - 1));
    const start = page * pageSize;
    heading.textContent = `${title} · ${records.length}`;
    search.placeholder = hint;
    search.setAttribute("aria-label", hint);
    const ul = el("ul", null, "fp-list");
    if (records.length === 0) ul.append(el("li", query ? "没有匹配项。" : `当前没有${title}。`, "fa-muted"));
    for (const item of records.slice(start, start + pageSize)) ul.append(row(item));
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
  // A region that left the configuration still has its nodes. The relays are
  // none, they have no tunnels.
  function regions() {
    const known = new Map(snapshot.regions.map((r) => [r.id, r]));
    for (const { region } of snapshot.nodes)
      if (!known.has(region.id) && region.id !== RELAY)
        known.set(region.id, { ...region, totals: { ...empty, nodes: snapshot.nodes.filter((n) => n.region.id === region.id).length } });
    return known;
  }
  const trace = () => liveChart(samples, 3000 * snapshot.interval_seconds);

  function render() {
    if (!["dashboard", "tunnels"].includes(view)) return;
    if (!snapshot) {
      const waiting = el("p", "隧道数据暂不可用。", "wsk-panel fp-section");
      if (view === "dashboard") {
        waiting.append(" ", link("查看连接记录 →", "#tunnels"));
        replace(dashboard, waiting);
      } else {
        context.textContent = "保留的历史记录仍可查询";
        replace(live, waiting);
      }
      return;
    }
    const now = Date.parse(snapshot.generated_at);
    if (view === "dashboard") {
      replace(dashboard, summary("隧道流量与连接", snapshot.totals, { hash: "#tunnels", trace: trace() }));
      return;
    }
    const node = route.node ? findNode(route.node) : null,
      known = regions(),
      region = known.get(node?.region.id ?? route.region);
    const crumbs = [link("全部地域", "#tunnels")];
    if (region) crumbs.push(" / ", link(region.name, tunnelHash({ region: region.id })));
    if (route.node) crumbs.push(" / ", link(node?.name ?? `#${route.node}`, tunnelHash({ node: route.node })));
    if (route.tunnel) crumbs.push(" / ", el("span", route.tunnel));
    replace(path, ...crumbs);
    context.textContent = `节点上报的隧道 · ${dateTimeText(now)}`;
    let card, table;
    if (route.tunnel) {
      const tunnel = node?.frp?.tunnels.find((t) => t.name === route.tunnel);
      if (!tunnel) {
        replace(live, el("p", "节点当前没有这条隧道，趋势按隧道名称保留。", "fp-section wsk-panel"));
        return;
      }
      card = summary(tunnel.name, tunnel, {
        extra: metric("状态", node.frp.live ? tunnelStates[tunnel.state] : "未知", frpState(node)),
        subtitle: `${tunnel.type.toUpperCase()} · ${node.name}`,
      });
      if (tunnel.error) card.append(el("p", tunnel.error, "fp-coverage"));
      const box = el("div", null, "fp-entries");
      box.append(el("strong", "访问入口"));
      for (const address of [...entries(tunnel, region), ...lineEntries(tunnel, node.region.id, snapshot)]) box.append(el("code", address));
      card.append(box, el("p", "入口由主控分配，外网能否访问取决于主控的防火墙。", "fp-caption"));
      replace(live, card);
      return;
    }
    if (route.node) {
      if (!node) {
        replace(live, el("p", "没有这个节点。", "fp-section wsk-panel"));
        return;
      }
      const totals = node.frp?.totals ?? empty;
      card = summary(node.name, totals, {
        extra: metric(
          "运行中的隧道",
          `${totals.running} / ${totals.tunnels}`,
          node.frp?.omitted ? `另有 ${node.frp.omitted} 条未上报` : "",
        ),
        subtitle: [
          frpState(node),
          node.frp?.live && node.frp.connected_at_ms ? `已连接 ${elapsed(node.frp.connected_at_ms, now)}` : "",
          region?.server_addr ? `主控 ${region.server_addr}:${region.server_port}` : "",
        ]
          .filter(Boolean)
          .join(" · "),
      });
      table = list(
        node.frp?.tunnels ?? [],
        "隧道",
        "搜索隧道名或类型",
        (t) => tunnelRow(t, node, region),
        (t) => `${t.name} ${t.type}`,
      );
    } else if (route.region) {
      card = summary(region?.name ?? route.region, region?.totals ?? { ...empty, nodes: 0 }, {
        subtitle: region?.server_addr ? `主控 ${region.server_addr}:${region.server_port}` : "",
      });
      table = list(
        snapshot.nodes.filter((n) => n.region.id === route.region),
        "节点",
        "搜索节点名或编号",
        (n) => nodeRow(n, now),
        (n) => `${n.name} #${n.id}`,
      );
    } else {
      card = summary("全部地域", snapshot.totals, { trace: trace() });
      table = list([...known.values()], "地域", "搜索地域", regionRow, (r) => `${r.name} ${r.id} ${r.server_addr ?? ""}`);
    }
    // Leave the search field in the DOM across live updates.
    if (live.lastElementChild === table) live.firstElementChild.replaceWith(card);
    else replace(live, card, table);
  }
  function update(raw) {
    samples = appendSample(samples, raw);
    snapshot = raw;
    clearTimeout(expiry);
    // When the page stops receiving snapshots, old readings expire.
    expiry = setTimeout(
      () => {
        snapshot = null;
        render();
      },
      Math.max(15000, 3000 * raw.interval_seconds),
    );
    render();
  }
  return {
    update,
    show(next) {
      const previous = view;
      view = next;
      const changed = previous !== view || location.hash !== route.hash;
      if (changed) {
        route = { ...tunnelRoute(location.hash), hash: location.hash };
        page = 0;
        search.value = "";
        if (view === "tunnels") history.open(route);
        else history.clear();
      }
      render();
    },
    refresh() {
      if (view === "tunnels") history.refresh();
    },
    clear() {
      view = "";
      route = {};
      clearTimeout(expiry);
      samples = [];
      snapshot = null;
      search.value = "";
      for (const root of [dashboard, live, path, context, results]) root.replaceChildren();
      history.clear();
    },
  };
}
