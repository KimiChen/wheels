# Agent

由 `collect/` 采样、`address/` 发现公网出口、`service/` 独立上报、`probe/` 执行获准 TCP 任务，上游补丁提供只读 FRP 适配器。
原生 frpc 的 `[telemetry]` 默认为关闭；在现有 TOML 中可加入：

```toml
[telemetry]
enabled = true
endpoint = "wss://monitor.example.invalid/agent/v1/ws"
serverID = "example-server"
tokenFile = "/path/to/private/agent.token"
intervalSeconds = 1
# caFile = "/path/to/private/monitor-ca.pem"
iface = ""
# probeEnabled = true
# probeAllowPrivate = false

# 公网出口发现独立于主机指标，显式启用才会请求外部 HTTPS 服务。
[telemetry.publicIP]
enabled = true
intervalSeconds = 1800
timeoutSeconds = 5
roundTimeoutSeconds = 10
# endpoints = ["https://address.example.invalid/ip"]
```

占位地址与路径须替换；本机可直接用根 README 的 `scripts/local.py` 生成有效配置。
远程连接必须 WSS 并校验服务器证书；默认使用系统 CA，配置 `caFile` 后仅信任该 CA，
系统根池不再参与校验，避免任一公共 CA 冒充主控。
只有显式 `allowInsecureLoopback = true` 才允许指向 IP 字面量回环地址的 `ws://`。
Token 是至少 32 随机字节的无填充 base64url 编码，文件为常规文件、权限恰为 0600，
与 FRP token 分离；服务端保存编码文本的 SHA256 摘要，格式见 monitor README。
探测默认关闭，显式启用才协商 `ping.v1`；私网额外授权与 DNS/拨号/队列限额见
[probe/README.md](probe/README.md)。只有配置的目标会被测量，不执行远程命令。

## 原生配置与监控

Proxy 和 Visitor 通过原生 frpc 文件、includes、Dashboard 或原生 Store 维护。Plus 仅保留只读运行状态，主控中的主机摘要显示是否连接、代理总数和运行数。客户端上报不决定当前 frps 代理的归属。原生 reload 更新转发快照，修改 `[telemetry]` 后应重启。

旧安装如启用 `[telemetry.configManagement]`，先使用它的原版本完成未决操作并退出托管。核对原生 `store.path` 和实际文件后移除旧段。新版拒绝启动仍启用托管的 Agent，避免静默跳过未完成的状态恢复。

## 公网出口地址

本机网卡地址仍由 `Facts()` 采集；公网出口由 `address/` 独立后台获取。公网出口用于描述
Agent 发起连接时外部服务观测到的地址，NAT 下可与本机内网地址不同，不证明此地址能接收入站连接。
FRP 隧道的访问入口沿用原生配置和运行状态，节点身份只使用监控凭据。clientID 用于原生 FRP 登记。

缺省未配置 `[telemetry.publicIP]` 或 `enabled = false` 时不查询外部服务。启用后启动立即查询，
IPv4/IPv6 分别使用 `tcp4`/`tcp6` 的直接 HTTPS 连接，使用系统 CA，禁用环境代理和重定向，
不使用 telemetry Token 或主控专用 CA。默认依次查询 Cloudflare trace 和 ipify；设置 `endpoints`
后改用所列候选源，支持纯 IP 文本及含唯一 `ip=` 行的 trace 文本。最多 8 个 HTTPS 源，
每次响应最多 4 KiB；拒绝地址族不符、私网、CGNAT、回环、链路本地、文档及保留地址。

正常刷新默认为 1800 秒，各族独立调度并加入约 ±10% 抖动。失败后从 30 秒指数退避至最多
10 分钟，且不会超过配置的正常间隔；单族故障不会令另一族额外频繁查询或延迟成功结果的上报。
`intervalSeconds` 可设为 30–86400，`timeoutSeconds` 为 1–30，`roundTimeoutSeconds` 为
1–60；请求超时不能超过整轮预算。默认单请求 5 秒、整轮 10 秒，DNS、连接、TLS、读取和
全部候选重试均受可取消的 context 约束；停机取消当前查询。外部请求不占用主机采样或心跳路径。

新版 Agent 在主控 HTTP 广告、hello 接受双方确认后才上报独立的 `network.addresses.v1` 能力，
通过 `network.addresses` 消息发送。旧主控仍只收到既有消息；新版主控可以区分新 Agent 的关闭状态。
只保留最新地址缓存，变化/刷新触发同一个 WebSocket writer，使用原会话的单调 sequence；
重连发送缓存而不重放离线消息。每族分别报告成功时间、尝试时间和固定错误枚举；来源仅为 `https`，
不上传查询源 URL 或原始错误。首次未得到地址为 `warming_up`，首次失败为 `unavailable`，
失败后保留上次成功地址为 `stale`；成功恢复为 `fresh`。查询时间与主机指标采样时间独立。

