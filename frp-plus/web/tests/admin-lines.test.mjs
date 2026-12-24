import test from "node:test";
import assert from "node:assert/strict";
import {firstPorts, later, linePlan, lineEntries, outageList, picker, stopping} from "../src/admin-lines-data.mjs";

// Two front machines share out five lines, as they run: Shanghai reaches Japan
// and, from the machine of the frps there, the US, and Taiwan without another
// machine; Guangzhou reaches Hong Kong.
const region = (id, number, name) => ({id, number, name, server_addr: `${id}.example.invalid`, server_port: 20000 + number * 1000});
const regions = [region("hk", 1, "香港"), region("tyo", 2, "日本"), region("sea", 3, "美国"), region("tw", 7, "台湾")];
const [, , sea] = regions;
const line = (name, end, addr, ...hops) => ({name, region: end, addr, hops: hops.map(([node_id, at]) => ({node_id, addr: at}))});
const a = ["11", "192.0.2.10"], d = ["14", "198.51.100.10"], b = ["12", "192.0.2.20"], e = ["15", "198.51.100.20"], end = "tyo.example.invalid";
const lines = [line("沪日", "tyo", end, a, b), line("沪美", "sea", "sea.example.invalid", a, b, ["1", end]), line("沪台", "tw", "192.0.2.80", a), line("穗港", "hk", "hk.example.invalid", d, e)];
const forwards = [["沪日", 22018], ["沪美", 23028], ["沪台", 27038]].map(([name, port]) => ({line: name, port}));

const forward = (port, target, extra = {}) => ({port, target, error: "", connections: "1", rx_bytes: "10", tx_bytes: "20", rx_bytes_per_second: 1, tx_bytes_per_second: 2, ...extra});
const check = (target, port, extra = {}) => ({target, port, since_ms: 5, latency_ms: 45, error: "", ...extra});
const down = {latency_ms: null, error: "no answer from the frps"};
const relay = {id: "relay", name: "转发机"};
const machine = (id, name, list, checks) => ({id, name, region: relay, frp: {live: true, connected_at_ms: 5, tunnels: [], forwards: list, checks}});
const node = (id, name, where, ports, frp = {}) => ({id, name, region: where, frp: {live: true, forwards: [], checks: [], tunnels: ports.map(port => ({name: `ss-${port}`, type: "tcp", remote_addr: `:${port}`})), ...frp}});
const shanghai = machine("11", "上海", [forward(22018, b[1]), forward(23028, b[1]), forward(27038, "192.0.2.80")], [check(b[1], 22000), check(b[1], 23000), check("192.0.2.80", 27000)]);
const japan = machine("12", "日本 IX", [22000, 22018, 23000, 23028].map(port => forward(port, end)), [check(end, 22000), check(end, 23000)]);
const tokyo = node("1", "tokyo-1", regions[1], [22018, 22012, 22000], {forwards: [forward(23000, "sea.example.invalid"), forward(23028, "sea.example.invalid")], checks: [check("sea.example.invalid", 23000)]});
const targets = [tokyo, node("2", "seattle-2", sea, [23028]), node("3", "taipei-3", regions[3], [27038]), node("4", "tokyo-4", regions[1], [6000]), node("5", "tokyo-5", regions[1], [22055])];
const snapshot = (...machines) => ({regions, lines, forwards, nodes: [...targets, ...machines].filter((item, index, list) => list.findLastIndex(other => other.id === item.id) === index)});
const all = snapshot(shanghai, japan, machine("14", "广州", [], [check(e[1], 21000)]), machine("15", "香港 IX", [], []));
const plan = (name, state = all) => linePlan(lines.find(item => item.name === name), state);
const change = (item, frp) => ({...item, frp: {...item.frp, ...frp}});

test("every line shows the ports chosen for it, with the figures of its entry", () => {
  for (const [name, port, tunnel] of [["沪日", 22018, "ss-22018"], ["沪美", 23028, "ss-23028"], ["沪台", 27038, "ss-27038"]]) {
    const {ports, health} = plan(name);
    assert.deepEqual(ports.map(item => [item.port, item.problem, item.tunnels.map(found => found.name), item.first.rx_bytes]), [[port, "", [tunnel], "10"]]);
    assert.deepEqual(health, {state: "success", text: "线路正常 · 45 ms", since: 5});
  }
  assert.deepEqual(plan("穗港").ports, []);
});

