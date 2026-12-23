import test from "node:test";
import assert from "node:assert/strict";
import {linePlan, linePorts, machineConfigs, lineEntries, outageList} from "../src/admin-lines-data.mjs";

// Two front machines share out six lines, as it is planned: five through a
// machine near the frps, and one whose frps stands on the exchange itself.
const region = (id, number, name) => ({id, number, name, server_addr: `${id}.example.invalid`, server_port: 9737});
const regions = [region("hk", 1, "香港"), region("tyo", 2, "东京"), region("sea", 3, "西雅图"), region("tw", 7, "台湾")];
const line = (name, end, addr, ...hops) => ({name, region: end, addr, hops: hops.map(([node_id, at]) => ({node_id, addr: at}))});
const a = ["11", "192.0.2.10"], d = ["14", "198.51.100.10"], b = ["12", "192.0.2.20"], c = ["13", "192.0.2.30"], e = ["15", "198.51.100.20"];
const lines = [line("沪日", "tyo", "tyo.example.invalid", a, b), line("沪美", "sea", "sea.example.invalid", a, c), line("沪台", "tw", "192.0.2.80", a), line("穗港", "hk", "hk.example.invalid", d, e)];

const forward = (port, target, extra = {}) => ({port, target, error: "", connections: "1", rx_bytes: "10", tx_bytes: "20", rx_bytes_per_second: 1, tx_bytes_per_second: 2, ...extra});
const check = (target, extra = {}) => ({target, port: 9737, since_ms: 5, latency_ms: 45, error: "", ...extra});
const down = {latency_ms: null, error: "no answer from the frps"};
const machine = (id, name, forwards, checks) => ({id, name, region: regions[0], frp: {live: true, connected_at_ms: 5, tunnels: [], forwards, checks}});
const node = (id, name, where, ...ports) => ({id, name, region: where, frp: {live: true, forwards: [], checks: [], tunnels: ports.map(port => ({name: `ss-${port}`, type: "tcp", remote_addr: `:${port}`}))}});
const shanghai = machine("11", "上海", [forward(22018, b[1]), forward(23028, c[1]), forward(27038, "192.0.2.80")], [check(b[1]), check(c[1]), check("192.0.2.80")]);
const japan = machine("12", "日本 IX", [forward(9737, "tyo.example.invalid"), forward(22018, "tyo.example.invalid")], [check("tyo.example.invalid")]);
const america = machine("13", "美国 IX", [forward(9737, "sea.example.invalid"), forward(23028, "sea.example.invalid")], [check("sea.example.invalid")]);
const targets = [node("1", "tokyo-1", regions[1], 22018, 22012), node("2", "seattle-2", regions[2], 23028), node("3", "taipei-3", regions[3], 27038)];
const snapshot = (...machines) => ({regions, lines, nodes: [...targets, ...machines]});
const all = snapshot(shanghai, japan, america);
const plan = (name, state = all) => linePlan(lines.find(item => item.name === name), state);
const change = (item, frp) => ({...item, frp: {...item.frp, ...frp}});

test("a machine of several lines shows each line only its own ports", () => {
  for (const [name, port, tunnel] of [["沪日", 22018, "ss-22018"], ["沪美", 23028, "ss-23028"], ["沪台", 27038, "ss-27038"]]) {
    const {ports, health} = plan(name);
    assert.deepEqual(ports.map(item => [item.port, item.problem, item.tunnels.map(found => found.name), item.first.rx_bytes]), [[port, "", [tunnel], "10"]]);
    assert.deepEqual(health, {state: "success", text: "线路正常 · 45 ms", since: 5});
  }
  assert.deepEqual(linePorts(plan("沪日")).map(item => [item.port, item.on]), [[22012, false], [22018, true]]);
  // A port outside of the scheme belongs to the line that shares its way.
  const odd = snapshot(change(shanghai, {forwards: [...shanghai.frp.forwards, forward(6000, c[1])]}), japan, america);
  assert.deepEqual(plan("沪美", odd).ports.map(item => item.port), [6000, 23028]);
  assert.deepEqual(plan("沪日", odd).ports.map(item => item.port), [22018]);
});

