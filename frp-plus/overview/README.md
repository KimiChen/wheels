# Overview：多主控汇总面板

`frp-plus-overview` 把多个地域主控（`frp-plus-server`）的公开数据合并成一个只读页面。
页面、脚本和样式复用主控公开网页。总览仅接收地域允许公开的节点与字段。

```mermaid
flowchart LR
    S1[香港主控] -->|/api/public/v1/nodes| O[frp-plus-overview]
    S2[东京主控] -->|/api/public/v1/nodes| O
    S3[其余地域主控] -->|/api/public/v1/nodes| O
    O -->|同源 API / SSE / 网页| B[浏览器]
    B -.->|节点历史| O -.->|按 ID 转发| S2
```

各地域保持自治：设备、凭据、FRP 登记表与隧道历史仍在各自主控维护，本程序不保存
任何业务数据，没有数据库，也不接入 Agent。停止本程序只影响汇总页面。

## 配置

单个 JSON 文件，字段沿用原生配置的 camelCase；未知字段、重复文档和越界值在启动前报错。
本程序是同一 Go module 内的独立程序，复用公开数据类型和内嵌网页，不链接 FRP 的配置加载器，
因此不支持 TOML/YAML 和环境变量模板。

```json
{
  "bindAddr": "127.0.0.1",
  "bindPort": 7402,
  "pushIntervalSeconds": 5,
  "staleAfterSeconds": 20,
  "regions": [
    {
      "id": 1,
      "name": "香港",
      "endpoint": "https://hk.example.invalid",
      "adminURL": "https://hk.example.invalid/admin/"
    },
    {
      "id": 2,
      "name": "东京",
      "endpoint": "https://tyo.example.invalid",
      "adminURL": "https://tyo.example.invalid/admin/"
    },
    {
      "id": 3,
      "name": "西雅图",
      "endpoint": "https://sea.example.invalid",
      "adminURL": "https://sea.example.invalid/admin/"
    },
    {
      "id": 4,
      "name": "新加坡",
      "endpoint": "https://sin.example.invalid",
      "adminURL": "https://sin.example.invalid/admin/"
    },
    {
      "id": 5,
      "name": "法兰克福",
      "endpoint": "https://fra.example.invalid",
      "adminURL": "https://fra.example.invalid/admin/"
    },
    {
      "id": 6,
      "name": "广州",
      "endpoint": "https://gz.example.invalid",
      "adminURL": "https://gz.example.invalid/admin/"
    }
  ]
}
```

以上域名为文档占位值。

| 字段 | 默认值 | 说明 |
|---|---|---|
| `bindAddr` / `bindPort` | `127.0.0.1` / `7402` | 监听地址须为 IP。非回环地址必须同时配置 `certFile`、`keyFile` |
| `certFile` / `keyFile` | 空 | 内置 TLS；两项一起配置。放在 HTTPS 反代后面时留空 |
| `pushIntervalSeconds` | 5 | 向每个主控拉取公开快照和向浏览器推送合并快照共用的周期，1–8 秒。`/api/public/v1/nodes` 与 `/api/overview/v1/regions` 的内容也按它更新，页面上显示的刷新秒数就是它 |
| `staleAfterSeconds` | 20 | 某主控超过该时间没有新快照即视为失联，5–300 秒，至少为推送周期的两倍。默认值能容忍一次拉取失败 |
| `regions` | 无 | 1–64 个地域主控 |
| `regions[].id` | 无 | 1–999，不可重复。它是节点 ID 的前缀和地域筛选 ID，**确定后不要改给其他地域** |
| `regions[].name` | 无 | 页面上的地域名，去除首尾空白后 1–128 字节、唯一、不含控制字符 |
| `regions[].endpoint` | 无 | 主控公开入口的根地址，不带路径、凭据、查询或片段，不可重复 |
| `regions[].caFile` | 空 | 主控使用私有 CA 时填写；填写后只信任该 CA，系统根证书不再参与校验 |
| `regions[].adminURL` | 空 | 该主控管理页的地址，只用于 `/admin/` 页面上的链接 |

