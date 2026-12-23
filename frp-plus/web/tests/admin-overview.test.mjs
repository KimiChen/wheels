import test from "node:test";
import assert from "node:assert/strict";
import {overview, filterAdminNodes, expiryCalendar} from "../src/admin-overview.mjs";
import {expiryState, localDay} from "../src/node-settings.mjs";

const now = Date.UTC(2026, 8, 30, 12), day = 86400000;
const node = (id, session, at = null) => ({id, name: `节点 ${id}`, region: {id: "hk", name: "香港"}, session, settings: {expires_at_ms: at}});
test("overview keeps waiting distinct, counts near expiry once and ignores tunnels", () => {
  const nodes = [node("1", "online", now + 7 * day), node("2", "offline", now), node("3", "waiting"), node("4", "online", now + 7 * day + 1)];
  const snapshot = {nodes};
  const result = overview(snapshot, now);
  assert.deepEqual(result.counts, {total: 4, online: 2, offline: 1, waiting: 1, due: 1, expired: 1});
  assert.equal(result.attention.length, 2);
  assert.deepEqual(result.attention[0].reasons, ["expired", "offline"]);
  assert.deepEqual(nodes.map(item => item.id), ["1", "2", "3", "4"]);
});
test("expired timestamps and unknown dates are distinct", () => {
  for (const at of [null, undefined, "0", NaN, Infinity, 8640000000000001]) assert.equal(expiryState(at, now), "unset");
  assert.equal(expiryState(0, now), "expired");
  assert.equal(expiryState(now + 1, now), "due");
  assert.equal(expiryState(now + 7 * day, now), "due");
  assert.equal(expiryState(now + 7 * day + 1, now), "later");
});
test("directory intersects region, state and egress address search without duplicates", () => {
  const nodes = [node("1", "online", now + day), {...node("2", "offline"), region: {id: "tyo", name: "东京"}, network: {ipv4: "8.8.4.4", ipv6: "2606:4700:4700::1001"}}, node("3", "waiting")];
  const snapshot = {nodes};
  assert.deepEqual(filterAdminNodes(snapshot, {query: "8.8.4", state: "offline"}, now).map(item => item.id), ["2"]);
  assert.deepEqual(filterAdminNodes(snapshot, {query: "2606:4700:4700::1001"}, now).map(item => item.id), ["2"]);
  assert.deepEqual(filterAdminNodes(snapshot, {query: "8.8.4", state: "online"}, now), []);
  assert.deepEqual(filterAdminNodes(snapshot, {state: "due"}, now).map(item => item.id), ["1"]);
  assert.equal(filterAdminNodes(snapshot, {}, now).length, 3);
  assert.deepEqual(filterAdminNodes(snapshot, {region: "tyo"}, now).map(item => item.id), ["2"]);
  assert.deepEqual(filterAdminNodes(snapshot, {region: "hk", state: "waiting"}, now).map(item => item.id), ["3"]);
  assert.deepEqual(filterAdminNodes(snapshot, {region: "gone"}, now), []);
});
test("expiry calendar observes local month boundaries, leap days and multiple nodes on a day", () => {
  const first = new Date(2024, 1, 1).getTime(), last = new Date(2024, 2, 1).getTime() - 1;
  const nodes = [node("1", "online", first), node("2", "online", last), node("3", "offline", last), node("4", "online", first - 1), node("5", "online", last + 1), node("6", "waiting")];
  const calendar = expiryCalendar(nodes, 2024, 1);
  assert.equal(calendar.offset, 3);
  assert.equal(calendar.days.length, 29);
  assert.equal(calendar.days[0].key, "2024-02-01");
  assert.deepEqual(calendar.days[28].nodes.map(item => item.id), ["2", "3"]);
  assert.equal(calendar.days.flatMap(item => item.nodes).length, 3);
  assert.equal(localDay(last), "2024-02-29");
});
