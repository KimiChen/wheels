import {linePlan, linePorts, machineConfigs, hostText} from "./admin-lines-data.mjs";
import {elapsed, rate, volume} from "./admin-tunnels-data.mjs";
import {createLineHistory} from "./admin-lines-history.mjs";
import {el} from "./format.mjs";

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

function table(plan) {
  if (!plan.ports.length) return el("p", "还没有转发端口。", "fa-muted");
  const wrap = el("div", null, "wsk-table-wrap"), root = el("table", null, "wsk-table fa-table fp-line-table");
  const head = el("thead"), titles = el("tr"), body = el("tbody");
  for (const title of ["入口", "隧道", "接收", "发送", "连接", "状态"]) { const cell = el("th", title); cell.scope = "col"; titles.append(cell); }
  head.append(titles);
  const figure = (total, speed) => { const cell = el("td", volume(total)); cell.append(el("small", rate(speed), "fp-caption")); return cell; };
  for (const {port, tunnels, first, problem} of plan.ports) {
    const row = el("tr"), entry = el("td");
    entry.append(el("code", `${hostText(plan.hops[0].addr)}:${port}`));
    row.append(entry, el("td", names(tunnels) || "没有隧道使用这个端口"), figure(first?.rx_bytes, first?.rx_bytes_per_second), figure(first?.tx_bytes, first?.tx_bytes_per_second),
      el("td", first?.connections ?? "—"), el("td", problem || "已转发", problem ? "fp-coverage" : ""));
    body.append(row);
  }
  root.append(head, body); wrap.append(root);
  return wrap;
}

// The boxes keep what is chosen while the figures above them change.
function choices(changed) {
  const root = el("details"), grid = el("div", null, "fp-choices"), boxes = new Map();
  let shown = "";
  root.append(el("summary", "选择端口"), grid);
  return {root, chosen: () => [...boxes].filter(([, box]) => box.checked).map(([port]) => port), update(plan) {
    const list = linePorts(plan), key = JSON.stringify(list);
    if (key === shown) return;
    shown = key;
    const before = new Map([...boxes].map(([port, box]) => [port, box.checked]));
    boxes.clear();
    grid.replaceChildren(...list.map(({port, on, tunnels}) => {
      const label = el("label", null, "wsk-choice"), box = el("input");
      box.type = "checkbox"; box.checked = before.get(port) ?? on; box.addEventListener("change", changed);
      boxes.set(port, box); label.append(box, `${port} · ${names(tunnels) || "没有隧道"}`);
      return label;
    }));
    if (!list.length) grid.append(el("p", `${plan.region.name}还没有带端口的 TCP 或 UDP 隧道。`, "fa-muted"));
  }};
}

export function createLineView(root, {copy, request}) {
  const cards = new Map();
  let snapshot = null;
  const output = el("div", null, "fp-configs"), generate = el("button", "生成配置", "wsk-button fa-primary");
  const configs = el("section", null, "wsk-panel fp-section"), actions = el("div", null, "fa-actions");
  generate.type = "button"; actions.append(generate);
  configs.append(el("h2", "机器配置"), el("p", "先在各条线路里勾选端口，再生成。只列出和现状不同的机器。", "fp-caption"), actions, output);
  generate.addEventListener("click", () => {
    const list = machineConfigs(snapshot, new Map([...cards].map(([name, card]) => [name, card.choice.chosen()])));
    if (!list.length) { output.replaceChildren(el("p", "各台机器已经是这样，不用改。", "fa-muted")); return; }
    output.replaceChildren(...list.map(({name, text}) => {
      const label = el("label", null, "wsk-field"), field = el("textarea", null, "wsk-textarea fp-config"), box = el("div");
      field.readOnly = true; field.spellcheck = false; field.value = text; field.rows = text.split("\n").length;
      const button = el("button", "复制", "wsk-button wsk-secondary fa-small-button");
      button.type = "button"; button.addEventListener("click", () => copy(field));
      label.append(el("span", `${name} 的 frp-plus-agent.toml`, "wsk-label"), field); box.append(label, button);
      return box;
    }), el("p", "加到文件末尾，用 frp-plus-agent verify 检查通过后重启节点服务，先改离主控近的机器。重启会断开经过这台机器的全部线路。", "fp-caption"));
  });
  function card(name) {
    const section = el("section", null, "wsk-panel fp-section"), live = el("div"), choice = choices(() => output.replaceChildren()), history = createLineHistory(name, {request});
    section.append(live, history.root, choice.root);
    cards.set(name, {section, live, choice, history});
    return cards.get(name);
  }
  return {
    update(next) {
      snapshot = next;
      if (!snapshot.lines.length) {
        root.replaceChildren(el("p", "还没有线路。在汇总机的 frp-plus-overview.toml 里用 [[lines]] 写明每条线路经过哪些机器，重启后显示在这里。", "wsk-panel fp-section fa-muted"));
        return;
      }
      const now = Date.parse(snapshot.generated_at);
      const sections = snapshot.lines.map(line => {
        const plan = linePlan(line, snapshot), {section, live, choice, history} = cards.get(line.name) ?? card(line.name);
        const heading = el("div", null, "fa-panel-heading"), badge = el("span", plan.health.text, `wsk-badge wsk-${plan.health.state}`);
        heading.append(el("h2", line.name), badge);
        live.replaceChildren(heading, chain(plan), table(plan), el("p", [plan.health.since ? `当前状态已持续 ${elapsed(plan.health.since, now)}。` : "", "流量和连接数取自第一跳，从它的节点程序启动时算起，不计入隧道合计。连接数不含 UDP。"].join(""), "fp-caption"));
        choice.update(plan); history.update(plan);
        return section;
      });
      // Moving a card would close its list, so the page only changes with the configuration.
      const wanted = [...sections, configs];
      if (wanted.length !== root.children.length || wanted.some((section, index) => root.children[index] !== section)) root.replaceChildren(...wanted);
    },
    refresh() { for (const {history} of cards.values()) history.refresh(); },
    clear() { snapshot = null; for (const {history} of cards.values()) history.stop(); cards.clear(); output.replaceChildren(); root.replaceChildren(); },
  };
}
