import {outageList} from "./admin-lines-data.mjs";
import {plot, select, trafficPlots} from "./admin-tunnels-history.mjs";
import {elapsed, storageLabels} from "./admin-tunnels-data.mjs";
import {windows} from "./history-data.mjs";
import {dateTimeText, el} from "./format.mjs";

const outageText = {over: "中断", open: "中断中", unknown: "中断，是否恢复未知"};
const lasted = ms => ms < 1000 ? "几秒" : elapsed(1, ms + 1);

function outages(history) {
  const {list, total} = outageList(history), box = el("div");
  if (!list.length) {
    box.append(el("p", "本时段没有记录到中断。机器离线时没有数据，看节点的上下线记录。", "fa-muted"));
    return box;
  }
  const items = el("ol", null, "fp-events");
  for (const {from, to, state} of list.slice(0, 20)) {
    const item = el("li");
    item.append(el("strong", outageText[state]), el("span", `${dateTimeText(from)} — ${state === "open" ? "现在" : dateTimeText(to)}`), el("span", lasted(to - from), "fp-caption"));
    items.append(item);
  }
  box.append(el("h3", `中断 ${list.length} 次，共 ${lasted(total)}`), items);
  if (list.length > 20) box.append(el("p", "只列出最近 20 次。", "fa-muted"));
  return box;
}

// The stored side of one line, as one of its machines saw it: how long the frps
// took to answer, when it did not, and what the machine passed on. It is read
// while the section is open.
export function createLineHistory(name, {request}) {
  const root = el("details"), bar = el("div", null, "fa-actions fp-line-history"), body = el("div");
  let machine = null, range = "1h", serial = 0, shown = "", timer = null;
  root.append(el("summary", "历史趋势"), bar, body);
  async function load(background = false) {
    if (!root.open || !machine || background && (document.hidden || root.offsetParent === null)) return;
    const current = ++serial;
    if (!background) body.replaceChildren(el("p", "正在读取趋势…", "fa-muted"));
    try {
      const history = await request(`/api/admin/v1/tunnels/history?${new URLSearchParams({node_id: machine, line: name, window: range})}`);
      if (current !== serial) return;
      if (history.storage.state === "disabled") { body.replaceChildren(el("p", "没有启用历史存储。", "fa-muted")); return; }
      const plots = el("div", null, "fp-plots");
      plots.append(plot("到主控的延迟", [{name: "延迟", read: p => p.latency_ms ?? null, format: n => `${Math.round(n)} ms`}], history, range), ...trafficPlots(history, range));
      body.replaceChildren(el("p", `历史存储${storageLabels[history.storage.state]} · 保留 ${history.storage.retention_days} 天 · ${history.step_seconds} 秒一格。`, "fa-muted"), outages(history), plots);
    } catch {
      if (current === serial) body.replaceChildren(el("p", "趋势暂不可用，请刷新重试。", "fp-coverage"));
    }
  }
  function stop() { clearInterval(timer); serial++; }
  root.addEventListener("toggle", () => {
    stop();
    if (root.open) { timer = setInterval(() => load(true), 30000); void load(); }
  });
  return {root, stop, refresh: () => load(true), update(plan) {
    const key = JSON.stringify(plan.hops.map(hop => [hop.id, hop.name]));
    if (key === shown) return;
    shown = key;
    if (!plan.hops.some(hop => hop.id === machine)) machine = plan.hops[0].id;
    bar.replaceChildren(
      select("", "从哪台机器看", plan.hops.map(hop => [hop.id, hop.name]), machine, value => { machine = value; void load(); }),
      select("", "趋势时段", Object.entries(windows), range, value => { range = value; void load(); }));
  }};
}
