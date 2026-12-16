# frp-plus

基于 FRP 的主机与隧道监控。节点运行 `frp-plus-agent`（frpc + 采集），主控运行
`frp-plus-server`（frps + API + 网页），各一个进程。原生穿透、Dashboard 和
wire v1/v2 保留；监控使用独立 HTTPS/WSS，不经自身隧道。多个主控可由独立的
`frp-plus-overview` 合并成一个只读总览，见[多地域部署](#多地域部署)和[多主控汇总](#多主控汇总)。

系统采用 SQLite 配置与业务存储、内存实时状态、可选内嵌 VictoriaMetrics 历史和
GitHub 管理登录。当前控制库为 v12，支持从 v4 至 v11 升级，保留节点、凭据和当前流量。
实际部署记录见下文；真实 GitHub 登录及其他验证边界见 [测试说明](tests/README.md)。

项目原名 `frp-monitor`，目录、发布包与程序名称现统一为 `frp-plus`；两个程序为
`frp-plus-agent` 和 `frp-plus-server`。已有安装升级时需更新启动命令中的程序名；
若同时移动安装或数据目录，还需更新配置及 systemd 单元中的绝对路径。
现有 `FRP_MONITOR_*` 环境变量、`--monitor-version`、`monitor` / `telemetry` 配置段、
内部 `extension/frpmonitor` 包路径、历史指标名、Cookie、浏览器存储键及
`.frp-monitor.json` 构建缓存标记继续沿用，以兼容已有配置、历史和本地缓存。

## 线上部署状态

2026-10-04 地址显示调整已上线：主控更新为 `b00ab2f` 的 Linux amd64 构建，新鲜公网
地址直接显示 IP，去掉“ · 公网出口”后缀；悬停提示和地址详情保留来源，过期与本机地址
提示保留。148 项前端测试和 Go 静态资源检查通过，主控本机与公网 HTTPS 资源摘要一致；
实际管理页核验 10 个 IPv4、9 个 IPv6 的后缀均已去掉，详情保留内网与查询来源。
替换前主控完整备份已下载核验，配置、节点身份与套餐设置保留，账本继续累计；Agent
程序保持上一轮构建，10/10 节点 online、fresh、FRP connected。私有证据保存在 ignored
的 `.cache/deployment-ip-label/`。

2026-10-04 本轮统一地址功能已开发并上线：1 个主控和 10 个 Agent 使用产品源码
`e635035` 的 Linux amd64 产物；验收工具固定为 `c583e77`。全部 Agent 显式开启公网
查询，主控只信任实际核对的反代最后一跳。10/10 节点 online、fresh、FRP connected；
10 个 IPv4、9 个 IPv6 公网出口与各主机独立 HTTPS 查询精确一致，另 1 个 IPv6 明确
显示查询不可用。既有内网节点优先显示新鲜公网出口，详情保留原网卡内网地址。

替换前 11 份完整停机备份已下载并核验，其中主控和既有 Store 托管节点使用 format4；
托管节点另保留同路径完整运行目录恢复材料。主控活动配置操作和 Agent journal 为零。
发布后 schema12、节点身份、Store、配置业务数据与账本保留；10 个节点的旧历史窗口
一致，全部有新增持久样本，3 个独立 frps 未改变。本轮没有触发生产回退。

148 项前端、相关 Go race/vet、真实浏览器及 Linux 公网发现/Store/TCP/监控历史验证
通过。本轮使用已有账号完成生产 GitHub 正常登录，实查管理目录及 10 节点地址详情；
公开 JSON/SSE 均无新增私有地址字段。源码、产物摘要和具体验收见
[todo.md](todo.md#7-项目统一-ip-获取与展示2026-10-04)。真实地址、私有备份与部署证据
保存在 ignored 的 `.env.serverlist`、`.cache/deployment-public-ip/`。

2026-10-04 已对一台既有 Agent 显式启用 Store 托管。原安装没有 Proxy、Visitor、include
或 Store，也没有未完成的配置操作，因此直接初始化空 Store，无需迁移对象。停机备份包含
原配置、凭据、安装元数据、程序、BUILD 和服务单元，已下载并核验原始摘要与恢复依赖。
Agent 重启后在线、采样新鲜且 FRP 已连接；托管目录为 0700、文件为 0600，并由服务用户
持有。通过现有管理员会话实查主控页面显示“当前来源可管理”，配置对象为 0，新建 Proxy
与 Visitor 入口可用。此次只调整该 Agent 的 Store、配置管理启动参数与安装标记，程序
和原有连接参数保持不变，10/10 节点在线。真实节点、备份位置和证据仅保存在 ignored 的
`.env.serverlist` 与 `.cache/store-enablement/`。

2026-10-04 后续修复仅将主控更新至 `c1952ea`：在线但未协商 Store 托管能力的节点，
明确提示通过原生配置维护；离线或连接中断仍提示通道暂不可用。主控完整停机备份已下载
校验，schema 保持 v12，10/10 节点和历史存储正常；10 个 Agent 的程序、进程与配置保持
下述三阶段版本，3 个独立 frps 未改变。主控 SHA256 为
`cc3cc8210e6ffbc100c565ad1579d6b73558ff42c081408e333baef620336099`。

2026-10-04 已将 1 个主控和 10 个 Agent 一次性替换为产品源码 `1f9cb5b` 的 Linux amd64
产物，使用 Go 1.26.6 和完整 15 条补丁，G1/G2/G3 均完成本次范围。当前版本包含观察详情、
显式配置事务、审计、隧道历史、保留策略，以及 Agent 和主控的完整依赖、静态模板、
显式外部映射与跨目录恢复。该批次上线时沿用原生文件来源，Store 托管保持关闭；后续
显式启用记录见本节开头。

11 个服务均核对实际运行程序摘要，10/10 节点在线、采样新鲜且 FRP 已连接。本次控制库
保持 v12，完整性检查通过；节点身份、凭据、绑定、分组、套餐和校准保留，流量账本没有
倒退。10 个节点共 2790 个旧历史共同桶一致（每节点 279 桶），全部节点都有新增的持久
样本。同机 3 个独立 `frps.service` 的 PID、启动时间、服务单元和程序未改变。

替换前停止全部 Plus 服务，完成 11 份私有归档的本机下载与校验；主控 format4、
无托管 Agent format2，匹配的旧程序、BUILD 和服务单元随同组清单保留。主控归档中的
一致 SQLite 快照实查活动配置操作为 0；线上 Agent 无 Store/托管 journal。
本次没有触发生产回退，恢复验证在隔离环境执行，不宣称完成生产故障后的整组回退演练。

最终产物在 Linux 完成原生 wire v1/v2、历史开/关监控及主控完整跨目录恢复四项回归。
测试工具来源另固定为 `ba9de07`；完整来源、产物摘要和验证边界见
[todo.md](todo.md#p3-06-发布迁移与阶段验收)。真实地址、路径、凭据和回退索引保存在
ignored 的 `.env.serverlist` 与 `.cache/deployment-run-v3/`。复杂 Linux NAT/P2P、
Linux ARM64 运行与真实账号 GitHub OAuth 登录未执行。

### 首批三阶段版本（2026-10-03）

源码 `ab110d6`、12 条补丁的首批版本已直接替换 1 主控和 10 Agent，将控制库从 v6
升级至 v12 并保留身份、账本及历史。该版包含观察、配置事务、审计、历史与同目录备份；
模板、外部映射和跨目录能力由上述最终版本补齐。首批私有归档及回退记录继续保留。

### 上一版本记录（2026-10-02）

2026-10-02 主控已升级至提交 `da9600f`，2026-10-03 完成验收。首页工具栏移除搜索框和
排序控件，卡片与表格保持服务端节点顺序，列表底部说明行已移除；顶栏搜索及快捷键保留。
管理入口使用中心镂空的实心齿轮；网络情况右上角显示“2 秒刷新”，卡片宽屏每行 4 个，窄屏按断点自适应。
公共顶栏内层保持 48px，随页面正常滚动；首页卡片/表格切换位于刷新按钮前。
三页页脚统一版权文案和 GitHub 项目链接，短页面仍贴底。
Linux amd64 产物从该提交的隔离源码构建，沿用上次生产 Go/Node/npm 工具链；
Agent 构建产物与上次逐字节一致，本次未更新或重启 Agent，已有独立 FRP 进程保持运行。

主控服务运行正常并保持开机启动。本次无协议、数据库或配置迁移；节点、分组、凭据、
流量账本和历史数据保留，数据库完整性、外键、业务配置摘要及凭据哈希检查通过。
升级前已完成包含运行数据和服务单元的完整冷备，旧发布版本与回退记录保留。

上线验收：10/10 节点在线、采样新鲜、FRP 连接与归属正常，历史存储 ready 且无丢样。
28 项页面资源通过主控本机及公网 HTTPS 的发布清单哈希比对，HTML 以实际 Handler
组合后的响应为基准。公网历史接口首次校验遇到一次 TLS 连接中断，重试后全部通过。
线上浏览器检查首页 1280px、390px 布局：工具栏搜索/排序和列表说明行均已移除；
顶栏搜索、快捷键、清除搜索、重置筛选后的焦点、卡片/表格切换及刷新正常。
宽屏四列、手机单列，无整页或工具栏横向溢出，控制台及本次启动后的服务日志无错误。
GitHub 登录入口配置检查通过；管理私有交互在隔离 fixture 验收，未执行真实账号 OAuth 登录。
78 项前端测试及 Web Go 测试通过，隔离发布源码亦通过生产工具链的 Web Go 测试。
服务器地址、发布与备份路径、校验和及操作记录仅保存在 ignored 的 `.env.serverlist`
和 `data/deploy-da9600f/`，不进入公开 Git。

## 快速开始

在本目录执行，需要 Python 3.11+、Git、Go 1.26.6+、Node.js/npm 和 OpenSSL：

```sh
python3 scripts/frp.py build --native
python3 scripts/local.py init
python3 scripts/local.py run
```

默认访问 `https://127.0.0.1:17401/`。初始化在 ignored 的 `data/local/` 生成私有控制库、
数字 ID 节点、独立 FRP/监控凭据和 30 天回环证书；agent 显式信任该证书，不修改系统
信任。浏览器信任由使用者配置。`Ctrl-C` 结束进程，保留配置和数据。

已有目录不覆盖。可用 `--directory data/demo` 新建安装，运行时指定同一目录。
初始化加 `--http` 可选择回环明文开发；加 `--probes` 可授权本机 FRP 端口的 TCP 探测。
macOS 可验证连接和页面，Linux 专属采集字段显示未知。

`.env.example` 列出初始化和构建默认值，可复制为 ignored 的 `.env`。这些工具按
默认值 → `.env` → 进程环境变量读取；生成运行配置后不会继续联动。
例如 `FRP_MONITOR_HISTORY_DATA_PATH=history` 会在运行数据目录下启用历史，留空关闭。

## 配置与管理

两端分别共用 FRP 的单一配置文件，通过 `-c` 加载，支持 TOML/YAML/JSON。
监控使用 `monitor` / `telemetry` 段，运行时环境变量通过 FRP 模板显式引用。
二进制不自动加载 `.env`，启动配置修改后重启。规则和完整示例见
[主控配置](monitor/README.md#配置加载)、[Agent 配置](agent/README.md)。

- 主控 `databaseFile` 指向私有目录中的 SQLite 控制库。
- `historyDataPath` 留空关闭历史，非空即启用内嵌 VictoriaMetrics；`retentionDays`
  默认 7 天，允许 1–365 天，无额外进程或端口。
- `/admin/` 仅通过 github.com 登录。配置 `githubClientID`、`githubClientSecretFile`、
  `githubCallbackURL`、`githubAdminUsers` 四项；允许的用户名直接写在主控配置中。
  Secret 使用外部 0600 文件。未配置 OAuth 时，公开监控和节点上报仍可运行。
- 节点、分组、套餐、公开策略、可信 FRP 绑定和探测通过管理界面即时修改，保存在 SQLite；
  不回写启动配置，不提供本地管理员密码或令牌登录。

公开首页采用紧凑节点卡片，表格入口切换为横向列表；状态、近期到期、分组和名称搜索可以
组合使用。节点详情先展示当前资源与历史趋势，再查看系统、运行状态、流量套餐和公开备注。
进度条保持单色，浅色与深色主题沿用同一套控件与数据口径。

管理页默认进入侧栏工作台，汇总全部私有节点的在线、离线、等待接入、到期和 FRP 核对
情况，提供到期日历及需要关注的节点入口。节点、分组、TCP 探测、FRP 对账与接入信息
在独立页面切换；原有配置保存、版本冲突保护与一次性凭据流程保留。页面直接读取现有
API/SSE，不包含设计预览中的示例节点。隧道配置操作使用下文的显式托管流程；
主机套餐、隧道流量和配置操作保持独立，不提供超额自动断网或历史账单。

## 节点地址与公网出口

项目分别记录本机网卡地址、公网出口、主控连接来源和 FRP 入口。`Facts.ipv4/ipv6`
保持原有网卡语义；Agent 的 `[telemetry.publicIP] enabled = true` 显式开启独立 HTTPS
查询，缺省或关闭时不请求外部服务。IPv4、IPv6 分别连接和退避，正常间隔 30 分钟并有
±10% 随机偏移；单次请求 5 秒、一轮 10 秒。使用系统 CA、禁止环境代理和重定向，
查询不携带监控凭据。原生启动配置改变后需要重启。

管理页每个地址族按新鲜公网出口 → 本机公网 → 标注过期的最近公网出口 → 本机内网或
特殊地址显示。详情保留地址来源、成功/尝试时间、固定失败原因及连接对端；管理目录和
工作台搜索采用同一规则。公开 JSON/SSE 保持地址隐藏。公网查询不会延迟资源采样，
也不刷新指标时间；本机地址、监控身份和 FRP 配置均不随查询结果修改。

主控默认只记录 socket 对端。只有配置 `monitor.trustedProxyCIDRs` 并匹配直接对端时，
才从右向左剥离可信反代链，采用 `X-Forwarded-For` 或单个 `X-Real-IP`；畸形来源头退回
socket 对端。连接来源仅供诊断，不用于鉴权、节点绑定或公网出口兜底。公网出口不证明
入站可达，FRP 访问地址仍来自原生配置、实际注册/监听和管理员公布入口。

详细选项见 [Agent 配置](agent/README.md#公网出口地址) 和
[主控地址来源](monitor/README.md#节点地址来源)。最新结果仅在内存保留，无 IP 历史或
数据库迁移；重连重新上报最新状态，未协商能力的旧端保留原有网卡展示。

## FRP 观察详情与原生配置入口

管理页的节点“资源”区域按需读取 Proxy、Visitor、入口、传输和错误详情；FRP 对账页
同时保留原版客户端和仅服务端可见的代理。公开 JSON/SSE 不包含这些新增私有信息。
客户端配置期望、节点观察、服务端实际监听和管理员公布地址分别标注：动态端口以当前
注册结果为准，通配/回环监听不会自动变成公网链接，STCP/SUDP/XTCP 使用 Visitor 访问。
Visitor 的本地监听、远端连接、P2P 和 fallback 分开表示，没有实际连接时保持未知。
错误只传固定错误码、阶段和发生/恢复时间，不透传可能带凭据的原生日志。

详情显示 TCP/KCP/QUIC/WS/WSS、wire v1/v2、TLS、复用及代理加密/压缩。
控制传输标注为启动配置值，不宣称已经观察到每次握手的实际协商结果。
现代配置的主文件、include、Store 来源可区分；覆盖关系明确显示。旧 INI 来源不能
可靠区分时显示未知。详情中的修订摘要仅用于观察有效对象及 `start` 筛选的变化，
**不作为完整原始配置的并发写入版本**。

“配置管理 · 原生维护说明”保留原生文件维护入口：文件/include 由节点本机维护，先执行
`frp-plus-agent verify -c <配置文件>`；Store 通过已启用的原生 frpc Dashboard/API 维护。
同名 Store 项禁用或删除可能重新启用文件定义，应先检查来源。frpc reload 只能重载
其支持的对象，不替换 serverAddr、认证、TLS、telemetry、Store 路径等全部启动配置；
frps 的监听及 monitor 配置修改需要重启。显式启用 Store 托管后的远程操作见下文；
文件维护入口不会把文件内容自动转成可写的托管对象。

可在主控原生配置中显式公布访问入口（重启生效，以下均为文档占位值）：

```toml
[monitor.nativeAccess]
serverDashboardURL = "https://frps-admin.example.invalid/"

[monitor.nativeAccess.clientDashboardURLs]
"1" = "https://frpc-admin.example.invalid/"

[[monitor.nativeAccess.publishedEndpoints]]
proxyName = "team.web"
user = "team"
clientID = "team.client-example"
url = "https://service.example.invalid/"
```

`clientDashboardURLs` 的键为监控节点数字 ID；公布入口的 `proxyName/user/clientID`
必须与当前服务端观察的完整字段精确匹配，不能用未加用户前缀的 raw client ID 代替。
Dashboard 地址只接受 HTTPS 或字面量回环 HTTP，不允许 URL 内嵌密码、查询参数或片段；
公布入口支持 HTTP/HTTPS 及 TCP/UDP/TCPMUX（后三者仅作为文本）。配置只提供管理页链接，
不会开启监听、代理请求或分发 Dashboard 凭据。回环入口需要本机访问或相应的 SSH 转发。

新详情能力 `frp.detail.v1` 通过握手响应头预告再协商；旧服务端没有预告时，Agent
继续使用旧首报和旧报告。新服务端兼容旧 Agent。详情单独判断新鲜度，失效或超限隐藏
对象列表；主机指标不因详情暂不可用而停止。本次采用整组直接替换，停止和恢复顺序见备份章节。

## 配置事务与运维能力

观察详情、配置事务、审计、隧道历史及完整依赖恢复均已实现，具体提交和验收记录见
[todo.md](todo.md)。原生生命周期、独立配置通道、候选校验与本地恢复已接通；管理页面、
恢复接管、失败回退、11 类型配置与实际转发有原生进程联合验证。写管理默认关闭，
线上沿用原生文件来源；实际 Store 应用和恢复接管使用隔离环境验收。

- 控制库 v4 至 v11 首次升级到 v12 前，会在数据库同目录生成 0600 的
  `<数据库文件>.pre-v12-v<旧版本>-<随机值>.sqlite` 一致性备份，包含已提交 WAL。
  备份或同步失败就停止升级；新建库及已有 v12 库不重复生成迁移备份。
- 操作与审计同事务保存；同一节点只允许一个活动操作。`outcome_unknown` 与
  `rollback_failed` 持续占用操作名额，超时、断线和删除节点均不自动抹去审计。
- 原生校验准备包含全部 Proxy/Visitor（包括禁用项），保留未编辑的受支持高级内容；
  来源覆盖、未知字段、重复定义或无法确定的依赖阻止托管。预览不写配置或调用 reload。
- 本地恢复材料使用私有目录、0600 文件和跨进程锁；回退前同时检查 Store 原文及
  文件/includes/启动参数/实际模板依赖。普通重启保留 Service 身份，恢复工具需显式
  更新身份才能拒绝旧命令。秘密引用只在本机解析，原生 Store 与恢复材料仍可能有明文。
- `scripts/ops.py` 保留 format 2/3；format 4 包装 Agent 依赖检查点与停机主控
  SQLite/TSDB 完整归档。Agent 检查点 v3、主控 server manifest v2 支持显式外部映射、
  静态环境模板和结构化跨目录恢复；具体授权和拒绝范围见下文，不承诺跨机器原子备份。

### 配置审计查询与导出

管理员侧栏的“配置审计”按时间、操作者、节点、Service、Proxy/Visitor、操作 ID 和
结果查询。列表每页 50 条，翻页保持同一查询上界；清理使旧游标失效时需重新查询。
详情保存事件当时的状态、变更字段名和修订摘要，不保存配置前后明文。外部漂移标记
“未知操作者”，观察记录者单独显示；恢复“已接管”不等同 Agent 已完成离线确认。

“导出本次查询”生成 UTF-8 JSONL，最多 10000 条、8 MiB，超限须缩小范围。导出本身记录
请求、准备完成或失败；准备完成仅表示服务端已生成文件。导出不包含秘密、私有快照或
配置字段值。退出登录会清空页面和待处理下载。审计是本地数据库记录，不承诺不可篡改。

保留策略在启动配置中设置，省略时采用下列默认值：

```toml
# frps：管理审计，与流量 TSDB 保留期相互独立
[monitor.audit]
retentionDays = 90
maxRows = 100000
maxBytes = 268435456

# frpc：已有 telemetry.configManagement 块内追加这两项
[telemetry.configManagement]
snapshotRetentionDays = 30
maxSnapshotBytes = 33554432
```

审计期限可设 1–366 天，行数上限 100–10000000，逻辑字节预算 1 MiB–16 GiB。
Agent 快照期限可设 1–366 天，旧/新 Store 快照预算 1 MiB–1 GiB；操作元数据固定最多
1024 条。容量是新配置操作的准入线，达到时返回 `audit_capacity` 或 `managed_capacity`，
不会为腾出空间提前删除恢复材料，也不阻止已有操作恢复。逻辑预算不等于 SQLite 文件
大小；清理不执行阻塞式压缩。

自动清理按有界批次运行。进行中、结果未知和恢复失败的操作保持受保护；恢复接管记录
必须收到身份、摘要和接管编号完全匹配的 Agent `confirmed` 事实，才开始计算其关联
审计的保留期。仅 `acknowledged` 不够。审计删除、容量计数和清理事件在同一事务内，
失败整体回退。仍需恢复的证据可能使容量暂时超过准入线。

Agent 仅清理已完成操作的私有 Store 快照，先持久化 `materials_state=expired`，再删除
旧/新文件；中途退出可重试清理。操作业务终态、最后验证事实、幂等索引和安全元数据仍
保留，秘密引用不随本轮快照清理删除。旧版终态记录从首次采用新策略时重新计算期限。
过期操作仍能查询，但回退明确返回材料不存在并保留历史终态，不占用永久未知操作名额。
检查点只归档过期操作的元数据，恢复后不能复活已过期的回退能力。旧 Agent 省略材料
状态时界面显示未知，不能据此判断材料已删除。

查询 API 为 `GET /api/admin/v1/configuration/audit`、详情为同路径加 `/{id}`；
`POST /api/admin/v1/configuration/audit/export` 需要管理员会话、同源和 CSRF 校验。
只读导出使用独立数据库快照，忙时返回可重试状态；审计检索不把配置写入队列用于批量读取。

### 隔离节点启用与维护边界

新安装默认关闭配置管理。仅在隔离测试节点可使用
`python3 scripts/local.py init --directory data/managed-demo --manage-config`，或为
`scripts/ops.py agent-init` 增加 `--manage-config`。工具创建 `managed/`（0700）与
`managed/store.json`（0600），将 Store 路径固定在该目录；不修改既有安装。
初始化默认值也可在 `.env` 设置 `FRP_CONFIG_MANAGEMENT_ENABLED=true`，
`--no-manage-config` 可覆盖此设置。生产默认示例保持 false。

在线 Agent 未协商配置管理能力时，页面明确显示 Store 托管通道未提供，并引导原生配置
维护；该状态不会通过稍后重试自动启用托管。历史操作仍可查询，写操作保持关闭。

已有安装须先备份、处理未完成事务，并在维护窗口明确选择原生文件或 Store 托管。
托管需单个 frpc Service、绝对路径的私有管理根，Store 必须是该根下的直接文件；
不得复用其他服务的身份或恢复材料。`telemetry.configManagement.enabled/root`
与 `store.path` 是启动配置，需要重启。托管时原生 Dashboard 的 Store CRUD、文件写入
与 reload 返回 409；退出托管后才恢复原生写入口。手工修改 Store 不会被原生 reload
自动读入，检测到未知磁盘版本时 Plus 会中止，而不是覆盖它。

`frp-plus-agent verify -c <文件>` 只验证原生文件/include，**不包含 Store 内容**。
Store 候选必须经过完整集合校验；纯本地校验不保证服务端策略接受，也不验证业务可达。

### 已有空配置 Agent 显式启用

适用于 `ops.py agent-init` 已生成的单 Agent 安装，主文件中没有 Proxy、Visitor 或
include，未配置 Store，且不存在托管目录或历史恢复材料。已有对象应按下文迁移流程
处理。不要在既有安装上重新执行 `agent-init`。

1. 核对节点身份、当前配置来源及未完成操作。停止 Agent，备份原配置、安装元数据和
   实际引用的凭据或证书，同时保留运行程序、BUILD 与服务单元；下载并校验归档。
2. 在安装目录创建 `managed/`（0700），其中创建 `store.json`（0600），内容为
   `{"proxies":[],"visitors":[]}`。目录和文件均归 Agent 服务用户所有。
3. 保留原配置，在 `agent.toml` 中加入以下启动配置，将示例绝对路径替换为实际路径：

   ```toml
   [store]
   path = "/private/frp/agent/managed/store.json"

   [telemetry.configManagement]
   enabled = true
   root = "/private/frp/agent/managed"
   ```

   在原 `installation.json` 中增加 `"managed": {"version": 1, "root": "managed",
   "store": "store.json"}`，保留 `format` 与 `roles`。这个安装标记使备份工具识别托管
   身份、日志、秘密引用和快照，不能只改运行配置。两个配置文件继续使用 0600 和原属主。
4. 使用当前 Agent 程序、原工作目录及原启动设置执行原生 `verify`，再启动 Agent。
   通过管理员会话重新读取隧道配置，确认“当前来源可管理”、对象数量为 0、新建入口
   可用，同时核对监控新鲜度和 FRP 连接。该步骤才完成 Store 与运行时的整集盘点。
5. 初始化失败时停止 Agent，将本次新建的托管目录私下封存到安装目录以外，恢复原配置
   与安装元数据，再启动原模式。若已经创建对象或发生配置操作，先完成对账和恢复流程，
   保留全部身份、日志和快照，不再按空配置初始化回退。

### 人工退出 Store 托管

1. 在管理页面核对该节点没有进行中、结果未知或回退失败的操作；保留所有操作 ID。
   未完成项先查询或走恢复流程，不能删除 journal 来解除限制。
2. 停止 Agent，按下文适用的检查点流程备份配置、Store、身份、秘密引用、journal 和快照，
   校验封存清单。只把本地 `telemetry.configManagement.enabled` 改为 `false`，
   保留 Store 路径、托管目录和全部恢复材料，再启动 Agent。
3. 重新读取来源和运行状态，核对 TCP/Visitor 等实际业务。原生 Dashboard 的 Store CRUD、
   文件 PUT 和 reload 恢复原有鉴权入口；文件 PUT 仍不等于校验并应用，手改 Store 磁盘也
   不会由 reload 自动读入。启动配置变化仍需重启。

此流程有真实原生进程回归：停止前操作已确认，封存检查点有效；退出后原身份和历史材料
保留，经过认证的 Store 增删读、文件写入与同值 reload 成功，TCP/STCP Visitor 继续转发。
退出托管不会把 Store 对象自动迁回原生文件，也不删除回退材料。

### 托管 Agent 的离线备份与恢复接管

首版 format 3 只接管新版 `agent-init` 生成、带托管安装标记且已启动完成身份初始化的
单 Agent 安装：`agent.toml`、`managed/store.json`、
实际引用的固定 Token/TLS 文件，以及身份、秘密引用、事务日志和旧新 Store 快照。
备份清单记录相对路径、字节摘要、大小和修改时间；归档包含秘密，只能私下保管。
`local.py` 双角色演示和无该标记的旧托管安装不在此范围。includes、环境模板、外部路径、
管理目录或归档清单中的未知内容，以及缺失依赖会明确拒绝。原 format 2
继续用于其原有安装范围，不会忽略托管目录后生成看似完整的备份。

先停止 Agent，再备份；`--offline` 是操作者的停机确认，同时原生 helper 必须取得
与运行实例相同的文件锁。仅传该参数无法绕过正在运行的进程。以下均为占位路径：

```sh
python3 scripts/ops.py backup --directory <安装绝对目录> \
  --output <新建私有归档路径> --offline --agent-binary <当前Agent绝对路径>
python3 scripts/ops.py restore --archive <私有归档路径> \
  --directory <原安装绝对目录> --offline --agent-binary <当前Agent绝对路径>
```

恢复只支持原安装绝对目录，原安装目录与管理根必须仍存在且权限为 0700；保留锁文件，
拒绝跨目录或替换锁目录。全部目录丢失后的灾后重建不在首版范围。
安装恢复材料前先持久化门禁；中途失败保持关闭，可使用同一份已验证归档重试，
不能手工删除门禁或恢复日志来绕过检查。安装成功返回新的 Service 身份、恢复 epoch
与清单摘要；原命令的旧 Service 身份不能继续操作新实例。

恢复分三次核对：

1. 启动 Agent，本地恢复未完成事务并验证实际 Store、启动上下文和 Proxy/Visitor。
   “隧道配置”仍只读；点击“恢复核对”读取当前实例事实，不用上次启动的成功记录冒充当前状态。
2. 管理员核对恢复身份、摘要和原活动操作，勾选后点击“确认接管恢复状态”。主控先核对原日志，
   记录接管审计再发送确认，并保留真实终态；不存在的旧事务以恢复接管事件结束，不伪装成回退成功。
   接管确认本身仍不开放写入，回复丢失时重新核对同一 epoch，不能重新应用旧候选。
3. 再停止 Agent，使用恢复结果中的 epoch 与清单摘要执行离线确认，然后启动并重新读取配置：

```sh
python3 scripts/ops.py restore-confirm --directory <原安装绝对目录> \
  --epoch <恢复epoch> --manifest-digest <恢复清单摘要> \
  --offline --agent-binary <当前Agent绝对路径>
```

离线确认会重新检查上下文、Store、事务状态与已确认的接管记录；重启后再验证一次，
通过才允许写入。管理员接管、磁盘恢复和业务转发是不同事实，仍须实际验证业务协议。
摘要用于检查材料一致性，不是归档来源签名；不要恢复不可信的材料。主控数据库与 TSDB
使用下文独立停机归档；程序、服务单元和跨机器协调由同组维护清单关联。

### 依赖图检查点

离线 `managed-maintenance checkpoint` 增加可选 `--dependency-graph`，生成包含依赖图的
v2 检查点。默认仍为 v1；安装和确认按已校验的检查点版本分派。v2 覆盖同一安装根中的
主文件、includes、Store、Token/TLS、插件证书，以及历史操作旧/新 Store 所引用的文件。
恢复保留锁目录身份，记录可重试的安装计划，并按现有“运行验证 → 管理端接管 → 离线确认”
流程恢复写管理。v2 限同目录、0700 目录/0600 文件；模板、外部映射和跨目录使用下节显式 v3，
依赖不完整时拒绝导出。运维工具用 format 4 的固定编号 USTAR 成员封装检查点，
源路径保留在私有清单中，支持深层目录和 UTF-8 文件名，不开放 PAX/GNU 扩展。
未过期事务包含完整旧/新快照；已过期事务只保存幂等记录，不重新归档待清理残余或恢复回退能力。

托管检查点和原生恢复 helper 必须由管理根的所有者运行；封装工具还需要在原安装目录的
父目录创建 0700 临时目录的权限。父目录可为可信所有者持有、不可被组或其他用户写入的
0755 目录，但这不赋予普通服务用户额外写权限。位于 root 持有的 `/var/lib` 下的托管
Agent，不能直接套用本次旧非托管部署的 root 恢复流程，也不能改变管理根所有者来绕过检查。

```sh
python3 scripts/ops.py backup --directory <Agent原安装绝对目录> \
  --output <新建私有归档路径> --offline --dependency-graph \
  --agent-binary <具备0011维护命令的Agent绝对路径>
```

`restore` 和 `restore-confirm` 沿用上一节命令，并按清单版本分派；format 2/3 原读取路径
不变。此流程已通过双 wire v1/v2 的真实 mTLS、Token 文件、include、HTTPS 插件证书恢复
及转发验证，包含精确字节/纳秒 mtime、原锁 inode、身份轮换和未接管时拒绝离线确认。

### 显式策略与 Agent 跨目录恢复（检查点 v3）

| 角色 / 格式 | 静态环境模板 | 外部依赖授权 | 跨目录恢复 |
| --- | --- | --- | --- |
| 单 Agent 检查点 v1/v2 | 拒绝 | v2 仅同安装根 | 拒绝 |
| 单 Agent 检查点 v3，format4 包装 | 显式本地供值 | 指定根及精确文件映射 | 结构化路径重写 |
| 主控 format4 / server manifest v1 | 拒绝 | 生成安装及配置的历史目录 | 原绝对路径 |
| 主控 format4 / server manifest v2 | 显式本地供值 | 指定根及精确文件映射 | 结构化路径重写 |

v3 使用 0600 的本地策略 JSON，`version` 为 1，包含 `config_file`、`working_dir`、
`store_file`、`roots`（`id`/`path` 数组）和 `files`（精确 `id`/`path` 数组）。主文件仍为
安装目录的 `agent.toml`，Store 为 `managed/store.json`。例如安装根可授权为
`roots: [{"id":"installation","path":"/srv/frp-agent"}]`；外部 CA 可授权为
`files: [{"id":"client-ca","path":"/srv/frp-private/ca.crt"}]`。完整文件必须是合法 JSON，
没有外部文件时写 `files: []`。源与目标策略保留相同 ID 和根/文件类型，只修改明确的路径。
归档自带策略用于比对，不能代替操作者提交的本地授权；精确文件映射不会授权其父目录的其他文件。

模板支持静态 `.Envs.NAME`、`$.Envs.NAME`、字面量 `index .Envs "NAME"`，及有界的原生
标量、条件和 `numberRange`。所有分支引用的变量均须在本地 `--env-file`（0600 JSON 字符串
映射）提供；不读取完整进程环境。包中保存原模板、变量名称和渲染摘要，不保存该供值文件或
渲染后的秘密。必要的派生路径仍属于私有清单，现有 Token/证书材料也仍是私有备份内容。
供值文件若同时成为配置、Store 或凭据依赖会被拒绝，避免把整个变量映射误收进归档。

```sh
python3 scripts/ops.py backup --directory <Agent源安装目录> \
  --output <新建私有归档> --offline --agent-binary <新版Agent> \
  --policy <源策略JSON> --env-file <源变量JSON>
# 停机并预先创建目标安装/managed/授权根及精确文件父目录，全部为0700。
python3 scripts/ops.py restore --archive <私有归档> --directory <Agent目标安装目录> \
  --offline --agent-binary <新版Agent> --source-policy <源策略JSON> \
  --policy <目标策略JSON> --source-env-file <源变量JSON> --env-file <目标变量JSON>
```

无模板可省略供值参数；省略 `--source-env-file` 时源校验使用显式目标供值。启动目标 Agent 时
须由本机服务环境提供相同变量。完成实际运行验证和管理端接管后，按原 `restore-confirm`
命令增加 `--policy <目标策略JSON> --env-file <目标变量JSON>` 离线确认，再启动验证。

只重写包括 Store、includes、管理根、TLS/Token/受支持插件证书在内的已知路径字段；完整原生
配置语义须相等。域名、用户名、身份、Start、禁用项、秘密及高级业务字段不会随路径替换。
同一变量同时改变路径和业务值、需要无法保真重写的控制流模板、动态文件目录或未知依赖均拒绝。
目录与文件采取 no-follow、精确摘要/纳秒 mtime CAS，源/目标存在进行中、结果未知或
`rollback_failed` 操作时拒绝搬迁。旧终态 journal 和快照保持原文，独立迁移证明随后续检查点保存；
旧操作显示 `materials_state=context_changed`，不改业务终态，也不向新上下文派发回退。
真正按 TTL 清理后仍显示 `expired`。恢复旧上下文须使用其原检查点。

跨身份的旧终态材料查询只允许经过同节点、同令牌绑定、已观察到最终运行确认的恢复谱系，
最多 128 代；保留原操作 ServiceID。没有完整谱系则返回 `service_mismatch` 并禁用回退。
v3 搬迁须先将主控和 Agent 一起更新到支持该状态的版本：旧 `config.manage.v1` 严格解析器
不认识 `context_changed`，混用旧主控的迁移场景不受支持；普通未搬迁安装不产生该状态。

本批已通过双 wire v1/v2 的真实源目录删除、新目录 mTLS/Token/include/HTTPS 插件与 TCP
转发、管理端接管、离线确认、历史只读查询及零回退派发，再备份后的同目录恢复；Python
包装额外验证源与外部文件全删除后恢复、幂等 epoch/字节/mtime、语义变化无写拒绝和环境文件
不入包。这里是隔离原生验收；生产 Agent 沿用未托管配置，不以线上空列表代替这些转发检查。

### 主控的显式依赖上下文与跨目录转换

具备补丁 0014 的 `frp-plus-server` 提供本机 `server-maintenance capture/transform`。
它校验普通配置依赖并生成私有上下文材料；SQLite 与 TSDB 由离线归档工具分别制作一致快照。
helper 成功不表示数据库已备份、恢复已发布或业务已验证。完整操作使用下面的 Python
包装，原生 helper 合同用于明确依赖与路径转换的验证边界。

本地策略为 0600 JSON：`version: 1`、`config_file`、`working_dir`、
`roots: [{"id":"installation","path":"/srv/frp-server"}]` 与
`files: [{"id":"server-ca","path":"/srv/frp-private/ca.crt"}]`。
路径均为规范绝对路径；`config_file` 可为 TOML、JSON 或 YAML 文件。根之间不得重叠，
精确文件也不能重复包含在某个根中。源、目标保留相同 ID 与根/文件类型，只改变授权路径；
归档内的策略不能替代本机提供的授权，精确文件也不授权其父目录。

转换保持授权布局。源安装根内的数据库随整个根映射，不能额外拆到目标根外；需要单独
迁移数据库或历史目录时，源安装就应采用独立授权位置。数据库可以由根或精确文件授权，
TSDB 目录须由根授权；二者与普通依赖不能重叠。日志输出路径参与语义核对及路径转换，
日志内容不进入普通依赖。旧恢复门禁、完成凭据、安装计划目录和数据库侧文件不能伪装成
普通配置依赖。

```sh
frp-plus-server server-maintenance capture --offline -c <源配置绝对路径> \
  --policy <源策略JSON> --env-file <源变量JSON> --output <新建私有上下文目录>
frp-plus-server server-maintenance transform --offline \
  --checkpoint <已封存上下文目录> --manifest-digest <CONTEXT.json的SHA256> \
  --source-policy <源策略JSON> --policy <目标策略JSON> \
  --source-env-file <源变量JSON> --env-file <目标变量JSON> \
  --output <新建目标上下文目录>
```

模板支持静态 `.Envs.NAME` 与字面量 `index .Envs "NAME"`，只使用显式 0600 JSON 供值，
不读取进程环境。没有模板可省略供值参数；省略 `--source-env-file` 时复用显式目标供值。
输出保存原模板、变量名及渲染摘要，不保存变量映射或渲染后的秘密；原有字面量秘密、
Token/私钥材料与必要的派生路径仍在私有备份中。供值文件不得同时成为依赖，也不能放在
将被发布的目标授权根或目标精确文件中。

严格解析按原扩展名执行原生 ServerConfig 校验，拒绝未知字段、重复键、大小写别名与
YAML 锚点。普通依赖覆盖文件型 `auth.tokenSource`、transport/web/monitor TLS、
`custom404Page`、SSH 已存在的私钥及 authorized keys、GitHub 客户端秘密文件。
启用 SSH 自动生成路径时必须已有可读取的私钥；缺失时不重新生成身份。
`webServer.assetsDir`、exec 型 tokenSource、动态模板索引和未知依赖均明确拒绝完整捕获。
只重写已知路径字段，并比较全部非路径配置语义：Token、域名、身份、监听参数和业务配置
必须保持一致。同一环境变量同时改变路径及业务值会失败；需要改写而无法保真保存的
控制流模板也会失败。转换只读取封存材料，不访问或安装目标目录。

输出目录为 0700，文件为 0600：`CONTEXT.json`、`POLICY.json` 与编号的 `context/f000001`
等材料。清单记录摘要、原路径、纳秒修改时间及数据库/历史目录元信息；普通材料上限为
128 个文件、单文件 1 MiB、合计 16 MiB。命令标准输出仅包含固定状态与摘要/计数，不输出
原生错误、私有路径或秘密。离线工具在数据库/TSDB 快照前后两次捕获普通上下文并比较，
用于发现源材料变化；这不构成跨机器原子备份。

helper 以服务用户读取策略和依赖时，需要逐级打开祖先目录；只有执行权限的祖先目录
不足以通过 no-follow 检查。应为该用户提供可信、不可被组或其他用户写入的可读目录，
例如专用服务组可读的 0750 父目录；配置、供值和恢复材料继续使用 0700/0600。

主控完整包装使用 format4、server manifest v2；安装目录内主文件为 `server.toml`。
如有 `installation.json`，须声明单一 server 角色；旧 combined 生成安装仍走下面的旧格式流程。

```sh
python3 scripts/ops.py backup --directory <源主控目录> --output <新私有归档> \
  --offline --server-binary <新版frp-plus-server> --policy <源策略JSON> --env-file <源变量JSON>
python3 scripts/ops.py restore --archive <私有归档> --directory <目标主控目录> \
  --offline --server-binary <新版frp-plus-server> --source-policy <源策略JSON> \
  --policy <目标策略JSON> --source-env-file <源变量JSON> --env-file <目标变量JSON>
# 启动后核对监控、历史和实际业务；通过管理页面查询/取消旧操作、完成各Agent恢复接管。
# 停止主控，再使用恢复命令返回的 checkpoint_id 确认。最后重新启动并重新读取配置。
python3 scripts/ops.py server-restore-confirm --directory <目标主控目录> \
  --checkpoint-id <恢复检查点UUID> --offline --agents-reviewed \
  --server-binary <新版frp-plus-server> --policy <目标策略JSON> --env-file <目标变量JSON>
```

源 SQLite/WAL 先复制到私有临时目录，再制作一致数据库，原文件字节和修改时间不变；
存在 rollback journal 时拒绝，需先原生干净关闭。TSDB 持有原锁并两次比较完整目录。
目标数据库及 WAL/SHM/journal/门禁必须不存在，目标历史目录也必须不存在；先将旧数据移开。
普通外部依赖只有字节、0600 权限和纳秒修改时间完全相同时才复用；精确文件授权不允许
创建父目录，现有父目录须为可信目录。其余新建目录/文件分别为 0700/0600。

跨目录安装在目标根的父目录保存私有计划，绑定归档、源/目标授权及供值产生的上下文。
先发布数据库旁的 `.restore-gate.json`，再安装数据，最后原子发布主安装目录。
多个目录不能形成一次文件系统原子事务；中断后用同一归档和参数重试，仅续写该计划中
仍缺失或完全匹配的内容，发现漂移即停止，不覆盖其他版本。

**自动主控门禁仅适用于上述 server manifest v2。** 有标记的主控启动后仍可观察、查询、
取消未应用操作并接管 Agent 恢复，但新建预览、应用和回退在 API 与发送队列前被拒绝。
离线确认要求相同上下文/授权、schema12 完整数据库、无活动操作，并核对每个恢复接管记录：
已接管且观察到 Agent 完成，或沿同节点/当前凭据的唯一后继替代链证明已被完成恢复取代。
真实 Agent 完成观察与主控接管应答可乱序；应答丢失时，页面支持针对同一恢复身份补确认。
工具只读账本，不伪造操作终态或 Agent 完成记录。旧库需先由新主控在门禁下完成正常迁移，
再停机确认。没有 TSDB 时，`--offline` 是操作者的停机声明，不表示工具已发现全部进程。
`--agents-reviewed` 表示操作者已核对相关 Agent，离线账本检查本身不证明当前在线或业务健康。
确认保存私有完成凭据并移除标记；运行中的主控不会因此开放写入，必须重启。
旧 format2/旧 server manifest v1 保留原恢复流程，由操作者执行停机对账，不具备此自动门禁。

Darwin arm64 与 Linux amd64 的真实隔离验收已覆盖外部 TLS/Token、模板原文保留且供值秘密不入归档、未 checkpoint 的 WAL
提交、完整 TSDB、删除全部源后跨目录启动、TCP 逐字回显、旧主机/探测样本保留及新样本续写，
并完成确认重启和再次备份；逐桶历史等价及生产结果由独立发布验收记录。

### 停机主控完整归档与 11 角色替换

主控执行 `backup --complete --offline`，format 4 同组保存生成安装的私有配置、凭据、
SQLite 及 `historyDataPath` 下完整 TSDB 文件和空目录。先读取停机 DB 与 WAL 的私有副本，
再用 SQLite backup API 生成一致数据库；不会在原库上创建或整理 WAL/SHM。TSDB 使用原
`flock.lock` 的非阻塞锁、固定目录身份和归档前后的文件闭包校验，锁文件本身不进入归档。
没有历史目录时明确记录不存在；历史关闭时不误收集旧目录。主控支持 schema 4–12，
未知版本拒绝，v6 原生主控和新 schema12 主控均已实测备份、恢复历史并继续采样。

```sh
python3 scripts/ops.py backup --directory <主控原安装绝对目录> \
  --output <主控私有归档路径> --complete --offline
# 停机后将当前主控目录移到同文件系统的私有保留目录；原路径此时须不存在。
python3 scripts/ops.py restore --archive <主控私有归档路径> \
  --directory <主控原安装绝对目录> --offline
```

恢复先在 0700 staging 校验全部摘要、数据库身份/版本和配置引用，再原子发布到原绝对路径。
文件为 0600，配置与历史文件保留纳秒 mtime；不修改域名、端点或配置内路径。原目录保留用于
失败回退，不逐文件覆盖正在运行的主控。归档记录的是最后持久化状态，不承诺强制退出前
尚在队列中的尾部样本；`--offline` 是停机确认，TSDB 锁不能代表 SQLite 的在线全站事务。
主控上限为单文件 1 GiB、合计 2 GiB、文件及目录 8192 项；Agent 依赖归档沿用检查点预算。
符号链接、硬链接、缺失依赖、动态模板、外部路径或超限均明确失败，不截断后声称完整。

主控备份须以运行目录所有者执行。当前非托管部署在 `/var/lib` 下恢复时，由有父目录写入
权限的管理员创建私有 staging 并发布，启动前把恢复后的目录和文件所有权交回服务用户；
不需要将 `/var/lib` 改为私有目录或给服务用户开放写入权限。此权限形状已单独验证，
不代表普通非 root 用户已能在该父目录下执行托管 Agent 恢复。

当前 1 主控 + 10 Agent 直接替换使用[私有组清单模板](packaging/backup-set.example.json)：

1. 在私有 0700 备份根复制模板，填写本次 UUID、实际 11 个角色、原路径、配置引用及依赖检查，
   保留每项旧二进制/BUILD、服务单元和 SHA256。真实主机别名与路径只写私有副本。
2. 先停止主控，确认进程退出、派发停止，再停止 10 个 Agent。未完成操作保留原 ID、
   主控状态与 Agent journal，不通过启动 Agent 或删日志来“排空”。无法联系某台主机、
   无法核验某角色已停止或缺少其备份时，组状态保持 incomplete。
3. 对旧无 Store、无托管目录的生成 Agent 使用新版 Python `backup --complete --offline`，
   生成原 format 2，无需旧 Agent 支持 checkpoint。主控用同命令生成 format 4。
   已托管的 Agent 则使用上面的 v2 helper 流程；不在旧运行目录自动创建 Store/身份或升级配置。
4. 逐项核验 11 份归档及旧程序的 SHA256、配置引用、依赖范围和停止状态，把结果与归档格式、
   主控 schema、活动操作 ID 写入同一清单。主控活动操作必须查询归档内已验证的一致 SQLite
   快照，不能从旧部署推断或写死为空；下载后再次独立核对。若存在 draft、validated、prepared、
   applying、verifying、outcome_unknown、rolling_back 或 rollback_failed，保留冻结备份，
   中止普通直接替换，先按恢复流程对账。托管 Agent 的未完成状态与操作 ID 还须从其封存
   journal 核对；主控零活动不能单独证明 Agent 无待恢复事务。11 项材料全部匹配且门禁通过才标 complete 并替换；
   工具不隐式连接远程主机，也不把部分完成当作全组快照。
5. 先启动主控，再启动 Agent，验证节点、配置、业务及历史。失败时先停全部角色，保留失败现场，
   用同一组旧程序、SQLite/TSDB 与 Agent 归档在各原路径恢复，再按相同顺序启动。
   旧二进制不得打开已升级的新库；托管恢复仍须完成运行验证、管理员接管和二次离线确认。

程序与 unit 不在单角色数据归档中，必须随组清单另外保留。模板仅是维护记录，不是已完成的
生产备份；实际 11 角色执行与哈希核验由部署流程完成。该同组替换流程使用各自原路径，
不承诺跨机器原子提交；需要跨目录时分别使用上述显式策略恢复流程并完成对账。

### 显式迁移文件对象到 Store

`config-migrate` 适用于已开启 telemetry、尚未启用托管的单配置安装。先使用同一配置文件、
工作目录及原生 unsafe-feature 设置生成计划，按原始名称逐个选择 Proxy/Visitor：

```sh
frp-plus-agent config-migrate plan -c /private/frp/frpc.toml \
  --root /private/frp/managed --output /private/frp/migration-review \
  --proxy service-a --visitor service-a-visitor
```

命令只新建 0700 的私有包：`manifest.private.json`、`store.candidate.json`、
逐个原始来源备份及 `MAINTENANCE.txt`，文件均为 0600。包可能包含密钥，不能上传公开仓库。
计划同时列出应从哪个主文件/include 移除哪些对象，并保留原 Store 的存在状态和原始字节。
候选保留现有 Store、禁用项和可校验的高级配置；同名覆盖、未知字段、重复定义、模板和插件
等无法安全迁移的输入直接拒绝，不自动改写既有文件。

在维护窗口停止 frpc，保存整个恢复包，再按清单手工移除选定的原定义；未选定的对象、
include 文件及匹配规则保持原样。将候选安装到计划中的固定 Store（0600、父目录 0700），
只调整 `store.path` 与 `telemetry.configManagement.enabled/root`，随后执行：

```sh
frp-plus-agent config-migrate check -c /private/frp/frpc.toml \
  --bundle /private/frp/migration-review --offline
```

`--offline` 是操作者对停机步骤的确认，工具不检测进程是否停止。成功仅返回
`disk_verified` 与 `runtime_checked=false`：它验证完整配置集合等价、原定义确实移除、
其他来源和 Store 未漂移。启动后仍须在管理页面重新读取来源，核对 Proxy/Visitor 资源及实际
业务转发，才算完成迁移；普通 `verify` 不能代替这个检查。

维护失败时保持停机，按私有清单恢复原来源字节、权限及原 Store 存在状态，再使用原文件模式。
工具不提供任意路径自动恢复，不覆盖其他身份或事务日志。恢复包不记录 UID/GID、ACL、xattr，
这些操作系统身份和权限需管理员保留并核对；摘要用于发现内容变化，不构成签名信任证明。

### 管理操作契约

所有入口位于管理员会话与同源校验保护下的
`/api/admin/v1/nodes/{id}/configuration`；写入还要求 CSRF。盘点只按需读取，不进入公开
节点 API 或 SSE。`operations` 创建请求只携带受限编辑指令、Service 身份、基础摘要、
幂等键和期限；主控先记录草案与脱敏审计，再准备候选。客户端明确确认预览后，才向
`operations/{operation_id}/apply` 提交版本与候选摘要。重连、刷新和主控重启只查询，
不会自动补发 apply。页面丢失预览后需取消并重新校验。

页面只编辑可管理 Store 中的对象；file/include、来源冲突和插件对象保持只读。
新建、编辑、复制、启停、删除和改名都先生成草案、校验及预览，再显式确认应用。
复制从原始 Store 对象取值；改名在同一操作中删除旧名并新增新名，保留已有秘密及
可校验的高级字段，不经浏览器 GET 将原生对象整体写回。

所有 Proxy 的共用字段是 `enabled`、`localIP/localPort`、
`transport.useEncryption/useCompression/bandwidthLimit/bandwidthLimitMode/proxyProtocolVersion`。
所有 Visitor 的共用字段是 `enabled`、`serverUser/serverName`、`bindAddr/bindPort`、
`transport.useEncryption/useCompression`。下表补充类型字段；秘密通过下一段专用流程处理。

| 对象 | 额外可编辑字段 | 已执行的隔离原生业务验收 |
|---|---|---|
| TCP Proxy | `remotePort` | TCP 回显 |
| UDP Proxy | `remotePort` | UDP 数据报回显 |
| HTTP Proxy | `customDomains`、`subdomain`、`locations`、`httpUser/httpPassword`、`hostHeaderRewrite`、`routeByHTTPUser` | 按 Host 路由的 HTTP 响应 |
| HTTPS Proxy | `customDomains`、`subdomain` | SNI 转发至真实 TLS 后端，客户端校验 CA、主机名及响应 |
| TCPMUX Proxy | `customDomains`、`subdomain`、`multiplexer`、`httpUser/httpPassword`、`routeByHTTPUser` | `httpconnect` 的 CONNECT 隧道回显 |
| STCP Proxy | `allowUsers`、`secretKey` | 配对 STCP Visitor 的 TCP 回显 |
| SUDP Proxy | `allowUsers`、`secretKey` | 配对 SUDP Visitor 的数据报回显 |
| XTCP Proxy | `allowUsers`、`secretKey` | 实际注册；未据此验证 NAT 穿透 |
| STCP Visitor | `secretKey` | TCP 回显 |
| SUDP Visitor | `secretKey` | 数据报回显 |
| XTCP Visitor | `secretKey`、`protocol`、`keepTunnelOpen`、`maxRetriesAnHour`、`minRetryInterval`、`fallbackTo/fallbackTimeoutMs` | 确定性的 STCP fallback；同时确认 P2P 失败状态，不宣称 P2P 成功 |

八种 Proxy、三种 Visitor 都已执行 v1/v2 创建、非法候选无副作用、启停及压缩字段修改，
并通过同一整集应用和逐字节回退流程。SUDP 配对对象另验证复制、改名和删除保留秘密。
这不代表表内每个字段组合都已业务测试；域名/端口/引用、传输组合等仍由原生校验约束。
`remotePort=0` 表示申请动态端口；Visitor 的 `bindPort=-1` 仅在原生支持的内部模式使用，
不能解释为已开启网络监听。

| 高级配置 | 当前管理边界 |
|---|---|
| Proxy 加密、压缩、限速及 PROXY 协议 | 上述共用表单开放，仍须通过原生整集校验 |
| HTTP 路由、Host 重写、认证；TCPMUX HTTP 认证 | 按类型开放表中字段；密码只走秘密流程 |
| `loadBalancer.group` | 不开放编辑，已有值在本机保留；`loadBalancer.groupKey` 可走秘密流程 |
| `healthCheck`，含路径、间隔及检查请求头 | 不开放编辑，已有完整配置保留 |
| `annotations`、`metadatas` | 不开放编辑，不把内容送入普通预览 |
| HTTP `requestHeaders`、`responseHeaders` | 不开放编辑，已有值保留，不展示原始请求头秘密 |
| XTCP Proxy/Visitor 的 `natTraversal` | 不开放编辑，已有可校验配置保留 |
| Proxy/Visitor 插件及其参数 | 整个插件对象只读，包含启停、删除、复制和改名 |
| 未知字段、动态或无法完整核对的文件依赖 | 拒绝托管写入；没有任意 JSON 高级编辑入口 |

“保留”指修改其他获准字段时保留已有原生内容，再对完整候选校验；不能用脱敏占位符
替换原值。启动项、`serverAddr/auth/TLS/telemetry/store.path` 和 frps 配置仍需本机
文件维护及重启，页面的 Proxy/Visitor 管理不能改变这些启动事实。

秘密使用保持、替换、清除或既有本机引用。一次 API 操作最多上传两个新秘密，引用可
在同批对象中复用；明文仅用于专用写入请求，不进入主控数据库、审计、预览或浏览器
持久存储。Agent Store、秘密引用库和私有回退快照可能含明文，必须按秘密文件保护。

结果分别记录配置持久化、运行时加载、Proxy 登记/Visitor 本地资源和业务验证。
确认会核对候选 Store 摘要、完整启用集合及 Agent 实际 Proxy/Visitor 管理器；禁用或删除项
须从运行集合消失，Proxy 须达到注册成功阶段，Visitor 须有实际监听或原生内部模式资源。
Proxy 注册状态包含 frps 登记响应，但事务尚未关联主控独立的 frps 观察快照；Visitor 本地
就绪也不证明远端会话、NAT 或业务连通。目前 `business_checked=false`，系统不会自动
访问业务目标；实际业务需要独立的、已授权测试。

页面预览同时显示受控字段差异、影响对象、验证警告、基础修订与候选摘要，并提示连接
可能重建。页面操作默认期限为提交草案后 5 分钟，具体以操作记录为准；未应用预览到期
取消，已应用但资源持续未就绪时由 Agent 本地看门狗进入串行回退。完整配置集合与当前
控制连接核对后，本次明确的 Proxy 注册/本地启动或 Visitor 创建/监听失败会提前回退。
正在等待注册、控制断线、锁忙和健康检查未通过继续按期限核对；Visitor 的远端连接、
P2P 与 fallback 不被当成本地启动失败。错误指本次尝试失败，不表示配置永久无效。
回退的检查、应用及验证各使用独立等待预算（默认每阶段 30 秒）；遇到回调未返回、
来源漂移或材料损坏，不能把期限已到解释成
恢复已完成。控制连接断开、管理员注销均不会取消已经下发的本地事务。

节点离线仍可查看带观察时间的历史结果；旧 confirmed 不能证明当前版本仍相同。
退出管理会话会清除浏览器草稿与秘密，已发出的操作仍按 Agent 本地日志确认或回退。

节点 Token 轮换或删除节点会关闭旧管理连接并拒绝旧凭据；尚未入队的命令不执行，
已下发但没有回复的操作保留 `outcome_unknown` 和审计，不能当作取消成功。轮换后安装新
Token 并恢复连接，再查询原操作；删除节点也不删除其历史或证明 Agent 已回退。管理员
注销只撤销浏览器会话，不会远程终止本地事务。Agent 禁用托管需要本机维护和重启：先处理
未完成操作、确认实际 Store 与运行状态并备份，再关闭开关；不能通过关开关或删日志绕过恢复。

手工回退以当前 Store 内容、存在状态与配置 Context 做 CAS；后续版本不匹配时返回
conflict，保留历史 confirmed，不占用永久恢复名额。这里没有配置历史代际保证：若
Store 字节和 Context 恰好恢复成相同值（ABA），仍允许显式回退。`rollback_failed`
或无法判定的启动恢复保持写入门禁，页面不能宣称“已恢复”。本机处理顺序是：

1. 记录操作 ID、错误码和最近的持久化/运行事实，停止 Agent，保留整个管理根、
   当前 Store、主文件/include、所需环境及凭据材料，保留原始存在态与权限。
2. 核对磁盘空间、权限、来源摘要和旧新快照。仅在确认原上下文后修复故障，再启动并
   查询该操作；`verify` 只检查文件/include，不能证明 Store 已恢复或业务已通。
3. 需要从备份恢复时使用上文离线安装、运行验证、管理员接管和离线确认流程。
   不符合首版最小安装范围、没有可信备份或无法判定应保留版本时保持停机，交管理员
   决策；不提供跳过 CAS 的通用强制覆盖命令，不删除身份、锁文件或事务日志解除门禁。

不能直接用不兼容的旧二进制打开 v12 控制库；降级需先恢复适用的旧版本备份，并核对节点实际
配置。本次生产已升级至 v12，适用的旧 v6 数据与旧程序随私有组备份保留。

## 隧道事件与历史

管理端“隧道历史”通过独立私有能力 `frp.tunnel.v1` 读取 Proxy/Visitor 生命周期，
不加入公开 API 或公开/管理 SSE。现有 Dashboard 与 Prometheus 的原生口径保持不变。
逻辑身份由 `server_id + user + raw_client_id + kind + raw_name` 和可信绑定区间确定；
没有稳定身份时只关联当前实例。删除重建生成新实例与 generation，节点重新绑定（包括
A→B→A）开启新绑定区间，删除节点保留历史。列表内 `instance_id` 是数据库非复用数字
字符串，`native_instance_id` 是原生运行 UUID，两者用途不同。

服务端为每个原生实例持有独立计数 handle，旧连接不会随同名新代理转移计数。RX 表示
服务端向 frpc 记录的字节，TX 为反向；TCP/STCP/HTTP/HTTPS/TCPMUX 在连接关闭时入账，
UDP 按数据报载荷记账。SUDP 的同/混 codec 字节口径不同，字节显示不支持观察，连接数
可独立显示；UDP 连接数、XTCP 服务端直连流量、客户端与 Visitor 字节量均不补零。
这些是原生转发观察，不是系统今日/套餐账本或精确计费依据。

SQLite 保存状态事件、采集缺口和实例摘要，普通字节变化不每秒写入 SQLite。原生事件
与采样发现的状态变化分别标明 `native` / `observed` 时间。进程、遥测会话或采集器
重启会留下缺口；完整性不足不会推断隧道已关闭。配置操作仅按已认证节点、实际托管
Service、绑定区间及声明的对象变更关联为 `declared_change`，不按邻近时间推断因果，
不把服务端事件冒称为某次配置应用的直接结果。

事件保留 30 天，目标上限 100,000 条，批量接收允许短暂越界后停止新增，清理每批最多
256 条并返回已清理边界。实例材料最多保留 10,000 份，超过容量显示 `capacity_limited`；
过期的已关闭实例或不再观察的来源按 `max(30, retentionDays)` 天清理，当前来源保留。
这些限制与可选 TSDB 开关独立。历史采集是单独低优先级 worker，每轮最多 16 个来源，
每个数据库事务最多处理 64 个对象/事件，不在 WebSocket 锁内执行磁盘操作。

隧道曲线沿用 `monitor.historyDataPath` 与 `retentionDays`（默认 7 天，上限 365 天）。
指标只以内部数字 `tunnel_series_id` 为标签，不使用名称、域名、IP、错误或秘密。
差分先以 uint64 精确相减，写入 TSDB 后按 float64 近似聚合。页面展示“记录字节增量”
和“估算记录速率（字节/秒）”，不称作真实瞬时带宽；连接关闭时集中入账尤其不能代表
该时刻的实际传输速率。缺样、重置或时间回拨保持未知/部分覆盖，区间存在缺口时不输出
估算速率；同一查询桶内的多个缺口合并展示。关闭或降级只影响指标历史，不关闭实时采集、
当前账本与配置管理。

仅登录管理员可访问下列端点，沿用管理会话和同源检查；分页游标绑定筛选及最高事件 ID：

- `GET /api/admin/v1/tunnels?node_id=&kind=&limit=&cursor=`：逻辑隧道与最新实例。
- `GET /api/admin/v1/tunnels/{id}/instances?source=&limit=&cursor=`：独立运行代际。
- `GET /api/admin/v1/tunnels/{id}/events?instance_id=&from_ms=&to_ms=&limit=&cursor=`：状态、缺口与声明关联。
- `GET /api/admin/v1/tunnels/{id}/history?instance_id=&window=1h|6h|24h|7d`：最多 500 个聚合点及缺口。

事件时间筛选的 `from_ms` / `to_ms` 须同时提供，范围不超过 31 天。
当前状态新鲜度独立于主机指标；主控重启后的持久摘要先显示 stale，收到新观察才恢复
fresh。历史查询有 3 秒预算、固定字段和有界结果，不返回原生配置或原始错误文本。

## 多地域部署

设备分布在多个地域时，按地域各部署一个主控，设备就近接入，再用 `frp-plus-overview`
汇总成一个总览。本节说明部署形态和取舍；任务、未完成项与验证状态见
[todo.md](todo.md#8-多地域部署与汇总面板2026-12-16)。除汇总程序外，本节是部署方案，
没有随包工具或实机验收记录。

适用前提：访问者与被访问的设备在同一地域；整个地域中断几十分钟可以接受。以跨地域访问
为主，或要求地域级高可用时，本方案不适用。

```mermaid
flowchart TB
    subgraph A[地域 A]
        DA[设备 frp-plus-agent] -->|FRP 隧道 + 监控 WSS| SA[frp-plus-server]
        VA[访问者] -->|地域 A 的域名| SA
    end
    subgraph B[地域 B]
        DB[设备 frp-plus-agent] -->|FRP 隧道 + 监控 WSS| SB[frp-plus-server]
        VB[访问者] -->|地域 B 的域名| SB
    end
    SA -->|/events/public| O[frp-plus-overview]
    SB -->|/events/public| O
    O --> P[总览页面]
```

### 每个地域一个主控

- 每个地域一台服务器运行一个 `frp-plus-server`；设备运行一个 `frp-plus-agent`，隧道和监控
  都连所在地域的主控。业务流量和监控数据都不跨地域，地域之间互不依赖。
- 设备启动时对各地域入口测延迟，接入最低的一个，并把结果缓存在本地。这一步需要设备端
  的包装程序，尚未实现。
- 单个主控最多 1,024 个节点，因此每个地域最多 1,024 台设备，超出需要在地域内再分主控。

不采用其他形态的原因：

| 形态 | 不采用的原因 |
|---|---|
| 全部设备接入一个中心主控 | 服务端对账只核对同进程 frps 的注册表，`server_id` 不一致即为 `mismatch`，连到各地域 frps 的设备会失去对账和隧道历史；监控数据也要跨地域传输 |
| 一个地域两台主控互备 | 一个节点凭据同一时间只有一个会话，一台设备的两个 Agent 不能共用节点，每台设备要两份节点和凭据，两个页面各显示一半连接；在可接受短时中断的前提下不值得 |
| 地域之间转发或互为容灾 | 访问者与设备同地域，不需要转发；容灾要求每台设备在备用地域预置节点和凭据，切换后访问域名随之改变 |

### 域名与入口

每个地域使用一个域名及其泛域名，下表为占位值：

| 域名 | 用途 | 去向 |
|---|---|---|
| `a.example.invalid` | 该地域主控的页面、API 与 Agent 上报 | 反代到主控的回环监控端口 |
| `*.a.example.invalid` | 访问设备上的 HTTP 服务 | 反代到 frps 的 `vhostHTTPPort`，frps 设 `subDomainHost = "a.example.invalid"` |

两者解析到同一台服务器，由前置反代按域名分流；证书需要同时包含域名本身和泛域名。
设备的访问域名因此与地域绑定，设备换地域后域名随之改变。TCP、UDP 等按端口暴露的隧道
使用地域域名加端口。`vhostHTTPPort`、`subDomainHost` 是原生 frps 配置；随包 nginx 模板
目前只覆盖主控页面，泛域名一段需自行补充。

### 设备接入

每台设备在所属地域的主控里有一个节点和一份监控凭据，配置形如（占位值）：

```toml
serverAddr = "a.example.invalid"
clientID = "device-0001"
loginFailExit = false

[telemetry]
enabled = true
endpoint = "wss://a.example.invalid/agent/v1/ws"
serverID = "region-a"
tokenFile = "/var/lib/frp-plus/agent.token"
```

- `serverID` 每个地域各不相同，与该地域主控的配置一致。
- `clientID` 固定且在地域内唯一；管理员在主控预绑定 `server_id + user + raw_client_id` 后，
  对账才会显示 `matched`。
- `loginFailExit = false` 使 FRP 登录失败时监控仍持续上报。
- 上报周期由主控的 `monitor.reportIntervalSeconds` 下发，边缘设备建议 10–30 秒。
- 采集只支持 Linux amd64 和 arm64，其他平台的采集字段为 `unsupported`。

单台设备的配置可用 [ops.py agent-init](packaging/README.md#agent-接入) 生成。建节点和签发凭据
目前只能由管理员登录主控页面操作，设备数量多时需要另行解决批量开通。

### 单点与恢复

一个地域只有一台主控，frps 与监控又在同一进程，这台服务器或进程故障时该地域的隧道和
页面同时中断。恢复时间取决于以下准备：

- **备份控制库**：`control.sqlite` 保存全部节点的凭据摘要和可信绑定，丢失后该地域每台设备
  的监控凭据都要重新签发。按[一致备份与恢复](packaging/README.md#一致备份与恢复)定期备份并
  异地保存。
- **固定入口地址**：使用可以改挂到新机器的公网地址，换机后设备自动重连，不依赖 DNS 生效。
- **自动拉起**：使用随包的 systemd 模板。重启后内存中的在线状态和管理会话丢失，设备重连后
  状态恢复，管理员需重新登录。
- **升级即停机**：替换程序时该地域隧道短暂中断，各地域错开进行。
- **外部探测**：进程故障时它自己无法上报。从汇总程序所在机器探测各地域入口，并轮询
  `GET /api/overview/v1/regions`，对 `stale` 和长时间 `connecting` 的地域报警。
- **演练**：在一个地域完整走一遍换机恢复并计时，否则恢复时间只是估计。

### 位于中国大陆的地域

- 以域名对外提供 80/443 服务前，域名需要完成备案。
- 管理登录由主控服务端访问 github.com 完成授权码交换，服务器到 GitHub 不通时无法登录
  管理页；公开页面与 Agent 上报不受影响。
- 汇总程序跨境读取主控时连接质量可能波动，表现为该地域在总览中被标为“主控失联”，
  不影响地域内的隧道与监控。公开字段不含 IP 和主机名，数据出境是否需要评估由使用者确认。

## 多主控汇总

按地域各部署一个主控时，`frp-plus-overview` 从每个主控的 `/events/public` 读取公开快照，
用相同格式重新提供 `/api/public/v1/nodes`、`/events/public` 和节点历史接口，并直接使用
主控内嵌的公开网页，因此总览与单个主控的首页、节点详情是同一套界面。

- 节点 ID 改写为 `地域编号 × 10 亿 + 主控内 ID`，保证跨主控唯一且仍是纯数字。
- 节点分组替换为所属地域，页面上的分组筛选即地域筛选；主控自己的分组不进入总览。
- 主控失联时保留其最后一份快照并标为数据过期，分组名加“（主控失联）”，不把设备判为离线。
- 只读：不接入 Agent、没有数据库和管理功能；`/admin/` 列出各地域主控及其管理页链接。

各主控互不依赖，汇总程序停止只影响总览页面。配置、合并规则、接口和部署边界见
[overview/README.md](overview/README.md)。

## 模块与职责

| 模块 | 职责与详细说明 |
|---|---|
| [agent](agent/README.md) | Linux `/proc`、`/sys` 和文件系统采集，WSS 上报、FRP 客户端状态；[TCP 探测](agent/probe/README.md) |
| [monitor](monitor/README.md) | 节点认证、公开/管理 API、SSE、OAuth 和服务端 FRP 对账 |
| `monitor/control` | SQLite 配置、当前流量账本、审计、隧道事件及串行事务 |
| [monitor/store](monitor/store/README.md) | 可选主机、TCP 探测与隧道指标历史，有界异步队列和窗口聚合 |
| [shared](shared/README.md) | 帧、质量标记、会话/序号、浏览器整数表示和可信绑定契约 |
| [overview](overview/README.md) | 独立程序 `frp-plus-overview`：合并多个主控的公开数据，复用同一套公开网页 |
| [web](web/README.md) | 嵌入式 HTML/CSS/ES Modules 页面，复用 web-standard-kit，无 CDN 或 Node 运行服务 |
| [scripts](scripts/README.md) | 固定源码构建、本地初始化；[发布与备份](packaging/README.md) |

```mermaid
flowchart LR
    A[Agent 采集] -->|独立 WSS| M[主控实时状态]
    F[原生 FRP 状态] --> M
    M --> C[(SQLite 当前配置与流量)]
    M --> T[(可选 TSDB 历史)]
    M --> W[API / SSE / 网页]
    C --> W
    T --> W
```

原生 FRP 登录失败时，agent 仍可上报；持续诊断需原生 `loginFailExit=false`。
监控断线不应阻塞隧道转发。格式错误在原生 `verify` / 配置加载阶段报错，运行故障
隔离不代表接受非法配置。监控和原生 FRP 使用独立凭据。

可信 FRP 关联键为 `server_id + user + raw_client_id`；只有管理员绑定、节点新鲜报告、
服务端观察三方唯一一致才归属，冲突不自动绑定。实时会话与指标新鲜度分别判断，
缺失或无差分基线显示未知，不能伪造为零。

## 存储与节点数据结构

SQL 基础来源是 [monitor/control/schema.sql](monitor/control/schema.sql)，
并拼接 [audit_retention_schema.sql](monitor/control/audit_retention_schema.sql)；
初始化工具与 Go 主控使用相同的 schema12。节点和分组使用 `nodes`、`settings`、`node_groups` 和
`node_group_members`；另有配置事务、恢复接管、审计及对象索引表。分组沿用哪吒的分组表与
成员关联表方式，避免在节点中重复保存组名。

| 位置 | 保存内容 |
|---|---|
| `nodes` 基本信息 | `INTEGER PRIMARY KEY AUTOINCREMENT` 数字 ID、名称、公开/私有备注、公开策略 |
| `nodes` 费用 | 最小货币单位价格、币种、账期、到期时间、续费说明，由管理员手工维护 |
| `nodes` 套餐 | 额度、Max/total/rx/tx 类型、每月固定日期或手动重置、套餐时区 |
| `nodes` 当前账本 | 当前周期 RX/TX 与校准差额、主控今日 RX/TX、覆盖不足标记、系统计数器基线 |
| `nodes` 接入 | 当前节点令牌的 SHA256 摘要、可信 FRP 绑定、配置修订号 |
| `settings` | 单行 `probe_json` 探测配置，带递增版本 |
| `node_groups` | 自增数字 ID、唯一分组名称、配置修订号 |
| `node_group_members` | 分组 ID 与节点 ID 联合主键；外键在删除节点或分组时自动清理关联 |
| 配置事务与审计 | 操作意图、状态事件、恢复接管、脱敏摘要、对象索引及外部上下文观察基线 |
| 隧道事件 | 可信绑定区间、逻辑身份、运行实例、状态变化、采集缺口及保留边界 |
| 内存 | 连接/会话、最新 Facts/Metrics、在线与新鲜度、FRP 实时状态、管理员会话 |
| 可选 TSDB | 主机资源、TCP 探测及隧道记录流量/连接数历史曲线 |

API 使用数字 ID 的十进制字符串，例如 `"1"`，删除不复用。时间戳统一 UTC 毫秒；
流量与浏览器大整数使用十进制字符串。价格为非负最小货币单位，流量校准差额可以为负。
不另建账单、续费、套餐版本、每日或周期历史表；只保留当前日和当前周期。

### 节点分组

一个节点可以加入多个分组。在管理页“分组”中创建、重命名、编辑成员或删除分组；
删除分组保留节点，删除节点自动移除其所有组内成员关系。允许空组，最多 128 个分组，
名称区分大小写、唯一、最多 128 个 UTF-8 字节；前后空白去除，控制字符拒绝。
修改或删除提交 `config_revision`，过期版本返回 409，不覆盖他人编辑。

公开首页提供“All”及命名分组切换，可与名称搜索组合，卡片和表格使用同一结果；无分组节点可在“All”中查看。
同一节点在列表中只出现一次。选择保存在当前浏览器会话中，实时快照和重连后保持；
组不再包含公开节点时回到“全部”。分组名可在公开卡片、表格和详情中查看。
公开数据只在可见节点上附带 `{id,name}`，不公开完整成员目录、空组或仅含隐藏节点的分组。
参考：[哪吒分组说明](https://nezha.wiki/guide/group.html)、
[分组模型](https://github.com/nezhahq/nezha/blob/master/model/server_group.go)和
[成员关联模型](https://github.com/nezhahq/nezha/blob/master/model/server_group_server.go)。

### 四种流量

| 名称 | 口径 |
|---|---|
| 系统累计 | 最新有效网卡 lifetime RX/TX，可能随主机、接口变化归零 |
| 今日流量 | 系统计数器差分，按主控机器系统时区的日历零点划日，支持夏令时 |
| 套餐周期 | 同批系统差分，按套餐独立时区和重置规则累计，再加人工校准差额 |
| FRP 隧道流量 | 原生服务端观察，保留 FRP 本地日与进程重启口径；部分协议关闭连接后计入 |

四者独立统计，FRP 流量不叠加到系统或套餐用量，仅在管理页展示。首次有效采样只建立基线；boot、
接口集合变化或计数回退时重建。基线、今日和周期增量同事务更新；失败回滚，
下次从旧基线继续。跨日/周期的增量按接收时间比例分摊并标记不完整。

### 套餐校准与重置

```text
F(RX, TX) = max(RX, TX) / RX+TX / RX / TX，按所选套餐类型
本周期已用 = F(周期累计 RX, TX) + 校准差额
管理员设置已用 U：校准差额 = U - F(当前周期累计 RX, TX)
```

Max 对整周期累计收发取较大值。手工校准不改原始 RX/TX、今日或系统累计。
切换类型保留当前已用，再按新类型继续累计：例如 RX=100、TX=80，Max 校准为 150，
改为 total 后差额为 -30，已用仍是 150。修改立即应用，过期 `config_revision` 返回冲突。

每月重置按套餐时区的配置日期零点，日期不存在时取月末，下一月仍使用原配置日期。
手动重置仅清周期 RX/TX 和差额，保留今日与基线；每月模式仍在下一配置日期自动重置。
修改重置日只调整下一边界，不清空已用。未提供套餐时默认无限流量（额度 NULL，显示 ∞），
每月 1 日按套餐时区重置；0 为实际零额度。

周期中途接入、计数器重建或采集缺口保留 `partial` 标记。TSDB 曲线使用浮点采样，
不能恢复人工校准的精确账本；历史关闭或降级时，SQLite 当前记账继续运行。
重启恢复累计，不恢复在线状态；强制终止可能丢失尚未提交的尾批。

## 页面与公开边界

首页、节点详情和管理页共用 `web/partials/header.html`、`web/partials/footer.html`
与 `web/assets/app.css` 中的公共样式。三个入口 HTML 通过 Go 模板引用公共栏，
管理页的工作台、节点管理、分组管理、TCP 探测、FRP 对账、接入信息分别位于
`web/partials/admin/` 下的 `dashboard.html`、`nodes.html`、`groups.html`、
`probes.html`、`frp.html`、`access.html`；登录、侧栏、创建/凭据/编辑弹窗及节点行模板也独立维护。
服务启动时使用标准库 `html/template` 一次组合并缓存完整页面，不额外请求 HTML 片段，
保留原路由、页内导航、DOM ID、主题首帧恢复与认证清理逻辑。片段文件仅嵌入程序，
不对外提供独立访问路径；模板错误会阻止启动，避免返回残缺页面。
HTML 的 ETag 和部署哈希校验以同一构建经 Web Handler 返回的完整页面为准，
不能再将入口模板源文件直接与 HTTP 响应比较；CSS/JS 仍按原文件校验。

2026-10-02 HTML 拆分本地验收：80 项前端测试及 Web Go 测试通过，新增覆盖模板组合、
缺失/损坏片段、初始认证状态、重复 ID、片段路径 404 和实际响应 ETag。
真实 Handler 输出的三页标签、属性及文本与拆分前一致（忽略格式空白）。浏览器检查
1440、820、390、320px 浅色三页及 320px 深色页面，公共栏对齐且无整页横向溢出；
后台六区切换、分组直达、搜索焦点返回、视图切换、编辑/创建弹窗、登录退出、会话失效清理
与主题跨页保持正常。
验收使用本地合成数据，截图和记录保存在 ignored 的 `.cache/template-audit/`。

顶栏内层最大宽度 1344px、最小高度 48px，随页面滚动离开视口，统一使用 28px pulse 品牌图标；
搜索、主题、管理入口及退出采用 36px 图标按钮，管理入口使用中心镂空的实心齿轮，返回入口保留。首页卡片/表格切换位于正文
工具栏的刷新按钮前，与分组筛选按可用宽度换行，操作区保持右对齐；正文保留原有宽度。
页脚位于正文外，最小高度 48px；随内容滚动，内容较少时由页面 flex 布局贴住窗口底部，
不覆盖正文。三页页脚左侧统一显示“© 2026 FRP Plus · Built with FRP Plus.”，
右侧“KimiChen / frp-plus”链接到 GitHub 项目目录，并在新标签页打开。
公共栏在桌面、中屏和窄屏分别使用 32px、24px、16px 水平留白；窄屏压缩顶栏文字，
页脚版权与仓库链接分行显示，仓库链接保持右对齐。页面预留滚动条空间，
避免长短页面切换时品牌与公共栏左右跳动。套件原始样式、主题存储及业务接口不变。

2026-10-02 公共栏统一验收：80 项前端测试及 Web Go 测试通过；隔离合成数据下检查
1440、820、390、320px 与浅/深主题，三页公共栏对齐且无整页横向溢出。
覆盖多节点、空列表、节点移除、断流重连、管理六个工作区、登录、退出成功/失败及会话失效；
搜索快捷键与焦点返回正常，窄屏编辑窗口操作可见，短页贴底、长页滚动均正常。
以上为本地合成场景验收，线上部署及真实数据检查见“线上部署状态”；未执行真实 GitHub OAuth
登录，fixture 与截图保存在 ignored 目录。

首页和节点页首屏静默加载，默认隐藏顶部提示条；页脚只展示版权与仓库链接。
快照到达后立即渲染，连接异常时才显示顶部警告，重试期间保留警告直到实时连接恢复。
首页直接展示概览，网络情况右上角显示“2 秒刷新”，与节点页共用公开 SSE 刷新周期常量。
卡片宽屏每行 4 个，1200px 及以下每行 3 个、1000px 及以下 2 个、680px 及以下 1 个。
`/` 顶部节点与网络两块总览显示全部、在线、离线、等待接入及累计流量、当前双向速率。
累计量包含离线节点最后有效的系统计数，当前速率仅包含在线且新鲜的有效样本。
状态、未来 7 天到期、分组与名称可组合筛选，卡片和表格按服务端顺序显示同一结果，
汇总保持全部公开节点口径。工具栏展示分组筛选、视图切换和刷新，名称搜索通过顶栏放大镜
或 `⌘ / Ctrl K` 打开弹窗，支持组合筛选、进入详情及键盘操作；列表底部说明行已移除。
首页卡片的每项资源显示名称、使用率及 CPU 核心数、内存容量、存储容量或周期流量限额，
下方为细单色进度条，使用率不加粗。接收/发送仅显示速率，
流量和费用明细在节点详情页查看。
首页卡片、表格及节点页显式显示“在线 / 等待 / 离线”，分组名称独立显示，多个分组以 ` · ` 分隔。
首页“表格”切换采用参考列表主题的紧凑横条：常规内容约 75px 高、8px 间隔和圆角。
CPU、内存、存储、套餐统一为线条图标、使用率、核心数或容量、细彩色进度条；
套餐容量显示额度，悬停显示周期已用/额度。列表不显示 PING/LOSS。
四项资源右侧依次为实时 IN/OUT、系统累计下载/上传、到期时间/运行时长，所有列在同一行。
实时速率以绿色 IN、蓝色 OUT 配合箭头展示，按 B/s 精确换算成十进制 Mbps，两位小数；
累计流量使用云下载/上传图标和“↓总 / ↑总”，按十进制 B、KB、MB、GB 等显示，并提示节点重启可能归零。
到期显示公开日期，悬停保留完整本地时间与倒计时，临近或已到期用提示色；运行时长取最后有效系统采样。
移除原列表中的负载、TCP/UDP、进程数、今日流量、套餐余额、计费和重置明细；详情页仍可查看。
窄屏仅列表内部横向滚动，卡片视图继续自动换行并保留原有字节速率与布局。
两种视图共用筛选、节点顺序与实时更新，保留既有视图偏好。
首页卡片的节点名与状态共用一行，分组位于系统摘要旁。
卡片系统摘要仅显示系统版本和架构，例如 `Debian 12 · x86_64`；去掉 `GNU/Linux`、
括号内的版本代号和虚拟化类型，保留 `LTS`。横向列表使用同一摘要，节点详情保留完整系统信息。
`/node/{id}` 标题旁展示状态徽章，首屏为 CPU、内存、存储和网络当前指标，其后为历史趋势，
底部信息面板按系统配置、运行状态、流量与套餐分区。操作系统合并显示架构与虚拟化环境，内存和存储展示“已用 / 总量”，运行状态
不显示 Agent 版本；今日收发突出显示，套餐详情合并已用 / 额度、类型、使用率与周期日期。
公开费用和备注在面板底部展示。信息面板桌面三列、平板两列、手机单列。
资源趋势展示 CPU、内存、存储、网络速率与负载曲线，卡片标题显示实时值；TCP 探测独立切换。
节点标题右侧与历史范围右侧分别显示“每 2 秒刷新一次”和“30 秒刷新”，替代手动刷新按钮。
首页与节点详情不展示 FRP 连接、隧道、核对状态或隧道流量。
`/admin/` 默认显示侧栏工作台，窄屏导航改为横向滚动。工作台提供状态汇总、需关注列表与到期日历，
节点管理按参考稿使用状态标签和七列表格：节点、分组、状态、IP 地址、套餐、到期、操作。
节点名下合并 ID、系统与隐藏标识；IP 分行展示 IPv4/IPv6，套餐显示占比，到期显示剩余天数。
点击名称或“编辑”进入参考稿样式的编辑窗口，以基本信息、费用与套餐、FRP 绑定三个标签组织配置。
基本信息支持所属分组多选；套餐采用双列表单，校准与重置等放在展开项中；资源详情与接入凭据在底部辅助入口。
跨标签修改统一保存，成功后关闭；取消、关闭和 Esc 放弃未保存内容。分组和设置使用修订号防止覆盖并发修改，
部分保存失败明确提示已完成步骤，重试不会重复已确认的套餐校准。分组与 TCP 探测仍提供独立管理页。

所有页面在上述布局和信息结构上使用 `web-standard-kit` 的组件与主题，包括
动态图表卡片、探测表单、登录和编辑对话框；业务 CSS 只补充布局与监控状态。
套件源码固定在 `6d41d588b3537b2d2460d73f999d958fd37eb00d`，来源与使用方式见
[Web 文档](web/README.md)。

费用和到期默认不公开，套餐默认公开；节点可整体隐藏。公开 API/SSE 使用字段白名单，
排除私有备注、IP、主机名、精确内核、本地目标、内部计数器标识和凭据。
保留系统/浅色/深色主题、键盘导航、减弱动画以及实时更新中的焦点和滚动位置。

TCP 探测不是 ICMP 丢包检测；默认只允许公网单播，私网/回环须由 agent 额外授权。
显式托管的 Store 支持受控 Proxy/Visitor 配置操作；不提供任意远程命令、自动进程升级、
告警或主题市场。

## 构建与验证

固定源码身份见 [upstream.lock](upstream.lock)。[补丁](patches/README.md) 只修改必要
上游接入点，Overlay 映射 `agent/monitor/shared/web/overview`；源码缓存不提交。运行程序不需要
Node.js、独立 TSDB 或外部网页资源。

```sh
python3 scripts/frp.py test
python3 -m unittest discover -s tests -p '*test*.py'
node --test web/tests/*.test.mjs
python3 tests/smoke.py --agent dist/darwin-arm64/frp-plus-agent --server dist/darwin-arm64/frp-plus-server
python3 tests/monitor_smoke.py --agent dist/darwin-arm64/frp-plus-agent --server dist/darwin-arm64/frp-plus-server --history
python3 scripts/frp.py package
```

示例二进制路径适用于 Apple Silicon；其他机器使用本机目标路径。`package` 构建
Linux amd64/arm64，并附源码身份、校验和、SQLite schema、初始化/备份工具和许可证。
FRP 互通矩阵、真实采样和故障恢复方法见 [tests/README.md](tests/README.md)。

生成物与依赖放 ignored 的 `.cache/`、`data/`、`dist/`。公开 Git 仅保存脱敏示例；
真实运行配置、密钥、地址与机器采样不提交。来源和许可统一维护于
[THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)，原始许可随发布包保留。

公开首页的节点卡片和表格在填写并公开到期时间后显示“N 天后到期”（不足一天按一天计），到期后显示“已到期”；未填写或未公开时隐藏，悬停可查看具体到期时间。

公开首页卡片底部显示到期提示、采样新鲜度和运行时长。运行时长显示为“在线 N 天 M 小时”，不足一天仅显示“在线 M 小时”，不足一小时显示 0 小时；离线节点保留最后上报时长并标为“运行”。该时长来自系统 uptime，不表示监控连续连接时长。
