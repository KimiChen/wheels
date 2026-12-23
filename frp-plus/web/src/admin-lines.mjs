import {firstPorts, hostText, linePlan, picker} from "./admin-lines-data.mjs";
import {elapsed, rate, volume} from "./admin-tunnels-data.mjs";
import {createLineHistory} from "./admin-lines-history.mjs";
import {el, replaceList} from "./format.mjs";

const names = tunnels => [...new Set(tunnels.map(item => item.node))]
  .map(node => `${node} · ${tunnels.filter(item => item.node === node).map(item => item.name).join("、")}`).join("；");

function sight(hop) {
  if (!hop.known) return "没有这个节点";
  if (!hop.live) return "离线";
  if (!hop.check || hop.check.since_ms === 0) return "在线";
  return hop.check.error ? `在线，看不到主控：${hop.check.error}` : `在线，到主控 ${hop.check.latency_ms} ms`;
}

function chain(plan) {
  const list = el("ol", null, "fp-chain");
  const add = (name, address, state) => {
    const item = el("li");
    item.append(el("strong", name), el("code", address), el("small", state, "fp-caption"));
    list.append(item);
  };
  for (const hop of plan.hops) add(hop.name, hop.addr, sight(hop));
  add(`${plan.region.name}主控`, `${hostText(plan.end)}:${plan.region.server_port}`, "终点");
  return list;
}

const way = (plan, node) => [...plan.hops.map(hop => hop.name), `${plan.region.name}主控`, ...node ? [node.name] : []].join(" → ");
const badge = plan => el("span", plan.health.text, `wsk-badge wsk-${plan.health.state}`);
// A machine that is away does what it was told last. It learns the rest when it
// is back.
const later = (plan, what) => {
  const away = plan.hops.filter(hop => hop.known && !hop.live).map(hop => hop.name);
  return away.length ? `${away.join("、")} 离线，重新连上后才会${what}。` : "";
};

// The steps of a new forward. What is picked stays while the page reads on, and
// so do the boxes.
function createPicker(changed) {
  const root = el("section", null, "wsk-panel fp-section"), steps = el("div", null, "fp-steps"), foot = el("div", null, "fa-panel-heading fp-steps-foot");
  let snapshot = null, picked = {}, chosen = null, shown = "";
  root.append(el("h2", "添加转发"), steps, foot);
  const pick = (key, value) => {
    // What follows was a choice for another way.
    const keys = ["entry", "exchange", "line", "node"];
    picked = Object.fromEntries(keys.slice(0, keys.indexOf(key)).map(item => [item, picked[item]]));
    picked[key] = value; chosen = null; draw();
  };
  const row = (title, options) => {
    const box = el("div", null, "fp-step"), list = el("div", null, "fp-options");
    list.setAttribute("role", "group"); list.setAttribute("aria-label", title);
    list.append(...options); box.append(el("span", title), list);
    return box;
  };
  function option(key, current, {value, text, note}) {
    const item = el(value === null ? "span" : "button", text, value === null ? "fp-option-off" : "wsk-button wsk-secondary fp-option");
    if (note) item.append(el("small", note));
    if (value === null) return item;
    item.type = "button"; item.dataset.focusKey = `${key} ${value}`; item.setAttribute("aria-pressed", String(value === current));
    item.addEventListener("click", () => pick(key, value));
    return item;
  }
  function box(item) {
    if (item.taken) { const off = el("span", item.text, "fp-option-off"); off.append(el("small", item.taken === chosen.line ? "已转发" : `已由「${item.taken}」转发`)); return off; }
    const label = el("label", null, "wsk-choice"), input = el("input");
    input.type = "checkbox"; input.dataset.focusKey = `port ${item.port}`; input.checked = chosen.ports.has(item.port);
    input.addEventListener("change", () => { if (input.checked) chosen.ports.add(item.port); else chosen.ports.delete(item.port); draw(); });
    label.append(input, item.text);
    return label;
  }
  function draw() {
    const state = picker(snapshot, picked), {plan, node, ports} = state;
    for (const {key, value} of state.steps) picked[key] = value;
    // The ports are ticked anew for every node and line.
    const target = node ? `${plan.name} ${node.id}` : null;
    if (chosen?.target !== target) chosen = node ? {target, line: plan.name, ports: new Set(firstPorts(ports))} : null;
    const wanted = ports.filter(item => !item.taken && chosen.ports.has(item.port)).map(item => item.port);
    const key = JSON.stringify([state.steps, ports, wanted, plan?.health.text]);
    if (key === shown) return;
    shown = key;
    const waiting = text => [el("span", text, "fp-option-off")];
    replaceList(steps, [
      ...state.steps.map(({key: name, title, options, value}, index) => row(title, options.length ? options.map(item => option(name, value, item)) : waiting(state.steps[index - 1].value === null ? "先选上一项" : `${plan.region.name}还没有节点`))),
      row("端口", node ? ports.map(box) : waiting("先选节点")),
    ]);
    if (!node) { foot.replaceChildren(); return; }
    const text = el("div"), add = el("button", "添加并生效", "wsk-button fa-primary");
    text.append(el("p", way(plan, node)), badge(plan));
    add.type = "button"; add.dataset.focusKey = "add"; add.hidden = !wanted.length;
    add.addEventListener("click", () => changed("POST", plan.name, wanted, `已添加，几秒内生效。${later(plan, "生效")}`));
    replaceList(foot, [text, add]);
  }
  return {root, update(next) { snapshot = next; draw(); }, clear() { snapshot = null; picked = {}; chosen = null; shown = ""; steps.replaceChildren(); foot.replaceChildren(); }};
}

