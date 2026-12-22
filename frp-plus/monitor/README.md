# Monitor

主控提供独立 Listener、节点认证、内存实时状态、公开/管理 JSON、公开 SSE、当前流量统计、
可选指标历史和 FRP 服务端观测。测试与实机验收方法见 [测试说明](../tests/README.md)。
构建时映射到固定 FRP 源码的 `extension/frpmonitor/monitor`，不依赖上游 `server` 根包。
入口为 `Start(ctx, shared.MonitorConfig, ...shared.ServerProvider)`、`Service.Address()`、
`Service.Close()`。监控与原生 FRP 转发的监听、认证和生命周期相互隔离。

## 启动配置

监控的配置单独放在 `frp-plus.toml`，用 `--plus-config` 指定；不指定时监控关闭。默认监听 `127.0.0.1:7401`，需要指定
`databaseFile`。非 loopback 监听必须配置 `certFile` / `keyFile`；可以使用内置 TLS，
或在回环 Listener 前放置 HTTPS/WSS 反向代理。不要复用 Dashboard 或 FRP 控制端口。

```toml
bindAddr = "127.0.0.1"
bindPort = 7401
databaseFile = "/private/frp-plus/data/control.sqlite"
reportIntervalSeconds = 1
historyDataPath = "" # 留空关闭；填写私有目录即启用
retentionDays = 7

# 以下四项一起配置后开放 GitHub 管理登录。
githubClientID = "OAUTH_APP_CLIENT_ID"
githubClientSecret = "OAUTH_APP_CLIENT_SECRET"
githubCallbackURL = "https://monitor.example.invalid/api/admin/v1/auth/github/callback"
githubAdminIDs = [123456789] # 占位值，须替换
```

以上地址和身份仅为占位示例。OAuth callback 必须是实际管理入口的 HTTPS URL，
本机开发可显式使用字面量 loopback 的 HTTP 地址；路径固定为
`/api/admin/v1/auth/github/callback`。代理应保留外部 Host。安全 Cookie 根据 TLS
连接或配置的 HTTPS callback 设置，不信任客户端提供的转发头。
启动配置改变后重启。Client Secret 只在这份配置里，不写入 SQLite、页面、日志或公开 API；文件权限必须是 0600 或 0640。

节点注册时要用的 FRP token 不在这里重复填写，主控直接取本进程 frps 的 `auth.token`。

## 配置加载

原生配置和专用配置是两个文件，互不包含。`frps.toml` 因此始终是官方 frps 也能读的文件，
照官方文档修改即可；frp-plus 的设置全部在 `frp-plus.toml` 的顶层。两个文件用同一个
FRP 原生加载器读取，TOML、YAML、JSON 使用相同的 camelCase 字段。

```sh
frp-plus-server verify -c /private/frp-plus/frps.toml --plus-config /private/frp-plus/frp-plus.toml
frp-plus-server -c /private/frp-plus/frps.toml --plus-config /private/frp-plus/frp-plus.toml
```

启动顺序为：读取两个文件 → 展开 FRP 的 `{{ .Envs.NAME }}` 环境变量模板 →
按格式解析 → 补默认值 → 校验配置 → 初始化 SQLite、管理登录与可选 TSDB。
未知字段报错：写在 `frps.toml` 里的 `[monitor]`、写在 `frp-plus.toml` 里的原生设置都会拒绝启动。
专用配置始终按严格模式读取，不受 `--strict_config` 影响。运行二进制不自动读取 `.env`、不扫描其他目录，
也不自动回写文件。

环境变量只影响显式引用它的字段，不自动覆盖同名配置。例如以下 YAML 片段：

```yaml
databaseFile: /private/frp-plus/data/control.sqlite
historyDataPath: {{ printf "%q" (or .Envs.FRP_MONITOR_HISTORY_DATA_PATH "") }}
retentionDays: 7
githubClientID: OAUTH_APP_CLIENT_ID
githubClientSecret: {{ .Envs.OAUTH_APP_CLIENT_SECRET }}
githubCallbackURL: https://monitor.example.invalid/api/admin/v1/auth/github/callback
githubAdminIDs: [123456789]
```

