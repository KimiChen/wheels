import test from "node:test";
import assert from "node:assert/strict";
import {adminClient, fieldText, errorText} from "../src/admin-data.mjs";

const session = {csrf_token: "memory-only-csrf-value", expires_at: "2026-09-28T00:00:00Z"};
const ok = (data, status = 200) => ({ok: true, status, json: async () => data});
function harness() {
  const requests = [], timers = new Map(); let expired = 0, nextTimer = 0;
  const client = adminClient({fetcher: (url, options) => new Promise(resolve => requests.push({url, options, resolve})), onExpired: () => expired++, timer: callback => { timers.set(++nextTimer, callback); return nextTimer; }, cancel: id => timers.delete(id)});
  return {client, requests, timers, expired: () => expired};
}
test("GitHub session writes use memory CSRF, same-origin cookies and no token-login method", async () => {
  const h = harness();
  await assert.rejects(h.client.request("/api/admin/v1/enrollment", {method: "POST", anonymous: true}), error => error.status === 401);
  assert.equal(h.requests.length, 0);
  const login = h.client.session();
  assert.equal(h.requests[0].url, "/api/admin/v1/session");
  assert.equal(h.requests[0].options.body, undefined);
  assert.equal(h.client.login, undefined);
  assert.equal(h.requests[0].options.headers["X-CSRF-Token"], undefined);
  h.requests[0].resolve(ok(session)); await login;
  const create = h.client.request("/api/admin/v1/nodes/1/settings", {method: "PATCH", body: {name: "公开标签"}});
  assert.equal(h.requests[1].options.headers["X-CSRF-Token"], session.csrf_token);
  assert.equal(h.requests[1].options.credentials, "same-origin");
  assert.equal(h.requests[1].options.cache, "no-store");
  assert.equal(h.requests[1].options.redirect, "error");
  h.requests[1].resolve(ok({name: "公开标签"})); await create;
  assert.equal(h.timers.size, 0);
  await assert.rejects(h.client.request("https://example.test/api/admin/v1/nodes"));
});
test("expired or rejected CSRF ends the session, cancels reads, and disallows later writes", async () => {
  for (const status of [401, 403]) {
    const h = harness(); const restore = h.client.session(); h.requests[0].resolve(ok(session)); await restore;
    const reading = h.client.request("/api/admin/v1/nodes");
    const writing = h.client.request("/api/admin/v1/nodes/1/rotate", {method: "POST"});
    h.requests[2].resolve({ok: false, status}); await assert.rejects(writing, error => error.status === status);
    assert.equal(h.expired(), 1); assert.equal(h.requests[1].options.signal.aborted, true);
    h.requests[1].resolve(ok({private: true})); await assert.rejects(reading, {name: "AbortError"});
    await assert.rejects(h.client.request("/api/admin/v1/logout", {method: "POST"}), error => error.status === 401);
    assert.equal(h.requests.length, 3);
  }
});
test("clearing the page discards late credential and session responses", async () => {
  const h = harness(); const login = h.client.session(); h.client.clear();
  h.requests[0].resolve(ok(session)); await assert.rejects(login, {name: "AbortError"});
  const restore = h.client.session(); h.requests[1].resolve(ok(session)); await restore;
  const rotate = h.client.request("/api/admin/v1/nodes/1/rotate", {method: "POST"});
  h.client.clear(); h.requests[2].resolve(ok({token: "must-not-render"})); await assert.rejects(rotate, {name: "AbortError"});
  assert.equal(h.timers.size, 0);
});
test("request timeout aborts and a late response cannot render private data", async () => {
  const h = harness(); const pending = h.client.request("/api/admin/v1/session");
  [...h.timers.values()][0](); assert.equal(h.requests[0].options.signal.aborted, true);
  h.requests[0].resolve(ok(session)); await assert.rejects(pending, {name: "AbortError"});
});
test("logout clears memory even when the server cannot be reached", async () => {
  const h = harness(); const restore = h.client.session(); h.requests[0].resolve(ok(session)); await restore;
  const logout = h.client.logout(); h.requests[1].resolve({ok: false, status: 503}); await assert.rejects(logout);
  await assert.rejects(h.client.request("/api/admin/v1/enrollment", {method: "POST"}), error => error.status === 401);
});
test("private facts retain unknown versus zero", () => {
  assert.equal(fieldText({quality: "ok", value: 0}), "0"); assert.equal(fieldText({quality: "unsupported", value: null}), "暂不支持");
  assert.match(errorText({status: 409}), /重新读取/);
});
