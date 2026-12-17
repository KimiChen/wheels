# shared：schema v1 契约

本目录实现独立监控通道的方法帧、字段类型、验证和浏览器整数转换；使用标准库，
在 Overlay 中映射为 `github.com/fatedier/frp/extension/frpmonitor/shared`，共享
固定上游 Go module，不单独创建 `go.mod`。

运行时由 agent/service、agent/probe、monitor、monitor/control 和 monitor/store 分别负责
握手凭据、连接归属、重连、采样、探测、SQLite 当前业务与可选 TSDB 历史。验证器不做 DNS、
网络请求或节点身份绑定，也不负责限速和探测目标授权。

## 启动配置与存储身份

`MonitorConfig` 对应 frps 的 `[monitor]`，启用后必须设置 SQLite `databaseFile`。
节点主键是 SQLite 自增整数，API 中使用十进制字符串；它与 JSON-RPC 的请求 id
是不同概念。认证只认数据库中当前节点令牌摘要。
节点费用、套餐、今日统计及计数器基线保存到同一节点行，探测文档保存到 settings 单行。
实时 Facts/Metrics 与在线状态不进入业务表。

`historyDataPath` 默认空，即关闭；填入目录即启用。保留期 `retentionDays`
默认 7 天，范围 1–365。历史后端内嵌主控进程，使用 VictoriaMetrics 保存曲线，
不参与 SQLite 精确流量记账。今日日期按主控系统时区划分，套餐有独立重置时区。
时间戳均使用 UTC 毫秒或 API 规定的 RFC3339 格式。

管理员只通过 github.com OAuth 登录。`githubClientID`、`githubClientSecretFile`、
`githubCallbackURL`、`githubAdminIDs` 必须成组配置。允许列表最多 32 个互异的正整数，用户名只用于显示。
密钥由外部 0600 文件提供，不写入业务表。未配置时不开放管理功能；部分配置或非法
callback 会被配置校验拒绝。callback 路径固定为 `/api/admin/v1/auth/github/callback`，
要求 HTTPS，字面量 loopback 的 HTTP 仅用于本机开发。具体 API 见
[monitor/README.md](../monitor/README.md)。

## 帧与会话

独立 WSS 路径 `/agent/v1/ws`，节点凭据通过 Authorization 握手交付，禁止写入正文。
一条连接就是一个会话，节点身份来自令牌，所以帧里没有会话标识、序号和节点编号。
同一节点建立新连接后，主控关闭旧连接，只接受当前连接上的帧。

`DecodeFrame` 解码下表中的 JSON-RPC 2.0 方法帧，并调用对应的 `Validate`。

| 方法 | 方向 | params | 行为 |
|---|---|---|---|
| `hello` | agent → monitor | `Hello` | 每条连接的第一帧：`schema`、是否执行探测 `probe`、Facts，可带 FRP 摘要 |
| `report` | agent → monitor | `Report` | Facts、Metrics、FRP 摘要，三者都可省略 |
| `network.addresses` | agent → monitor | `NetworkSnapshot` | 公网出口观察，见下文 |
| `ping.tasks` | monitor → agent | `PingTasks` | 完整任务列表和它的版本；空列表表示清空 |
| `ping.result` | agent → monitor | `PingResult` | 标明任务列表版本和 task_id |

`hello` 带字符串请求 `id`，主控在成功响应里原样返回，并给出采样周期：

```json
{"jsonrpc":"2.0","id":"hello","result":{"report_interval":1}}
```

`report_interval` 来自主控的 `reportIntervalSeconds`（1–3600 秒）。Agent 握手前按 1 秒采样，
握手后改用这个周期，所以 Agent 一侧没有采样周期配置。`schema` 不是 1、首帧不是 `hello`
或帧无法通过校验时，主控以策略违规关闭连接，Agent 按退避重连。

Agent 和主控由同一次构建产出，协议不做能力协商。Agent 是否执行探测由 `hello.probe`
说明，主控只向 `probe` 为 true 的连接下发任务。帧里没有采集时间：在线、新鲜度和累计
日期都以主控的接收时间为准，差分 CPU 和网速使用采集器本地的单调时间。

## 字段、单位和质量

Facts 和 Metrics 的每个字段都是 `Field[T]`：

