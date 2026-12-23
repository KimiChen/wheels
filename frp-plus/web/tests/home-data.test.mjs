import test from "node:test";
import assert from "node:assert/strict";
import {expiresSoon, expiryUrgent, normalizeHomeFilters, filterHomeNodes} from "../src/home-data.mjs";
import {overview} from "../src/store.mjs";

const now = Date.UTC(2026, 8, 30, 12), day = 86400000;
const node = (id, session, expires, name = `Node ${id}`) => ({id, name, session,
  freshness: session === "online" ? "fresh" : "stale", region: {id: "hk", name: "香港"},
  ...(expires === undefined ? {} : {billing: {expires_at_ms: expires}})});

test("seven-day expiry uses public integer timestamps and excludes already expired nodes", () => {
  for (const expires of [now + 1, now + day, now + 7 * day]) assert.equal(expiresSoon(node("1", "online", expires), now), true);
  for (const expires of [undefined, null, "1790769600000", NaN, Infinity, 8.64e15 + 1, now - 1, now, now + 7 * day + 1]) {
    assert.equal(expiresSoon(node("1", "online", expires), now), false);
  }
  const privateOnly = {...node("1", "online"), expires_at_ms: now + day, private_billing: {expires_at_ms: now + day}};
  assert.equal(expiresSoon(privateOnly, now), false);
});

test("state and expiry intersect the region without disturbing ordering or global summaries", () => {
  const nodes = [node("1", "online", now + day, "East alpha"), node("2", "offline", now + 2 * day, "East beta"),
    node("3", "waiting", now + 3 * day, "East gamma"), node("4", "online", now + 20 * day, "East delta"),
    {...node("5", "online", now + day, "East epsilon"), region: {id: "tyo", name: "东京"}},
    node("6", "online", now + day, "West zeta")];
  assert.deepEqual(filterHomeNodes(nodes, {region: "region:hk", status: "online", expiring: true}, now).map(n => n.id), ["1", "6"]);
  assert.deepEqual(filterHomeNodes(nodes, {status: "offline"}, now).map(n => n.id), ["2"]);
  assert.deepEqual(filterHomeNodes(nodes, {status: "waiting"}, now).map(n => n.id), ["3"]);
  assert.deepEqual(filterHomeNodes(nodes, {region: "region:gone", expiring: true}, now), []);
  assert.equal(overview(nodes).total, 6);
  assert.equal(nodes.filter(n => expiresSoon(n, now)).length, 5);
  assert.deepEqual(filterHomeNodes(nodes, {}, now), nodes);
});

test("stored filter values are limited to supported states and actual booleans", () => {
  for (const value of [null, undefined, "offline", {}, {status: "hidden", expiring: "true"}]) {
    assert.deepEqual(normalizeHomeFilters(value), {status: "all", expiring: false});
  }
  assert.deepEqual(normalizeHomeFilters({status: "waiting", expiring: true, region: "private"}), {status: "waiting", expiring: true});
});

test("card urgency covers expired and seven-day public dates only", () => {
  for (const expires of [now - day, now, now + 1, now + 7 * day]) assert.equal(expiryUrgent({billing: {expires_at_ms: expires}}, now), true);
  assert.equal(expiryUrgent({billing: {expires_at_ms: now + 7 * day + 1}}, now), false);
  for (const expires of [undefined, null, "0", NaN, Infinity, Number.MAX_SAFE_INTEGER]) {
    assert.equal(expiryUrgent({billing: {expires_at_ms: expires}, expires_at_ms: now, private_billing: {expires_at_ms: now}}, now), false);
  }
});
