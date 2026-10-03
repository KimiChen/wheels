import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {adminAddresses, adminAddressSearchText, adminAddressDetailRows, parseIPAddress, addressTimeText} from "../src/admin-addresses.mjs";
import {directoryRow} from "../src/admin-directory.mjs";
import {filterAdminNodes} from "../src/admin-overview.mjs";
import {filterHomeNodes, homeRowDetails} from "../src/home-data.mjs";

// Generic resolver addresses and documentation/private ranges are fixtures;
// these are unrelated to the deployment inventory.
const ok = value => ({quality: "ok", value});
const observed = (address, state = "fresh") => ({address, state, last_success_at: "2026-10-04T01:02:03Z", last_attempt_at: "2026-10-04T01:02:04Z", source: "https", error: ""});
const node = {id: "1", name: "地址测试", session: "online", facts: {ipv4: ok("10.0.0.5"), ipv6: ok("fd00::5")}, network: {state: "ready", ipv4: observed("8.8.8.8"), ipv6: observed("2606:4700:4700::1111"), connection: {address: "172.16.0.8", source: "direct", observed_at: "2026-10-04T01:00:00Z"}}};

test("fresh public egress is selected independently per family ahead of local addresses", () => {
  const data = adminAddresses(node), row = directoryRow(node);
  assert.equal(data.ipv4.address, "8.8.8.8"); assert.equal(data.ipv6.address, "2606:4700:4700::1111");
  assert.equal(data.ipv4.label, "公网出口"); assert.equal(data.ipv4.source, "egress");
  assert.equal(row.ipv4, "8.8.8.8 · 公网出口"); assert.equal(row.ipv6, "2606:4700:4700::1111 · 公网出口");
  const oneFamily = adminAddresses({...node, network: {...node.network, ipv6: {state: "unavailable", error: "timeout"}}});
  assert.equal(oneFamily.ipv4.source, "egress"); assert.equal(oneFamily.ipv6.address, "fd00::5"); assert.equal(oneFamily.ipv6.label, "本机内网");
});

test("public local precedes expired egress, while expired egress precedes private local", () => {
  const stale = {...node, network: {...node.network, ipv4: observed("8.8.8.8", "stale")}};
  const fallback = adminAddresses(stale).ipv4;
  assert.equal(fallback.address, "8.8.8.8"); assert.equal(fallback.state, "stale"); assert.match(fallback.label, /已过期/);
  const publicLocal = adminAddresses({...stale, facts: {ipv4: ok("9.9.9.9")}}).ipv4;
  assert.equal(publicLocal.address, "9.9.9.9"); assert.equal(publicLocal.source, "local"); assert.equal(publicLocal.label, "本机公网");
});

test("offline or expired report cannot make a family fresh, even if its payload still says fresh", () => {
  const data = adminAddresses({...node, session: "offline", network: {...node.network, state: "stale"}});
  assert.equal(data.ipv4.state, "stale"); assert.equal(data.ipv6.state, "stale");
  assert.equal(data.observations.ipv4.state, "stale"); assert.match(directoryRow({...node, network: {...node.network, state: "stale"}}).ipv4, /已过期/);
  // Timestamp ageing is authoritative in the backend, independent of metrics.
  assert.equal(adminAddresses({...node, metrics_at: "2099-01-01T00:00:00Z", network: {...node.network, ipv4: observed("8.8.8.8", "stale")}}).ipv4.state, "stale");
});

test("legacy, unsupported, unavailable and disabled sources keep explicitly labelled local fallback", () => {
  for (const network of [undefined, null, {state: "unsupported"}, {state: "unavailable", ipv4: observed("8.8.8.8")}, {state: "ready", ipv4: {...observed("8.8.8.8"), state: "disabled"}}, {state: "ready", ipv4: {...observed("8.8.8.8"), state: "warming_up"}}]) {
    const value = adminAddresses({...node, network}).ipv4;
    assert.equal(value.address, "10.0.0.5"); assert.equal(value.label, "本机内网"); assert.equal(value.source, "local");
    assert.equal(adminAddressSearchText({...node, network}).includes("8.8.8.8"), false);
  }
  assert.match(JSON.stringify(adminAddressDetailRows({...node, network: null})), /Agent 不支持公网地址上报/);
  assert.equal(adminAddresses(null).ipv4.address, null);
  assert.equal(directoryRow({id: "2", name: "等待"}).ipv4, "—");
});

test("local classifier rejects private, CGNAT, special and reserved blocks as public", () => {
  for (const address of ["10.0.0.1", "172.16.0.1", "172.31.255.255", "192.168.0.1", "100.64.0.1", "100.127.255.255", "fd00::1", "fc00::1"]) assert.equal(parseIPAddress(address)?.kind, "private", address);
  for (const address of ["0.1.2.3", "127.0.0.1", "169.254.1.1", "192.0.0.9", "192.0.2.1", "192.88.99.1", "198.18.1.1", "198.19.1.1", "198.51.100.1", "203.0.113.1", "224.0.0.1", "255.255.255.255", "::", "::1", "fe80::1", "ff02::1", "2001:db8::1", "2001::1", "2001:2::1", "2001:10::1", "2001:1f::1", "2001:20::1", "2001:2f::1", "2002::1", "3fff::1", "3fff:fff:ffff::1"]) assert.equal(parseIPAddress(address)?.kind, "special", address);
  for (const address of ["8.8.8.8", "9.9.9.9", "100.63.255.255", "100.128.0.1", "172.15.255.255", "172.32.0.1", "198.20.0.1", "2606:4700:4700::1111", "2001:3::1", "2001:30::1", "3ffe::1", "3fff:1000::1"]) assert.equal(parseIPAddress(address)?.kind, "public", address);
});

