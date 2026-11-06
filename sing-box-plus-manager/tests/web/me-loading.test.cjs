// Run with: node --test tests/web/me-loading.test.cjs
// Exercise the shipped script's request scheduling and error scopes without a browser
// or dependencies. Only row cloning is stubbed; fetch, startup, bindings, guards,
// errors and the real retry event listener all execute from web/assets/api.js.
const assert = require("node:assert/strict");
const { readFileSync } = require("node:fs");
const { join } = require("node:path");
const { test } = require("node:test");
const vm = require("node:vm");

const source = readFileSync(join(__dirname, "../../web/assets/api.js"), "utf8");
const tick = () => new Promise((resolve) => setImmediate(resolve));

class Element {
  constructor(attrs = {}, children = []) {
    this.attrs = { ...attrs };
    this.children = children;
    this.listeners = {};
    this.textContent = "";
    this.hidden = Object.hasOwn(attrs, "hidden");
    this.dataset = Object.fromEntries(Object.entries(attrs)
      .filter(([name]) => name.startsWith("data-"))
      .map(([name, value]) => [name.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase()), value]));
    for (const child of children) child.parentElement = this;
  }
  matches(selector) {
    const match = selector.match(/^\[([^=\]]+)(?:=["']([^"']*)["'])?\]$/);
    return !!match && Object.hasOwn(this.attrs, match[1]) &&
      (match[2] === undefined || this.attrs[match[1]] === match[2]);
  }
  closest(selector) {
    return this.matches(selector) ? this : this.parentElement?.closest(selector) ?? null;
  }
  querySelectorAll(selector) {
    if (selector.includes(",")) return selector.split(",").flatMap((part) => this.querySelectorAll(part.trim()));
    const parts = selector.split(" ");
    const matches = [];
    const visit = (node) => {
      if (node.matches(parts.at(-1)) && (parts.length === 1 || node.parentElement?.closest(parts[0]))) {
        matches.push(node);
      }
      node.children.forEach(visit);
    };
    this.children.forEach(visit);
    return matches;
  }
  querySelector(selector) { return this.querySelectorAll(selector)[0] ?? null; }
  setAttribute(name, value) { this.attrs[name] = value; }
  removeAttribute(name) { delete this.attrs[name]; }
  addEventListener(name, listener) { (this.listeners[name] ??= []).push(listener); }
  async click() { await Promise.all((this.listeners.click ?? []).map((listener) => listener({ target: this }))); }
}

const node = (attrs, ...children) => new Element(attrs, children);
const errorBox = () => node({ "data-pm-error": "", hidden: "" }, node({ "data-pm-error-text": "" }));
const collection = (name) => node({ "data-pm-collection": name },
  node({ "data-table-empty": "" }, node({ "data-pm-empty-text": "" })));

function fixture(pathname = "/me.html") {
  const subscription = node({ "data-pm-me-subscription": "" }, errorBox(), collection("subscriptions"),
    node({ "data-pm-sub-valid": "", "data-pm-state": "" }));
  const quota = node({ "data-pm-me-quota": "" },
    node({ "data-pm": "cycle.key" }), node({ "data-pm-bytes": "cycle.used_bytes" }),
    node({ "data-pm-bytes": "cycle.monthly_bytes" }), node({ "data-pm-bytes": "cycle.remaining_bytes" }));
  const usage = node({ "data-pm-me-usage": "" }, errorBox(), collection("me-nodes-usage"),
    node({ "data-pm-retry-nodes": "", hidden: "" }),
    node({ "data-pm-entries-included": "", "data-pm-state": "" }));
  const body = node({ "data-pm-mode": "live" }, subscription, quota, usage,
    collection("me-usage"), collection("me-sources"));
  const document = node({}, body);
  document.body = body;
  document.readyState = "loading";
  const requests = [];
  const mounts = [];
  const window = { dispatchEvent() {}, wsk: { mount(container) { mounts.push(container); } } };
  const context = {
    document, window, Element, HTMLInputElement: class {}, HTMLTextAreaElement: class {},
    URLSearchParams, CustomEvent: class {}, location: { pathname, search: "" }, console,
    fetch(url, options) {
      let resolve;
      let reject;
      const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
      requests.push({ url, options,
        ok(data) { resolve({ ok: true, json: async () => data }); },
        fail(message = "请求失败") { reject(new Error(message)); },
      });
      return promise;
    },
    __renderRows(container, rows, emptyText) {
      container.rows = rows;
      const empty = container.querySelector("[data-table-empty]");
      empty.hidden = rows.length > 0;
      if (!rows.length) empty.querySelector("[data-pm-empty-text]").textContent = emptyText;
      if (rows.length) window.wsk.mount(container);
    },
  };
  assert.equal(source.split("  window.pm = {").length, 2, "the test hook must remain unique");
  vm.runInNewContext(source.replace("  window.pm = {", "  renderRows = __renderRows;\n  window.pm = {"), context);
  const started = document.listeners.DOMContentLoaded[0]();
  return { requests, started, window, document, subscription, quota, usage, mounts,
    request(path, number = 0) { return requests.filter((r) => r.url === `/api/v1${path}`)[number]; },
    retry: usage.querySelector("[data-pm-retry-nodes]"),
  };
}

