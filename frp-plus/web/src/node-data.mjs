import {UNKNOWN, value} from "./format.mjs";

// The place of a region for the machines that only forward ports for the lines
// and sign in to no frps, as RelayRegion in shared/config.go.
export const RELAY = "relay";
export const isRelay = node => node.region?.id === RELAY;
export function validNodeID(id) { return typeof id === "string" && /^[1-9][0-9]{0,18}$/.test(id) && BigInt(id) <= 9223372036854775807n; }
export function nodeURL(id) { return validNodeID(id) ? `/node/${id}` : null; }
export function sessionCounts(nodes) {
  const counts = {total: nodes.length, online: 0, offline: 0, waiting: 0};
  for (const node of nodes) counts[node.session]++;
  return counts;
}
export function nodeID(pathname) {
  const match = /^\/node\/([^/]+)\/?$/.exec(pathname);
  if (!match) return null;
  try { const id = decodeURIComponent(match[1]); return validNodeID(id) ? id : null; } catch { return null; }
}
export function hardwareValue(field) {
  const raw = value(field);
  return typeof raw === "string" && raw.trim() ? raw.trim() : UNKNOWN;
}
export function cpuCores(hardware) {
  const n = value(hardware?.cpu_cores);
  return Number.isInteger(n) && n > 0 && n <= 4294967295 ? n : null;
}
export function cardHardwareText(hardware) {
  const os = hardwareValue(hardware?.os)
    .replace(/\bGNU\/Linux\b/gi, "")
    .replace(/\([^)]*\)/g, "")
    .replace(/\s+/g, " ").trim()
    .replace(/^Alpine(?: Linux)?\s+v?(?=\d)/i, "Alpine ");
  const parts = [os, hardwareValue(hardware?.arch)].filter(item => item && item !== UNKNOWN);
  return parts.length ? parts.join(" · ") : "系统信息待上报";
}
export function cpuModel(hardware) {
  const name = hardwareValue(hardware?.cpu_name), cores = cpuCores(hardware);
  return name === UNKNOWN ? (cores === null ? UNKNOWN : `${cores} 个逻辑核心`) : `${name}${cores === null ? "" : ` × ${cores}`}`;
}