`endpoint` 与 `adminURL` 必须是 HTTPS；只有字面量回环地址（如 `http://127.0.0.1:17401`，
用于同机主控或本地测试）允许明文 HTTP。访问主控时不使用环境代理、不跟随重定向。

推送周期上限为 8 秒，是因为浏览器 10 秒收不到快照就判定断线并重连。

```sh
frp-plus-overview verify -c /opt/frp-plus/overview.json
frp-plus-overview -c /opt/frp-plus/overview.json
```

`verify` 只校验配置并在 stdout 输出 `{"ok":true,"regions":N}`。运行时在 stdout 输出一行
监听地址 JSON，地域状态变化写入 stderr。配置修改后重启生效，收到 TERM/INT 后退出。
监听意外停止时进程以状态码 1 退出，由进程管理器拉起，不会留下一个不再应答的进程。

## 合并规则

本程序按 `pushIntervalSeconds`（默认 5 秒）向每个主控请求一次 `/api/public/v1/nodes`，请求失败后间隔逐次加倍，最长 30 秒。拉取和推送共用一个周期：拉得比推得勤，多拉的快照没有人看到。合并快照里的 `refresh_seconds` 就是这个周期，页面按它显示刷新秒数。
每份快照先校验并按 [公开结构](../shared/public.go) 投影，再补充地域与全局 ID。未知字段会被丢弃。新增公开字段时需要同步升级总览。配置可从[发布模板](../packaging/overview.example.json)开始。

- **节点 ID**：各主控的节点 ID 都从 1 开始，而浏览器要求 ID 是不重复的纯数字。
  全局 ID = `地域 id × 1,000,000,000 + 主控内 ID`，例如地域 3 的节点 42 为 `3000000042`，
  详情地址是 `/node/3000000042`。主控内 ID 达到 10 亿的快照会被拒绝。
- 每个节点只带一个 `groups` 条目，如 `[{"id":"1","name":"香港"}]`，供地域筛选使用。地域主控没有本地分组。
- **顺序**：按地域 `id` 升序，地域内保持主控给出的顺序。
- **`generated_at`**：使用本程序的时钟。

不同地域里同名的节点是两个独立节点，不做合并。

浏览器只要遇到一个不合规的节点就会丢弃整份快照，所以校验在这里完成：任何一个节点的
`id`、`name`、`session`、`freshness` 不合规，或节点数超过 4,096、单份快照超过 16 MiB，
该主控的这份快照整体作废，继续使用它上一份有效快照。

## 主控失联

公开页面的节点状态只有在线、离线、等待，没有“数据来源失联”。主控失联不等于设备离线，
所以超过 `staleAfterSeconds` 没有新快照时：

- 保留该主控最后一份有效快照，节点的 `session` 不变；
- 原本 `fresh` 的节点改为 `stale`，页面按数据过期显示；
- 地域名改为“香港（主控失联）”，一眼可见问题在主控而不在设备。

主控恢复后自动还原。从未连通过的地域没有节点可显示，只能在下面的状态接口和 `/admin/`
页面看到。本程序重启后不保留旧快照。

## 接口

| 路径 | 行为 |
|---|---|
| `GET /api/public/v1/nodes` | 合并后的 `{nodes, generated_at}`，格式与主控相同 |
| `GET /events/public` | 连接后立即、此后每个推送周期发送一次 `event: snapshot`；最多 128 个并发 |
| `GET /api/public/v1/nodes/{id}/history?window=` | 按全局 ID 找到所属主控并转发，返回中的 `node_id` 换回全局 ID；最多 16 个并发，8 秒预算 |
| `GET /api/overview/v1/regions` | 各地域的数据状态，供外部监控和告警使用 |
| `GET /admin/` | 地域主控列表：状态、节点数、最近快照时间和管理页链接 |
| 其余网页与静态资源 | 主控内嵌公开网页的原样输出 |