test("the last machine that cannot see the frps stands in front of the break", () => {
  const health = (...machines) => plan("沪日", snapshot(...machines)).health.text;
  const blind = change(shanghai, {checks: [check(b[1], down), check(c[1])]});
  assert.equal(health(blind, japan), "上海 到 日本 IX 不通");
  assert.equal(health(blind, change(japan, {checks: [check("tyo.example.invalid", down)]})), "日本 IX 连不上东京主控");
  assert.equal(plan("沪美", snapshot(blind, japan, america)).health.state, "success");
  assert.equal(health(shanghai, change(japan, {live: false})), "日本 IX 离线");
  assert.equal(health(shanghai), "没有节点 #12");
  assert.equal(health({...shanghai, frp: null}, japan), "上海 离线");
  assert.equal(health(change(shanghai, {checks: []}), japan), "没有启用线路检查");
  assert.equal(health(change(shanghai, {checks: [check(b[1], {since_ms: 0, latency_ms: null})]}), japan), "正在检查线路");
  assert.equal(plan("沪台", snapshot(change(shanghai, {checks: [check("192.0.2.80", down)]}))).health.text, "上海 连不上台湾主控");
});

test("hops that do not fit together are named", () => {
  const problem = (...forwards) => plan("沪日", snapshot(shanghai, change(japan, {forwards}))).ports.map(item => item.problem);
  assert.deepEqual(problem(), ["日本 IX 没有转发"]);
  assert.deepEqual(problem(forward(22018, "192.0.2.99")), ["日本 IX 转给了 192.0.2.99，应为 tyo.example.invalid"]);
  assert.deepEqual(problem(forward(22018, "tyo.example.invalid", {error: "address already in use"})), ["日本 IX：address already in use"]);
});

const chosen = (more = {}) => new Map(Object.entries({"沪日": [22018], "沪美": [23028], "沪台": [27038], ...more}));

test("nothing is written for machines that already work as chosen", () => {
  assert.deepEqual(machineConfigs(all, chosen()), []);
});

test("a new port changes the machines of its line, and the other lines of a shared one stay", () => {
  const configs = machineConfigs(all, chosen({"沪日": [22012, 22018]}));
  assert.deepEqual(configs.map(item => item.name), ["上海", "日本 IX"]);
  assert.equal(configs[0].text, `# 上海 的全部转发，替换原来的 [[forwards]]

[[forwards]]
target = "192.0.2.20"
ports = [22012, 22018]
check = 9737

[[forwards]]
target = "192.0.2.30"
ports = [23028]
check = 9737

[[forwards]]
target = "192.0.2.80"
ports = [27038]
check = 9737`);
  assert.equal(configs[1].text, `# 日本 IX 的全部转发，替换原来的 [[forwards]]

[[forwards]]
target = "tyo.example.invalid"
ports = [9737, 22012, 22018]
check = 9737`);
});

test("machines start from nothing, lose a line, and keep what was written by hand", () => {
  const fresh = snapshot(machine("14", "广州", [], []), machine("15", "香港 IX", [], []));
  assert.deepEqual(machineConfigs(fresh, new Map([["穗港", [21018]]])).map(item => [item.name, item.text.match(/ports = .*/)[0]]), [["广州", "ports = [21018]"], ["香港 IX", "ports = [9737, 21018]"]]);
  const gone = machineConfigs(all, chosen({"沪美": []}));
  assert.deepEqual(gone.map(item => item.name), ["上海", "美国 IX"]);
  assert.doesNotMatch(gone[0].text, /23028|192\.0\.2\.30/);
  assert.equal(gone[1].text, "# 美国 IX 的全部转发，替换原来的 [[forwards]]");
  const manual = snapshot(change(shanghai, {forwards: [...shanghai.frp.forwards, forward(8080, "203.0.113.5")], checks: [...shanghai.frp.checks, check("203.0.113.5")]}), japan, america);
  assert.deepEqual(machineConfigs(manual, chosen()), []);
  assert.match(machineConfigs(manual, chosen({"沪台": []}))[0].text, /\[\[forwards\]\]\ntarget = "203\.0\.113\.5"\nports = \[8080\]\ncheck = 9737$/);
});

