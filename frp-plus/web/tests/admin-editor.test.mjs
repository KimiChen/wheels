import test from "node:test";
import assert from "node:assert/strict";
import {saveNodeChanges, retainAcknowledgedSettings} from "../src/admin-editor.mjs";

const settings = {name: "节点", config_revision: 2, traffic_used_bytes: "0"};
const saved = {name: "节点", config_revision: 3};
const status = code => Object.assign(new Error("request failed"), {status: code});
test("uncertain settings writes require explicit reload and do not automatically replay calibration", async () => {
  const calls = [];
  await assert.rejects(saveNodeChanges({nodeID: "1", settings, request: async (path, options) => { calls.push({path, options}); throw status(503); }}), error => error.needsReload);
  assert.equal(calls.length, 1); assert.equal(calls[0].options.body.traffic_used_bytes, "0");
});

test("acknowledged settings survive stale reads and are released when the snapshot catches up", () => {
  const acknowledged = new Map([["1", saved]]);
  const stale = {nodes: [{id: "1", name: "旧名称", settings: {config_revision: 2}}]};
  retainAcknowledgedSettings(stale, acknowledged);
  assert.equal(stale.nodes[0].settings.config_revision, 3); assert.equal(stale.nodes[0].name, "节点");
  assert.equal(acknowledged.size, 1);
  retainAcknowledgedSettings({nodes: [{id: "1", name: "另一次编辑", settings: {config_revision: 4}}]}, acknowledged);
  assert.equal(acknowledged.size, 0);
});

test("settings use a single revision-checked request and retain an explicit conflict",async()=>{
  const calls=[];
  const request=async (path,opts)=>{calls.push([path,opts]);return saved;};
  assert.equal(await saveNodeChanges({nodeID:"1",settings,request}),saved);
  assert.deepEqual(calls,[["/api/admin/v1/nodes/1/settings",{method:"PATCH",body:settings}]]);
  for(const code of [400,404,409,503]){
    await assert.rejects(saveNodeChanges({nodeID:"1",settings,request:async()=>{throw status(code);}}),
      e=>e.status===code && e.needsReload===(code!==400));
  }
  await assert.rejects(saveNodeChanges({nodeID:"1",settings,request:async()=>settings}),e=>e.needsReload);
});
