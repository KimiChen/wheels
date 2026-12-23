# frp-plus

frp-plus 在固定的 [FRP v0.72.1](upstream.lock) 上，把转发和管理分开：各地域的主控只跑原版 frps，节点直接向一台汇总机上报，管理、记账、历史和公开页都在汇总机。

| 机器 | 程序 | 职责 |
|---|---|---|
| 主控，每个地域一台 | 原版 `frps` | 只做转发，配置只有 `frps.toml` |
| 节点 | `frp-plus-agent` | 原生 frpc，加上主机和隧道的统计上报 |
| 汇总机，一台 | `frp-plus-overview` | 节点接入与管理、SQLite 账本、可选 VictoriaMetrics 历史、公开页 |

```mermaid
flowchart LR
    V[访问者] --> S[主控 frps]
    D[节点 frp-plus-agent] -->|隧道 TCP 9737| S
    D -->|统计 WSS 443| O[汇总机 frp-plus-overview]
    A[管理员、访客] -->|HTTPS| O
```

两条连接互不依赖：汇总机停机不影响任何隧道，主控停机时节点照常上报，并报告自己没连上主控。汇总机从不连接主控。

节点程序保留上游 frpc 的全部功能：Dashboard、wire v1/v2、文件、includes、原生 Store 与 reload。用原版 frpc 接入的设备照常使用隧道，但不会出现在汇总机上。

## 线上部署状态

本文描述本地源码。线上已在 2026-12-23 切换到本版：汇总机运行 `frp-plus-overview`（v16，历史开启），六个地域的主控运行官方 frps 0.72.1，每个地域有一个与主控同机的节点，全部向汇总机上报。上一版的程序、控制库、证书副本和主控上的 nginx 已清理，主控只运行 frps 和节点程序。进度见 [todo](todo.md) 第 19 节。汇总机已在 2026-12-24 换上支持 macOS 节点的发布包（第 20 节），还没有接入真实的 Mac 节点。更早的生产环境（v12）的记录可在 `git show e88ebf5:frp-plus/README.md` 中查看。