// Everything that is forwarded, one row for each port.
function table(snapshot, plans, changed) {
  const wrap = el("div", null, "wsk-table-wrap"), root = el("table", null, "wsk-table fa-table fp-line-table");
  const head = el("thead"), titles = el("tr"), body = el("tbody");
  for (const title of ["入口", "经过", "隧道", "接收", "发送", "连接", "状态", ""]) { const cell = el("th", title); cell.scope = "col"; if (!title) cell.setAttribute("aria-label", "操作"); titles.append(cell); }
  head.append(titles);
  const figure = (total, speed) => { const cell = el("td", volume(total)); cell.append(el("small", rate(speed), "fp-caption")); return cell; };
  for (const {line, port} of snapshot.forwards) {
    const row = el("tr"), plan = plans.get(line), entry = el("td"), remove = el("button", "删除", "wsk-button wsk-secondary fa-small-button"), action = el("td");
    const {tunnels, first, problem} = plan?.ports.find(item => item.port === port) ?? {tunnels: [], problem: "配置里没有这条线路，没有转发"};
    entry.append(el("code", plan ? `${hostText(plan.hops[0].addr)}:${port}` : port), el("small", line, "fp-caption"));
    remove.type = "button"; remove.dataset.focusKey = `delete ${line} ${port}`; remove.setAttribute("aria-label", `删除 ${line} 的端口 ${port}`);
    remove.addEventListener("click", () => {
      if (!plan || window.confirm(`停止在「${line}」上转发 ${port}？经它连接的客户端会立即断开。`)) changed("DELETE", line, [port], `已删除。${plan ? later(plan, "停止转发") : ""}`);
    });
    action.append(remove);
    row.append(entry, el("td", plan ? way(plan) : "—"), el("td", names(tunnels) || "没有隧道使用这个端口"), figure(first?.rx_bytes, first?.rx_bytes_per_second), figure(first?.tx_bytes, first?.tx_bytes_per_second),
      el("td", first?.connections ?? "—"), el("td", problem || "已生效", problem ? "fp-coverage" : ""), action);
    body.append(row);
  }
  root.append(head, body); wrap.append(root);
  return wrap;
}

export function createLineView(root, {request, change}) {
  const cards = new Map(), list = el("section", null, "wsk-panel fp-section"), rows = el("div");
  const changed = (method, line, ports, success) => change(async () => {
    try { await request("/api/admin/v1/forwards", {method, body: {line, ports}}); }
    catch (error) {
      if (error.status === 409) error.userMessage = "没有添加：线路上有机器已经把这个端口转给别处，或者它转发的端口会超过 128 个。";
      throw error;
    }
  }, success);
  const steps = createPicker(changed);
  list.append(el("h2", "已有转发"), rows);
  function card(name) {
    const section = el("section", null, "wsk-panel fp-section"), live = el("div"), history = createLineHistory(name, {request});
    section.append(live, history.root);
    cards.set(name, {section, live, history});
    return cards.get(name);
  }
  return {
    update(snapshot) {
      const now = Date.parse(snapshot.generated_at), plans = new Map(snapshot.lines.map(line => [line.name, linePlan(line, snapshot)]));
      if (plans.size) steps.update(snapshot);
      replaceList(rows, [snapshot.forwards.length ? table(snapshot, plans, changed) : el("p", "还没有转发。", "fa-muted"),
        el("p", "流量和连接数取自入口，从开始转发或节点程序启动时算起，不计入隧道合计。连接数不含 UDP。", "fp-caption")]);
      const sections = [...plans.values()].map(plan => {
        const {section, live, history} = cards.get(plan.name) ?? card(plan.name), heading = el("div", null, "fa-panel-heading");
        heading.append(el("h2", plan.name), badge(plan));
        live.replaceChildren(heading, chain(plan), ...plan.health.since ? [el("p", `当前状态已持续 ${elapsed(plan.health.since, now)}。`, "fp-caption")] : []);
        history.update(plan);
        return section;
      });
      const none = el("p", "还没有线路。在汇总机的 frp-plus-overview.toml 里用 [[lines]] 写明每条线路经过哪些机器，重启后就能在这里选。", "wsk-panel fp-section fa-muted");
      // Moving a card would close its history, so the page only changes with the configuration.
      const wanted = plans.size ? [steps.root, list, ...sections] : snapshot.forwards.length ? [none, list] : [none];
      if (wanted.length !== root.children.length || wanted.some((section, index) => root.children[index] !== section)) root.replaceChildren(...wanted);
    },
    refresh() { for (const {history} of cards.values()) history.refresh(); },
    clear() { for (const {history} of cards.values()) history.stop(); cards.clear(); steps.clear(); rows.replaceChildren(); root.replaceChildren(); },
  };
}
