export const tunnelWindows = {
  "1h": "最近 1 小时",
  "6h": "最近 6 小时",
  "24h": "最近 24 小时",
  "7d": "最近 7 天",
};
export const storageLabels = {
  ready: "可用",
  disabled: "未启用",
  degraded: "降级",
  capacity_limited: "容量受限",
};
export const qualityLabels = { ok: "有效", partial: "部分覆盖", unknown: "未知", unsupported: "不支持观察" };
export const stateLabels = {
  starting: "启动中",
  registered: "已登记",
  running: "运行中",
  error: "异常",
  closed: "已关闭",
  unknown: "未知",
};
export const eventLabels = {
  created: "创建实例",
  registered: "代理登记",
  state_changed: "状态变化",
  closed: "实例关闭",
  settled: "关闭后计数结清",
  counter_invalid: "计数异常",
  collector_gap: "采集缺口",
  event_gap: "事件缺口",
  source_overflow: "源事件溢出",
  source_truncated: "源列表截断",
  source_unavailable: "源暂不可用",
};
export const accountingLabels = {
  stream_io: "持续统计转发流量",
  connection_close: "连接关闭时记账",
  datagram: "按数据报记账",
  not_observed: "未观察字节量",
};
export const scopeLabels = {
  forwarded_stream: "转发流字节",
  datagram_payload: "数据报载荷",
  not_observed: "无统一可观察口径",
};
// Paged reads are merged on the client, so a row is kept once per id.
const merge = (items, more, key) => {
  const seen = new Set(items.map((item) => item[key]));
  return [...items, ...more.filter((item) => !seen.has(item[key]))];
};
// The shared plot's samples field is only its draw/no-draw gate. Byte sample
// counts cannot hide a valid connection mean (for example SUDP). The actual
// sample/coverage numbers remain unchanged in the response and detail table.
export function tunnelChartRows(history, series) {
  return history.points.map((p) => ({
    ...p,
    at: new Date(p.at_ms).toISOString(),
    samples: series.some((s) => s.read(p) !== null) ? 1 : 0,
  }));
}