```json
{"value":null,"quality":"warming_up"}
```

`ok` 必须有非 null 值；其他质量必须为 null。真实 0 必须用 `{"value":0,"quality":"ok"}`，
不可代替读取失败。

| quality | 含义 |
|---|---|
| `ok` | 有效读数 |
| `warming_up` | 尚无可用差分基线，或计数器刚回退 |
| `unavailable` | 本次读取缺失或失败 |
| `unsupported` | 当前平台或范围不支持 |

每次完整 Facts/Metrics 对象都包含全部规定字段；局部读取失败用质量表示，
不通过遗漏字段或沿用旧值伪装成新读数。

| 对象 | 字段 | Go 值与单位 |
|---|---|---|
| Facts | `hostname, os, kernel, arch, virt, cpu_name, agent_version` | UTF-8 文本；有效文本非空，virt 无虚拟化可用 `none` |
| Facts | `cpu_cores` | uint32，逻辑处理器数，有效值≥1 |
| Facts | `ipv4, ipv6` | 对应地址族的单个本机地址；没有地址用 unavailable，不写空串 |
| Metrics | `cpu` | float64，整机百分比，0–100；无差分基线为 warming_up |
| Metrics | `load` | 恰好三个有限非负 float64，依次为 1/5/15 分钟负载 |
| Metrics | `mem_total, mem_used, swap_total, swap_used, disk_total, disk_used` | uint64，字节；两者有效时 used≤total |
| Metrics | `net_rx, net_tx` | uint64，B/s，除以实际单调时差后向下取整；无基线为 warming_up |
| Metrics | `net_rx_total, net_tx_total` | uint64，所计网卡内核 lifetime 字节计数器，不能当今日新增 |
| Metrics | `boot_id` | 参考范围标识：内核 boot ID 加所计网卡集合摘要；字符串视为不透明值 |
| Metrics | `iface` | 原始接口筛选 spec；空串表示默认筛选，空串+ok 是有效状态 |
| Metrics | `uptime` | uint64，秒 |
| Metrics | `tcp, udp, procs` | uint64，socket 汇总/进程数；TCP 包括 TIME_WAIT，不是 established 数 |

参考 boot_id 的网卡集合摘要使用 FNV-1a；具体确定性集合构造由采集器按固定
参考源码实现。boot_id 的变化包含主机重启/所计集合改变，不能据此判定 agent 进程
或监控会话是否重启。有效 lifetime 计数器必须同时有有效 boot_id 和 iface；缺失读数
不得用 0 改写流量基线。相同范围的差分、计数器回退、同事务累计由 monitor/control 实现。

本目录只验证表示与范围，不实现 CPU、内存、磁盘、网卡算法。算法与覆盖范围以
根 README 及 `tests/fixtures/collect/` 为准。

## FRP 摘要与 TCP 探测

`frp` 可附在 hello/report 上，只有三个值：

- `control_state`：`unknown/connecting/connected/disconnected/error`。
- `proxy_total`：本机配置的代理数，包括被禁用或未列入 `start` 的。
- `proxy_running`：已启用且处于运行状态的代理数，不超过 `proxy_total`。

代理的名称、类型和本地目标留在 Agent 本机，不上报。摘要不声明主机对应哪个 frps 客户端；
原生注册表与代理计数由主控在本机 frps 上独立采集。公开数据里的 `frp` 就是这三个值。

`ping.tasks` 附 `version`（正 uint64）和完整 `tasks` 列表，每项 `id/target/interval`。
`target` 是 `host:port`（IPv6 用方括号），port=1–65535，interval=5–3600 秒。
验证器只校验文本形状；目标是否可探测由 Agent 的探测引擎按本机策略决定。
`ping.result` 附 `task_version/task_id/latency_ms`；主控丢弃旧版本列表的结果。
成功 latency 为有限 0–900 毫秒，失败为 -1；DNS 超时不发送结果，普通
解析错误发送失败。调度器每地址最多 900ms、最多三个地址，延迟不包含 DNS 及此前
地址失败耗时。指标应命名“TCP 探测失败率”，不是 IP 丢包率。

## JSON、大小限制与浏览器边界

### 主控本地观测和公开数据