未提供环境变量时，例中的历史目录为空；设置变量后启用。管理员名单仍直接写在主控
配置里。不想把密钥写进文件时，可以像例中那样从进程环境变量取。相对运行路径按进程工作目录解析，
部署建议使用绝对路径或固定 systemd `WorkingDirectory`。今日统计取主控系统时区，
也可由启动进程的标准 `TZ` 环境变量确定；套餐的每月重置用同一个时区，不另设时区配置。

`.env` 只供 `local.py` / `ops.py` 初始化和构建工具使用；这些工具读取顺序是默认值 →
子项目 `.env` → 进程环境变量，生成 TOML 后不会继续联动。已有安装修改实际运行配置并
重启。节点与套餐属于 SQLite 业务数据，通过管理界面即时修改，不回写启动配置。

参考：[哪吒配置加载源码](https://github.com/nezhahq/nezha/blob/master/model/config.go)、
[哪吒 TSDB 目录开关](https://nezha.wiki/guide/q15.html)。哪吒的 `NZ_` 环境变量映射和配置
回写属于其自身实现，本项目沿用 FRP 的显式模板机制，避免出现两套覆盖规则。

## SQLite 控制库与节点凭据

新建控制库使用 [schema v15](control/schema.sql)。表结构每改一次，版本号就加一。主控只打开空库或 v15 库，其他版本的库拒绝启动且不改动文件，没有迁移。旧版上线到本版的步骤见[全新安装](../README.md#全新安装)。

| 表 | 内容 |
|---|---|
| `nodes` | 主机资料、公开策略、费用、套餐、今日及周期用量、计数器基线、令牌摘要和修订号 |
| `frps_client_events` | 服务端客户端上下线、原生事件序号、缺失事件数和临时身份标记 |

节点 ID 是 SQLite 自增整数，API 返回十进制字符串。删除后不复用，最多 1,024 个节点。


打开时自检一次：数据库直接父目录、数据库及 WAL/SHM 的权限不得对组和其他人开放。
使用 WAL 和 FULL 同步；配置更新与当前流量更新都是普通事务，同一时刻只执行一个。
调用方的 context 只能阻止事务开始，事务开始后返回的就是它提交或回滚的真实结果。
`config_revision` 只随管理员修改递增，采样不修改版本。
控制库是认证和记账的权威来源，失败必须报告不可用，不能作为可选历史后端处理。

停服共用一个期限：收到退出信号后，主控先把已接收的样本写进控制库，再关闭历史，
整个过程最多 8 秒；frps 为此等待 9 秒，systemd 单元的 `TimeoutStopSec` 是 10 秒。
期限内没写完或写入失败时在日志里告警，说明最后一批样本可能丢失。

节点令牌由至少 32 个随机字节进行无填充 base64url 编码；`token_sha256` 只保存该
编码文本的 SHA256 小写摘要。注册和轮换响应仅返回一次明文，读取接口不返回令牌或摘要。
安装密钥的格式和保存方式相同，放在只有一行的 `enrollment` 表里，重新生成即替换。
重装密钥的格式相同，摘要只在内存里，主控重启后失效。
不复用 FRP/OIDC/Dashboard 凭据。轮换关闭旧监控连接，包括尚未完成 hello 的连接；
删除节点后，公开列表和历史入口立即不再提供该节点。
原生 FRP 连接与凭据不随监控凭据操作改变。

客户端连接 `/agent/v1/ws`，通过 `Authorization: Bearer <token>` 握手，禁止浏览器 Origin。

### 节点注册

节点不在管理页创建。待接入的机器向 `POST /agent/v1/enroll` 注册，由[安装脚本](../packaging/README.md#节点接入)调用：

- 请求头 `Authorization: Bearer <安装密钥>`，表单正文只有一个 `name`（节点名称，脚本填主机名）。
- 主控用默认配置新建节点（公开），返回 201 和 `text/plain` 正文，每行一个 `名称=值`：`id`、`token`（这个节点自己的令牌）、`client_id`（`node-<id>`）、`frp_port`（本进程 frps 的 `bindPort`）、`frp_token`（本进程 frps 的 `auth.token`）。响应禁止缓存。
- 没有安装密钥、密钥不对或已被替换返回 401；控制库不可用、frps 没有使用 token 认证或还没取到 frps 快照返回 503；握手准入限额用尽返回 429；`name` 不合法返回 400。
- 安装密钥只能用在这里：它打不开 `/agent/v1/ws`，节点令牌也不能用来注册。重新生成安装密钥不影响已注册的节点。
- 请求头也可以带某个节点的重装密钥（`POST /api/admin/v1/nodes/{id}/reinstall` 生成）。主控这时不新建节点，只给该节点换一份新令牌，应答格式相同。名称、设置、套餐账本和历史不变，请求里的 `name` 不使用。旧令牌失效，旧连接关闭。
- 重装密钥一小时内有效，只能用一次。再次生成、轮换令牌、删除节点或重启主控都会使它失效，失效后返回 401。生成它不影响节点现有的连接；400、429 和 503 不消耗它。
- FRP token 取自启动时的 frps 配置，frps 换了 token 要重启，重启后注册发出的就是新值。应答每行一个值，所以 token 不能含换行等控制字符，含有时注册返回 503。
节点归属由数据库凭据确定，正文不允许注册或指定节点。先完成 `hello`，再发送 `report`；
同一节点的新连接顶替旧连接。握手之后主控只发送心跳，不再下发任何数据帧。
每条连接按消息数限速：每秒 6 条、突发 16 条。

## 节点出口地址

`network.addresses` 与指标走同一条连接，不推进指标新鲜度和会话时间。主控按节点保存最近
一次上报，放在管理快照的 `network` 中，形如 `{"ipv4": "…", "ipv6": "…"}`，没有查到的
地址族不出现。公开节点 JSON、SSE、历史接口不返回这些地址。地址只在内存保留：节点离线后
继续显示，节点建立新连接时清空，由该连接重新上报。主控不记录监控连接的对端地址，
也不读取转发头。

## 当前流量与校准

系统累计、主控时区今日、套餐周期、FRP 隧道流量分别展示，不相加。
SQLite 只保留当前日和当前套餐周期；跨边界覆盖旧值，不保留历史账本。

- 首个有效样本只建立基线。boot、接口变化或累计回退时重建基线，这一个样本不计流量。
- 同一事务保存基线、今日 RX/TX 和周期 RX/TX；失败整体回滚，下一样本从旧基线继续。
- 今日按主控 `time.Local` 的日历零点划分，支持夏令时，不固定按 86400 秒划日。
- 套餐每月固定日期重置，与今日用同一个时区，日期不存在时取月末；管理员也可随时手动重置一次，
  之后仍按月自动重置。重置清空周期 RX/TX 和校准差额，保留今日与系统基线。
- Max 使用整周期累计 RX/TX 的较大值；total 为两者之和，rx/tx 为对应方向。
  已用量等于原始计费用量加校准差额。管理员输入非负已用值时只重算差额。
- 套餐修改立即生效；切换计费类型时重算差额以保持已用值，再按新类型继续累计。
- 跨边界增量按接收时间比例分摊。同一次开机内计数是连续的，上报中断后的第一个样本补齐
  中断期间的全部流量。中途接入和基线重建之前的流量没有计入，也不另作标记，由管理员校准。

样本先进有界的内存缓冲，由后台协程按到达顺序批量写入，不阻塞 FRP 转发线程。`Healthy()` 在缓冲满或写事务失败时返回 false，
下一次成功的计数器批次可以从持久基线恢复。重启恢复累计，不恢复在线状态。
流量使用精确整数和十进制字符串，不能把未知数据当成零或服务商账单。

## 可选历史

`historyDataPath` 默认空，历史关闭；填写目录后在主控进程内运行
VictoriaMetrics `lib/storage`，不启动额外服务或端口。主控配置 `retentionDays` 默认 7，
允许 1–365；历史目录独立于控制库。历史不可用时实时上报与当前流量记账继续工作。
一次查询读取的样本数有上限，按最长的 7 天窗口、每条序列每秒一个样本的两倍计算。超过上限的查询被拒绝，
但不算存储故障，不会把历史状态标成降级。
历史状态区分 `disabled`、`ready`、`degraded`，无样本保持空值，不补零。
TSDB 以浮点数保存曲线指标，不能替代 SQLite 的精确套餐账本。实现细节见
[store/README.md](store/README.md)。

## 实时与历史 API

`GET /api/public/v1/nodes` 返回 `{nodes, generated_at, refresh_seconds}`，其中 `refresh_seconds` 是事件流的推送周期，
页面按它显示刷新秒数；`GET /events/public` 立即及每两秒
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
周期起止、RX/TX 和已用。系统累计仍在实时 metrics 中，FRP 流量保留自己的口径。
`hardware` 只含 `os/arch/virt/cpu_name/cpu_cores/agent_version`，保留质量标记。
地域主控不附带本地分组。Overview 对公开节点补充唯一的地域标签。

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
| `GET /api/admin/v1/nodes` | 节点、状态与独立的 frps 登记表 |
| `POST /api/admin/v1/enrollment` | 生成安装密钥并替换旧的，返回一次性明文 `{token}`。节点快照的 `enrollment_at` 是当前密钥的生成时间，没有密钥时为 `null` |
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
管理 DTO 包含 `settings`、费用/流量和私有 Facts/FRP；公开 API 始终使用独立白名单。

## FRP 实时与历史

`Start` 接收本进程 frps 的只读快照。后台每秒取样，管理页定时读取。`GET /api/admin/v1/nodes` 的顶层 `frp` 独立于节点列表。采样忙、截断或超过新鲜度上限时不展示旧登记表。

客户端键由 `serverID`、`user`、原生 `clientID` 或临时运行标识、临时标志共同生成。未提供固定标识的客户端重新登录后可能改变身份。聚合前按同一实例及计数 epoch 比较连续样本，间隔要求 250 毫秒至 5 秒。每个实例先做整数差分，汇总用大整数。连接数、流量与速率分别报告覆盖条数。

以下路径均位于 `/api/admin/v1/` 下，要求同源管理员会话，仅接受 GET。

| 路径 | 查询 |
|---|---|
| `frp/events` | 可选 `client_key`，分页读取客户端上下线 |
| `frp/history` | 可选 `client_key`，缺省为本地主控总趋势。`client_key` 加 `proxy`（代理名称，最长 256 字节）为该代理的趋势。`window` 支持 1h、6h、24h、7d |

上下线记录使用 `limit`（1–200）和 `cursor`，按主键倒序翻页；`cursor` 是上一页返回的 `next_cursor`，翻页时过滤条件保持不变。未列出的查询参数一律返回 400。启用历史后主控、客户端和代理各有一组序列，三者写入方式相同，缺失的指标与有效零值区分。代理的序列按“客户端键 + 代理名称”寻址，重新登记后接续原序列，控制库不保存代理的登记记录；每次采样按名称顺序最多写 1,024 条代理。客户端事件从原生 256 条窗口增量写入 SQLite，重试幂等，标记丢失数量。事件按 30 天和条数清理。这些写入与流量记账使用同一种普通事务；在采集器的短期限内轮不到就放弃，留待下一轮重试。没有历史目录也能看实时状态和保留的事件。

## 验证

当前验收命令见 [tests/README.md](../tests/README.md)。核心控制库测试覆盖自增 ID、
凭据唯一性和客户端隔离、精确大整数、主控时区与 DST、月末重置和手动重置、校准/计费类型切换、
基线重建、事务失败恢复和重启；整体验收还需结合 OAuth、Web、历史后端、真实二进制
与原生 FRP 回归，不能将单个包测试通过视为部署完成。
