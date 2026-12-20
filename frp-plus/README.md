# frp-plus

frp-plus 在固定的 [FRP v0.72.1](upstream.lock) 上提供独立主机监控和只读的 FRP 连接视图。每个地域单独运行一个主控。转发规则保存在设备的原生 frpc 配置中，监控通过独立的 HTTPS / WSS 连接传输。

| 程序 | 运行位置 | 职责 |
|---|---|---|
| `frp-plus-agent` | 被监控主机 | 原生 frpc、主机采集和公网地址查询 |
| `frp-plus-server` | 独立地域主控 | 原生 frps、注册表观测、节点管理、SQLite 账本和可选 VictoriaMetrics 历史 |
| `frp-plus-overview` | 独立汇总机 | 只读汇总各地公开节点，按地域筛选和转发历史查询 |

三个程序各自独立启动。保留上游 Dashboard、wire v1/v2、文件、includes、原生 Store 与 reload。业务 FRP 和监控凭据分开。普通 frpc 能出现在 FRP 连接页，无须安装主机监控。

## 线上部署状态

本文描述本地源码。仓库最近一次上线记录为 2026-10-04，主控地址显示调整对应 `b00ab2f`，Agent 延续 `e635035`，控制库为 v12。原始记录可在 `git show e88ebf5:frp-plus/README.md` 中查看。上游 v0.72.1、v14、后台精简和多地域部署尚未切换生产。

