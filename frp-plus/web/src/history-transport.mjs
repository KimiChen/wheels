import {windows} from "./history-data.mjs";
import {getJSON} from "./transport.mjs";

export const HISTORY_REFRESH_SECONDS = 30;

// One request per visible node detail page; superseded responses cannot change its graph.
export function connectHistory({nodeID, onData, onState, fetcher = globalThis.fetch, timer = globalThis.setTimeout, cancel = globalThis.clearTimeout}) {
  let selected = "1h", active = false, generation = 0, pending = null, controller = null;
  function clean() { cancel(pending); pending = null; controller?.abort(); controller = null; }
  async function refresh() {
    if (!active) return;
    clean();
    const current = ++generation, own = new AbortController();
    controller = own;
    onState("loading");
    try {
      const data = await getJSON(`/api/public/v1/nodes/${encodeURIComponent(nodeID)}/history?window=${selected}`, own, {fetcher, timer, cancel});
      if (!active || current !== generation) return;
      onData(data); onState("ready");
    } catch {
      if (active && current === generation) onState("error");
    } finally {
      if (active && current === generation) { controller = null; pending = timer(refresh, HISTORY_REFRESH_SECONDS * 1000); }
    }
  }
  return {
    activate(next) {
      if (next === active) return;
      active = next;
      if (active) refresh(); else { generation++; clean(); }
    },
    select(window) { if (!Object.hasOwn(windows, window) || selected === window) return; selected = window; refresh(); },
    refresh,
    stop() { active = false; generation++; clean(); },
  };
}
