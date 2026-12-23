import test from "node:test";
import assert from "node:assert/strict";
import {portPlan, portNote, range, tunnelConfig} from "../src/admin-ports.mjs";

const hk = {id: "hk", number: 1}, tcp = (name, port) => ({name, type: "tcp", remote_addr: `:${port}`});

test("a node's ten ports follow from its region and its number", () => {
  const plan = portPlan({id: "7", frp: null}, hk);
  assert.equal(range(plan.first), "21070–21079");
  assert.deepEqual(plan.ports.map(item => item.port), [21070, 21071, 21072, 21073, 21074, 21075, 21076, 21077, 21078, 21079]);
  assert.equal(plan.ports[2].use, "SSH");
  assert.equal(portPlan({id: "99", frp: null}, {number: 6}).first, 26990);
  // Node 100 of region 1 would get the test ports of region 2.
  assert.equal(portPlan({id: "100", frp: null}, hk), null);
  assert.equal(portPlan({id: "7", frp: null}, undefined), null);
});

test("tunnels are found by their port, TCP and UDP side by side", () => {
  const tunnels = [tcp("ss-tcp", 21018), {name: "ss-udp", type: "udp", remote_addr: ":21018"}, tcp("old", 29000),
    {name: "web", type: "http", remote_addr: "a.example.invalid:80"}, {name: "failed", type: "tcp", remote_addr: ""}];
  const node = {id: "1", frp: {tunnels}}, plan = portPlan(node, hk);
  assert.deepEqual(plan.ports[8].tunnels.map(item => item.name), ["ss-tcp", "ss-udp"]);
  assert.equal(plan.ports.filter(item => item.tunnels.length).length, 1);
  assert.deepEqual(plan.outside.map(item => [item.name, item.port]), [["old", 29000]]);
  assert.deepEqual(tunnels.map(item => portNote(item, node, hk) !== ""), [false, false, true, false, false]);
});

const one = {id: "1"};
test("the lines name the tunnel after its use, and the user keeps the nodes apart", () => {
  assert.equal(tunnelConfig(one, 21012), '# frpc.toml 开头要有 user = "node-1"，没有就补上，否则会和别的节点重名\n[[proxies]]\nname = "ssh"\ntype = "tcp"\nlocalPort = 22\nremotePort = 21012');
  // A node can have several of these.
  assert.match(tunnelConfig(one, 21015), /name = "tunnel-21015"[\s\S]*localPort = 8080 {2}# 改成本机服务的端口/);
});

test("Shadowsocks is served by the node program, for TCP and UDP, with the configured key or a new one", () => {
  const ss = tunnelConfig(one, 21018);
  assert.deepEqual(ss.match(/name = .*/g), ['name = "ss-tcp"', 'name = "ss-udp"']);
  assert.deepEqual(ss.match(/^type = .*/gm), ['type = "tcp"', 'type = "shadowsocks"', 'type = "udp"', 'type = "shadowsocks"']);
  assert.equal(ss.match(/^remotePort = 21018\n\[proxies\.plugin\]$/gm).length, 2);
  const keys = text => [...text.matchAll(/^password = "([A-Za-z0-9+/]{43}=)"\nipVersion = 4$/gm)].map(match => match[1]);
  const [first, second, ...more] = keys(ss);
  assert.equal(atob(first).length, 32);
  assert.deepEqual([second, more.length], [first, 0]);
  assert.notEqual(keys(tunnelConfig(one, 21018))[0], first);
  assert.match(ss, /每次点都不同/);
  const shared = tunnelConfig(one, 21018, first);
  assert.deepEqual(keys(shared), [first, first]);
  assert.match(shared, /取自汇总机的配置/);
  assert.doesNotMatch(ss, /localPort/);
  assert.match(ss, /^# .*user = "node-1".*\n# .*旧版本先重装.*\n# .*要更换就运行 openssl rand -base64 32.*\n\[\[proxies\]\]\n/);
});
