import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createTunnelController, tunnelChartRows } from "../src/admin-tunnels-data.mjs";
import { chart } from "../src/history-data.mjs";

const fixture = JSON.parse(
  readFileSync(new URL("../../tests/fixtures/tunnels/api.json", import.meta.url), "utf8"),
);
const copy = (value) => structuredClone(value);
const deferred = () => {
  let resolve;
  const promise = new Promise((done) => (resolve = done));
  return { promise, resolve };
};
const first = fixture.list.items[0],
  instance = fixture.instances.items[0];
const turn = () => new Promise((resolve) => setImmediate(resolve));
function response(path) {
  if (path.includes("/instances")) return copy(fixture.instances);
  if (path.includes("/events")) return copy(fixture.events);
  if (path.includes("/history")) return copy(fixture.history);
  const page = copy(fixture.list);
  if (path.includes("client_key="))
    page.items = page.items.filter((t) => path.includes("client_key=" + t.client_key));
  return page;
}

test("trend does not connect across an explicitly missing bucket or apportion gap bytes", () => {
  const h = copy(fixture.history);
  h.points.push({ ...h.points[0], at_ms: h.points[1].at_ms + 60000 });
  h.generated_at_ms = h.points.at(-1).at_ms;
  const result = chart(
    h.points.map((p) => ({ ...p, at: new Date(p.at_ms).toISOString() })),
    [{ name: "RX", read: (p) => p.rx_estimated_bytes_per_second, format: String }],
    { window: "1h", generatedAt: new Date(h.generated_at_ms).toISOString(), step: 60 },
  );
  assert.equal((result.paths[0].path.match(/M/g) || []).length, 2);
  assert(!result.paths[0].path.includes("L"));
});
test("connection-only history remains visible", () => {
  const h = copy(fixture.history);
  Object.assign(h.points[0], {
    samples: 0,
    quality: "unsupported",
    connections_quality: "ok",
    connections: 1,
  });
  const rows = tunnelChartRows(h, [{ read: (p) => p.connections }]);
  assert.equal(rows[0].samples, 1);
  assert.equal(h.points[0].samples, 0);
  assert.equal(rows[1].samples, 0);
});
test("controller queries an explicit instance, changes only trend window, and clears every private result", async () => {
  const calls = [],
    c = createTunnelController({
      request: async (path) => {
        calls.push(path);
        return response(path);
      },
    });
  await c.search({ client_key: first.client_key });
  await c.select(first.tunnel_id);
  assert.equal(c.state.instanceID, instance.instance_id);
  assert(c.state.events);
  assert(c.state.history);
  assert.equal(c.state.detailPending, false);
  const eventCalls = calls.filter((p) => p.includes("/events")).length;
  await c.setWindow("7d");
  assert(calls.at(-1).includes("window=7d"));
  assert.equal(calls.filter((p) => p.includes("/events")).length, eventCalls);
  c.clear();
  for (const key of ["list", "selected", "events", "history", "instanceID"]) assert.equal(c.state[key], null);
  assert.equal(c.state.instances.length, 0);
});
test("late list, events and history cannot restore data after logout or another instance selection", async () => {
  const hold = deferred(),
    c = createTunnelController({ request: () => hold.promise });
  const search = c.search({});
  c.clear();
  hold.resolve(copy(fixture.list));
  await search;
  assert.equal(c.state.list, null);
  const histories = [];
  const d = createTunnelController({
    request: async (path) => {
      if (path.includes("/history")) {
        const value = deferred();
        histories.push(value);
        return value.promise;
      }
      return response(path);
    },
  });
  await d.search({});
  const selected = d.select(first.tunnel_id);
  await turn();
  assert.equal(histories.length, 1);
  d.clear();
  histories[0].resolve(copy(fixture.history));
  await selected;
  assert.equal(d.state.events, null);
  assert.equal(d.state.history, null);
});
test("partial request failure preserves independently read events and does not fabricate a trend", async () => {
  const c = createTunnelController({
    request: async (path) => {
      if (path.includes("/history")) throw { status: 503 };
      return response(path);
    },
  });
  await c.search({});
  await c.select(first.tunnel_id);
  assert(c.state.events);
  assert.equal(c.state.history, null);
  assert.match(c.state.message, /失败/);
  assert.equal(c.state.detailPending, false);
});
test("list pagination caches read pages and clears selection when changing pages", async () => {
  let calls = 0;
  const next = copy(fixture.list);
  next.items = [];
  const firstPage = { ...copy(fixture.list), next_cursor: "next" };
  const c = createTunnelController({
    request: async (path) => {
      calls++;
      return path.includes("cursor=next") ? next : firstPage;
    },
  });
  await c.search({});
  await c.next();
  assert.equal(c.state.list.items.length, 0);
  c.previous();
  assert.equal(c.state.list.items.length, firstPage.items.length);
  await c.next();
  assert.equal(calls, 2);
});