export function createTunnelController({ request, onChange = () => {} }) {
  let epoch = 0,
    selection = 0,
    historyEpoch = 0;
  const initial = () => ({
    filters: {},
    list: null,
    pages: [],
    pageIndex: 0,
    loaded: false,
    pending: false,
    detailPending: false,
    historyPending: false,
    message: "",
    selected: null,
    instances: [],
    instanceCursor: "",
    instanceID: null,
    events: null,
    history: null,
    window: "1h",
  });
  const state = initial();
  let revision = 0;
  const notify = () => {
    revision++;
    onChange();
  };
  const fail = (e) =>
    e?.status === 404 ? "所选历史已不可用，请重新查询。" : "隧道历史请求失败，请重新查询。";
  const path = () => `/api/admin/v1/tunnels/${state.selected.tunnel_id}`;
  const controller = {
    state,
    clear() {
      epoch++;
      selection++;
      historyEpoch++;
      Object.assign(state, initial());
      notify();
    },
    async search(filters = {}) {
      controller.clear();
      // An unset filter must not reach the query string as the text "undefined".
      state.filters = Object.fromEntries(Object.entries(filters).filter(([, value]) => value));
      state.pending = true;
      notify();
      const current = epoch;
      try {
        const data = await request(
          `/api/admin/v1/tunnels?${new URLSearchParams({ ...state.filters, limit: "50" })}`,
        );
        if (current !== epoch) return;
        state.pages = [data];
        state.list = data;
        state.loaded = true;
        if (state.filters.native_instance_id && data.items.length === 1)
          await controller.select(data.items[0].tunnel_id);
      } catch (e) {
        if (current === epoch) state.message = fail(e);
      } finally {
        if (current === epoch) {
          state.pending = false;
          notify();
        }
      }
    },
    // Replace a complete set in one render. Never let a background read undo
    // a newer selection, user pagination or session cleanup.
    async refresh(background = false) {
      if (state.pending || state.detailPending || state.historyPending) return;
      const instance = state.instances.find((i) => i.instance_id === state.instanceID);
      if (background && (state.pageIndex || state.instances.length > 100 || state.events?.items.length > 100))
        return;
      const current = ++revision;
      try {
        if (!instance) {
          if (state.selected) return controller.select(state.selected.tunnel_id);
          const q = new URLSearchParams({ ...state.filters, limit: "50" });
          const page = await request(`/api/admin/v1/tunnels?${q}`);
          if (current !== revision) return;
          state.list = page;
          state.pages = [page];
          state.pageIndex = 0;
          state.loaded = true;
          state.message = "";
          if (state.filters.native_instance_id && page.items.length === 1)
            return controller.select(page.items[0].tunnel_id);
        } else {
          const id = instance.instance_id;
          const [page, events, history] = await Promise.all([
            request(`${path()}/instances?limit=100`),
            request(`${path()}/events?instance_id=${id}&limit=100`),
            request(`${path()}/history?instance_id=${id}&window=${state.window}`),
          ]);
          if (current !== revision) return;
          const changes = { events, history, message: "" };
          if (page.items.some((i) => i.instance_id === id && i.generation === instance.generation)) {
            changes.instances = page.items;
            changes.instanceCursor = page.next_cursor;
          }
          Object.assign(state, changes);
        }
      } catch (e) {
        if (current !== revision) return;
        state.message = e?.status === 404 ? fail(e) : "刷新未完成，保留上次读取的代理记录。";
      }
      notify();
    },
    async next() {
      if (state.pending || !state.list?.next_cursor) return;
      selection++;
      historyEpoch++;
      Object.assign(state, {
        selected: null,
        instances: [],
        instanceID: null,
        events: null,
        history: null,
        detailPending: false,
        historyPending: false,
      });
      if (state.pages[state.pageIndex + 1]) {
        state.list = state.pages[++state.pageIndex];
        notify();
        return;
      }
      const current = epoch;
      state.pending = true;
      notify();
      try {
        const data = await request(
          `/api/admin/v1/tunnels?${new URLSearchParams({ ...state.filters, limit: "50", cursor: state.list.next_cursor })}`,
        );
        if (current !== epoch) return;
        state.pages.push(data);
        if (state.pages.length > 10) state.pages.shift();
        state.pageIndex = state.pages.length - 1;
        state.list = data;
      } catch (e) {
        if (current === epoch) state.message = fail(e);
      } finally {
        if (current === epoch) {
          state.pending = false;
          notify();
        }
      }
    },
    previous() {
      if (state.pending || state.pageIndex === 0) return;
      selection++;
      historyEpoch++;
      Object.assign(state, {
        selected: null,
        instances: [],
        instanceID: null,
        events: null,
        history: null,
        detailPending: false,
        historyPending: false,
      });
      state.list = state.pages[--state.pageIndex];
      notify();
    },
    async select(tunnelID) {
      const selected = state.list?.items.find((t) => t.tunnel_id === tunnelID);
      if (!selected) return;
      const current = ++selection;
      historyEpoch++;
      Object.assign(state, {
        selected,
        instances: [],
        instanceCursor: "",
        instanceID: null,
        events: null,
        history: null,
        detailPending: true,
        historyPending: false,
        message: "",
      });
      notify();
      try {
        const data = await request(`${path()}/instances?limit=100`);
        if (current !== selection) return;
        state.instances = data.items;
        state.instanceCursor = data.next_cursor;
        state.detailPending = false;
        const wanted = state.filters.native_instance_id;
        const instance = wanted ? data.items.find((i) => i.native_instance_id === wanted) : data.items[0];
        if (instance) await controller.selectInstance(instance.instance_id);
        else if (wanted) state.message = "该次登记不在当前实例页内，请选择对应的历史实例。";
      } catch (e) {
        if (current === selection) state.message = fail(e);
      } finally {
        if (current === selection) {
          state.detailPending = false;
          notify();
        }
      }
    },
    async moreInstances() {
      if (state.detailPending || !state.instanceCursor) return;
      const current = selection;
      state.detailPending = true;
      notify();
      try {
        const data = await request(
          `${path()}/instances?${new URLSearchParams({ limit: "100", cursor: state.instanceCursor })}`,
        );
        if (current !== selection) return;
        const combined = merge(state.instances, data.items, "instance_id");
        if (combined.length > 512) {
          state.message = "实例列表达到本页上限，请缩小对象范围后查询。";
          state.instanceCursor = "";
        } else {
          state.instances = combined;
          state.instanceCursor = data.next_cursor;
        }
      } catch (e) {
        if (current === selection) state.message = fail(e);
      } finally {
        if (current === selection) {
          state.detailPending = false;
          notify();
        }
      }
    },
    async selectInstance(instanceID) {
      if (!state.instances.some((i) => i.instance_id === instanceID)) return;
      const current = ++selection;
      historyEpoch++;
      Object.assign(state, {
        instanceID,
        events: null,
        history: null,
        detailPending: true,
        historyPending: false,
        message: "",
      });
      notify();
      await Promise.all([
        controller.loadHistory(),
        (async () => {
          try {
            const data = await request(
              `${path()}/events?${new URLSearchParams({ instance_id: instanceID, limit: "100" })}`,
            );
            if (current === selection) state.events = data;
          } catch (e) {
            if (current === selection) state.message = fail(e);
          }
        })(),
      ]);
      if (current === selection) {
        state.detailPending = false;
        notify();
      }
    },
    async loadHistory() {
      const instance = state.instances.find((i) => i.instance_id === state.instanceID);
      if (!instance) return;
      const current = ++historyEpoch,
        selected = selection;
      state.historyPending = true;
      state.history = null;
      notify();
      try {
        const data = await request(
          `${path()}/history?${new URLSearchParams({ instance_id: instance.instance_id, window: state.window })}`,
        );
        if (current === historyEpoch && selected === selection) state.history = data;
      } catch (e) {
        if (current === historyEpoch && selected === selection) state.message = fail(e);
      } finally {
        if (current === historyEpoch && selected === selection) {
          state.historyPending = false;
          notify();
        }
      }
    },
    async setWindow(window) {
      if (!Object.hasOwn(tunnelWindows, window)) return;
      state.window = window;
      await controller.loadHistory();
    },
    async moreEvents() {
      if (state.detailPending || !state.events?.next_cursor) return;
      const current = selection,
        instanceID = state.instanceID;
      state.detailPending = true;
      notify();
      try {
        const data = await request(
          `${path()}/events?${new URLSearchParams({ instance_id: instanceID, limit: "100", cursor: state.events.next_cursor })}`,
        );
        if (current !== selection) return;
        const items = merge(state.events.items, data.items, "event_id");
        if (items.length > 1000) {
          state.message = "事件列表已达 1000 条，请重新选择实例查询。";
          state.events.next_cursor = "";
        } else state.events = { ...data, items };
      } catch (e) {
        if (current === selection) state.message = fail(e);
      } finally {
        if (current === selection) {
          state.detailPending = false;
          notify();
        }
      }
    },
  };
  return controller;
}