const account = {
  role: "user",
  cycle: { key: "2026-11", used_bytes: "1024", monthly_bytes: "4096", remaining_bytes: "3072" },
};
const subscriptionData = {
  enabled: true, usable: true,
  subscriptions: [{ note: "公网", profile_name: "test-alice", url: "https://example.invalid/sub/test.yaml" }],
};
const usageData = { nodes: [{ node_id: "node-test", sources: [] }] };
const rows = (root, name) => root.querySelector(`[data-pm-collection="${name}"]`).rows;
const failed = (root) => !root.querySelector("[data-pm-error]").hidden;
const emptyText = (root) => root.querySelector("[data-pm-empty-text]").textContent;
const quotaUsed = (f) => f.quota.querySelector('[data-pm-bytes="cycle.used_bytes"]').textContent;

async function boot() {
  const f = fixture();
  f.request("/me").ok(account);
  await tick();
  return f;
}

test("quota and subscription appear while node usage is still pending; /me is fetched once", async () => {
  const f = await boot();
  assert.equal(quotaUsed(f), "1.00 KiB");
  assert.match(emptyText(f.usage), /加载节点用量/);
  assert.equal(f.usage.attrs["aria-busy"], "true");
  f.request("/me/subscription").ok(subscriptionData);
  await f.started; // Must finish without resolving /me/usage.
  assert.equal(rows(f.subscription, "subscriptions")[0].url, subscriptionData.subscriptions[0].url);
  assert.equal(f.requests.filter((r) => r.url === "/api/v1/me").length, 1);
  assert.deepEqual(f.requests.map((r) => r.url), ["/api/v1/me", "/api/v1/me/subscription", "/api/v1/me/usage"]);
  for (const r of f.requests) assert.equal(r.options.credentials, "same-origin");
  f.request("/me/usage").ok(usageData);
  await tick();
  assert.equal(rows(f.usage, "me-nodes-usage")[0].node_id, "node-test");
  assert.equal(quotaUsed(f), "1.00 KiB");
  assert.equal(f.usage.attrs["aria-busy"], "false");
});

test("node failure stays in its section and retry fetches only node usage", async () => {
  const f = await boot();
  f.request("/me/subscription").ok(subscriptionData);
  await f.started;
  f.request("/me/usage").fail("统计暂时不可用");
  await tick();
  assert.equal(failed(f.usage), true);
  assert.equal(failed(f.subscription), false);
  assert.equal(f.retry.hidden, false);
  assert.equal(quotaUsed(f), "1.00 KiB");
  assert.equal(rows(f.subscription, "subscriptions").length, 1);
  const retried = f.retry.click();
  assert.equal(failed(f.usage), false);
  assert.equal(f.retry.hidden, true);
  assert.match(emptyText(f.usage), /加载节点用量/);
  f.request("/me/usage", 1).ok(usageData);
  await retried;
  assert.equal(failed(f.usage), false);
  assert.equal(rows(f.usage, "me-nodes-usage").length, 1);
  assert.equal(f.requests.filter((r) => r.url === "/api/v1/me/subscription").length, 1);
});

test("late subscription failure does not replace successful node data or quota", async () => {
  const f = await boot();
  f.request("/me/usage").ok(usageData);
  await tick();
  f.request("/me/subscription").fail("订阅暂时不可用");
  await f.started;
  assert.equal(failed(f.subscription), true);
  assert.equal(failed(f.usage), false);
  assert.equal(rows(f.usage, "me-nodes-usage").length, 1);
  assert.equal(quotaUsed(f), "1.00 KiB");
});

test("late subscription success does not clear earlier node values", async () => {
  const f = await boot();
  f.request("/me/usage").ok(usageData);
  await tick();
  f.request("/me/subscription").ok(subscriptionData);
  await f.started;
  assert.equal(rows(f.usage, "me-nodes-usage")[0].node_id, "node-test");
  assert.equal(quotaUsed(f), "1.00 KiB");
});

test("stale success and stale failure cannot overwrite a newer result", async () => {
  const f = await boot();
  const rendered = [];
  let resolveOld;
  let rejectOld;
  const old = f.window.pm.guarded("race", () => new Promise((resolve) => { resolveOld = resolve; }), (value) => rendered.push(value));
  await f.window.pm.guarded("race", async () => "new", (value) => rendered.push(value));
  resolveOld("old");
  await old;
  assert.deepEqual(rendered, ["new"]);
  const oldFailure = f.window.pm.guarded("race", () => new Promise((_, reject) => { rejectOld = reject; }), (value) => rendered.push(value));
  await f.window.pm.guarded("race", async () => "newer", (value) => rendered.push(value));
  rejectOld(new Error("stale error"));
  await assert.doesNotReject(oldFailure);
  assert.deepEqual(rendered, ["new", "newer"]);
  f.request("/me/subscription").ok(subscriptionData);
  f.request("/me/usage").ok(usageData);
  await f.started;
});

test("the separate usage page keeps its original endpoint and both collections", async () => {
  const f = fixture("/me-usage.html");
  f.request("/me").ok(account);
  await tick();
  const sources = [{ label: "公网", total_bytes: "2048" }];
  f.request("/me/usage").ok({ ...usageData, sources });
  await f.started;
  assert.deepEqual(f.requests.map((r) => r.url), ["/api/v1/me", "/api/v1/me/usage"]);
  assert.equal(rows(f.document, "me-usage")[0].node_id, "node-test");
  assert.equal(rows(f.document, "me-sources")[0].total_bytes, "2048");
});