test("loading earlier instances and events keeps one row per id", async () => {
  const c = createTunnelController({
    request: async (path) => {
      const page = response(path);
      if (path.includes("/history")) return page;
      if (path.includes("cursor=older")) {
        const key = path.includes("/events") ? "event_id" : "instance_id";
        page.items = [...page.items, { ...page.items[0], [key]: "777" }];
      } else if (path.includes("/instances") || path.includes("/events")) page.next_cursor = "older";
      return page;
    },
  });
  await c.search({});
  await c.select(first.tunnel_id);
  const instances = c.state.instances.length,
    events = c.state.events.items.length;
  await c.moreInstances();
  await c.moreEvents();
  assert.equal(c.state.instances.length, instances + 1);
  assert.equal(c.state.instances.at(-1).instance_id, "777");
  assert.equal(c.state.events.items.length, events + 1);
  assert.equal(c.state.events.items.at(-1).event_id, "777");
  assert.equal(c.state.message, "");
});
test("a live proxy opens its exact native registration and never falls through to a different generation", async () => {
  const calls = [],
    c = createTunnelController({
      request: async (path) => {
        calls.push(path);
        return response(path);
      },
    });
  await c.search({ client_key: first.client_key, native_instance_id: instance.native_instance_id });
  assert(calls[0].includes("native_instance_id=" + instance.native_instance_id));
  assert.equal(c.state.instanceID, instance.instance_id);
  assert.equal(c.state.history.generation, instance.generation);
  await c.search({
    client_key: first.client_key,
    native_instance_id: "33333333-3333-4333-8333-333333333333",
  });
  assert.equal(c.state.instanceID, null);
  assert.equal(c.state.history, null);
  assert.match(c.state.message, /不在当前实例页/);
});

test("refresh picks up a delayed observation, then keeps the selected generation and window after reload", async () => {
  let published = false;
  const calls = [];
  const c = createTunnelController({
    request: async (path) => {
      calls.push(path);
      const page = response(path);
      if (!published) page.items = [];
      if (path.includes("/instances") && calls.some((p) => p.includes("window=7d"))) {
        page.items[0].state.status = "closed";
        const next = {
          ...copy(instance),
          instance_id: "15",
          generation: "3",
          native_instance_id: "33333333-3333-4333-8333-333333333333",
        };
        page.items.unshift(next);
      }
      return page;
    },
  });
  await c.search({ client_key: first.client_key, native_instance_id: instance.native_instance_id });
  assert.equal(c.state.instanceID, null);
  published = true;
  await c.refresh(true);
  await c.setWindow("7d");
  await c.refresh(true);
  assert.equal(c.state.instanceID, instance.instance_id);
  assert.equal(c.state.history.generation, instance.generation);
  assert.equal(c.state.window, "7d");
  assert.equal(c.state.instances[1].state.status, "closed");
  assert.equal(c.state.instances[0].generation, "3");
  assert(calls.at(-1).includes("window=7d"));
});

test("a late refresh cannot overwrite a newer window, resurrect logout data or reset paginated events", async () => {
  let hold;
  const c = createTunnelController({
    request: async (path) => (hold && path.includes("/instances") ? hold.promise : response(path)),
  });
  await c.search({ client_key: first.client_key, native_instance_id: instance.native_instance_id });
  hold = deferred();
  const pending = c.refresh(true);
  await c.setWindow("6h");
  const latest = c.state.history;
  hold.resolve(copy(fixture.instances));
  await pending;
  assert.equal(c.state.history, latest);
  assert.equal(c.state.window, "6h");
  const events = c.state.events;
  events.items = Array(101).fill(events.items[0]);
  await c.refresh(true);
  assert.equal(c.state.events, events);
  events.items.length = 1;
  hold = deferred();
  const logout = c.refresh(true);
  c.clear();
  hold.resolve(copy(fixture.instances));
  await logout;
  assert.equal(c.state.history, null);
  assert.equal(c.state.events, null);
  assert.equal(c.state.instanceID, null);
});
