# 汇总机

`frp-plus-overview` 是唯一有状态的程序：接入节点、接收上报、记账、保存可选历史，提供公开页和管理页。
它不连接任何 frps，转发的数据也不经过它，只告诉线路上的机器转哪些端口。测试与实机验收方法见 [测试说明](../tests/README.md)。
构建时映射到固定 FRP 源码的 `extension/frpmonitor/monitor`，只用到上游的配置加载器和日志，不依赖 `client`、`server` 根包。
入口为 `Start(ctx, shared.MonitorConfig)`、`Service.Address()`、`Service.Done()`、`Service.Err()` 和 `Service.Close()`，程序在 [cmd/frp-plus-overview](cmd/frp-plus-overview/main.go)。

## 启动配置

```sh
frp-plus-overview verify -c /opt/frp-plus/frp-plus-overview.toml
frp-plus-overview -c /opt/frp-plus/frp-plus-overview.toml
```

默认监听 `127.0.0.1:7402`，需要指定 `databaseFile` 和至少一个地域。非 loopback 监听必须配置 `certFile` / `keyFile`；
可以使用内置 TLS，或在回环监听前放置 HTTPS/WSS 反向代理。

```toml
bindAddr = "127.0.0.1"
bindPort = 7402
databaseFile = "/opt/frp-plus/data/control.sqlite"
reportIntervalSeconds = 5 # 1–60，连接时下发给节点
timezone = "Asia/Shanghai" # 今日流量和套餐重置的时区，所有地域共用
historyDataPath = "" # 留空关闭；填写私有目录即启用
retentionDays = 7

# 以下四项一起配置后开放 GitHub 管理登录。
githubClientID = "OAUTH_APP_CLIENT_ID"
githubClientSecret = "OAUTH_APP_CLIENT_SECRET"
githubCallbackURL = "https://status.example.invalid/api/admin/v1/auth/github/callback"
githubAdminIDs = [123456789] # 占位值，须替换

# 可选，openssl rand -base64 32 的输出。管理页生成 Shadowsocks 隧道配置时填入这把密钥，各节点共用；
# 不写则每次随机生成。
shadowsocksPassword = ""

# 每个地域一段，1–9 个，页面按这里的顺序排列。
[[regions]]
id = "hk" # 保存在每个节点上，定下后不要改
number = 2 # 1–9，不能重复；管理页按它推算节点的隧道端口
name = "香港"
serverAddr = "hk.example.invalid" # 该地域 frps 的域名或 IP，不带端口
serverPort = 22000
token = "<该地域 frps 的 auth.token>"

# 可选，转发线路：经过哪些机器，用什么地址。转哪些端口在管理页上选。
[[lines]]
name = "专线"
region = "hk" # 终点地域的 id
addr = "" # 最后一跳连接主控用的地址，留空用该地域的 serverAddr
[[lines.hops]] # 按访问的方向排列，1–8 跳
node = 8 # 节点编号
addr = "192.0.2.10" # 上一跳或客户端连它用的域名或 IP
```