test("the last machine that cannot see the frps stands in front of the break", () => {
  const health = (...machines) => plan("沪日", snapshot(...machines)).health.text;
  const blind = change(shanghai, {checks: [check(b[1], 22000, down), check(b[1], 23000)]});
  assert.equal(health(blind, japan), "上海 到 日本 IX 不通");
  assert.equal(health(blind, change(japan, {checks: [check(end, 22000, down)]})), "日本 IX 连不上日本主控");
  assert.equal(plan("沪美", snapshot(blind, japan)).health.state, "success");
  assert.equal(health(shanghai, change(japan, {live: false})), "日本 IX 离线");
  assert.equal(health(shanghai), "没有节点 #12");
  assert.equal(health({...shanghai, frp: null}, japan), "上海 离线");
  assert.equal(health(change(shanghai, {checks: []}), japan), "没有启用线路检查");
  assert.equal(health(change(shanghai, {checks: [check(b[1], 22000, {since_ms: 0, latency_ms: null})]}), japan), "正在检查线路");
  assert.equal(plan("沪台", snapshot(change(shanghai, {checks: [check("192.0.2.80", 27000, down)]}))).health.text, "上海 连不上台湾主控");
});

test("a port works once every machine passes it on, and the ones that do not are named", () => {
  const problem = (frp, front = shanghai) => plan("沪日", snapshot(front, change(japan, frp))).ports.map(item => item.problem);
  assert.deepEqual(problem({forwards: []}), ["日本 IX 还没有转发"]);
  assert.deepEqual(problem({live: false}), ["日本 IX 离线"]);
  assert.deepEqual(problem({forwards: [forward(22018, "192.0.2.99")]}), ["日本 IX 转给了 192.0.2.99，应为 tyo.example.invalid"]);
  assert.deepEqual(problem({forwards: [forward(22018, end, {error: "address already in use"})]}), ["日本 IX：address already in use"]);
  assert.deepEqual(problem({forwards: []}, change(shanghai, {forwards: []})), ["上海 还没有转发；日本 IX 还没有转发"]);
  // The machine refuses a list that is too long, whatever it still forwards.
  const [first] = lines, full = {...first, hops: [{...first.hops[0], overloaded: true}, first.hops[1]]};
  assert.deepEqual(linePlan(full, all).ports.map(item => item.problem), ["上海 要转发的端口超过 128 个，仍按原来的转发，请删掉一些"]);
  // Chosen while the line ended in another region, or the control port of this one.
  const moved = {...all, forwards: [21018, 22000].map(port => ({line: "沪日", port}))};
  assert.deepEqual(plan("沪日", moved).ports.map(item => item.problem), Array(2).fill("不是日本的端口，没有转发，请删除"));
  // One that has not got the new list, or refuses it, may still pass the port on.
  const held = (front, hops) => linePlan({...first, hops}, {...snapshot(front, japan), forwards: moved.forwards});
  const gone = held(change(shanghai, {live: false}), first.hops), stuck = held(shanghai, full.hops), both = held(change(shanghai, {live: false}), [first.hops[0], {...first.hops[1], overloaded: true}]);
  assert.equal(gone.ports[0].problem, "不是日本的端口，请删除；上海 离线，可能还在转发");
  assert.equal(stuck.ports[0].problem, "不是日本的端口，请删除；上海 要转发的端口超过 128 个，可能还在转发");
  assert.equal(both.ports[0].problem, "不是日本的端口，请删除；上海 离线、日本 IX 要转发的端口超过 128 个，可能还在转发");
  assert.deepEqual([plan("沪日"), gone, stuck, both].map(item => later(item, "停止转发")), ["", "上海 离线，重新连上后才会停止转发。", "上海 要转发的端口超过 128 个，降到 128 个以内才会停止转发。",
    "上海 离线，重新连上后才会停止转发。日本 IX 要转发的端口超过 128 个，降到 128 个以内才会停止转发。"]);
  // The question before deleting promises no more than that. Only the entry
  // has clients to cut off, a machine behind it may be away.
  const cut = "经它连接的客户端会立即断开。", behind = plan("沪日", snapshot(shanghai, change(japan, {live: false})));
  for (const [item, now] of [[plan("沪日"), cut], [gone, ""], [stuck, ""], [both, ""], [behind, cut]]) assert.equal(stopping(item), now + later(item, "停止转发"));
  assert.equal(stopping(behind), `${cut}日本 IX 离线，重新连上后才会停止转发。`);
  assert.deepEqual(plan("沪日", snapshot(shanghai)).ports.map(item => item.problem), ["没有节点 #12"]);
  // What the entry passes on for another line are no figures of this one.
  assert.equal(plan("沪日", snapshot(change(shanghai, {forwards: [forward(22018, "192.0.2.21")]}), japan)).ports[0].first, undefined);
});

const steps = state => state.steps.map(({options, value}) => [options.map(option => option.text), value]);