test("IP parsing rejects malformed values, ports, zones and wrong family egress", () => {
  for (const address of [null, 0, "", "256.0.0.1", "08.8.8.8", "8.8.8", "8.8.8.8:443", "[::1]", "fe80::1%eth0", "1::2::3", "1:2:3:4:5:6:7", "1:2:3:4:5:6:7:8:9", "1:2:3:4:5:6:7:8::", "https://8.8.8.8/", "<script>8.8.8.8</script>"]) assert.equal(parseIPAddress(address), null, String(address));
  for (const ipv4 of [observed("10.0.0.1"), observed("2606:4700:4700::1111"), observed("08.8.8.8"), observed("arbitrary downstream error")]) assert.equal(adminAddresses({...node, network: {...node.network, ipv4}}).ipv4.address, "10.0.0.5");
  assert.equal(adminAddresses({...node, network: {...node.network, ipv6: observed("::ffff:8.8.8.8")}}).ipv6.address, "fd00::5");
});

test("local IPv4-mapped IPv6 normalizes into the IPv4 display and search", () => {
  const mapped = {...node, network: undefined, facts: {ipv6: ok("::ffff:192.168.1.7")}};
  assert.equal(adminAddresses(mapped).ipv4.address, "192.168.1.7"); assert.equal(adminAddresses(mapped).ipv4.label, "本机内网");
  assert.equal(adminAddresses(mapped).ipv6.address, null); assert.equal(adminAddressSearchText(mapped), "192.168.1.7");
  assert.deepEqual(parseIPAddress("0:0:0:0:0:ffff:0808:0808"), {address: "8.8.8.8", family: "ipv4", kind: "public"});
});

test("detail uses the same selection and keeps local, query times and connection source separate", () => {
  const rows = new Map(adminAddressDetailRows(node));
  assert.equal(rows.get("显示 IPv4"), directoryRow(node).ipv4);
  assert.equal(rows.get("本机 IPv4"), "10.0.0.5 · 内网");
  assert.equal(rows.get("公网出口 IPv4"), "8.8.8.8 · 新鲜");
  assert.notEqual(rows.get("IPv4 最近成功"), "—"); assert.notEqual(rows.get("IPv4 最近尝试"), "—");
  assert.equal(rows.get("IPv4 查询方式 / 原因"), "HTTPS 查询 / —");
  assert.equal(rows.get("连接来源地址"), "172.16.0.8"); assert.equal(rows.get("连接来源方式"), "直接连接对端");
  const proxy = adminAddresses({...node, network: {...node.network, connection: {address: "203.0.113.7", source: "trusted_proxy", observed_at: "2026-10-04T01:00:00Z"}}});
  assert.equal(proxy.connection.source, "trusted_proxy"); assert.equal(proxy.ipv4.address, "8.8.8.8");
});

test("bounded reason labels and typed metadata do not expose arbitrary source or error strings", () => {
  const unexpected = {...node, network: {...node.network, ipv4: {...observed("8.8.8.8", "stale"), source: "https://private.invalid/token", error: "private raw failure", last_success_at: "1", last_attempt_at: null}, connection: {address: "http://private.invalid/token", source: "untrusted", observed_at: "1"}}};
  const text = JSON.stringify(adminAddressDetailRows(unexpected));
  assert.equal(text.includes("private"), false); assert.match(text, /查询原因未知/); assert.equal(adminAddresses(unexpected).connection.address, null);
  for (const value of [null, undefined, 1, "1", "not-a-time"]) assert.equal(addressTimeText(value), "—");
  const timeout = new Map(adminAddressDetailRows({...node, network: {...node.network, ipv4: {state: "unavailable", error: "timeout"}}}));
  assert.equal(timeout.get("IPv4 查询方式 / 原因"), "未记录 / 查询超时");
});

test("directory searches valid shown and detail addresses with the same helper and group filters", () => {
  const snapshot = {nodes: [node], groups: [{id: "1", name: "测试组", node_ids: ["1"]}]};
  for (const query of ["8.8.8.8", "10.0.0.5", "FD00::5", "2606:4700:4700::1111", "172.16.0.8"]) assert.deepEqual(filterAdminNodes(snapshot, {query, group: "1"}).map(item => item.id), ["1"], query);
  assert.deepEqual(filterAdminNodes(snapshot, {query: "8.8.8.8", group: "missing"}), []);
  const altered = {...node, facts: {...node.facts, ipv4: {quality: "unavailable", value: "192.168.99.99"}}, network: {...node.network, ipv4: {state: "disabled", address: "9.9.9.9"}}};
  const search = adminAddressSearchText(altered);
  assert.equal(search.includes("192.168.99.99"), false); assert.equal(search.includes("9.9.9.9"), false);
});

test("public views neither import private address helpers nor search contaminated admin fields", async () => {
  const contaminated = {...node, billing: null};
  for (const query of ["8.8.8.8", "10.0.0.5", "172.16.0.8"]) assert.deepEqual(filterHomeNodes([contaminated], {query}), []);
  assert.equal(JSON.stringify(homeRowDetails(contaminated)).includes("8.8.8.8"), false);
  for (const file of ["app.mjs", "node.mjs", "node-data.mjs", "home-data.mjs", "store.mjs"]) {
    const source = await readFile(new URL(`../src/${file}`, import.meta.url), "utf8");
    assert.equal(source.includes("admin-addresses.mjs"), false, file);
  }
  const source = await readFile(new URL("../src/admin-addresses.mjs", import.meta.url), "utf8");
  assert.equal(/setInterval|setTimeout/.test(source), false);
});