test("two lines through the same machine keep a check each", () => {
  // The one to the US goes on from the machine of the frps in Tokyo.
  const tokyo = {...regions[1], server_port: 22000}, sea = {...regions[2], server_port: 23000}, shared = [line("沪日", "tyo", "tyo.example.invalid", a, b), line("沪美", "sea", "sea.example.invalid", a, b, ["1", "tyo.example.invalid"])];
  const state = (...machines) => ({regions: [tokyo, sea], lines: shared, nodes: [...targets, ...machines].filter((item, index, list) => list.findLastIndex(other => other.id === item.id) === index)});
  const ports = new Map([["沪日", [22018]], ["沪美", [23028]]]);
  const configs = machineConfigs(state(machine("11", "上海", [], []), machine("12", "日本 IX", [], [])), ports);
  assert.deepEqual(configs.map(item => [item.name, item.text.split("\n\n").slice(1)]), [
    ["上海", ['[[forwards]]\ntarget = "192.0.2.20"\nports = [22018]\ncheck = 22000', '[[forwards]]\ntarget = "192.0.2.20"\nports = [23028]\ncheck = 23000']],
    ["日本 IX", ['[[forwards]]\ntarget = "tyo.example.invalid"\nports = [22000, 22018]\ncheck = 22000', '[[forwards]]\ntarget = "tyo.example.invalid"\nports = [23000, 23028]\ncheck = 23000']],
    ["tokyo-1", ['[[forwards]]\ntarget = "sea.example.invalid"\nports = [23000, 23028]\ncheck = 23000']],
  ]);
  const at = (port, target) => ({...check(target), port}), end = "tyo.example.invalid", first = targets[0];
  const running = state(machine("11", "上海", [forward(22018, b[1]), forward(23028, b[1])], [at(22000, b[1]), {...at(23000, b[1]), ...down}]),
    machine("12", "日本 IX", [22000, 22018, 23000, 23028].map(port => forward(port, end)), [at(22000, end), at(23000, end)]),
    change(first, {forwards: [23000, 23028].map(port => forward(port, "sea.example.invalid")), checks: [at(23000, "sea.example.invalid")]}));
  assert.deepEqual(machineConfigs(running, ports), []);
  const [japan, america] = shared.map(item => linePlan(item, running));
  assert.deepEqual([japan.health.state, japan.ports.map(item => [item.port, item.problem])], ["success", [[22018, ""]]]);
  assert.deepEqual([america.health.text, america.ports.map(item => [item.port, item.problem])], ["上海 到 日本 IX 不通", [[23028, ""]]]);
});

test("outages are listed from the latest, and one that has not ended is marked", () => {
  const at = 1790000000000, seen = outageList({generated_at_ms: at, outages: [{from_ms: at - 900000, to_ms: at - 600000}, {from_ms: at - 60000, to_ms: at - 5000}]});
  assert.deepEqual(seen, {total: 355000, list: [{from: at - 60000, to: at - 5000, open: true}, {from: at - 900000, to: at - 600000, open: false}]});
  assert.deepEqual(outageList({generated_at_ms: at}), {total: 0, list: []});
});

test("a tunnel names the line as an entry only when every hop passes its port on", () => {
  const [tokyo] = targets, [ss, ssh] = tokyo.frp.tunnels;
  assert.deepEqual(lineEntries(ss, "tyo", all), ["tcp://192.0.2.10:22018（沪日）"]);
  assert.deepEqual(lineEntries({type: "udp", remote_addr: ":27038"}, "tw", all), ["udp://192.0.2.10:27038（沪台）"]);
  for (const [tunnel, where, state] of [[ssh, "tyo", all], [{type: "http", remote_addr: "a.example.invalid:80"}, "tyo", all], [ss, "hk", all], [ss, "tyo", snapshot(shanghai)]]) assert.deepEqual(lineEntries(tunnel, where, state), []);
});