本版本不兼容任何历史版本，不支持原地升级，上线方式是[全新安装](#全新安装)。汇总机只打开空库或 v16 库，遇到其他版本的控制库会拒绝启动，不做迁移；其他版本的备份也不能恢复。

### 上游 v0.72.1

- 上游 [v0.72.1](https://github.com/fatedier/frp/releases/tag/v0.72.1) 修复了 frps 在登录前处理多路复用连接的[资源耗尽问题](https://github.com/fatedier/frp/security/advisories/GHSA-m5jp-qc7p-f2f6)。
- [v0.72.0 引入的选项](https://github.com/fatedier/frp/releases/tag/v0.72.0)按需配置。两端的 `metricsServer.port` 默认为 0，frp-plus 不需要打开该端口。frpc 的 `transport.tls.useSystemCa = true` 会启用系统证书校验，指定 `trustedCaFile` 时将私有 CA 加入系统信任池。该选项只作用于原生连接，监控 WSS 仍使用自己的证书配置。

## 快速开始

在本目录执行以下命令。准备 Python 3.11+、Git、Go 1.26.6+、Node.js/npm 和 OpenSSL。

```sh
python3 scripts/frp.py build --native
python3 tests/build_original.py
python3 scripts/local.py init
B="$PWD/dist/darwin-arm64"
"$PWD/.cache/original/bin/darwin-arm64/frps" -c data/local/frps.toml
"$B/frp-plus-overview" -c data/local/frp-plus-overview.toml
"$B/frp-plus-agent" -c data/local/frpc.toml --plus-config data/local/frp-plus-agent.toml
```

三个程序各占一个终端。`build_original.py` 从同一份固定源码构建原版 frps，也可以换成官方发布的同版本程序。示例路径以 Apple Silicon 为例，其他机器换成构建命令返回的目录。
默认访问 `https://127.0.0.1:7402/`。初始化在 ignored 的 `data/local/` 生成私有控制库、一个名为“本机”的地域、
一个节点、独立 FRP/监控凭据和 30 天回环证书。agent 显式信任该证书，不修改系统
信任。浏览器信任由使用者配置。`Ctrl-C` 结束进程，保留配置和数据。证书过期后在新目录重新初始化。

已有目录不覆盖。可用 `--directory data/demo` 新建安装，启动时换成该目录下的配置。
初始化加 `--http` 可选择回环明文开发。
macOS 上可以验证采集、连接、隧道和页面。

`.env.example` 列出初始化和构建默认值，可复制为 ignored 的 `.env`。这些工具按
默认值 → `.env` → 进程环境变量读取。生成运行配置后不会继续联动。
例如 `FRP_MONITOR_HISTORY_DATA_PATH=history` 会在运行数据目录下启用历史，留空关闭。

## 配置与管理

| 机器 | 配置 | 内容 |
|---|---|---|
| 主控 | `frps.toml` | 原生 frps 配置 |
| 节点 | `frpc.toml`（`-c`） | 与官方 frpc 的写法完全相同，隧道加在这里，连接所属地域的主控 |
| 节点 | `frp-plus-agent.toml`（`--plus-config`） | 汇总机地址、节点令牌、网卡筛选和出口地址查询 |
| 汇总机 | `frp-plus-overview.toml`（`-c`） | 监听、控制库、历史、时区、GitHub 登录和六个地域 |

- 节点的两份配置各管一边。`frpc.toml` 可以直接交给同版本的官方 frpc 使用；专用设置写进原生配置，或反过来，都会被当作未知字段拒绝启动。不带 `--plus-config` 时没有监控，程序等同于原生 frpc。
- 密钥直接写在配置里，没有另外的密钥文件。`frp-plus-agent.toml` 和 `frp-plus-overview.toml` 的权限必须是 0600 或 0640，否则拒绝启动。
- 配置都支持 TOML/YAML/JSON，运行时环境变量通过 FRP 模板显式引用。二进制不自动加载 `.env`。
- 汇总机的配置和节点的专用配置修改后要重启。节点的 `frpc.toml` 沿用原生 reload。

完整示例见[汇总机配置](monitor/README.md#启动配置)、[Agent 配置](agent/README.md)。

- `databaseFile` 指向私有目录中的 SQLite 控制库。
- `historyDataPath` 留空关闭历史，非空即启用内嵌 VictoriaMetrics。`retentionDays`
  默认 7 天，允许 1–365 天，无额外进程或端口。
- `reportIntervalSeconds` 是节点的上报间隔，默认 5 秒，由汇总机在连接时下发。每次上报约 0.8 KB，按 5 秒算每个节点每月约 0.45 GB，按 1 秒算约 2.2 GB；隧道有变化时另加一条状态。
- `timezone` 是今日流量和套餐重置的时区，默认 `Asia/Shanghai`，所有地域共用，与机器的系统时区无关。
- `/admin/` 使用 GitHub OAuth。配置 `githubClientID`、`githubClientSecret`、`githubCallbackURL`、`githubAdminIDs` 四项，或全部留空停用管理登录。回调路径固定为 `/api/admin/v1/auth/github/callback`，在 GitHub 上登记同一个地址。
- `githubAdminIDs` 是 1 至 32 个互异的正整数，填写已核验的 GitHub 数字账户 ID。登录名仅供显示。
- 节点是否公开由一个开关控制。公开的节点连同套餐用量和已填写的费用、到期时间、续费说明一起公开。公开快照另含地域名、允许的主机指标、硬件概况和公开备注。私有备注、IP、主机名、凭据、隧道和上下线记录只在管理端。公开备注、名称、费用和续费说明也需自行脱敏。

### 管理页

| 入口 | 可查看和维护的内容 |
|---|---|
| 工作台 | 全部隧道的速率、累计、连接数和最近一分钟曲线，下方为主机状态、到期日历和提醒 |
| 隧道 | 按地域 → 节点 → 隧道逐层查看。每层都有流量与连接趋势，前三层另有上下线记录 |
| 节点管理 | 按地域、状态筛选节点，生成安装命令，维护名称、备注、费用、套餐、公开范围，轮换令牌、重装、撤销 |

没有隧道编辑器、远程规则写接口、配置审计页或本地分组。过期的节点设置修订号返回冲突，先重新读取再保存。节点令牌在安装时直接写到节点上，不经过管理页；轮换时新令牌只展示一次。安装命令里的安装密钥也只在生成时展示一次，遗失后重新生成。撤销会删除节点资料、账本和上下线记录。需要保留记录的转出节点应改为私有并轮换令牌。

### 隧道观测

隧道使用原生 `[[proxies]]`、`[[visitors]]`、`includes` 或原生 Store，写在节点的 `frpc.toml` 里，通过 `frp-plus-agent verify -c /path/to/frpc.toml` 校验，按原生运行方式 reload 或重启。

节点上报 frpc 是否连上主控，以及每条隧道的状态、失败原因、公网入口、连接数和收发累计。隧道没有变化时不重复发送。

- 计数在节点的转发处进行，连接还开着时就能看到流量，不用等它关闭。覆盖 TCP、HTTP、HTTPS、TCPMux、STCP、XTCP（含直连）、UDP 和 SUDP，统计解密解压后的净荷。
- 接收是主控发往节点的数据，发送是节点发回的数据。累计按隧道名称和类型记录，frpc 断线重连、reload 都接着算，节点程序重启后从零开始。
- UDP 和 SUDP 没有连接数，显示 `—`。HTTP 隧道的连接数是主控到节点的连接数，会被主控复用，不等于访问人数。
- 速率由相邻两次上报求差。节点离线后只显示最后一次上报的累计，不显示速率和连接数。
- 启用历史后，全部、地域、节点和单条隧道都可查 1 小时、6 小时、24 小时及 7 天的趋势。趋势是近似采样，缺失区间留空。隧道按“节点 + 名称”寻址，停用再启用后接续同一条曲线。
- 上下线记录分两类：节点上线、离线，以及 frpc 连上、断开主控。机器离线和隧道断开因此能分清。记录按 30 天和约 10 万条清理。
- 每个节点最多上报 256 条隧道，超出的只报条数。不上报 visitor、本地服务地址和访问者地址。

## 节点出口地址

管理页显示每个节点的出口 IPv4 和出口 IPv6，即节点访问外部服务时对方看到的地址。
在 `frp-plus-agent.toml` 的 `[publicIP]` 里写 `enabled = true` 才开启独立 HTTPS 查询，缺省或关闭时
不请求外部服务，对应节点显示 `—`。IPv4、IPv6 分别连接和退避，正常间隔 30 分钟并有
±10% 随机偏移。单次请求 5 秒、一轮 10 秒，这些时间是固定值，可配置的只有查询源。
使用系统 CA、禁止环境代理和重定向，查询不携带监控凭据。原生启动配置改变后需要重启。

Agent 只上报每个地址族最近一次查到的地址，查询失败时保留上一次的结果。管理目录、
节点搜索和节点详情读取同一份数据。公开 JSON/SSE 不包含地址。查询不会延迟资源采样，
也不刷新指标时间。项目不采集本机网卡地址，也不记录监控连接的来源地址。出口地址
不证明入站可达，FRP 访问地址仍来自原生配置、实际注册和监听。

详细选项见 [Agent 配置](agent/README.md#出口地址)。地址只在汇总机内存保留，没有历史。
节点离线后仍显示最近一次上报的地址，建立新连接后由该连接重新上报。

## 节点费用与流量

节点详情维护费用、到期日和续费说明。费用是一栏自由文字，例如“88 CNY / 年”，程序不做计算。到期日历及提醒在工作台，低频的校准和重置收在高级设置中。

### 四种流量

| 名称 | 口径 |
|---|---|
| 系统累计 | 最新有效网卡 lifetime RX/TX，可能随主机、接口变化归零 |
| 今日流量 | 系统计数器差分，按汇总机配置的 `timezone` 在零点划日，默认北京时间 |
| 套餐周期 | 同批系统差分，按每月重置日累计，再加人工校准差额；重置用同一个时区的零点 |
| 隧道流量 | 节点程序在 frpc 转发处计数，从该程序启动时算起，重启后归零 |

四者独立统计，隧道流量不叠加到系统或套餐用量，仅在管理页展示。首次有效采样只建立基线。boot、
接口集合变化或计数回退时重建。基线、今日和周期增量同事务更新。失败回滚，
下次从旧基线继续。跨日/周期的增量按接收时间比例分摊。

### 套餐校准与重置

```text
F(RX, TX) = max(RX, TX) / RX+TX / RX / TX，按所选套餐类型
本周期已用 = F(周期累计 RX, TX) + 校准差额
管理员设置已用 U：校准差额 = U - F(当前周期累计 RX, TX)
```

Max 对整周期累计收发取较大值。手工校准不改原始 RX/TX、今日或系统累计。
切换类型保留当前已用，再按新类型继续累计：例如 RX=100、TX=80，Max 校准为 150，
改为 total 后差额为 -30，已用仍是 150。修改立即应用，过期 `config_revision` 返回冲突。

套餐每月在配置日期的零点重置，时区与今日流量一致，所有地域共用；日期不存在时取月末，
下一月仍使用原配置日期。管理页的“重置套餐周期”只清周期 RX/TX 和差额，保留今日与基线，
之后仍在下一配置日期自动重置。修改重置日只调整下一边界，不清空已用。未提供套餐时默认
无限流量（额度 NULL，显示 ∞），每月 1 日重置。0 为实际零额度。

周期中途接入的节点、主机重启或计数回退时，重建基线之前的那一段流量没有计入，页面不另作标记，
需要时用校准对齐商家面板。TSDB 曲线使用浮点采样，
不能恢复人工校准的精确账本。历史关闭或降级时，SQLite 当前记账继续运行。
汇总机停机期间节点的网卡计数仍在增长，恢复后的第一次上报补齐这段流量；期间重启过的节点会少记重启前的那一部分。重启恢复累计，不恢复在线状态。强制终止可能丢失尚未提交的尾批。

## 全新安装

旧版的节点、令牌、套餐账本和历史不带到新版。旧库只能用旧程序查阅。

1. 每个地域准备一台主控，按[主控](packaging/README.md#主控)安装原版 frps。
2. 准备汇总机，按[汇总机初始化](packaging/README.md#汇总机初始化)填写六个地域并生成配置，按 [nginx 反代](packaging/README.md#nginx-反代与来源限流)对外提供 HTTPS。
3. 在 GitHub 上登记汇总机的回调地址，登录管理页。
4. 在节点管理中选地域、生成安装命令，逐台按[节点接入](packaging/README.md#节点接入)安装。节点程序从汇总机的 `/install/` 下载，和汇总机程序出自同一个发布包。
5. 校验管理员登录、节点首报、公开开关、套餐数值、历史、实际业务转发和上下线记录。

### 从上一版切换

上一版每个地域有自己的 `frp-plus-server`。它的 frps 部分就是原生 frps，新节点程序可以继续连接，所以主控放在最后换，前面任何一步有问题都能用旧主控把节点装回去。

1. **汇总机**：停掉旧的 `frp-plus-overview`，旧程序和 `overview.json` 移走保留，按上面第 2、3 步安装。各地域的 `token` 填现有 `frps.toml` 的 `auth.token`。公开页会先变空，节点换过来后逐个出现。
2. **节点**：先换一个地域。把 `frpc.toml` 里手工加的 `[[proxies]]` 另存，卸载旧程序，执行新的安装命令，再把隧道加回去并重启。隧道只在重装期间中断。备注、费用和套餐在新节点上重新填写。
3. **主控**：某个地域的节点都换完后，停掉 `frp-plus-server`，用同一份 `frps.toml` 启动原版 frps。端口和 token 不变，隧道短暂重连。
4. **收尾**：确认正常后，删除主控上的旧程序、控制库、只给管理页用的 nginx 站点和证书，以及 GitHub 上旧的六个回调地址。

## 多地域部署

方案覆盖六个地域，加一台汇总机，共七台机器：

| 地域 | 示例 `id` | 示例入口 | 接入的设备 |
|---|---|---|---|
| 香港 | `hk` | `hk.example.invalid` | 港澳台 |
| 东京 | `tyo` | `tyo.example.invalid` | 日本、韩国 |
| 西雅图 | `sea` | `sea.example.invalid` | 美洲 |
| 新加坡 | `sin` | `sin.example.invalid` | 东南亚、南亚、大洋洲 |
| 法兰克福 | `fra` | `fra.example.invalid` | 欧洲、中东、非洲 |
| 广州 | `gz` | `gz.example.invalid` | 中国大陆 |
| 汇总机 | 无 | `status.example.invalid` | 所有节点的统计上报 |

`id` 保存在每个节点上，定下后不要改。页面按配置里的顺序排列地域。从配置里去掉一个地域后，它的节点仍在，地域名显示为 `id`，但不能再接入或重装。

接入地域在生成安装命令时选定，按设备所在位置对照上表选择；访问者使用设备所在地域的入口。每个地域的 FRP token 和安装密钥各自独立。这个方案接受单区维护窗口，不提供自动换区或跨区高可用。换地域时在新地域重新接入，旧节点撤销。

汇总机集中了所有节点的 IP、私有备注和六份 FRP token，也是记账的唯一来源：

- 备份只剩一处，`ops.py backup` 的结果要保存到本机之外，按[一致备份与恢复](packaging/README.md#一致备份与恢复)演练。
- 停机期间看不到统计，不能接入新节点；隧道不受影响，恢复后流量补记，历史曲线缺一段。
- 建议放在到中国大陆和到海外都稳定的地点。最多接入 1,024 个节点。

### 端口与入口

| 机器 | 监听 | 默认值 | 是否对外 | 用途 |
|---|---|---|---|---|
| 主控 | frps 控制端口 | TCP 9737 | 对外 | 节点登录和建立隧道，六个地域统一 |
| 主控 | 业务端口 | 按地域登记 | 对外 | 各隧道的 `remotePort`，防火墙只开放登记过的范围 |
| 主控 | HTTP 业务入口 | `127.0.0.1:18081`（`vhostHTTPPort` 示例） | 仅回环 | 有 HTTP 隧道时才需要，由主控上的 nginx 反代 |
| 汇总机 | HTTPS | TCP 443（nginx） | 对外 | 公开页、管理页、SSE、节点注册和上报；`/install/` 下的安装脚本和节点程序由 nginx 直接提供 |
| 汇总机 | 程序端口 | `127.0.0.1:7402`（`FRP_MONITOR_PORT`） | 仅回环 | 网页和接口 |

- 主控不再需要域名证书、443 端口和 GitHub 登录。只有 HTTP 隧道要用地域泛域名时才配证书，例如 `*.hk.example.invalid` 转发到受保护的 `vhostHTTPPort`，保留 Host，配合 `subDomainHost = "hk.example.invalid"`，见[业务泛域名模板](packaging/nginx-vhost.conf.example)。
- 汇总机采用[随包的反代模板](packaging/README.md#nginx-反代与来源限流)。`/agent/v1/ws` 支持 WebSocket，`/events/public` 禁用缓存及缓冲。

### 设备接入

在汇总机的管理页“节点管理 → 接入节点”选择地域、生成安装命令，在设备上执行，需要 root 或 sudo 权限。Linux 和 Apple 芯片的 Mac（macOS 15 起）用同一条命令，Mac 上用平时的用户执行：

```sh
curl -fsSL https://status.example.invalid/install/agent.sh | sh -s -- https://status.example.invalid <安装密钥>
```

脚本从汇总机下载节点程序，凭安装密钥注册；汇总机新建一个属于该地域的节点，发回只属于它的令牌和该地域 frps 的地址、端口、token；脚本随后写好配置并启动 `frp-plus-agent` 服务。步骤、前提和卸载见[节点接入](packaging/README.md#节点接入)。

- 安装密钥每个地域一把，长期有效，可以在多台设备上反复使用，密钥决定接入哪个地域。它只能注册新节点，读不到监控数据，也不能冒充已有节点。泄露或人员变动时在管理页重新生成，旧密钥立即失效，已接入的节点不受影响。
- 已有的节点失联、卸载过或要换机器时，在节点详情里生成重装命令，装好后仍是原来的编号和地域，设置、套餐账本和历史都保留。重装命令只对这一个节点有效，一小时内可用，只能用一次。
- 注册的回复里带着该地域的 FRP token，和该地域每台已接入的设备拿到的是同一份。拿到安装密钥的人因此也能在该地域的 frps 上登录和开隧道。安装密钥泄露后，除了重新生成，还要核对节点列表里有没有不认识的节点，并决定是否更换 FRP token；更换时改主控的 `frps.toml`、汇总机配置里该地域的 `token`，以及该地域所有节点的 `frpc.toml`。
- 每台设备有自己的节点令牌，在节点详情里单独轮换或撤销。撤销只切断上报，不切断隧道：隧道用的是该地域共用的 FRP token。
- 新节点的名称是设备的主机名，默认公开，装好后主机名就出现在公开页上。主机名不适合公开的设备，安装前先改主机名，或装好后立即在节点详情里改名、改为私有。
- `clientID` 是 `node-<节点编号>`，全局唯一且稳定。

生成的两份配置如下，域名、端口和编号以实际为准。`/opt/frp-plus-agent/frpc.toml`：

```toml
serverAddr = "hk.example.invalid"
serverPort = 9737
clientID = "node-12"
loginFailExit = false
auth.method = "token"
auth.token = "<该地域的 FRP token>"
```

`/opt/frp-plus-agent/frp-plus-agent.toml`：

```toml
endpoint = "wss://status.example.invalid/agent/v1/ws"
token = "<这个节点的令牌>"
```

`loginFailExit = false` 允许 FRP 登录失败时监控继续上报。主机指标采集支持 Linux amd64、arm64 和 macOS，各字段的口径见 [Agent](agent/README.md#采集器)。

Mac 上的 `frpc.toml` 另有两行 `log.*`，日志写在 `/opt/frp-plus-agent/logs/`，见[在 Mac 上](packaging/README.md#在-mac-上)。

### 广州地域

- **用途**。广州主控只接入中国大陆的设备，访问者使用广州入口，不用它为其他地域的业务做跨境转发。云厂商对内网穿透类服务的条款事先核对。
- **网页入口**。主控不对外提供网页，不涉及 443 上的备案要求。以后在广州开 HTTP 隧道时，需要按云厂商要求使用已完成备案和接入的域名。
- **上报**。广州节点跨境向汇总机上报。链路中断时节点显示离线，隧道和用量累计不受影响，恢复后补记。
- **数据范围**。广州节点的主机指标、主机名、出口 IP、隧道名称和私有备注都会传到汇总机并保存在那里。上线前按当地要求核对，不希望出境时不要接入。

## 信任边界

每类输入只在它进入系统的那一处校验一次。校验通过后，内层代码按下表最后一栏使用，不再重复检查。新增代码先确定输入属于哪一行，再决定写不写检查。

| 来源 | 是否可信 | 校验位置 | 校验内容 | 内层可以假定 |
|---|---|---|---|---|
| 公网访客：页面、公开 API、公开 SSE | 不可信 | nginx；汇总机的 HTTP 入口 | nginx 按来源限流。入口检查方法、路径和参数，只输出公开开关允许的白名单字段 | 访客读到的只有公开投影 |
| 待接入的机器：节点注册 | 持有安装密钥或某个节点的重装密钥才受理，内容不可信 | nginx；`/agent/v1/enroll` | nginx 按来源限流。密钥摘要比对；节点名称的长度和字符；节点总数上限 | 安装密钥属于一个地域，一次只新增一个默认配置的节点，读不到数据，也不能冒充已有节点。重装密钥只能接替它所属的节点，限时且只能用一次 |
| Agent 的监控连接 | 凭据可信，内容不可信 | `/agent/v1/ws` 握手；[共享协议](shared/README.md)的帧校验 | 令牌摘要比对；帧大小、字段范围、隧道数量和名称；每个节点只认最新一条连接 | 帧属于令牌对应的节点，数值在协议范围内。一个节点只能影响自己的数据 |
| 出口地址查询服务 | 不可信 | Agent 的地址查询；汇总机收到地址帧时再校验一次 | 系统 CA，禁止重定向和代理；结果须为同族公网地址 | 记录下来的地址是公网地址 |
| 管理员浏览器 | 登录后可信，请求来源不可信 | 管理 API 入口 | 会话、同源、CSRF；请求体严格解析，业务取值校验 | 输入合法。管理员不是攻击者 |
| GitHub | 身份可信 | OAuth 回调 | state、PKCE、数字 ID 白名单 | 会话对应一个已授权的账户 |
| 反向代理 nginx | 可信 | 无 | 汇总机不读取转发头，没有来自反代的输入需要校验 | 公网部署时汇总机程序只监听回环，按来源限流由 nginx 完成 |
| 本机文件系统：配置（含密钥）、控制库、历史目录、证书 | 可信，只有 root 和服务账户能读 | 进程启动时 | 专用配置和数据目录的权限，用来发现部署失误 | 运行期间不被他人改写。库里的数据都是本程序写入的 |
| 运维者和运维脚本 | 可信 | 脚本参数、`verify` | 防误操作：格式、路径、备份校验和 | 参数表达的就是运维者的意图 |
| 同进程的原生 frpc | 可信 | 无；隧道名称和错误文字在上报前整理成协议允许的文本 | 无 | 可能还没登录主控 |
| 各地域的 frps | 不连接 | 无 | 汇总机只把配置里的地址和 token 发给节点，不与 frps 通信 | 无 |
| 构建输入：上游 FRP、Go 模块、npm 包 | 按内容摘要信任 | 构建时 | 固定提交、`go.sum`、`package-lock.json` | 通过摘要校验的源码即预期源码 |

### 检查的去留

保留：

- 面向不可信来源的校验，放在上表的校验位置。
- 环境故障的处理：磁盘、网络、时区数据、上游不可达。这类故障与信任无关，一定会发生。
- 启动时一次性的部署自检。成本低，能直接指出配置错误。
- 监控与原生转发的隔离。两者在节点上同进程，监控代码的故障和阻塞不得影响转发：后台协程的 panic 兜底、转发路径上只有原子计数都属于这一条。
- 撤销凭据立即生效、令牌只存摘要、公开字段白名单、流量的精确整数记账。

不写：

- 防备可信方作恶的检查。例如运行期反复核对文件类型和符号链接，或防备数据库被绕过本程序改写。
- 上一层已经排除的状态。例如入库前校验过的值，读出后再校验一遍。
- 另一层负责的事。例如按来源限流属于 nginx，程序只保留保护自身的总量上限。
- 为结果不确定准备的补救。先让结果确定，例如管理写入不随请求取消，而不是事后推断是否提交。
- 对历史版本的兼容。只支持全新安装：不写迁移，不读旧库、旧备份和旧配置字段，汇总机和 Agent 不做跨版本协商。控制库的表结构每改一次，版本号加一，其他版本的库和备份在启动、恢复时直接拒绝。

现有代码里还有超出本节约定的检查，清理进度和剩余任务见 [R-01 至 R-10](todo.md#9-按信任边界精简2026-12-17)。

## 模块与职责

[Agent](agent/README.md) · [汇总机](monitor/README.md) · [共享协议](shared/README.md) · [网页](web/README.md) · [上游补丁](patches/README.md) · [构建工具](scripts/README.md) · [发布与恢复](packaging/README.md)

## 构建与验证

固定源码身份见 [upstream.lock](upstream.lock)。[补丁](patches/README.md) 只修改 frpc 的必要
接入点，frps 不改。Overlay 映射 `agent/monitor/shared/web`。源码缓存不提交。运行程序不需要
Node.js、独立 TSDB 或外部网页资源。

```sh
python3 scripts/frp.py test
python3 -m unittest discover -s tests -p '*test*.py'
node --test web/tests/*.test.mjs
python3 scripts/frp.py build --native
python3 tests/build_original.py
B=dist/darwin-arm64; O=.cache/original/bin/darwin-arm64
python3 tests/smoke.py --agent $B/frp-plus-agent --server $O/frps
python3 tests/monitor_smoke.py --agent $B/frp-plus-agent --frps $O/frps --overview $B/frp-plus-overview --history
python3 tests/regions_smoke.py --agent $B/frp-plus-agent --frps $O/frps --overview $B/frp-plus-overview
python3 scripts/frp.py package
```

示例二进制路径适用于 Apple Silicon。其他机器使用本机目标路径。`package` 构建
Linux amd64/arm64 的汇总机程序，以及 Linux amd64/arm64、macOS arm64 的节点程序，并附源码身份、校验和、SQLite schema、初始化/备份工具和许可证。
与原版 FRP 的互通、真实采样和故障恢复方法见 [tests/README.md](tests/README.md)。

生成物与依赖放 ignored 的 `.cache/`、`data/`、`dist/`。公开 Git 仅保存脱敏示例。
真实运行配置、密钥、地址与机器采样不提交。来源和许可统一维护于
[THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)，原始许可随发布包保留。