历史接口在查询前后核对节点是否还在地域最新公开列表中。未公开、未配置的地域或形状不对的 ID 返回 404；主控不认识该节点时透传 404，主控繁忙
透传 503，主控前的反向代理对本服务限流（429）时同样返回 503，主控不可达或返回内容对不上请求的节点时为 502，超时为 504。`/api/admin/`
一律 404，管理功能只在各主控上。

`/api/overview/v1/regions` 返回：

```json
{
  "regions": [
    {"id": 1, "name": "香港", "state": "live", "nodes": 4, "source_generated_at": "2026-01-02T03:04:05.100Z", "last_snapshot_at": "2026-01-02T03:04:05.678Z", "error": null},
    {"id": 3, "name": "美国", "state": "stale", "nodes": 4, "source_generated_at": "2026-01-02T03:01:00.000Z", "last_snapshot_at": "2026-01-02T03:01:00.123Z", "error": "timeout"}
  ],
  "generated_at": "2026-01-02T03:04:06.000Z"
}
```

`source_generated_at` 是主控生成时间，`last_snapshot_at` 是本机接收最后一份新快照的时间。同一地域重复或倒退的生成时间不会重置超时计时，也不会覆盖更新的节点可见性。源时间超前本机一分钟以上的快照被拒绝。各机应同步时钟，若源时间回拨则需等时间追上或修复源时钟。

`state` 为 `connecting`（尚未收到有效快照）、`live` 或 `stale`。`error` 是最近一次请求失败的
固定原因码，下一次请求成功后清空：`connect_failed`、`bad_response`、`invalid_snapshot`、
`too_large`、`timeout`、`closed`。主控有应答但快照超过 `staleAfterSeconds` 没有更新时也记为
`timeout`。原始错误文本可能含地址，不对外输出，也不写日志。

## 部署边界

- **主控侧**：只有设为公开的节点才出现在公开接口里，也就对所有人可见。需要限制时，在各
  主控的 nginx 上把 `/api/public/` 和 `/events/public` 限定为只放行本程序所在机器的 IP。
  本程序的轮询和所有访客的历史查询都从本机 IP 发往主控的 `/api/public/`，共用主控
  nginx 对单一来源的限额；轮询本身每个推送周期 1 次。
- **本程序侧**：页面没有登录。默认只监听回环，对外提供时在前面放 HTTPS 反代，并按需要
  加来源白名单或统一登录。SSE 路径需关闭代理缓冲，见[汇总反代模板](../packaging/nginx-overview.conf.example)。
- **数据量**：每次拉取和每次推送都是全量节点，一个公开节点约 1.5 KB。主控和汇总两份反代模板
  都对公开数据开启了 gzip。按 6 个主控、每个 10 个公开节点、周期 5 秒估算：拉取主控每月合计
  约 12 GB（不压缩约 50 GB）；总览页每开着一个页面每小时约 9 MB（不压缩约 67 MB）。
  流量与公开节点数成正比，与周期成反比。
- **内容范围**：只有公开字段，不含 IP、主机名、Proxy 明细和隧道事件；这些在所属主控的
  管理页查看。
- 本程序不发告警。可由外部监控轮询 `/api/overview/v1/regions`，对 `stale` 与长时间
  `connecting` 的地域报警。

## 构建与测试

目录由 Overlay 映射到固定 FRP 源码的 `extension/frpmonitor/overview`，随
`scripts/frp.py build` 产出第三个二进制 `frp-plus-overview`，`package` 把它单独打成一个发布包。
它依赖标准库以及 `extension/frpmonitor/web` 和 `extension/frpmonitor/shared`，不引入新的第三方依赖。

`scripts/frp.py test` 会运行本目录的 Go 测试。测试用本地 HTTP 服务模拟主控，覆盖配置
校验、ID 映射、快照字段裁剪与重放保护、多地域合并、主控失联与恢复、无效快照保留旧值、
从未连通的地域、事件流、历史转发及页面路由；不联网。页面读取的字段见
[web/src/store.mjs](../web/src/store.mjs) 与
[web/src/history-data.mjs](../web/src/history-data.mjs)，页面开始读取新的公开字段时需要
同步核对本目录的 `transform` 和 [公开结构](../shared/public.go)。
