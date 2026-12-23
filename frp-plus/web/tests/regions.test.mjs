import test from "node:test";
import assert from "node:assert/strict";
import {select, overview, regionOptions, regionKey, resolveRegion, ALL_REGIONS} from "../src/store.mjs";

const hk = {id: "hk", name: "香港"}, tyo = {id: "tyo", name: "东京"};
const node = (id, region) => ({id, region, session: "online", freshness: "fresh"});
const nodes = [node("4", hk), node("1", tyo), node("3", tyo)];

test("region buttons keep the order of the server and count public nodes", () => {
  assert.deepEqual(regionOptions(nodes), [
    {key: ALL_REGIONS, name: "全部", count: 3}, {key: regionKey("hk"), name: "香港", count: 1}, {key: regionKey("tyo"), name: "东京", count: 2},
  ]);
  assert.deepEqual(regionOptions([]), [{key: ALL_REGIONS, name: "全部", count: 0}]);
});

test("the region filter keeps order and leaves the summary of all nodes alone", () => {
  assert.deepEqual(select(nodes, regionKey("tyo")).map(item => item.id), ["1", "3"]);
  assert.deepEqual(select(nodes), nodes);
  assert.deepEqual(select(nodes, regionKey("gone")), []);
  assert.equal(overview(nodes).total, 3);
});

test("a region called all does not collide with the button for every region", () => {
  const reserved = [node("1", {id: "all", name: "全部"}), node("2", hk)];
  assert.deepEqual(select(reserved, regionKey("all")).map(item => item.id), ["1"]);
  assert.equal(select(reserved, ALL_REGIONS).length, 2);
});

test("the choice survives snapshots and a new name, but not the end of its region", () => {
  assert.equal(resolveRegion(regionKey("tyo"), regionOptions(nodes)), regionKey("tyo"));
  assert.equal(resolveRegion(regionKey("tyo"), regionOptions([node("1", {id: "tyo", name: "Tokyo"})])), regionKey("tyo"));
  assert.equal(resolveRegion(regionKey("tyo"), regionOptions([nodes[0]])), ALL_REGIONS);
  assert.equal(resolveRegion("invalid stored value", regionOptions(nodes)), ALL_REGIONS);
});
