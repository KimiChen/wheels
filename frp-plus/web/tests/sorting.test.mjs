import test from "node:test";
import assert from "node:assert/strict";
import {overview} from "../src/store.mjs";

const ok = value => ({value, quality: "ok"});

test("network totals include last reported offline counters, while rates use only fresh online nodes", () => {
  const max = "18446744073709551615";
  const metric = {net_tx: ok("100"), net_rx: ok("0"), net_tx_total: ok(max), net_rx_total: ok("0")};
  const stats = overview([
    {session: "online", freshness: "fresh", metrics: metric},
    {session: "offline", freshness: "stale", metrics: metric},
    {session: "waiting", freshness: "waiting", metrics: null},
    {session: "online", freshness: "fresh", metrics: {net_tx_total: {value: max, quality: "unavailable"}}},
  ]);
  assert.deepEqual(stats.txTotal, {value: 36893488147419103230n, count: 2});
  assert.deepEqual(stats.rxTotal, {value: 0n, count: 2});
  assert.deepEqual(stats.tx, {value: 100n, count: 1});
  assert.deepEqual(stats.rx, {value: 0n, count: 1});
  assert.equal(stats.total, 4); assert.equal(stats.online, 2); assert.equal(stats.offline, 1); assert.equal(stats.waiting, 1);
  assert.deepEqual(overview([]).txTotal, {value: null, count: 0});
});