本版本不兼容任何历史版本，不支持从旧版原地升级，上线方式是[全新安装](#全新安装)。新主控只打开空库或 v14 库，遇到其他版本的控制库会拒绝启动，不做迁移；其他版本的备份也不能恢复。

### 上游 v0.72.1

- 上游 [v0.72.1](https://github.com/fatedier/frp/releases/tag/v0.72.1) 修复了 frps 在登录前处理多路复用连接的[资源耗尽问题](https://github.com/fatedier/frp/security/advisories/GHSA-m5jp-qc7p-f2f6)。
- [v0.72.0 引入的选项](https://github.com/fatedier/frp/releases/tag/v0.72.0)按需配置。两端的 `metricsServer.port` 默认为 0，Plus 主控采集无需打开该端口。frpc 的 `transport.tls.useSystemCa = true` 会启用系统证书校验，指定 `trustedCaFile` 时将私有 CA 加入系统信任池。该选项只作用于原生连接，监控 WSS 仍使用自己的证书配置。

## 快速开始

在本目录执行以下命令。准备 Python 3.11+、Git、Go 1.26.6+、Node.js/npm 和 OpenSSL。

```sh
python3 scripts/frp.py build --native
python3 scripts/local.py init
B="$PWD/dist/darwin-arm64"
"$B/frp-plus-server" -c data/local/server.toml
"$B/frp-plus-agent" -c data/local/agent.toml
```

两个程序各占一个终端。示例路径以 Apple Silicon 为例，其他机器换成 `build --native` 返回的目录。
默认访问 `https://127.0.0.1:17401/`。初始化在 ignored 的 `data/local/` 生成私有控制库、
数字 ID 节点、独立 FRP/监控凭据和 30 天回环证书。agent 显式信任该证书，不修改系统
信任。浏览器信任由使用者配置。`Ctrl-C` 结束进程，保留配置和数据。证书过期后在新目录重新初始化。

已有目录不覆盖。可用 `--directory data/demo` 新建安装，启动时把 `-c` 指向该目录下的两份配置。
初始化加 `--http` 可选择回环明文开发。
macOS 可验证连接和页面，Linux 专属采集字段显示未知。

`.env.example` 列出初始化和构建默认值，可复制为 ignored 的 `.env`。这些工具按
默认值 → `.env` → 进程环境变量读取。生成运行配置后不会继续联动。
例如 `FRP_MONITOR_HISTORY_DATA_PATH=history` 会在运行数据目录下启用历史，留空关闭。

## 配置与管理

两端分别共用 FRP 的单一配置文件，通过 `-c` 加载，支持 TOML/YAML/JSON。
监控使用 `monitor` / `telemetry` 段，运行时环境变量通过 FRP 模板显式引用。
二进制不自动加载 `.env`，启动配置修改后重启。规则和完整示例见
[主控配置](monitor/README.md#配置加载)、[Agent 配置](agent/README.md)。

- 主控 `databaseFile` 指向私有目录中的 SQLite 控制库。
- `historyDataPath` 留空关闭历史，非空即启用内嵌 VictoriaMetrics。`retentionDays`
  默认 7 天，允许 1–365 天，无额外进程或端口。
- `/admin/` 使用 GitHub OAuth。配置 `githubClientID`、`githubClientSecretFile`、`githubCallbackURL`、`githubAdminIDs` 四项，或全部留空停用管理登录。回调路径固定为 `/api/admin/v1/auth/github/callback`。Secret 放在 0600 文件。
- `githubAdminIDs` 是 1 至 32 个互异的正整数，填写已核验的 GitHub 数字账户 ID。登录名仅供显示。初始化工具使用 `FRP_GITHUB_ADMIN_IDS`，以英文逗号分隔。已有安装直接修改私有 `server.toml` 并重启。
- 节点是否公开由一个开关控制。公开的节点连同套餐用量和已填写的费用、到期时间、续费说明一起公开。公开快照另含允许的主机指标、硬件概况和公开备注。私有备注、IP、主机名、凭据、代理明细和连接事件限于所属地域的管理端。公开备注、名称、费用和续费说明也需自行脱敏。

### 管理页

| 入口 | 可查看和维护的内容 |
|---|---|
| 工作台 | 首屏显示 frps 当前连接、收发量、速率和最近一分钟曲线。下方为主机状态、到期日历和提醒 |
| FRP 连接 | 按当前 frps → 已注册 frpc → 代理逐层查看。三层各有流量与连接趋势，前两层另有 frpc 上下线记录 |
| 节点管理 | 添加、名称与地址、主机资料、公开及私有备注、费用、套餐、公开范围、令牌一次性展示与轮换、撤销 |

主控没有 Proxy / Visitor 编辑器、远程规则写接口、配置审计页、节点绑定、本地分组或独立隧道历史页。过期的节点设置修订号返回冲突，先重新读取再保存。令牌只展示一次，遗失后在节点管理中轮换。撤销会删除节点资料和账本。需要保留记录的转出节点应改为私有并轮换令牌。

### 转发与观测

设备使用原生 `[[proxies]]`、`[[visitors]]`、`includes` 或原生 Store。通过 `frp-plus-agent verify -c /path/to/agent.toml` 校验，按原生运行方式 reload 或重启。监控配置需重启进程。原生 Dashboard 的权限和写入能力仍由上游配置决定。

主机按监控令牌识别。Agent 的上报不带 frpc 的连接状态和代理数量，节点页面也不显示这些。FRP 的连接和代理信息只来自本进程的 frps 注册表，按 `serverID`、`user`、`clientID` 区分客户端。缺少原生 `clientID` 时使用临时运行标识，重连后可能改变。不会按名称或 IP 推断节点归属。

- 当前连接、收发累计及可用速率按 frpc 方向显示。累计只加总当前代理实例，实例重建或退出会改变总数。连接时长按本次登记时间计算。入口是监听或域名信息，不能证明公网可达。
- TCP 等流式代理持续统计字节和并发。UDP 只统计数据报载荷，SUDP 只观察连接，XTCP 的直连数据由两端传输。不可观测的值显示 `—`，部分覆盖显示条数。同一在线会话连续两次无代理时速率为 0。跨实例、计数回退或采样间隔异常时不计算速率。
- 已启用历史时，主控、客户端和代理可查 1 小时、6 小时、24 小时及 7 天的流量与连接趋势。时序是近似采样，缺失区间留空。SQLite 保留客户端上下线记录，按 30 天和约 10 万条清理，采集窗口溢出会标示缺少的条数。
- 代理趋势按“客户端 + 代理名称”记录，代理重新登记后接续同一条曲线，不保存历次登记和代理的登记、关闭事件。每次采样按名称顺序最多记录 1,024 条代理，名称超过 256 字节的代理没有单独的趋势，两者仍计入客户端和主控的汇总。

## 节点出口地址

管理页显示每个节点的出口 IPv4 和出口 IPv6，即节点访问外部服务时对方看到的地址。
Agent 的 `[telemetry.publicIP] enabled = true` 显式开启独立 HTTPS 查询，缺省或关闭时
不请求外部服务，对应节点显示 `—`。IPv4、IPv6 分别连接和退避，正常间隔 30 分钟并有
±10% 随机偏移。单次请求 5 秒、一轮 10 秒，这些时间是固定值，可配置的只有查询源。
使用系统 CA、禁止环境代理和重定向，查询不携带监控凭据。原生启动配置改变后需要重启。

Agent 只上报每个地址族最近一次查到的地址，查询失败时保留上一次的结果。管理目录、
节点搜索和节点详情读取同一份数据。公开 JSON/SSE 不包含地址。查询不会延迟资源采样，
也不刷新指标时间。项目不采集本机网卡地址，也不记录监控连接的来源地址。出口地址
不证明入站可达，FRP 访问地址仍来自原生配置、实际注册和监听。

详细选项见 [Agent 配置](agent/README.md#出口地址)。地址只在主控内存保留，没有历史。
节点离线后仍显示最近一次上报的地址，建立新连接后由该连接重新上报。

## 节点费用与流量

节点详情维护费用、到期日和续费说明。费用是一栏自由文字，例如“88 CNY / 年”，程序不做计算。到期日历及提醒在工作台，低频的校准和重置收在高级设置中。

### 四种流量

| 名称 | 口径 |
|---|---|
| 系统累计 | 最新有效网卡 lifetime RX/TX，可能随主机、接口变化归零 |
| 今日流量 | 系统计数器差分，按主控机器系统时区的日历零点划日，支持夏令时 |
| 套餐周期 | 同批系统差分，按每月重置日累计，再加人工校准差额；重置同样取主控机器系统时区的零点 |
| FRP 隧道流量 | 当前 frps 代理实例的收发量，重建后单独计数 |

四者独立统计，FRP 流量不叠加到系统或套餐用量，仅在管理页展示。首次有效采样只建立基线。boot、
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

套餐每月在配置日期的零点重置，时区取主控机器的系统时区，与今日流量一致；日期不存在时取月末，
下一月仍使用原配置日期。管理页的“重置套餐周期”只清周期 RX/TX 和差额，保留今日与基线，
之后仍在下一配置日期自动重置。修改重置日只调整下一边界，不清空已用。未提供套餐时默认
无限流量（额度 NULL，显示 ∞），每月 1 日重置。0 为实际零额度。

周期中途接入的节点、主机重启或计数回退时，重建基线之前的那一段流量没有计入，页面不另作标记，
需要时用校准对齐商家面板。TSDB 曲线使用浮点采样，
不能恢复人工校准的精确账本。历史关闭或降级时，SQLite 当前记账继续运行。
重启恢复累计，不恢复在线状态。强制终止可能丢失尚未提交的尾批。

## 全新安装

旧版的节点、令牌、套餐账本和历史不带到新版。旧库只能用旧程序查阅。

1. 停掉旧服务，把旧程序、服务单元、配置、凭据、SQLite 和历史目录整套移到别处保留。
2. 按[服务端初始化](packaging/README.md#服务端初始化)用新版发布包建立新的运行目录。配置、控制库、FRP 认证材料和证书引用都由初始化工具重新生成，不沿用旧文件。
3. 在节点管理中重新创建节点，逐台用 [agent-init](packaging/README.md#agent-接入) 生成配置并接入。主控和 Agent 使用同一版本的发布包。
4. 校验管理员登录、节点首报、公开开关、套餐数值、历史、实际业务转发和连接事件。
5. 需要退回时停掉新进程，把第 1 步保留的整套旧目录和旧程序放回原处。旧程序不能打开 v14 库。

## 多地域部署

方案覆盖六个地域：广州、香港、东京、圣何塞、伦敦、新加坡。每个地域一台独立主控，另外单独准备一台 Overview，共七台机器；现有设备池只运行 Agent 和原有业务。每个地域有独立的控制库、历史目录、FRP 认证材料、节点令牌和管理会话，互不共享；GitHub OAuth App 可以由同一根域下的地域共用。单个主控最多 1,024 个监控节点。

```mermaid
flowchart LR
    subgraph R[每个地域各一套]
        D[设备 frp-plus-agent] -->|FRP 隧道 TCP 9737 + 监控 WSS 443| S[frp-plus-server]
        V[访问者] -->|本地域的域名| S
    end
    HK[香港主控] & TYO[东京主控] & SJC[圣何塞主控] -->|/api/public/v1/nodes| O[frp-plus-overview]
    SIN[新加坡主控] & LON[伦敦主控] & GZ[广州主控] -->|/api/public/v1/nodes| O
    O --> P[总览页面]
```

| 地域 | 固定编号 | 示例入口 | 接入的设备 | 上线批次 |
|---|---|---|---|---|
| 香港 | 1 | `hk.example.invalid` | 港澳台 | 一：接替原主控，沿用原 `serverID` 和入口，全新安装 |
| 东京 | 2 | `tyo.example.invalid` | 日本、韩国 | 二：新建独立库，为转入节点单独发放凭据 |
| 圣何塞 | 3 | `sjc.example.invalid` | 美洲 | 二：新建独立库，先用一台设备验证跨区迁移 |
| 新加坡 | 4 | `sin.example.invalid` | 东南亚、南亚、大洋洲 | 三：新建独立库 |
| 伦敦 | 5 | `lon.example.invalid` | 欧洲、中东、非洲 | 三：新建独立库 |
| 广州 | 6 | `gz.example.invalid` | 中国大陆 | 四：先完成[广州地域](#广州地域)的核查 |
| Overview | 无 | `status.example.invalid` | 不接入设备 | 一：先只接香港，之后每上线一个地域加一项 |

固定编号是 Overview 里节点 ID 的前缀，定下后不能改给其他地域。示例入口是文档占位值。

### 每个地域一个主控

接入地域由管理员首次分配并固定，按设备所在位置对照上表选择；访问者使用设备所在地域的入口。主控只观测本进程的 frps，外部独立 frps 继续单独维护。业务转发和直接上报在本地域完成，经允许的公开数据可由 Overview 跨地域读取。汇总机停机不影响任何地域的隧道或采集。这个方案接受单区维护窗口，不提供自动换区、双写或跨区高可用。

每个地域各准备一份：

| 项目 | 内容 |
|---|---|
| 机器 | 一台 Linux amd64 或 arm64，规格按节点数、业务并发和历史保留期核对 |
| 域名与证书 | 一个精确域名和匹配的证书；需要 HTTP 业务时再加地域泛域名和证书 |
| GitHub OAuth App | 回调为 `https://<地域域名>/api/admin/v1/auth/github/callback`。同一根域下的地域可以[共用一个 App](#github-登录)，根域不同的单独注册；管理员数字账户 ID 各地域可以相同 |
| `serverID` | 每个地域一个固定值，例如 `hk`、`tyo`；香港沿用原值 |
| 凭据 | FRP token 和节点令牌由该地域的初始化工具和管理页生成，不跨地域复用 |
| 时区 | 今日流量和套餐重置按主控机器的系统时区划日。六台主控分属六个时区，安装前定好每台的时区（建议用当地时区），之后保持不变 |
| 备份 | `ops.py backup` 的结果保存到本机之外，按[一致备份与恢复](packaging/README.md#一致备份与恢复)演练 |

### GitHub 登录

管理登录在各地域主控上完成，会话只在该地域有效，六个地域各登录一次。Overview 没有登录，在汇总机上配置 OAuth 不起作用。

同一根域下的地域可以共用一个 GitHub OAuth App：

- GitHub 上登记的回调地址填根域上的固定路径，例如 `https://example.invalid/api/admin/v1/auth/github/callback`。
- 各主控填同一个 Client ID 和同一份 Client Secret。`FRP_GITHUB_CALLBACK_URL` 仍填本地域自己的地址，例如 `https://hk.example.invalid/api/admin/v1/auth/github/callback`。
- 按 [GitHub 文档](https://docs.github.com/en/apps/oauth-apps/building-oauth-apps/authorizing-oauth-apps)，回调地址的主机匹配不计子域名，端口和路径必须一致。上线前在第一批地域用真实登录验证，不通过时改回每个地域单独注册。
- 同一份 Secret 保存在多台主控上。任何一台泄露都要在 GitHub 重新生成，并在所有共用的主控上更换。
- 根域不同的地域单独注册，例如使用单独备案域名的广州入口。

### 端口与入口

| 监听 | 默认值 | 是否对外 | 用途 |
|---|---|---|---|
| frps 控制端口 | TCP 9737（`FRP_SERVER_PORT`） | 对外 | 设备上的 frpc 登录和建立隧道，六个地域统一 |
| HTTPS | TCP 443（nginx） | 对外 | 公开页、管理页、SSE 和 Agent 的监控 WSS，反代到监控端口 |
| 监控端口 | `127.0.0.1:17401`（`FRP_MONITOR_PORT`） | 仅回环 | 主控的网页和接口 |
| 业务端口 | 按地域登记 | 对外 | 各代理的 `remotePort`，防火墙只开放登记过的范围 |
| HTTP 业务入口 | `127.0.0.1:18081`（`vhostHTTPPort` 示例） | 仅回环 | 地域泛域名的 HTTP 业务，由 nginx 反代 |
| Overview | `127.0.0.1:7402` | 仅回环 | 只在汇总机上，由 nginx 的 443 反代 |

- 地域精确域名的 HTTPS 443 转发到 `127.0.0.1:17401`。`/agent/v1/ws` 支持 WebSocket，`/events/public` 禁用缓存及缓冲。管理登录的 GitHub 回调必须属于该地域。
- 原生 FRP 控制入口默认为 TCP 9737，取自 `.env` 的 `FRP_SERVER_PORT`，初始化服务端和 Agent 时写进各自的配置。业务端口按地域登记和授权。需要 HTTP 业务时，为地域泛域配置 DNS 和相应证书。例如 `*.hk.example.invalid` 转发到受保护的 `vhostHTTPPort`，保留 Host，配合 `subDomainHost = "hk.example.invalid"`。迁移后业务域名可能改变。
- Overview 单独监听回环 7402。采用[随包的反代模板](packaging/README.md#nginx-反代与来源限流)，按需将各主控公开接口限制到汇总机的出口地址，并为总览本身设置访问策略。多个访客的历史查询共享汇总机来源配额。
- 汇总机每 2 秒向六个主控各请求一次公开快照。建议放在到中国大陆和到海外都稳定的地点，例如香港，并与香港主控分开，香港主控维护时总览仍然可用。配置从[六地配置示例](packaging/overview.example.json)复制，只保留已上线的地域。

### 设备接入

先在所属地域的节点管理中创建节点并保存一次性令牌。使用 [agent-init](packaging/README.md#agent-接入) 生成初始配置。下面是对应的示意片段，文件路径和域名均须替换。

```toml
serverAddr = "hk.example.invalid"
serverPort = 9737
clientID = "device-0001"
loginFailExit = false
auth.method = "token"
auth.tokenSource.type = "file"
auth.tokenSource.file.path = "/var/lib/frp-plus/frp.token"

[telemetry]
enabled = true
endpoint = "wss://hk.example.invalid/agent/v1/ws"
tokenFile = "/var/lib/frp-plus/agent.token"
```

推荐同一地域同一用户下使用唯一且稳定的 `clientID`，便于重连后查询连续历史。`loginFailExit = false` 允许 FRP 登录失败时监控继续上报。主机指标采集面向 Linux amd64 和 arm64。

### 广州地域

广州是唯一的中国大陆地域，排在最后一批。下面几项核查通过后再上线，未通过时其余五个地域照常运行：

- **域名接入**。大陆机房对外提供 443 上的网页，需要按云厂商要求使用已完成备案和接入的域名。广州入口单独确认域名和证书，不默认与其他地域共用同一个根域。
- **GitHub 登录**。管理登录需要管理员的浏览器和广州主控都能访问 `github.com` 与 `api.github.com`。主控一侧只有换取令牌、读取账户两个请求，遵循进程的 `HTTPS_PROXY` 环境变量；直连不稳定时，在测试机上验证为主控设置出站代理的做法，确认不影响 frps 的其他出站。登录不可用只影响管理页，隧道、采集和公开页不受影响。
- **汇总读取**。汇总机跨境读取广州主控的公开快照。链路中断超过 `staleAfterSeconds` 时，总览把广州标记为数据过期，广州本地不受影响。上线前连续观察 `/api/overview/v1/regions` 里广州的状态。
- **数据范围**。广州的设备、凭据、控制库和历史都留在广州主控。离开广州的只有设为公开的节点快照，以及经 Overview 转发的公开历史查询。上线前按当地要求核对公开字段。
- **用途**。广州主控只接入中国大陆的设备，访问者使用广州入口，不用它为其他地域的业务做跨境转发。云厂商对内网穿透类服务的条款事先核对。

### 分批上线与恢复

上线顺序为香港、Overview、圣何塞、东京、新加坡、伦敦、广州。每批在实际入口验收 TLS、WSS、SSE、GitHub 登录与回调、业务访问、凭据隔离和恢复耗时，通过后再做下一批。外部监控检查六个地域入口、总览和 `/api/overview/v1/regions` 中的来源状态。

1. 先在隔离环境验证全新安装与完整恢复，核对凭据、历史和转发。保持同一主控只有一个写入者。
2. 原地域停机并保留整套旧目录，在独立机器上全新安装。可以沿用域名、`serverID` 和证书，节点令牌和 FRP 认证材料重新生成，全部节点重新接入。先让 Overview 只接入这一地。
3. 在新地域以独立空库创建私有试点节点。记录旧节点当期用量和配置，停止旧连接，切换 FRP 与 WSS 两个端点和凭据。新端验证通过后隐藏旧条目再公开新条目。每批验收后再扩容。
4. 原地域的旧历史保留在原库。跨区新节点会有新的全局 ID。手工校准只还原本期已用数值，无法重建双向基线或旧时序。精确账期衔接优先选择重置边界。
5. 单个节点回退时先停新连接，恢复原配置、凭据、入口及原可见性，核对首报与账本后再撤销失败端凭据。地域主控失败按[一致备份与恢复](packaging/README.md#一致备份与恢复)成套还原。演练应计入入口切换和业务重连耗时。

跨地域部署前复核到 GitHub 的访问、数据可见范围、公开字段和当地网络要求。任务状态见 [O-01 至 O-11](todo.md#8-多地域部署与汇总面板2026-12-16)。

## 多主控汇总

Overview 每 2 秒从每个主控的 `/api/public/v1/nodes` 读取公开快照，复用公开首页与详情。每个节点使用 `地域编号 × 10 亿 + 地域内 ID`，同名节点独立。只在 Overview 提供地域筛选。公开历史请求按编号还原到原地域，主控仍会检查公开权限。

`/admin/` 展示地区状态和管理入口。`/api/overview/v1/regions` 给出状态、最近主控生成时间及本地接收时间。重复或倒退的生成时间不会延长有效期。失联时保留最后会话，标记数据过期，不将来源故障推断为主机离线。外部监控应分别检查区域状态和节点状态。详见[汇总服务](overview/README.md)和[六地配置示例](packaging/overview.example.json)。

## 信任边界

每类输入只在它进入系统的那一处校验一次。校验通过后，内层代码按下表最后一栏使用，不再重复检查。新增代码先确定输入属于哪一行，再决定写不写检查。

| 来源 | 是否可信 | 校验位置 | 校验内容 | 内层可以假定 |
|---|---|---|---|---|
| 公网访客：页面、公开 API、公开 SSE | 不可信 | nginx；主控和 Overview 的 HTTP 入口 | nginx 按来源限流。入口检查方法、路径和参数，只输出公开开关允许的白名单字段 | 访客读到的只有公开投影 |
| Agent 的监控连接 | 凭据可信，内容不可信 | `/agent/v1/ws` 握手；[共享协议](shared/README.md)的帧校验 | 令牌摘要比对；帧大小、字段范围；每个节点只认最新一条连接 | 帧属于令牌对应的节点，数值在协议范围内。一个节点只能影响自己的数据 |
| 出口地址查询服务 | 不可信 | Agent 的地址查询；主控收到地址帧时再校验一次 | 系统 CA，禁止重定向和代理；结果须为同族公网地址 | 记录下来的地址是公网地址 |
| 管理员浏览器 | 登录后可信，请求来源不可信 | 管理 API 入口 | 会话、同源、CSRF；请求体严格解析，业务取值校验 | 输入合法。管理员不是攻击者 |
| GitHub | 身份可信 | OAuth 回调 | state、PKCE、数字 ID 白名单 | 会话对应一个已授权的账户 |
| 地域主控，从 Overview 看 | 不可信 | Overview 读取快照处 | TLS、快照结构、节点编号范围、公开字段投影 | 合并后的节点编号不冲突，字段都是公开字段。主控可能失联或重发旧快照 |
| 反向代理 nginx | 可信 | 无 | 主控不读取转发头，没有来自反代的输入需要校验 | 公网部署时主控只监听回环，按来源限流由 nginx 完成 |
| 本机文件系统：配置、密钥文件、控制库、历史目录、证书 | 可信，服务账户独占 | 进程启动时 | 密钥文件和数据目录的权限，用来发现部署失误 | 运行期间不被他人改写。库里的数据都是本程序写入的 |
| 运维者和运维脚本 | 可信 | 脚本参数、`verify` | 防误操作：格式、路径、备份校验和 | 参数表达的就是运维者的意图 |
| 同进程的原生 frps / frpc | 可信 | 无 | 无 | 快照可能暂时取不到 |
| 构建输入：上游 FRP、Go 模块、npm 包 | 按内容摘要信任 | 构建时 | 固定提交、`go.sum`、`package-lock.json` | 通过摘要校验的源码即预期源码 |

### 检查的去留

保留：

- 面向不可信来源的校验，放在上表的校验位置。
- 环境故障的处理：磁盘、网络、时区数据、上游不可达。这类故障与信任无关，一定会发生。
- 启动时一次性的部署自检。成本低，能直接指出配置错误。
- 监控扩展与原生转发的隔离。两者同进程，监控代码的故障和阻塞不得影响转发：后台协程的 panic 兜底、不阻塞转发线程的有界缓冲都属于这一条。
- 撤销凭据立即生效、令牌只存摘要、公开字段白名单、流量的精确整数记账。

不写：

- 防备可信方作恶的检查。例如运行期反复核对文件类型和符号链接，或防备数据库被绕过本程序改写。
- 上一层已经排除的状态。例如入库前校验过的值，读出后再校验一遍。
- 另一层负责的事。例如按来源限流属于 nginx，程序只保留保护自身的总量上限。
- 为结果不确定准备的补救。先让结果确定，例如管理写入不随请求取消，而不是事后推断是否提交。
- 对历史版本的兼容。只支持全新安装：不写迁移，不读旧库、旧备份和旧配置字段，主控和 Agent 不做跨版本协商。控制库的表结构每改一次，版本号加一，其他版本的库和备份在启动、恢复时直接拒绝。

现有代码里还有超出本节约定的检查，清理进度和剩余任务见 [R-01 至 R-10](todo.md#9-按信任边界精简2026-12-17)。

## 模块与职责

[Agent](agent/README.md) · [主控](monitor/README.md) · [共享协议](shared/README.md) · [网页](web/README.md) · [上游补丁](patches/README.md) · [构建工具](scripts/README.md) · [发布与恢复](packaging/README.md)

## 构建与验证

固定源码身份见 [upstream.lock](upstream.lock)。[补丁](patches/README.md) 只修改必要
上游接入点，Overlay 映射 `agent/monitor/shared/web/overview`。源码缓存不提交。运行程序不需要
Node.js、独立 TSDB 或外部网页资源。

```sh
python3 scripts/frp.py test
python3 -m unittest discover -s tests -p '*test*.py'
node --test web/tests/*.test.mjs
python3 tests/smoke.py --agent dist/darwin-arm64/frp-plus-agent --server dist/darwin-arm64/frp-plus-server
python3 tests/monitor_smoke.py --agent dist/darwin-arm64/frp-plus-agent --server dist/darwin-arm64/frp-plus-server --history
python3 tests/overview_smoke.py --agent dist/darwin-arm64/frp-plus-agent \
  --server dist/darwin-arm64/frp-plus-server --overview dist/darwin-arm64/frp-plus-overview
python3 scripts/frp.py package
```

示例二进制路径适用于 Apple Silicon。其他机器使用本机目标路径。`package` 构建
Linux amd64/arm64，并附源码身份、校验和、SQLite schema、初始化/备份工具和许可证。
FRP 互通矩阵、真实采样和故障恢复方法见 [tests/README.md](tests/README.md)。

生成物与依赖放 ignored 的 `.cache/`、`data/`、`dist/`。公开 Git 仅保存脱敏示例。
真实运行配置、密钥、地址与机器采样不提交。来源和许可统一维护于
[THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)，原始许可随发布包保留。