以上地址和身份仅为占位示例。`serverAddr`、`serverPort`、`token` 只在节点注册时发给节点，本程序不用它们连接。
转发线路的用法见[根 README](../README.md#转发线路)。线路指向的节点不存在时照常启动，管理页会标出来。终点地域的 `serverPort` 必须在该地域编号的端口段里。
OAuth callback 必须是实际管理入口的 HTTPS URL，本机开发可显式使用字面量 loopback 的 HTTP 地址；路径固定为
`/api/admin/v1/auth/github/callback`。代理应保留外部 Host。安全 Cookie 根据 TLS
连接或配置的 HTTPS callback 设置，不信任客户端提供的转发头。
启动配置改变后重启。Client Secret 和各地域的 token 只在这份配置里，不写入 SQLite、页面、日志或任何接口（注册应答除外）；`shadowsocksPassword` 另外会发给已登录的管理员，只在点“生成配置”时读取。这些内容都不要提交到仓库；文件权限必须是 0600 或 0640。

监听意外停止时进程以状态码 1 退出，由进程管理器拉起，不会留下一个不再应答的进程。

## 配置加载

本程序和节点的专用配置用同一个 FRP 原生加载器读取，TOML、YAML、JSON 使用相同的 camelCase 字段。
启动顺序为：读取文件 → 展开 FRP 的 `{{ .Envs.NAME }}` 环境变量模板 →
按格式解析 → 补默认值 → 校验配置 → 初始化 SQLite、管理登录与可选 TSDB。未知字段一律拒绝启动。
运行二进制不自动读取 `.env`、不扫描其他目录，也不自动回写文件。

环境变量只影响显式引用它的字段，不自动覆盖同名配置。例如不想把密钥写进文件时：

```yaml
githubClientSecret: {{ .Envs.OAUTH_APP_CLIENT_SECRET }}
```

相对路径按进程工作目录解析，部署建议使用绝对路径。时区数据编译在程序里，不依赖系统的 tzdata。

`.env` 只供 `local.py` / `ops.py` 初始化和构建工具使用，生成 TOML 后不会继续联动。已有安装修改实际运行配置并
重启。节点与套餐属于 SQLite 业务数据，通过管理界面即时修改，不回写启动配置。

## SQLite 控制库与节点凭据

新建控制库使用 [schema v17](control/schema.sql)。表结构每改一次，版本号就加一。程序只打开空库或 v17 库，其他版本的库拒绝启动且不改动文件，没有迁移。

| 表 | 内容 |
|---|---|
| `nodes` | 地域、主机资料、公开策略、费用、套餐、今日及周期用量、计数器基线、令牌摘要和修订号 |
| `enrollment` | 每个地域和转发机各至多一把安装密钥的摘要和生成时间 |
| `node_events` | 节点上下线，以及节点的 frpc 连上、断开主控。随节点一起删除 |
| `forwards` | 每条线路转发的端口。线路本身在配置文件里，这里只存名称 |

节点 ID 是 SQLite 自增整数，全局唯一，API 返回十进制字符串。删除后不复用，最多 1,024 个节点。

打开时自检一次：数据库直接父目录、数据库及 WAL/SHM 的权限不得对组和其他人开放。
使用 WAL 和 FULL 同步；配置更新与当前流量更新都是普通事务，同一时刻只执行一个。
调用方的 context 只能阻止事务开始，事务开始后返回的就是它提交或回滚的真实结果。
`config_revision` 只随管理员修改递增，采样不修改版本。
控制库是认证和记账的权威来源，失败必须报告不可用，不能作为可选历史后端处理。

停服共用一个期限：收到退出信号后，先把已接收的样本写进控制库，再关闭历史，
整个过程最多 8 秒，systemd 单元的 `TimeoutStopSec` 是 10 秒。
期限内没写完或写入失败时在日志里告警，说明最后一批样本可能丢失。

节点令牌由至少 32 个随机字节进行无填充 base64url 编码；`token_sha256` 只保存该
编码文本的 SHA256 小写摘要。注册和轮换响应仅返回一次明文，读取接口不返回令牌或摘要。
安装密钥的格式和保存方式相同，重新生成即替换该地域或转发机的旧密钥。
重装密钥的格式相同，摘要只在内存里，重启后失效。
轮换关闭旧监控连接，包括尚未完成 hello 的连接；
删除节点后，公开列表和历史入口立即不再提供该节点。
这些操作只管上报。隧道用的是该地域共用的 FRP token，不随节点令牌改变。

客户端连接 `/agent/v1/ws`，通过 `Authorization: Bearer <token>` 握手，禁止浏览器 Origin。

### 节点注册

节点不在管理页创建。待接入的机器向 `POST /agent/v1/enroll` 注册，由[安装脚本](../packaging/README.md#节点接入)调用：

- 请求头 `Authorization: Bearer <安装密钥>`，表单正文只有一个 `name`（节点名称，脚本填主机名）。密钥决定节点属于哪个地域，或者是转发机。
- 用默认配置新建节点（公开），返回 201 和 `text/plain` 正文，每行一个 `名称=值`：`id`、`token`（这个节点自己的令牌）、`client_id`（`node-<id>`）、`frp_addr`、`frp_port`、`frp_token`（该地域的 frps）。响应禁止缓存。
- 转发机不属于任何地域，应答里只有 `id` 和 `token`，默认私有。库里和接口里它的 `region` 是保留值 `relay`，名称是“转发机”，排在各地域之后；它不计入隧道合计，也没有主控连接的上下线记录。
- 没有安装密钥、密钥不对或已被替换返回 401；控制库不可用或配置里已没有这个地域返回 503；握手准入限额用尽返回 429；`name` 不合法返回 400。
- 安装密钥只能用在这里：它打不开 `/agent/v1/ws`，节点令牌也不能用来注册。重新生成安装密钥不影响已注册的节点。
- 请求头也可以带某个节点的重装密钥（`POST /api/admin/v1/nodes/{id}/reinstall` 生成）。这时不新建节点，只给该节点换一份新令牌，应答格式相同。地域、名称、设置、套餐账本和历史不变，请求里的 `name` 不使用。旧令牌失效，旧连接关闭。
- 重装密钥一小时内有效，只能用一次。再次生成、轮换令牌、删除节点或重启都会使它失效，失效后返回 401。生成它不影响节点现有的连接；400、429 和 503 不消耗它。

节点归属由数据库凭据确定。先完成 `hello`，再发送其他帧；
同一节点的新连接顶替旧连接。握手之后本程序只发送心跳，和[转发列表](../README.md#转发线路)：
`hello` 的应答带着这台机器要转发的整份列表，之后只在列表有变化时用 `forwards` 帧再发一份完整的，
重新连接时又随应答给出。每份都取代前一份；机器自己再校验一遍，通不过就保持原来的转发。
没有转发的节点收到空列表。
每条连接按消息数限速：每秒 6 条、突发 16 条。

## 节点出口地址

`network.addresses` 与指标走同一条连接，不推进指标新鲜度和会话时间。按节点保存最近
一次上报，放在管理快照的 `network` 中，形如 `{"ipv4": "…", "ipv6": "…"}`，没有查到的
地址族不出现。公开节点 JSON、SSE、历史接口不返回这些地址。地址只在内存保留：节点离线后
继续显示，节点建立新连接时清空，由该连接重新上报。不记录监控连接的对端地址，
也不读取转发头。

## 隧道

节点用 `frp.status` 上报 frpc 的会话和隧道，格式见[共享协议](../shared/README.md#隧道状态)。节点只在内容变化时发送，并且总在同一批的 `report` 之前，所以每次收到 `report` 时手里的状态就是当前的。

- 每次 `report` 与上一次求差得出速率。每个会话的第一次只建立基线，因为中间节点程序可能重启过；间隔不足 250 毫秒的并入下一次。上次没有的隧道、计数变小的隧道，按从零开始计算。
- 节点离线或超过三个上报间隔没有新报告时，保留最后一次的隧道和累计，速率和连接数为空。
- 地域和全部的合计每个上报间隔取一次，只汇总正在上报的节点。没有节点上报时不记录，不当作零。
- `frp.status` 的登录时间改变时写入上下线记录。两次上报之间断开又重连的，也会记下一次断开和一次连上。本程序重启不算节点的事件，重复的状态不写。

以下路径均位于 `/api/admin/v1/` 下，要求同源管理员会话，仅接受 GET。未列出的查询参数一律返回 400。

| 路径 | 查询 |
|---|---|
| `events` | 可选 `region` 或 `node_id`，`limit`（1–200）和 `cursor` 翻页，按时间倒序。`kind` 为 `node` 或 `frp` |
| `tunnels/history` | 可选 `region`，或 `node_id`，或 `node_id` 加 `tunnel`（名称，最长 256 字节），或 `node_id` 加 `line`（线路名称）；都不带时为全部。线路另有每格的平均延迟 `latency_ms` 和中断时段 `outages`；最后一次中断之后没有成功的检查时，它的 `ongoing` 为真。`window` 支持 1h、6h、24h、7d |

上下线记录按 30 天和约 10 万条清理，每个节点每类会话的最新一条始终保留，下一次变化要和它比较；写入和流量记账共用同一个缓冲和事务，写入失败的批次不重试。没有历史目录也能看实时状态和上下线记录。

## 当前流量与校准

系统累计、今日、套餐周期、隧道流量分别展示，不相加。
SQLite 只保留当前日和当前套餐周期；跨边界覆盖旧值，不保留历史账本。

- 首个有效样本只建立基线。boot、接口变化或累计回退时重建基线，这一个样本不计流量。
- 同一事务保存基线、今日 RX/TX 和周期 RX/TX；失败整体回滚，下一样本从旧基线继续。
- 今日按配置的 `timezone` 在日历零点划分，支持夏令时，不固定按 86400 秒划日。
- 套餐每月固定日期重置，与今日用同一个时区，日期不存在时取月末；管理员也可随时手动重置一次，
  之后仍按月自动重置。重置清空周期 RX/TX 和校准差额，保留今日与系统基线。
- Max 使用整周期累计 RX/TX 的较大值；total 为两者之和，rx/tx 为对应方向。
  已用量等于原始计费用量加校准差额。管理员输入非负已用值时只重算差额。
- 套餐修改立即生效；切换计费类型时重算差额以保持已用值，再按新类型继续累计。
- 跨边界增量按接收时间比例分摊。同一次开机内计数是连续的，上报中断后的第一个样本补齐
  中断期间的全部流量。中途接入和基线重建之前的流量没有计入，也不另作标记，由管理员校准。

样本先进有界的内存缓冲，由后台协程按到达顺序批量写入，不阻塞连接的处理。`Healthy()` 在缓冲满或写事务失败时返回 false，
下一次成功的计数器批次可以从持久基线恢复。重启恢复累计，不恢复在线状态。
流量使用精确整数和十进制字符串，不能把未知数据当成零或服务商账单。

## 可选历史

`historyDataPath` 默认空，历史关闭；填写目录后在本进程内运行
VictoriaMetrics `lib/storage`，不启动额外服务或端口。`retentionDays` 默认 7，
允许 1–365；历史目录独立于控制库。历史不可用时实时上报与当前流量记账继续工作。
一次查询读取的样本数有上限，按最长的 7 天窗口、每条序列每秒一个样本的两倍计算。超过上限的查询被拒绝，
但不算存储故障，不会把历史状态标成降级。
历史状态区分 `disabled`、`ready`、`degraded`，无样本保持空值，不补零。
TSDB 以浮点数保存曲线指标，不能替代 SQLite 的精确套餐账本。实现细节见
[store/README.md](store/README.md)。

## 实时与历史 API

`GET /api/public/v1/nodes` 返回 `{nodes, generated_at, refresh_seconds}`，其中 `refresh_seconds` 是事件流的推送周期，
页面按它显示刷新秒数；`GET /events/public` 立即发送一次，此后按上报间隔（限制在 2 至 8 秒）
发送同结构 `event: snapshot`。两者复用发布点编码好的同一字节串，不逐请求重新编码。
API/SSE 使用 `Cache-Control: no-store`。公开 SSE 最多 128 并发。管理端没有事件流，管理页定时请求
`GET /api/admin/v1/nodes`，每次请求都验证会话。管理快照不缓存，每次请求现算，配置修改后的下一次请求
一定是新的；JSON 编码及网络读写不占用配置锁。后台配置刷新持配置锁读取
数据库并应用，与管理写入串行，读到的不会早于已提交的写入，因此不会恢复已撤销的凭据。
隐藏节点不进入公开列表或公开历史接口。

公网部署的来源限额由 nginx 执行，见 [反代模板](../packaging/nginx.conf.example) 与
[部署说明](../packaging/README.md#nginx-反代与来源限流)。来源限额不从转发头读取。程序保留 OAuth 回调出站请求的全站并发上限和 SSE 总并发限制；OAuth 的来源限额只由反代执行。模板未安装时，SSE 总量限制不能
防止单一来源占满名额；多来源请求仍受全站容量上限约束。

公开节点包括会话/新鲜度、硬件摘要、实时指标、`public_note`、`traffic_today`、
`traffic_plan` 和 `billing`。费用、到期时间和续费说明都没填时不带 `billing`。`traffic_today`
包含 `day/timezone/rx_bytes/tx_bytes`；`traffic_plan` 包含额度、类型、每月重置日、
周期起止、RX/TX 和已用。系统累计仍在实时 metrics 中，隧道流量不公开。
`hardware` 只含 `os/arch/virt/cpu_name/cpu_cores/agent_version`，保留质量标记。
每个节点带 `region`（`{id, name}`）；节点按配置里的地域顺序、再按编号排列。

公开投影不含私有备注、主机名、IP、精确内核、boot/interface 标识、FRP 身份/目标和凭据。
实时 uint64 和流量字节值使用十进制字符串，缺样为 null。费用是管理员填写的一段文字，原样下发。

`GET /api/public/v1/nodes/{id}/history?window=1h` 的窗口支持 `1h/6h/24h/7d`，`window` 是唯一参数，其他参数或重复的 `window` 返回 400；
对应 1/1/5/30 分钟步长，最多 500 点。返回 storage 状态、样本数和字段均值；
不从历史接口提供今日流量。
历史查询最多 8 个并发、请求预算 2 秒，匿名访问仍受节点公开策略约束。

## GitHub 管理登录与 API

只接受 github.com OAuth；不提供管理员密码或令牌登录，也没有本地管理员表。
未配置 OAuth 时 `GET /api/admin/v1/auth` 返回 `{provider:"github",enabled:false}`，
管理读写不开放。配置四项 OAuth 参数后，使用 state、短期 cookie 和 PKCE
完成授权码交换；只有 GitHub 返回的数字 ID 属于 `githubAdminIDs` 的个人账号可创建管理会话。
服务端不保存未完成的授权：state、PKCE 校验值和 10 分钟的过期时间密封在 OAuth 临时
Cookie 中，密钥在进程启动时随机生成且只在内存，重启后进行中的登录需要重新发起。
回调解封 Cookie、核对过期时间和 state 后才向 GitHub 换取身份；授权码的一次性由 GitHub 保证。
换取身份的出站请求全站最多同时 4 个，满时回调立即按登录失败返回，不排队。按来源限流由反代完成。
GitHub access token 只用于本次身份查询，不持久化，也不发送给浏览器。

管理会话保存在内存，固定 8 小时过期，最多 64 个；重启需重新登录。
会话 Cookie 为 `frp_monitor_admin`，Path=/、HttpOnly、SameSite=Strict；OAuth 临时
Cookie 为 SameSite=Lax，便于回调。写请求检查同源和 `X-CSRF-Token`，JSON 最大 1 MiB，
拒绝未知字段、多余的尾随内容和非法 UTF-8，其余按标准 JSON 解码。所有管理响应禁止缓存，不开放 CORS。
同源检查将 HTTPS 443、HTTP 80 与省略默认端口视为相同来源，仍校验协议、Host 和实际端口。

| 方法与路径 | 请求 / 结果 |
|---|---|
| `GET /api/admin/v1/auth` | 查询 GitHub 登录是否可用 |
| `GET /api/admin/v1/auth/github` | 跳转 github.com 授权 |
| `GET /api/admin/v1/auth/github/callback` | 校验回调并建立会话 |
| `GET /api/admin/v1/session` | 当前登录名、CSRF 与过期时间 |
| `POST /api/admin/v1/logout` | 注销当前会话 |
| `GET /api/admin/v1/nodes` | 上报间隔、各地域、全部节点及其隧道和合计。地域的 `number` 是配置里的编号，`enrollment_at`（转发机的在顶层 `relay_enrollment_at`）是当前安装密钥的生成时间，没有时为 `null`；不含 FRP token。`lines` 是配置里的线路，其中一跳的 `overloaded` 表示这台机器要转发的端口超过 128 个，它不会照做；`forwards` 是选中的端口 `{line, port}`，配置里已没有的线路排在最后 |
| `GET /api/admin/v1/shadowsocks` | 配置里的 `shadowsocksPassword`：`{password}`，没配置时为空 |
| `POST /api/admin/v1/forwards` | `{line, ports}`，在线路上转发这些端口，要么全加要么全不加。端口须属于终点地域且不是控制端口，否则 400；有机器已把端口转给别处，或超过 128 个，返回 409 |
| `DELETE /api/admin/v1/forwards` | `{line, ports}`，停止转发 |
| `POST /api/admin/v1/enrollment` | `{region}`，生成该地域的安装密钥，`relay` 是转发机的，并替换旧的，返回一次性明文 `{token}` |
| `PATCH /api/admin/v1/nodes/{id}/settings` | 完整可编辑配置、`config_revision`、可选 `traffic_used_bytes` |
| `POST /api/admin/v1/nodes/{id}/reset-traffic` | `{config_revision}`，重置当前套餐周期 |
| `POST /api/admin/v1/nodes/{id}/rotate` | 返回新的一次性节点 token |
| `POST /api/admin/v1/nodes/{id}/reinstall` | 生成该节点的重装密钥并替换旧的，返回一次性明文 `{id, token, expires_at}` |
| `DELETE /api/admin/v1/nodes/{id}` | 删除节点 |

配置和计费修改写入 SQLite，不改外部 JSON 文件。修订冲突返回 409，未知节点 404，
未登录 401，同源/CSRF 拒绝 403，非法输入 400，存储不可用 503。
管理写入不随 HTTP 请求取消，也不设期限：浏览器断开后仍等到控制库给出结果。成功响应表示已提交，
且内存中的凭据和配置在响应前已更新；提交后回读失败时关闭全部节点授权，等下一次刷新成功再恢复。
错误响应表示未提交。只有进程关停会中断等待，此时结果以重启后读到的数据库为准。
管理接口的节点包含 `settings`、费用/流量、主机资料和隧道；公开 API 始终使用独立白名单。

## 验证

当前验收命令见 [tests/README.md](../tests/README.md)。控制库测试覆盖自增 ID、
凭据唯一性、精确大整数、时区与 DST、月末重置和手动重置、校准/计费类型切换、
基线重建、事务失败恢复、重启和上下线记录；隧道测试覆盖求差、合计、四层趋势和会话中断；整体验收还需结合 OAuth、Web、历史后端、真实二进制
与原版 frps 回归，不能将单个包测试通过视为部署完成。
