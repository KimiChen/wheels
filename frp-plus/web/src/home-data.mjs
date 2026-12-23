import {select} from "./store.mjs";
import {expiryState} from "./node-settings.mjs";

export const statusFilters = ["all", "online", "offline", "waiting"];

// Only the public billing projection may contribute to this count or filter.
// Expired nodes are not described as expiring within the next seven days.
export function expiresSoon(node, now = Date.now()) {
  return expiryState(node?.billing?.expires_at_ms, now) === "due";
}

// A card highlights a public expiry date that has passed or is due within seven days.
export function expiryUrgent(node, now = Date.now()) {
  return ["expired", "due"].includes(expiryState(node?.billing?.expires_at_ms, now));
}

export function normalizeHomeFilters(value) {
  return {status: statusFilters.includes(value?.status) ? value.status : "all", expiring: value?.expiring === true};
}

export function filterHomeNodes(nodes, {region = "all", status = "all", expiring = false} = {}, now = Date.now()) {
  const filters = normalizeHomeFilters({status, expiring});
  return select(nodes, region).filter(node =>
    (filters.status === "all" || node.session === filters.status) && (!filters.expiring || expiresSoon(node, now)));
}
