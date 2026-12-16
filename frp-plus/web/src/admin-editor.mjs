// If delivery is uncertain, require a fresh read before another PATCH.
export async function saveNodeChanges({nodeID, settings, request}) {
  if (!settings) return null;
  try {
    const saved = await request(`/api/admin/v1/nodes/${nodeID}/settings`, {method: "PATCH", body: settings});
    if (!saved || !Number.isSafeInteger(saved.config_revision) || saved.config_revision <= settings.config_revision || typeof saved.name !== "string") {
      throw new Error("invalid_settings_save");
    }
    return saved;
  } catch (cause) {
    const needsReload = !cause.status || cause.status >= 500 || [404,409].includes(cause.status);
    const userMessage = needsReload ? "设置已变更或保存结果待确认，请重新读取。" : "未能保存节点设置，已保留输入内容。";
    throw Object.assign(new Error(userMessage, {cause}), {userMessage, needsReload, status: cause.status});
  }
}

// A successful settings response is authoritative even if the following read
// still returns the previous snapshot. Clear this cache once that read catches up.
export function retainAcknowledgedSettings(snapshot, acknowledged) {
  for (const node of snapshot.nodes) {
    const saved = acknowledged.get(node.id);
    if (!saved) continue;
    if (node.settings?.config_revision >= saved.config_revision) acknowledged.delete(node.id);
    else { node.settings = saved; node.name = saved.name; }
  }
  const present = new Set(snapshot.nodes.map(node => node.id));
  if (snapshot.credentials_state !== "degraded") for (const id of acknowledged.keys()) if (!present.has(id)) acknowledged.delete(id);
  return snapshot;
}
