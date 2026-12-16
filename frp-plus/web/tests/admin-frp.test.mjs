import test from "node:test";
import assert from "node:assert/strict";
import {
  frpRoute,
  serverView,
  clientTitle,
  endpointText,
  listeners,
  elapsed,
  rate,
  volume,
  proxyTotals,
  coverage,
  appendSample,
  readClientEvents,
} from "../src/admin-frp-data.mjs";

const key = "a".repeat(64),
  instance = "33333333-3333-4333-8333-333333333333";
const generated_at = "2026-10-02T00:00:00Z";
const totals = {
  proxies: 1,
  metered: 1,
  counted: 1,
  rated: 1,
  connections: "3",
  rx_bytes: "18446744073709551615",
  tx_bytes: "0",
  rx_bytes_per_second: 123,
  tx_bytes_per_second: 0,
};
const client = { key, online: true, client_id: "edge", user: "demo", totals };
const proxy = {
  client_key: key,
  name: "forward",
  type: "tcp",
  instance_id: instance,
  counters: {
    quality: "ok",
    connections_quality: "ok",
    connections: "3",
    rx_bytes: totals.rx_bytes,
    tx_bytes: "0",
  },
  rx_bytes_per_second: 123,
  tx_bytes_per_second: 0,
};
const server = {
  state: "ready",
  server_id: "sample",
  generated_at,
  totals,
  clients: [client],
  proxies: [proxy],
};

test("the private route accepts only an exact client digest and optional native UUID", () => {
  assert.deepEqual(frpRoute("#frp/" + key), { key, instance: undefined });
  assert.deepEqual(frpRoute("#frp/" + key + "/" + instance), { key, instance });
  for (const bad of [
    "#frp",
    "#frp/007",
    "#frp/" + key + "/../x",
    "#frp/" + key + "/%2F",
    "#frp/" + key + "/" + instance + "/extra",
    "#nodes/" + key,
    null,
  ])
    assert.deepEqual(frpRoute(bad), {});
  assert.equal(clientTitle(client), "demo / edge");
  assert.equal(clientTitle(null), "历史客户端");
});
test("busy, invalid or duplicate registry responses never retain an earlier directory", () => {
  assert.equal(serverView(server), server);
  assert.deepEqual(serverView({ ...server, state: "busy" }), { state: "busy", clients: [], proxies: [] });
  for (const bad of [
    null,
    {},
    { ...server, clients: [client, client] },
    { ...server, generated_at: "?" },
    { ...server, totals: { ...totals, counted: 2 } },
    { ...server, totals: { ...totals, rx_bytes: 1 } },
    { ...server, proxies: [{ ...proxy, type: null }] },
    { ...server, proxies: [{ ...proxy, rx_bytes_per_second: -1 }] },
    { ...server, proxies: [{ ...proxy, instance_id: "invalid" }] },
    { ...server, totals: { ...totals, proxies: 2 }, proxies: [proxy, proxy] },
  ]) {
    assert.deepEqual(serverView(bad), { state: "unavailable", clients: [], proxies: [] });
  }
});
test("entry labels describe listeners, including IPv6, paths, visitors and incomplete data", () => {
  assert.equal(
    endpointText({ kind: "https", host: "2001:db8::1", port: 443, path: "/demo" }),
    "https://[2001:db8::1]:443/demo",
  );
  assert.equal(endpointText({ kind: "visitor" }), "通过 Visitor 访问");
  for (const port of [0, 65536, "8090", -1])
    assert.equal(endpointText({ kind: "tcp", host: "demo", port }), "入口未知");
  assert.deepEqual(listeners({ endpoints_partial: true, endpoints: [{ kind: "visitor" }] }), [
    "入口信息不完整",
  ]);
  assert.deepEqual(listeners({}), ["入口未知"]);
});
test("incomplete counters are distinguished from zero while decimal totals remain exact", () => {
  assert.deepEqual(proxyTotals(proxy), totals);
  assert.equal(coverage(totals), "");
  const partial = proxyTotals({
    ...proxy,
    counters: { ...proxy.counters, quality: "unsupported" },
    rx_bytes_per_second: null,
    tx_bytes_per_second: null,
  });
  assert.equal(partial.rx_bytes, null);
  assert.equal(partial.connections, "3");
  assert.equal(coverage(partial), "流量覆盖 0/1 条");
  assert.equal(coverage({ ...totals, counted: 0, rated: 0 }), "连接数覆盖 0/1 条 · 速率覆盖 0/1 条");
  assert.equal(volume("18446744073709551616"), "16.0 EiB");
  assert.equal(volume(null), "—");
  assert.equal(rate(null), "—");
  assert.equal(rate(0), "0 B/s");
  assert.equal(rate(0.125), "< 1 B/s");
  assert.equal(rate(1024), "1.0 KiB/s");
  assert.equal(elapsed(1, 1 + 90000000), "1 天 1 小时");
  assert.equal(elapsed(100, 10), "—");
});
test("REST and SSE duplicates do not add samples or splice two servers together", () => {
  const samples = appendSample([], server);
  const at = (n) => ({ ...server, generated_at: new Date(Date.parse(generated_at) + n).toISOString() });
  assert.equal(appendSample(samples, server), samples);
  assert.equal(appendSample(samples, at(-1)), samples);
  assert.equal(appendSample(samples, { state: "busy" }), samples);
  assert.equal(appendSample(samples, at(59000)).length, 2);
  assert.equal(appendSample(samples, at(60000)).length, 1);
  assert.equal(appendSample(samples, { ...at(1), server_id: "different" }).length, 1);
  let points = [];
  for (let i = 0; i < 140; i++) points = appendSample(points, at(i * 250));
  assert.equal(points.length, 60);
});
test("client event responses stay scoped to the active key, including missing-event markers", () => {
  const item = {
    id: "9007199254740993",
    client_key: key,
    user: "demo",
    client_id: "sample",
    temporary: false,
    online: true,
    occurred_at_ms: 1,
    missing: 12,
  };
  const raw = { items: [item], next_cursor: "" };
  assert.equal(readClientEvents(raw, key).items[0].missing, 12);
  assert.throws(() => readClientEvents(raw, "b".repeat(64)));
  assert.throws(() => readClientEvents({ ...raw, items: [item, item] }, key));
  for (const invalid of [
    { id: 1 },
    { client_key: null },
    { missing: -1 },
    { occurred_at_ms: 0 },
    { online: 1 },
  ])
    assert.throws(() => readClientEvents({ ...raw, items: [{ ...item, ...invalid }] }, key));
});
