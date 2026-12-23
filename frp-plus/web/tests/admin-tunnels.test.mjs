import test from "node:test";
import assert from "node:assert/strict";
import {tunnelHash, tunnelRoute, tunnelStates, frpState, entries, elapsed, rate, volume, appendSample, trendPoint} from "../src/admin-tunnels-data.mjs";
import {chart} from "../src/history-data.mjs";

test("each level has one address and free tunnel names survive it", () => {
  for (const route of [{}, {region: "hk"}, {node: "12"}, {node: "12", tunnel: "forward"}]) assert.deepEqual(tunnelRoute(tunnelHash(route)), route);
  // The node's owner chooses the name.
  for (const tunnel of ["team.web/v2", "隧道 #1", "50%", "..", "a?b&c"]) assert.deepEqual(tunnelRoute(tunnelHash({node: "7", tunnel})), {node: "7", tunnel});
  for (const bad of ["#tunnels", "#tunnels/hk", "#tunnels/region/HK", "#tunnels/region/hk/x", "#tunnels/node/0", "#tunnels/node/x", "#tunnels/node/1/", "#tunnels/node/1/%E0%A4%A", "#tunnels/node/1/a/b", "#nodes/node/1", null])
    assert.deepEqual(tunnelRoute(bad), {});
});

test("a machine that is gone is told apart from an frpc without its frps", () => {
  const frp = {live: true, connected_at_ms: 5};
  assert.equal(frpState({session: "online", frp}), "已连主控");
  assert.equal(frpState({session: "online", frp: {...frp, connected_at_ms: 0}}), "未连主控");
  assert.match(frpState({session: "offline", frp: {...frp, live: false}}), /节点离线/);
  assert.equal(frpState({session: "offline", frp: null}), "节点离线");
  assert.equal(frpState({session: "online", frp: null}), "没有隧道信息");
  assert.equal(frpState({session: "waiting", frp: null}), "等待接入");
  // A relay has no frps to be signed in to.
  const relay = {region: {id: "relay"}, session: "online", frp: {live: true, connected_at_ms: 0, forwards: [{}, {}]}};
  assert.equal(frpState(relay), "转发 2 个端口");
  assert.match(frpState({...relay, session: "offline", frp: {...relay.frp, live: false}}), /节点离线/);
  assert.deepEqual(Object.keys(tunnelStates).sort(), ["failed", "running", "starting", "stopped", "unhealthy"]);
});

test("entries combine the port frps names with the address of the region", () => {
  const region = {server_addr: "hk.example.invalid"};
  assert.deepEqual(entries({type: "tcp", remote_addr: ":6000"}, region), ["tcp://hk.example.invalid:6000"]);
  assert.deepEqual(entries({type: "udp", remote_addr: ":53"}, {server_addr: "2001:db8::1"}), ["udp://[2001:db8::1]:53"]);
  assert.deepEqual(entries({type: "http", remote_addr: "a.example.invalid:80,b.example.invalid:80"}, region), ["http://a.example.invalid:80", "http://b.example.invalid:80"]);
  assert.deepEqual(entries({type: "stcp", remote_addr: ""}, region), ["通过 Visitor 访问"]);
  assert.deepEqual(entries({type: "tcp", remote_addr: ""}, region), ["入口未知"]);
  assert.deepEqual(entries({type: "tcp", remote_addr: ":6000"}, undefined), ["tcp://:6000"]);
});

test("missing figures are told apart from zero and large totals stay exact", () => {
  assert.equal(volume("18446744073709551616"), "16.0 EiB");
  assert.equal(volume(null), "—");
  assert.equal(rate(null), "—");
  assert.equal(rate(0), "0 B/s");
  assert.equal(rate(0.125), "< 1 B/s");
  assert.equal(rate(1024), "1.0 KiB/s");
  assert.equal(elapsed(1, 1 + 90000000), "1 天 1 小时");
  assert.equal(elapsed(0, 10), "—");
  assert.equal(elapsed(100, 10), "—");
});

test("repeated and late snapshots add no sample", () => {
  const base = Date.parse("2026-10-02T00:00:00Z");
  const at = offset => ({generated_at: new Date(base + offset).toISOString(), totals: {rx_bytes_per_second: 1, tx_bytes_per_second: null}});
  const samples = appendSample([], at(0));
  assert.deepEqual(samples, [{at: base, rx: 1, tx: null}]);
  for (const other of [at(0), at(-1), null, {}]) assert.equal(appendSample(samples, other), samples);
  assert.equal(appendSample(samples, at(59000)).length, 2);
  assert.equal(appendSample(samples, at(60000)).length, 1);
});

const measured = {at_ms: 1791000000000, quality: "ok", samples: 12, coverage_seconds: 60, connections: 1, rx_bytes: "4096", tx_bytes: "2048", rx_bytes_per_second: 68.25, tx_bytes_per_second: 34.1};
const missing = {at_ms: measured.at_ms + 60000, quality: "unknown", samples: 0, coverage_seconds: 0, connections: null, rx_bytes: null, tx_bytes: null, rx_bytes_per_second: null, tx_bytes_per_second: null};
const draw = (points, read) => chart(points, [{name: "x", read, format: String}], {window: "1h", generatedAt: new Date(points.at(-1).at_ms).toISOString(), step: 60, point: trendPoint});

test("a trend does not connect across a missing bucket", () => {
  const {paths} = draw([measured, missing, {...measured, at_ms: missing.at_ms + 60000}], point => point.rx_bytes_per_second);
  assert.equal((paths[0].path.match(/M/g) || []).length, 2);
  assert(!paths[0].path.includes("L"));
});

test("a bucket with connections alone stays visible", () => {
  const result = draw([{...missing, at_ms: measured.at_ms, connections: 2}, missing], point => point.connections);
  assert.equal(result.empty, false);
  assert.equal(result.paths[0].dots.length, 1);
});