主机指标的 `telemetry.intervalSeconds` 为初始 1–3600 秒周期，握手后以服务端下发周期为准并立即调整。
只保留最新样本，不积累离线队列；心跳与采样独立。重连按 1–30 秒指数退避，
握手后存活不足 10 秒的会话视为失败连接，继续退避而不重置。report 超过 256 KiB
帧上限时先丢弃 FRP 扩展信息重发一次，仍超限才断开会话。监控在首次 FRP 登录前异步启动，
若需在 FRP 登录失败后持续监控，原生配置须使用 `loginFailExit = false`。
改动 telemetry 配置或 token 后重启 agent；原生 Proxy reload/ProxyStore 变化会自动反映。
`--monitor-version` 同时输出监控版本与 FRP 基线，原生 `-v` 保持 FRP 版本输出。

本目录由 Overlay 构建映射到固定 FRP `v0.71.0` 源码的
`extension/frpmonitor/agent`，共享上游 Go module，不建立独立 `go.mod`。
具体生命周期、传输及验收规格以根目录 [README.md](../README.md) 为准。
通过窄接口读取 FRP 状态，不得反向 import 上游 `client` 根包而造成循环依赖。

## Linux 采集器

`collect.New(collect.Config{Iface: "eth0,-eth1", Version: "…"})` 返回采集实例。
`Facts() shared.Facts` 读取主机描述；`Metrics() shared.Metrics` 读取指标并推进 CPU、
网络差分基线。两方法串行化访问内部状态，Facts 不消耗差分样本；首次采样前不等待一秒。
创建实例只校验配置，不要求本机 Linux `/proc` 可读。

实现支持 Linux amd64/arm64，直接读取 `/proc`、`/sys`，Linux `statfs` 返回的
`Frsize/Blocks/Bfree` 对应协议要求的 statvfs 统计口径。不调用 shell、不访问外部地址服务。
非 Linux 平台的采集字段完整返回 `unsupported`，版本仍可报告，供本地 WSS 演示使用。

- CPU 只加前八个累计字段，idle 包含 iowait，guest 不重复加算。
- 内存按 MemAvailable 计算，仅缺失时回退；SwapCached 不抵扣 swap 使用量。
- 本地磁盘过滤伪文件系统、远程文件系统、重复设备及 ZFS pool，并识别覆盖挂载；
  使用 `f_bfree`、优先 fragment size，乘法及汇总饱和到 uint64。没有有效本地挂载，
  或任一所计挂载读取失败时，该次磁盘总量和使用量均未知，不发布部分合计。
- 网络按完整接口名纳入/排除，排除优先；显式纳入覆盖名称和内核拓扑过滤。
  默认检查设备、lower、bridge port、类型和 DEVTYPE，sysfs 不可读时保留参考名称规则。
  `boot_id` 是内核 boot ID 加排序后的实际计数接口集合 FNV-1a 摘要。
- CPU/网速无基线为 `warming_up/no_baseline`；读取错误为 `unavailable/read_error`，
  不覆盖有效基线。网络范围变化或计数器回退先重建基线，下一次有效样本才给速率；
  网速用实际单调时差，向下取整，首次仍保留有效的内核累计字节数；时钟未前进时
  不替换基线，当次仍发布 boot ID 与累计字节数，仅速率为 unknown。
- TCP 为 IPv4 inuse + tw + IPv6 inuse，UDP 为两族 inuse；不是 established 数。
- 主机地址优先公网、再优先稳定 IPv6；屏蔽容器/隧道名称、未运行、回环及链路本地地址。
  桥和 bond 可持有主机地址，地址选择不沿用流量叠加设备过滤。

容器内可见数值不承诺是 cgroup 配额。虚拟化 `none` 只表示未发现已知标志，不是裸机证明。

采集器不创建 goroutine。单文件最多 4 MiB，目录最多 131072 个条目，网卡、地址及挂载
分别最多 4096 项；坏数据和超过上限的文件返回未知。只对已过滤的本地文件系统调用
statfs，避免远程存储阻塞；本地内核 I/O 不保证硬超时。服务应由独立采样 goroutine 调用，
不能占用 FRP 转发 goroutine，也不能每次超时都新建采样 goroutine。

## 验证与参考来源

算法对照固定的 [monitor-probe/agent collect.rs](https://github.com/monitor-probe/agent/blob/cebc5383abb5963abeb722877a2d82c1a7aea5c6/src/collect.rs)，
本目录 Go 实现和测试独立编写；过滤集合、拓扑规则及算法口径参考该实现，按参考算法
移植保留 [MIT 版权和许可](collect/LICENSE.monitor-probe)。原参考测试未复制。
参考公开算法的数值口径相同，质量状态与网络集合变更语义采用本项目协议扩展，不能称为
上游逐字节协议兼容。有效样本之外的差异见 [参考向量](../tests/fixtures/collect/README.md)。

测试通过真实生产 `Metrics` 路径及其解析/拓扑函数消费全部 17 个采集 fixture。
唯一数据源保留在 `tests/fixtures/collect/cases.json`，Overlay 测试时设置
`FRP_MONITOR_COLLECT_FIXTURES` 为它的绝对路径，不复制第二份。补充测试覆盖错误恢复、
缺失数据、范围/时钟/重启变化、地址优先级、饱和、并发及非 Linux 合法输出。

生命周期在首次 FRP 登录前启动，每进程仅一个实例，reload 更新配置快照。
默认每秒采样，经独立 WSS 主动上报；无 Proxy 或 FRP 登录失败也能采集。
受限 TCP 探测由独立 probe 包实现。协议见 [shared](../shared/README.md)。