test("a forward is picked along its way, and a step without a choice is taken", () => {
  let state = picker(all);
  assert.deepEqual(steps(state), [[["上海", "广州"], null], [[], null], [[], null], [[], null]]);
  state = picker(all, {entry: "14"});
  assert.deepEqual(steps(state), [[["上海", "广州"], "14"], [["香港 IX"], "15"], [["香港"], "穗港"], [[], null]]);
  state = picker(all, {entry: "11"});
  assert.deepEqual(steps(state).slice(1), [[["日本 IX", "直达主控"], null], [[], null], [[], null]]);
  state = picker(all, {entry: "11", exchange: "12"});
  assert.deepEqual(state.steps[2].options, [{value: "沪日", text: "日本", note: ""}, {value: "沪美", text: "美国", note: "经 tokyo-1"}]);
  state = picker(all, {entry: "11", exchange: "12", line: "沪美"});
  assert.deepEqual([state.plan.name, state.node.name, state.ports], ["沪美", "seattle-2", [{port: 23028, taken: "沪美", text: "Shadowsocks 23028"}]]);
  assert.deepEqual(firstPorts(state.ports), []);
  assert.deepEqual(picker(all, {entry: "11", exchange: "direct"}).plan.name, "沪台");
  // A choice that is gone from the configuration is no choice.
  assert.equal(picker(all, {entry: "99"}).steps[0].value, null);
});

test("only tunnels that can pass are offered, Shadowsocks ticked first", () => {
  const free = {...all, forwards: []}, way = {entry: "11", exchange: "12", line: "沪日"};
  // Neither the control port nor one outside of the region.
  assert.deepEqual(picker(free, way).steps[3].options, [{value: "1", text: "tokyo-1"}, {value: null, text: "tokyo-4", note: "没有可转发的隧道"}, {value: "5", text: "tokyo-5"}]);
  let {ports} = picker(free, {...way, node: "1"});
  assert.deepEqual(ports.map(item => [item.text, item.taken]), [["SSH 22012", null], ["Shadowsocks 22018", null]]);
  assert.deepEqual(firstPorts(ports), [22018]);
  // With that one on its way, SSH still waits to be asked for.
  assert.deepEqual(firstPorts(picker(all, {...way, node: "1"}).ports), []);
  ({ports} = picker(free, {...way, node: "5"}));
  assert.deepEqual([ports[0].text, firstPorts(ports)], ["ss-22055 22055", [22055]]);
  // Another way from the same entry has the port, another entry does not matter.
  const second = {...free, lines: [...lines, line("沪日备用", "tyo", end, a, e), line("穗日", "tyo", end, d, b)]};
  const taken = name => picker({...second, forwards: [{line: name, port: 22018}]}, {...way, node: "1"}).ports.map(item => item.taken);
  assert.deepEqual([taken("沪日备用"), taken("穗日"), taken("不在配置里")], [[null, "沪日备用"], [null, null], [null, null]]);
  // A line that had another end once does not hold on to the ports from then.
  assert.deepEqual(taken("沪美"), [null, null]);
});

test("outages are listed from the latest, and one that has not ended is marked", () => {
  const at = 1790000000000, states = (...outages) => outageList({generated_at_ms: at, outages: outages.map(([from, to, ongoing]) => ({from_ms: at - from, to_ms: at - to, ongoing}))}).list.map(item => item.state);
  const seen = outageList({generated_at_ms: at, outages: [{from_ms: at - 900000, to_ms: at - 600000, ongoing: false}, {from_ms: at - 60000, to_ms: at - 5000, ongoing: true}]});
  assert.deepEqual(seen, {total: 355000, list: [{from: at - 60000, to: at - 5000, state: "open"}, {from: at - 900000, to: at - 600000, state: "over"}]});
  assert.deepEqual(outageList({generated_at_ms: at}), {total: 0, list: []});
  // The line is up again, however short ago it failed.
  assert.deepEqual(states([85000, 75000, false], [20000, 15000, false]), ["over", "over"]);
  // The machine went away while the line was down.
  assert.deepEqual(states([120000, 89999, true]), ["open"]);
  assert.deepEqual(states([120000, 90000, true]), ["unknown"]);
});

test("a tunnel names the line as an entry only when every hop passes its port on", () => {
  const [ss, ssh] = tokyo.frp.tunnels;
  assert.deepEqual(lineEntries(ss, "tyo", all), ["tcp://192.0.2.10:22018（沪日）"]);
  assert.deepEqual(lineEntries({type: "udp", remote_addr: ":27038"}, "tw", all), ["udp://192.0.2.10:27038（沪台）"]);
  for (const [tunnel, where, state] of [[ssh, "tyo", all], [{type: "http", remote_addr: "a.example.invalid:80"}, "tyo", all], [ss, "hk", all], [ss, "tyo", snapshot(shanghai)]]) assert.deepEqual(lineEntries(tunnel, where, state), []);
});