`ServerSnapshot` 使用服务端实际登记的客户端与代理，`ClientKey` 对地域主控标识、用户、客户端标识及临时标志编码。临时运行标识和同名稳定标识互不合并。`TunnelSnapshot` 只在主控内部传递代理实例、计数和状态事件。这些类型不用于向 Agent 发送转发配置。

`shared/public.go` 定义地域主控和 Overview 共用的公开节点、账单、套餐、历史和探测结果。主控在编码前应用可见性设置。总览重新解码允许的字段并改写地域及节点编号。未知字段、私有 FRP 观察、令牌、地址和内部探测目标均不会被转发。

### 公网地址

通知 `network.addresses` 的 params 是 `{ipv4,ipv6,refresh_seconds}`。每个地址族的观察字段为
`state,address,last_success_at,last_attempt_at,error,source`。状态为 fresh、stale、
unavailable、disabled、warming_up。fresh/stale 只能带匹配地址族的规范公网地址、成功与
尝试时间及 https 来源；stale 可以保留最后成功值。错误仅传七个固定码，不发送网址、
原始错误或认证信息。主控独立判断观察过期，地址消息不更新资源指标时间。
未启用查询的 Agent 每条连接发送一次 disabled 快照。

`AgentConfig.publicIP` 是显式本地启动配置，缺省/关闭不查询；默认 1800 秒、单次 5 秒、
一轮 10 秒，最多八个无凭据/查询/片段的 HTTPS 服务地址。地址校验排除内网、CGNAT、
回环、链路本地、保留/文档/组播及 IPv6 特殊范围。公网出口表示出站观察，不证明 FRP
入站可达；Facts 仍描述本机网卡。此 DTO 只投影到管理员 API/SSE，不进入公开 DTO。

### 通用边界

| 边界 | 限制 |
|---|---|
| 单帧字节数 | 256 KiB，由连接的读限制执行 |
| Facts/Metrics 的文本值 | 最多 1024 UTF-8 字节，不含换行和 NUL |
| hello 请求 id | 最多 64 字节 |
| task id | 最多 128 字节 |
| probe target | 最多 256 字节 |
| probe tasks | 最多 64 项，id 不重复 |

解码使用标准库 `encoding/json`，由 `StrictJSON` 附加三条规则：拒绝未知字段、拒绝尾随的
第二个 JSON 值、拒绝非法 UTF-8。主控的管理请求体和 Overview 的配置文件用同一个函数。
省略的字段取零值，再由 `Validate` 判断是否可接受：缺 `quality`、缺 `schema`、任务版本为 0
都会被拒绝。负整数、uint 溢出、非有限浮点和类型不符在解码时即失败。

agent ↔ monitor 的 uint64 使用 JSON 整数，由 Go 精确解析；浏览器不得直接消费这些
原始帧。`Metrics.Public()` 把所有 uint64 读数转成十进制 JSON 字符串（仍保留质量和 null），
包括容量、速率、计数器、uptime 和 socket/进程数，同时去掉 `boot_id` 和 `iface`。
uint32 CPU 核数、CPU/load 等有限浮点仍为 JSON number。对其他 uint64（如任务 version），
前端解析和提交必须保持整数精度，不能先经过 JavaScript Number。控制库中的字节数、
API 流量与价格最小单位同样使用十进制字符串；TSDB 曲线样本的浮点精度不等于业务账本精度。

Facts 含 IP、主机名和内核版本，只出现在管理员 API 里；公开数据只取 `PublicHardware`
列出的硬件与系统摘要。公开裁剪与管理鉴权由 monitor 在服务端完成。

## 测试与 fixture

`testdata/` 的四个 JSON 为自行构造的脱敏协议样例，使用文档保留地址与
`example.invalid`；没有参考项目实现代码或生产信息。首报 fixture 故意包含 CPU/网速
未知、MemAvailable=0 对应的 mem_used=mem_total，以及超过 JS 安全整数范围、达到 uint64
上界的计数器读数。

上游 Overlay 测试运行 `go test ./extension/frpmonitor/shared`。
表驱动测试覆盖正确帧、畸形 JSON、身份冒充字段、其他协议修订的字段、数值范围、
任务列表、FRP 摘要及浏览器精度，并提供 `FuzzDecodeFrame` 入口。
