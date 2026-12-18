import {value, quality} from "./format.mjs";
export function fieldText(field) { const v = value(field); return typeof v === "string" || typeof v === "number" ? String(v) : quality(field); }
export function errorText(error) {
  if (error?.name === "AbortError") return "请求已取消，请重试。";
  return ({400: "输入内容无效，请检查后重试。", 401: "管理会话已失效，请重新登录。", 403: "请求校验未通过，请重新登录后重试。", 404: "所选节点或功能不可用，请刷新。", 409: "配置已变更或存在冲突，请重新读取后再保存。", 413: "内容超过允许大小，请精简后重试。", 429: "请求过于频繁，请稍后重试。", 503: "服务暂不可用或配置写入失败，请稍后重试。"})[error?.status] ?? "请求失败，请检查连接后重试。";
}

// The CSRF token lives only in this instance; GitHub OAuth credentials stay on the server.
export function adminClient({fetcher = globalThis.fetch, onExpired = () => {}, timer = setTimeout, cancel = clearTimeout} = {}) {
  let csrf = null, epoch = 0;
  const active = new Set();
  function clear() { epoch++; csrf = null; for (const controller of active) controller.abort(); active.clear(); }
  async function perform(path, {method = "GET", body} = {}) {
    if (!path.startsWith("/api/admin/v1/")) throw new Error("invalid_admin_path");
    const write = method !== "GET", generation = epoch, controller = new AbortController();
    if (write && !csrf) throw Object.assign(new Error("unauthorized"), {status: 401});
    active.add(controller);
    const timeout = timer(() => controller.abort(), 10000);
    try {
      const headers = {Accept: "application/json"};
      if (body !== undefined) headers["Content-Type"] = "application/json";
      if (write) headers["X-CSRF-Token"] = csrf;
      const response = await fetcher(path, {method, headers, body: body === undefined ? undefined : JSON.stringify(body), credentials: "same-origin", cache: "no-store", signal: controller.signal, redirect: "error"});
      if (generation !== epoch || controller.signal.aborted) throw Object.assign(new Error("cancelled"), {name: "AbortError"});
      if (!response.ok) {
        if (response.status === 401 || response.status === 403) { clear(); onExpired(); throw Object.assign(new Error("request_failed"), {status: response.status}); }
        throw Object.assign(new Error("request_failed"), {status: response.status});
      }
      const data = response.status === 204 ? null : await response.json();
      if (generation !== epoch || controller.signal.aborted) throw Object.assign(new Error("cancelled"), {name: "AbortError"});
      return data;
    } catch (error) { controller.abort(); throw error; }
    finally { cancel(timeout); active.delete(controller); }
  }
  const request = (path, options) => perform(path, options);
  function acceptSession(data) { csrf = data.csrf_token; return data; }
  return {request, clear, session: async () => acceptSession(await request("/api/admin/v1/session")), logout: async () => { try { await request("/api/admin/v1/logout", {method: "POST"}); } finally { clear(); } }};
}
