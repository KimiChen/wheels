# Agent

由 `collect/` 采样、`address/` 查询出口地址、`tunnels/` 统计隧道、`service/` 独立上报。上游补丁在 frpc 的转发处调用计数，并提供隧道列表。
`shadowsocks/` 是另加的 frpc 插件，`forward/` 是端口转发，两者与监控无关。
监控的配置单独放在 `frp-plus-agent.toml`，用 `--plus-config` 指定；原生的 `frpc.toml` 仍用 `-c` 指定，写法与官方 frpc 相同，只多一种 [`shadowsocks` 插件](#shadowsocks-插件)。不带 `--plus-config` 时不采集也不上报。

```sh
frp-plus-agent verify -c /private/frpc.toml --plus-config /private/frp-plus-agent.toml
frp-plus-agent -c /private/frpc.toml --plus-config /private/frp-plus-agent.toml
```

`frp-plus-agent.toml` 的内容：

```toml
endpoint = "wss://status.example.invalid/agent/v1/ws" # 汇总机，与 frpc.toml 里的主控无关
token = "<节点令牌>"
# caFile = "/path/to/private/monitor-ca.pem"
iface = "" # 只算这些网卡，写全名、逗号分隔，"-eth1" 表示不算；写法有误时 verify 和启动都会报错。留空按默认规则

# 出口地址查询独立于主机指标，显式启用才会请求外部 HTTPS 服务。
[publicIP]
enabled = true
# endpoints = ["https://address.example.invalid/ip"]
```

占位地址与路径须替换；本机可直接用根 README 的 `scripts/local.py` 生成有效配置。线上节点的两份配置和服务单元由[安装脚本](../packaging/README.md#节点接入)生成，和节点程序一起位于 `/opt/frp-plus-agent/`。
远程连接必须 WSS 并校验服务器证书；默认使用系统 CA，配置 `caFile` 后仅信任该 CA，
系统根池不再参与校验，避免任一公共 CA 冒充汇总机。
只有显式 `allowInsecureLoopback = true` 才允许指向 IP 字面量回环地址的 `ws://`。
`token` 是至少 32 随机字节的无填充 base64url 编码，与 FRP token 分离；配置里有它，
文件权限必须是 0600 或 0640。服务端保存编码文本的 SHA256 摘要，格式见 monitor README。

## 原生配置与监控

隧道通过原生 frpc 文件、includes、Dashboard 或原生 Store 维护，frp-plus 只读取它们的状态。原生 reload 只重新读取 `frpc.toml`，修改 `frp-plus-agent.toml` 后应重启。一台机器是一个节点，因此 `--plus-config` 不能和同时运行多个 frpc 的 `--config_dir` 一起使用。

原生 Store 在它的文件旁边新建临时文件再改名，所在目录要对运行用户可写。`/opt/frp-plus-agent/` 归 root，启用 Store 时在里面单独建一个归 `frp-plus-agent` 的子目录，把 `store.path` 指到那里。

## Shadowsocks 插件

给隧道配上 `shadowsocks` 插件，它就是一个 Shadowsocks 2022（SIP022）服务端：外部客户端连主控的 `remotePort`，流量从节点出去。主控的官方 frps 只看到普通的 TCP 和 UDP 隧道，不用改程序。

```toml
[[proxies]]
name = "ss-tcp"
type = "tcp"
remotePort = 22018
[proxies.plugin]
type = "shadowsocks"
method = "2022-blake3-aes-256-gcm"
password = "<openssl rand -base64 32 的输出>"
ipVersion = 4

[[proxies]]
name = "ss-udp"
type = "udp"
remotePort = 22018
[proxies.plugin]
type = "shadowsocks"
method = "2022-blake3-aes-256-gcm"
password = "<同上>"
ipVersion = 4
```

例子是香港节点 1，端口按[统一规则](../README.md#隧道端口)分配，末位 8 留给 Shadowsocks，TCP 和 UDP 共用。同一主控上的隧道不能重名，`frpc.toml` 里的 `user` 把各节点分开，见[隧道端口](../README.md#隧道端口)。只要 TCP 就不写第二条。`ipVersion = 4` 让 TCP 和 UDP 都从 IPv4 出去，见[选择出口](#选择出口)。
管理页“端口”一栏点末位 8 的空闲端口，会生成同样的两段配置，`password` 已经填好：用汇总机配置里的 `shadowsocksPassword`，各节点共用一把；没配置时由浏览器每次随机生成，不发给汇总机。要换成别的，按下表生成，两处一起改。共用一把密钥时，它泄露就等于所有节点都能被访问，更换要逐台改；想互相隔开就给每个节点换成自己的。节点程序要是带这个插件的版本，旧版本会拒绝这份配置，服务起不来；加好后先用 `frp-plus-agent verify` 检查，再重启服务。

| `method` | `password` |
|---|---|
| `2022-blake3-aes-128-gcm` | `openssl rand -base64 16` |
| `2022-blake3-aes-256-gcm` | `openssl rand -base64 32` |
| `2022-blake3-chacha20-poly1305` | `openssl rand -base64 32` |

### 选择出口

机器有几块网卡，或 IPv4、IPv6 都有时，可以在 `[proxies.plugin]` 里指定流量从哪里出去。两项都可选，可以只写一项，不写就由系统决定：

```toml
interface = "eth1"   # 从这块网卡出去
ipVersion = 4        # 4 或 6，只用这一种
```

- 要用几个出口就开几条隧道，各写各的 `interface`，客户端选哪条就从哪里出去，汇总机随之分开统计。
- 不写 `ipVersion` 时，访问域名的 TCP 通常先试 IPv6，UDP 优先 IPv4，同一个网站可能看到两个地址。写了之后两者一致，客户端直接请求另一种地址时会失败。网卡只有一种地址时也要写上。
- 网卡要有自己的默认路由，否则绑定了也出不去。Linux 上第二块网卡通常要加一条优先级较低的，例如 `ip route add default via <网关> dev eth1 metric 200`。
- 网卡不存在或不能用时连接直接失败，不会改走别的出口；隧道启动时会在日志里提醒。网卡之后出现就自动可用。
- 一块网卡上有几个同类地址时，用的是系统选的那个，不能指定。
- 它只决定出口，不是隔离：macOS 上发给本机的 UDP 仍会送达。域名解析、节点连主控和汇总机都不受它影响。
- Linux 需要内核 5.7 以上，普通用户才能绑定网卡。

### 使用须知

- **密钥就是全部权限。** 拿到密钥的人能访问节点能到达的一切，包括节点本机的回环端口和局域网，与自带的 `socks5` 插件相同。
- 密钥缺失、长度不对或加密方式不支持时，程序拒绝启动，reload 也会被拒绝，原来的隧道继续运行。密钥不写日志、不上报；节点自己的 frpc Dashboard 会显示配置原文，它默认关闭。
- 一条隧道一把密钥。要区分用户，就给每人开自己的隧道，汇总机随之分开统计。
- 不支持旧的 AEAD 加密（如 `aes-256-gcm`）和多用户扩展（EIH）。
- **时钟：** 客户端与节点的时钟相差超过 30 秒就连不上，这是协议的重放保护。主控的时钟没有影响。
- **排错：** 请求不合法时节点不作任何回应，30 秒后断开，不让探测者看出原因。把 `log.level` 设为 `debug` 可以在节点日志里看到拒绝的原因。
- **UDP 大小：** frp 默认只转发 1500 字节以内的数据报，扣除协议开销后，业务数据约 1400 字节，更大的会丢弃。需要更大时，把主控 `frps.toml` 和节点 `frpc.toml` 的 `udpPacketSize` 一起改成 4096。UDP 会话空闲 5 分钟后结束。
- 换密钥后，已经建立的 TCP 连接用到断开为止，与自带的插件相同。
- 隧道统计的是加密后的字节，比实际内容略多。
- **TCP 半关闭：** 客户端只关闭发送方向后，收不到后面的应答。这是 FRP 本身的限制，所有 TCP 隧道和转发线路都一样，网页、SSH 等常见用法一般不受影响。
- `sudp` 隧道不经过这个插件。官方 frpc 没有这个插件，会拒绝带它的配置。

`stream.go` 处理 TCP，`packet.go` 处理 UDP，`key.go` 和 `address.go` 是两者共用的密钥与地址，`egress*.go` 选择出口。报文格式和校验规则参考 [shadowsocks-rust](https://github.com/shadowsocks/shadowsocks-rust/tree/v1.25.0)。有两处按 frp 调整：frp 会把数据重新切分，所以请求头允许分段到达；节点碰不到访问者的连接，无法直接重置它，所以拒绝的方式是沉默。用过的盐在整个进程里共用一份，frpc 重连或 reload 后仍然挡得住重放。

## 端口转发

机器可以是[转发线路](../README.md#转发线路)的一跳：收到的 TCP 连接和 UDP 数据报原样转给下一台机器的同一个端口，回来的数据原路送回。转哪些端口、转给谁由汇总机下发，在管理页“转发”里选；机器自己的配置只说明它接受：

```toml
[forwarding]
file = "/opt/frp-plus-agent/state/forwards.json" # 保存最后一次收到的列表，所在目录要对运行用户可写
# listen = "192.0.2.10" # 可选，只在这个地址上监听，不写就是全部地址
```

转发机没有 `frpc.toml`，用 `frp-plus-agent relay --plus-config frp-plus-agent.toml` 运行：不登录主控，没有隧道，只做转发和监控上报。检查配置用 `frp-plus-agent verify --plus-config frp-plus-agent.toml`。代码在 `relay/`。安装脚本为转发机写好这一段并建立 `state/`。普通节点默认没有这一段，汇总机让它转发时只在日志里提醒；要让它也做一跳，手工加上这一段，建立归 `frp-plus-agent` 用户、权限 0700 的 `state/`，再重启服务。

- 汇总机每次发来完整的列表，程序只处理有变化的部分：新端口立即打开；去掉的端口关闭，经它的连接也断开；没变的端口、连接和计数都不受影响。换了下一跳的端口按去掉再新开处理。
- 列表不合规则就整份拒绝，继续用原来的：端口必须在 21000–29999，不能重复，最多 128 个。进出用同一个端口号，所以汇总机不能借它打开或访问别的端口。
- 启动时先按 `file` 里的列表转发，不等汇总机；连上以后以汇总机的为准。文件写不进去时在日志里提醒，当次照常转发，之后每次采样再试一次，写成为止，不需要重新连上汇总机；写成之前重启，会先按文件里原来的列表转发，连上汇总机后纠正。
- 每条线路每 20 秒经下一跳与终点的 frps 做一次 TLS 握手，失败后每 5 秒重试；通断变化写进日志，结果随隧道状态上报。出口机器因此也转发 frps 的控制端口，由汇总机自动加上。延迟是握手用的时间，包括最后一跳连接主控。
- 端口被占用时上报原因并每 5 秒重试，其他端口照常工作。
- 下一跳写域名时在后台每分钟解析一次，解析失败沿用上次的地址，不影响转发。地址变了以后，新的 TCP 连接和已有的 UDP 会话都改用新地址；已经建立的 TCP 连接不动。域名有几个地址时，正在用的那个还在就不换。
- UDP 按访问者的地址分会话，每个端口最多 1024 个，空闲 90 秒结束。单个数据报最大 8192 字节，更大的整个丢弃，但线路终点的 frps 仍受 `udpPacketSize` 限制。
- 机器有几块网卡或几个地址时，`listen` 写上一跳连接的那个地址，否则 UDP 的回包可能从别的地址发出，被上一跳丢弃。
- 每个端口上报下一跳、监听失败的原因、TCP 连接数和收发累计，从这个端口打开时算起。接收是访问者一侧来的数据，发送是送回去的数据。
- 转发与监控、隧道在同一个进程里，但互不依赖：连不上汇总机或主控时照常转发。重启节点程序会断开经过它的连接。

## 隧道统计

补丁把 frpc 接受的每条工作连接交给 `tunnels/` 计数，位置在解密解压之后，所以数字就是业务净荷：

- 流式隧道（TCP、HTTP、HTTPS、TCPMux、STCP、XTCP）包一层读写计数，连接在关闭或处理结束时减一，两者只算一次。插件隧道由插件持有连接，也在关闭时结束计数。
- UDP 和 SUDP 按数据报净荷计数，没有连接数。
- 计数器按“名称 + 类型”保存在进程内，frpc 重连、reload 都不清零。隧道删掉且没有连接后，计数器随下一次采样释放。
- 没有启用监控时连接原样通过，不加任何包装。启用时每次读写只多一次原子加法。采样、编码和发送都在独立协程，出错只影响上报。

每次采样同时读取 frpc 是否登录着主控、每条隧道的状态、失败原因和 frps 分配的入口。内容与上次发送的相同就不发。名称超过 256 字节或含控制字符的隧道不上报，每个节点最多 256 条，省略的条数一并上报。

## 出口地址

出口地址是 Agent 访问外部服务时对方看到的地址，由 `address/` 在后台查询。NAT 下它与本机
网卡地址不同，也不证明此地址能接收入站连接。Agent 不采集本机网卡地址。
FRP 隧道的访问入口沿用原生配置和运行状态，节点身份只使用监控凭据。clientID 用于原生 FRP 登记。

缺省未配置 `[publicIP]` 或 `enabled = false` 时不查询外部服务。启用后启动立即查询，
IPv4/IPv6 分别使用 `tcp4`/`tcp6` 的直接 HTTPS 连接，使用系统 CA，禁用环境代理和重定向，
不使用 telemetry Token 或汇总机专用 CA。默认依次查询 Cloudflare trace 和 ipify；设置 `endpoints`
后改用所列候选源，支持纯 IP 文本及含唯一 `ip=` 行的 trace 文本。最多 8 个 HTTPS 源，
每次响应最多 4 KiB；拒绝地址族不符、私网、CGNAT、回环、链路本地、文档及保留地址。

这一段只有 `enabled` 和 `endpoints` 两个配置项，查询节奏固定：每 30 分钟刷新一次，各族独立调度
并加入约 ±10% 抖动；失败后从 30 秒指数退避至最多 10 分钟。单族故障不会令另一族额外频繁查询
或延迟成功结果的上报。单次请求 5 秒、整轮 10 秒，DNS、连接、TLS、读取和全部候选重试均受
可取消的 context 约束；停机取消当前查询。外部请求不占用主机采样或心跳路径。

每个地址族只保留最近一次查到的地址，通过 `network.addresses` 消息发送：查到新地址时发送，
每条新连接开始时再发送一次。还没有查到任何地址时不发送，未启用查询的 Agent 因此从不发送。
查询失败保留上一次的地址，不上报失败原因、查询时间或查询源。地址消息与主机指标共用
同一个 WebSocket writer，查询时间与主机指标采样时间独立。

主机指标的采样周期由汇总机在握手时下发（汇总机的 `reportIntervalSeconds`），Agent 一侧没有对应配置；
握手前按 1 秒采样，让速率字段在首次上报前有基线。
只保留最新样本，不积累离线队列；心跳与采样独立。重连按 1–30 秒指数退避，
重连后先发最新样本，让刚重启的汇总机立刻有数据；但超过两个采样周期没有更新的样本不再重发，
等采集器给出新样本再上报。汇总机按收到的时间判断新鲜度，重发旧样本会让卡住的采集器看起来仍在更新。
握手后存活不足 10 秒的会话视为失败连接，继续退避而不重置。监控在首次 FRP 登录前异步启动，
若需在 FRP 登录失败后持续监控，原生配置须使用 `loginFailExit = false`。
改动 `frp-plus-agent.toml` 后重启 agent；原生 Proxy reload/ProxyStore 变化会自动反映。
`--monitor-version` 同时输出监控版本与 FRP 基线，原生 `-v` 保持 FRP 版本输出。

本目录由 Overlay 构建映射到固定 FRP `v0.72.1` 源码的
`extension/frpmonitor/agent`，共享上游 Go module，不建立独立 `go.mod`。
具体生命周期、传输及验收规格以根目录 [README.md](../README.md) 为准。
`service.Start` 接收一个读取 frpc 状态的函数，不得反向 import 上游 `client` 根包而造成循环依赖。

## 采集器

`collect.New(collect.Config{Iface: "eth0,-eth1", Version: "…"})` 返回采集实例。
`Facts() shared.Facts` 读取主机描述；`Metrics() shared.Metrics` 读取指标并推进 CPU、
网络差分基线。两方法串行化访问内部状态，Facts 不消耗差分样本；首次采样前不等待一秒。
创建实例只校验配置，不读取系统。

两个系统共用同一套质量规则、差分基线和 `boot_id` 构造，只有读数的来源和选网卡、选磁盘的规则不同。
其他平台的采集字段完整返回 `unsupported`，版本仍可报告。

### Linux

实现支持 Linux amd64/arm64，直接读取 `/proc`、`/sys`，Linux `statfs` 返回的
`Frsize/Blocks/Bfree` 对应协议要求的 statvfs 统计口径。不调用 shell、不访问外部地址服务。

- CPU 只加前八个累计字段，idle 包含 iowait，guest 不重复加算。
- 内存按 MemAvailable 计算，仅缺失时回退。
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

容器内可见数值不承诺是 cgroup 配额。虚拟化 `none` 只表示未发现已知标志，不是裸机证明。

### macOS

读取 sysctl、`getfsstat`/`statfs`、单调时钟和 `host_statistics64`，不启动 `vm_stat`、`netstat` 之类的命令，普通用户权限就够。
`host_statistics64` 在 `golang.org/x/sys/unix` 里没有封装，按该包的方式直接调用系统库，所以仍不需要 cgo，能从 Linux 交叉编译，也没有新增依赖。

| 字段 | 来源与口径 |
|---|---|
| 系统、内核、架构 | `macOS 15.6` 这样的版本号，内核版本和架构与 `uname -r`、`uname -m` 相同 |
| 虚拟化 | 在虚拟机里为 `vm`，否则为 `none` |
| CPU | 四种累计时间求差，`nice` 算忙。系统计数器只有 32 位，核数多的机器几周回绕一次，回绕的那次采样为 `warming_up` |
| 内存 | 已用 = 应用内存 + 联动内存 + 压缩占用，即“活动监视器”的“已使用内存”。文件缓存和可清除内存不算，与 Linux 的 MemAvailable 口径对应 |
| 磁盘 | 同一个 APFS 容器的各个宗卷共享空间，只算一次。不算 `/System/Volumes/` 下的固件和恢复分区、只读宗卷（磁盘映像）和网络盘。其他本地可写磁盘会计入 |
| 网络 | 默认只算名称为 `en` 加数字的以太网类接口：有线、Wi-Fi、USB 和雷雳网卡。VPN、网桥、VLAN、虚拟机网络和隔空投送接口不算，需要时用 `iface` 指定 |
| `boot_id` | 每次开机生成的 `kern.bootsessionuuid`，加接口集合摘要，规则同 Linux |
| 运行时长 | 开机至今的时间，包含睡眠 |
| TCP、UDP | 系统的套接字列表，不算已关闭的 TCP 和没有端口的 UDP，两族合计 |
| 进程数 | 全部进程，含内核 |

- 网卡累计值取自 `net.link.generic`。更常见的路由接口（`NET_RT_IFLIST2`）对没有 Apple 授权的程序只给低 32 位，还取整到 1 KiB，每 4 GiB 就归零一次，不能用来记账。
- 套接字列表是否完整取决于由谁启动节点程序。macOS 27 上，由 launchd 或系统终端启动时完整，由没有正式签名的程序启动时只得到空列表，也不报错。节点自己就有一条 TCP 连接，所以空列表按 `unavailable` 处理，不当作 0。
- 所有字段在 macOS 上都有来源，没有固定为 `unsupported` 的字段。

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
缺失数据、范围/时钟/重启变化、地址优先级、饱和、并发及其他平台的合法输出。
macOS 的解析和基线规则用自行构造的二进制样本测试，在任何系统上都能运行；在 Mac 上另有一项测试把真实读数与 `vm_stat`、`df`、`netstat -ib`、`ps` 等命令对照。

生命周期在首次 FRP 登录前启动，每进程仅一个实例。
按汇总机下发的间隔采样，经独立 WSS 主动上报；没有隧道或 FRP 登录失败也能采集。
协议见 [shared](../shared/README.md)。
