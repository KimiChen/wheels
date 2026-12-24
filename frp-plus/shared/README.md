# shared：schema v1 契约

本目录实现独立监控通道的方法帧、字段类型、验证和浏览器整数转换；使用标准库，
在 Overlay 中映射为 `github.com/fatedier/frp/extension/frpmonitor/shared`，共享
固定上游 Go module，不单独创建 `go.mod`。

运行时由 agent/service、monitor、monitor/control 和 monitor/store 分别负责
握手凭据、连接归属、重连、采样、SQLite 当前业务与可选 TSDB 历史。验证器不做 DNS、
网络请求或节点身份绑定，也不负责限速。

## 启动配置与存储身份

`MonitorConfig` 对应 `frp-plus-overview.toml`，必须设置 SQLite `databaseFile` 和至少一个 `[[regions]]`；`AgentConfig` 对应 `frp-plus-agent.toml`。
两个文件由 `plusconfig/` 加载，规则见[配置加载](../monitor/README.md#配置加载)。
节点主键是 SQLite 自增整数，API 中使用十进制字符串；它与 JSON-RPC 的请求 id
是不同概念。认证只认数据库中当前节点令牌摘要。
节点费用、套餐、今日统计及计数器基线保存到同一节点行。
实时 Facts/Metrics 与在线状态不进入业务表。

`historyDataPath` 默认空，即关闭；填入目录即启用。保留期 `retentionDays`
默认 7 天，范围 1–365。历史后端内嵌在汇总机程序里，使用 VictoriaMetrics 保存曲线，
不参与 SQLite 精确流量记账。今日日期和套餐的每月重置都按 `timezone` 划分。
时间戳均使用 UTC 毫秒或 API 规定的 RFC3339 格式。

管理员只通过 github.com OAuth 登录。`githubClientID`、`githubClientSecret`、
`githubCallbackURL`、`githubAdminIDs` 必须成组配置。允许列表最多 32 个互异的正整数，用户名只用于显示。
密钥只在配置文件里，不写入业务表。未配置时不开放管理功能；部分配置或非法
callback 会被配置校验拒绝。callback 路径固定为 `/api/admin/v1/auth/github/callback`，
要求 HTTPS，字面量 loopback 的 HTTP 仅用于本机开发。具体 API 见
[monitor/README.md](../monitor/README.md)。

## 帧与会话

独立 WSS 路径 `/agent/v1/ws`，节点凭据通过 Authorization 握手交付，禁止写入正文。
一条连接就是一个会话，节点身份来自令牌，所以帧里没有会话标识、序号和节点编号。
同一节点建立新连接后，汇总机关闭旧连接，只接受当前连接上的帧。

帧都是 JSON-RPC 2.0。`DecodeFrame` 解码下表中 Agent 发出的方法，并调用对应的 `Validate`；`DecodeForwards` 解码 `forwards`，由 Agent 校验。

| 方法 | 方向 | params | 行为 |
|---|---|---|---|
| `hello` | agent → monitor | `Hello` | 每条连接的第一帧：`schema` 和 Facts |
| `report` | agent → monitor | `Report` | Facts 和 Metrics，两者都可省略 |
| `network.addresses` | agent → monitor | `NetworkSnapshot` | 节点出口地址，见下文 |
| `frp.status` | agent → monitor | `FRPStatus` | frpc 会话与隧道，见下文 |
| `forwards` | monitor → agent | `ForwardList` | 这台机器要转发的整份列表，只在有变化时发送 |

`hello` 带字符串请求 `id`，汇总机在成功响应里原样返回，并给出采样周期和要转发的列表：

```json
{"jsonrpc":"2.0","id":"hello","result":{"report_interval":5,"forwards":[{"target":"192.0.2.20","ports":[22018],"check":22000}]}}
```

`report_interval` 来自汇总机的 `reportIntervalSeconds`（1–60 秒）。Agent 握手前按 1 秒采样，
握手后改用这个周期，所以 Agent 一侧没有采样周期配置。`schema` 不是 1、首帧不是 `hello`
或帧无法通过校验时，汇总机以策略违规关闭连接，Agent 按退避重连。

Agent 和汇总机程序由同一次构建产出，协议不做能力协商。握手之后汇总机只发心跳和 `forwards`，
Agent 收到别的数据帧就断开重连。帧里没有采集时间：在线、新鲜度和累计
日期都以汇总机的接收时间为准，差分 CPU 和网速使用采集器本地的单调时间。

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
| Metrics | `cpu` | float64，整机百分比，0–100；无差分基线为 warming_up |
| Metrics | `load` | 恰好三个有限非负 float64，依次为 1/5/15 分钟负载 |
| Metrics | `mem_total, mem_used, disk_total, disk_used` | uint64，字节；两者有效时 used≤total |
| Metrics | `net_rx, net_tx` | uint64，B/s，除以实际单调时差后向下取整；无基线为 warming_up |
| Metrics | `net_rx_total, net_tx_total` | uint64，所计网卡内核 lifetime 字节计数器，不能当今日新增 |
| Metrics | `boot_id` | 参考范围标识：内核 boot ID 加所计网卡集合摘要，采集器见到某张网卡计数回退后摘要随之改变；字符串视为不透明值 |
| Metrics | `iface` | 原始接口筛选 spec；空串表示默认筛选，空串+ok 是有效状态 |
| Metrics | `uptime` | uint64，秒 |
| Metrics | `tcp, udp, procs` | uint64，socket 汇总/进程数；TCP 包括 TIME_WAIT，不是 established 数 |

参考 boot_id 的网卡集合摘要使用 FNV-1a；具体确定性集合构造由采集器按固定
参考源码实现。boot_id 的变化包含主机重启、所计集合改变和单张网卡计数回退，不能据此
判定 agent 进程或监控会话是否重启。累计值是各网卡之和，一张网卡回退可能被另一张的增长
盖住，所以回退由采集器逐张网卡判断并体现在 boot_id 上。回退次数只记在采集器内存里：
没发生过回退时，Agent 重启前后的 boot_id 相同，停机期间的流量照常补记。有效 lifetime 计数器必须同时有有效 boot_id 和 iface；缺失读数
不得用 0 改写流量基线。相同范围的差分、计数器回退、同事务累计由 monitor/control 实现。

本目录只验证表示与范围，不实现 CPU、内存、磁盘、网卡算法。算法与覆盖范围以
根 README 及 `tests/fixtures/collect/` 为准。

## 隧道状态

```json
{"connected_at_ms":1790000000000,"omitted":0,"tunnels":[
  {"name":"ssh","type":"tcp","state":"running","remote_addr":":29022","connections":1,"rx_bytes":2048,"tx_bytes":4096}]}
```

| 字段 | 含义 |
|---|---|
| `connected_at_ms` | frpc 本次登录 frps 的时间，没有登录时为 0。登录换了一次，值就变一次 |
| `omitted` | 没有放进这一帧的隧道条数 |
| `state` | `running` 已被 frps 接受，`starting` 等待应答，`failed` 被拒绝或配置出错，`unhealthy` 本地健康检查失败而撤下，`stopped` frpc 没有登录 |
| `error` | 失败原因，frps 或 frpc 的原文，去掉控制字符，最长 512 字节 |
| `remote_addr` | frps 的写法：`":29022"` 是 frps 自己的端口，HTTP 类隧道是域名列表，STCP 等没有入口 |
| `connections` | 当前连接数，UDP 和 SUDP 为 null |
| `rx_bytes`、`tx_bytes` | 从 frps 收到、发回 frps 的净荷，从 Agent 进程启动时累计，只增不减 |

最多 256 条，名称不重复、最长 256 字节。Agent 在内容变化时发送，并且先于同一批的 `report`；没有收到新的就表示没有变化。
不含 token、本地服务地址、访问者地址和 visitor。

转发机另带 `forwards`，每个转发的端口一项，按端口升序，最多 128 项，以及 `checks`，每条受检查的线路一项。不转发的节点没有这两个字段：

```json
"forwards":[{"port":24018,"target":"192.0.2.20","connections":1,"rx_bytes":2048,"tx_bytes":4096}],
"checks":[{"target":"192.0.2.20","port":24000,"since_ms":1790000000000,"latency_ms":45}]
```

`target` 是[转发列表](#转发列表)里的下一跳。`error` 是端口监听失败的原因，正常时省略。TCP 和 UDP 合计字节，`connections` 只算 TCP。它们不是隧道，汇总机不把它们计入隧道合计。

`checks` 是从这台机器经 `target` 看终点 frps 的结果。`since_ms` 是进入当前状态的时间，还没有结果时为 0；`error` 是握手失败的原因，正常时省略，此时 `latency_ms` 有效。

## 转发列表

汇总机发给机器的数据只有这一种：`hello` 的应答里带一份，之后有变化时再发一帧。每次都是完整的列表，替换上一份：

```json
{"jsonrpc":"2.0","id":"hello","result":{"report_interval":5,"forwards":[{"target":"192.0.2.20","ports":[24018],"check":24000}]}}
{"jsonrpc":"2.0","method":"forwards","params":[{"target":"192.0.2.20","ports":[24018,24078],"check":24000}]}
```

`target` 是下一跳，`ports` 是转给它的端口，`check` 是终点 frps 的控制端口，用来检查线路；线路还没有端口时 `ports` 为空，照样检查。端口和 `check` 都必须在 21000–29999，端口不能重复，合计最多 128 个，否则机器整份拒绝并保留原来的。不在任何线路上的机器收到空列表。机器的配置里没有 `[forwarding]` 时不照做。

## JSON、大小限制与浏览器边界

### 公开数据

`shared/public.go` 定义访客能看到的节点、地域、账单、套餐和历史，编码前应用可见性设置。隧道、令牌和地址不在其中。

### 出口地址

通知 `network.addresses` 的 params 是 `{ipv4,ipv6}`，两个字段都可省略。值是对应地址族的
规范公网地址文本。内网、CGNAT、回环、链路本地、保留/文档/组播、IPv6 特殊范围和
IPv4 映射地址都不合法，收到后连接关闭。地址消息不更新资源指标时间。Agent 还没有
查到地址时不发送此消息。

`AgentConfig.publicIP` 是显式本地启动配置，只有 `enabled` 和 `endpoints` 两项，缺省/关闭不查询；
`endpoints` 最多八个无凭据/查询/片段的 HTTPS 服务地址，查询间隔和超时是固定值。出口地址表示出站观察，不证明 FRP
入站可达。此 DTO 只投影到管理员 API/SSE，不进入公开 DTO。

### 通用边界

| 边界 | 限制 |
|---|---|
| 单帧字节数 | 256 KiB，由连接的读限制执行 |
| Facts/Metrics 的文本值 | 最多 1024 UTF-8 字节，不含换行和 NUL |
| hello 请求 id | 最多 64 字节 |

解码使用标准库 `encoding/json`，由 `StrictJSON` 附加三条规则：拒绝未知字段、拒绝尾随的
第二个 JSON 值、拒绝非法 UTF-8。管理请求体用同一个函数。
省略的字段取零值，再由 `Validate` 判断是否可接受：缺 `quality`、缺 `schema`
都会被拒绝。负整数、uint 溢出、非有限浮点和类型不符在解码时即失败。

agent ↔ monitor 的 uint64 使用 JSON 整数，由 Go 精确解析；浏览器不得直接消费这些
原始帧。`Metrics.Public()` 把所有 uint64 读数转成十进制 JSON 字符串（仍保留质量和 null），
包括容量、速率、计数器、uptime 和 socket/进程数，同时去掉 `boot_id` 和 `iface`。
uint32 CPU 核数、CPU/load 等有限浮点仍为 JSON number。对其他 uint64，
前端解析和提交必须保持整数精度，不能先经过 JavaScript Number。控制库中的字节数、
API 流量同样使用十进制字符串；TSDB 曲线样本的浮点精度不等于业务账本精度。

Facts 含主机名和内核版本，只出现在管理员 API 里；出口地址由 `network.addresses`
单独上报，同样只给管理员看；公开数据只取 `PublicHardware`
列出的硬件与系统摘要。公开裁剪与管理鉴权由 monitor 在服务端完成。

## 测试与 fixture

`testdata/` 的两个 JSON 为自行构造的脱敏协议样例，使用文档保留地址与
`example.invalid`；没有参考项目实现代码或生产信息。首报 fixture 故意包含 CPU/网速
未知、MemAvailable=0 对应的 mem_used=mem_total，以及超过 JS 安全整数范围、达到 uint64
上界的计数器读数。

上游 Overlay 测试运行 `go test ./extension/frpmonitor/shared`。
表驱动测试覆盖正确帧、畸形 JSON、身份冒充字段、其他协议修订的字段、数值范围
及浏览器精度，并提供 `FuzzDecodeFrame` 入口。
