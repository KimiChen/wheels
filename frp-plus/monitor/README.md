# Monitor

主控提供独立 Listener、节点认证、内存实时状态、公开/管理 JSON 与 SSE、当前流量统计、
可选指标历史和 FRP 服务端观测。测试与实机验收方法见 [测试说明](../tests/README.md)。
构建时映射到固定 FRP 源码的 `extension/frpmonitor/monitor`，不依赖上游 `server` 根包。
入口为 `Start(ctx, shared.MonitorConfig, ...shared.ServerProvider)`、`Service.Address()`、
`Service.Close()`。监控与原生 FRP 转发的监听、认证和生命周期相互隔离。

## 启动配置

原生 frps 的 `[monitor]` 默认关闭。启用后默认监听 `127.0.0.1:7401`，需要指定
`databaseFile`。非 loopback 监听必须配置 `certFile` / `keyFile`；可以使用内置 TLS，
或在回环 Listener 前放置 HTTPS/WSS 反向代理。不要复用 Dashboard 或 FRP 控制端口。

```toml
[monitor]
enabled = true
bindAddr = "127.0.0.1"
bindPort = 7401
databaseFile = "/private/frp-plus/control.sqlite"
reportIntervalSeconds = 1
historyDataPath = "" # 留空关闭；填写私有目录即启用
retentionDays = 7

# 以下四项一起配置后开放 GitHub 管理登录。
githubClientID = "OAUTH_APP_CLIENT_ID"
githubClientSecretFile = "/private/frp-plus/github.secret"
githubCallbackURL = "https://monitor.example.invalid/api/admin/v1/auth/github/callback"
githubAdminIDs = [123456789] # 占位值，须替换
```

以上地址和身份仅为占位示例。OAuth callback 必须是实际管理入口的 HTTPS URL，
本机开发可显式使用字面量 loopback 的 HTTP 地址；路径固定为
`/api/admin/v1/auth/github/callback`。代理应保留外部 Host。安全 Cookie 根据 TLS
连接或配置的 HTTPS callback 设置，不信任客户端提供的转发头。
启动配置改变后重启，密钥必须是外部 0600 常规文件，不写入 SQLite、页面或公开 API。

## 配置加载

借鉴哪吒的单文件配置方式，复用 FRP 原生加载器，不增加监控专用配置文件或加载库。
服务端与客户端各使用自己的单一配置文件；分别将 `monitor` / `telemetry` 放入原生
FRP 配置中。TOML、YAML、JSON 使用相同的 camelCase 字段。

```sh
frp-plus-server verify -c /private/frp-plus/server.yaml
frp-plus-server -c /private/frp-plus/server.yaml
frp-plus-agent -c /private/frp-plus/agent.toml
```

启动顺序为：读取 `-c` 指定文件 → 展开 FRP 的 `{{ .Envs.NAME }}` 环境变量模板 →
按格式解析 → 补默认值 → 校验配置 → 初始化 SQLite、管理登录与可选 TSDB。
保留原生严格模式，未知字段报错。运行二进制不自动读取 `.env`、不扫描其他目录，
不合并第二份监控配置，也不自动回写文件。

环境变量只影响显式引用它的字段，不自动覆盖同名配置。例如以下 YAML 片段：

```yaml
monitor:
  enabled: true
  databaseFile: /private/frp-plus/control.sqlite
  historyDataPath: {{ printf "%q" (or .Envs.FRP_MONITOR_HISTORY_DATA_PATH "") }}
  retentionDays: 7
  githubClientID: OAUTH_APP_CLIENT_ID
  githubClientSecretFile: /private/frp-plus/github.secret
  githubCallbackURL: https://monitor.example.invalid/api/admin/v1/auth/github/callback
  githubAdminIDs: [123456789]
```

未提供环境变量时，例中的历史目录为空；设置变量后启用。管理员名单仍直接写在主控
配置里。密钥用外部私有文件，配置模板只引用路径。相对运行路径按进程工作目录解析，
部署建议使用绝对路径或固定 systemd `WorkingDirectory`。今日统计取主控系统时区，
也可由启动进程的标准 `TZ` 环境变量确定；不增加第二套今日时区配置。

`.env` 只供 `local.py` / `ops.py` 初始化和构建工具使用；这些工具读取顺序是默认值 →
子项目 `.env` → 进程环境变量，生成 TOML 后不会继续联动。已有安装修改实际运行配置并
重启。节点、套餐与探测属于 SQLite 业务数据，通过管理界面即时修改，不回写启动配置。

参考：[哪吒配置加载源码](https://github.com/nezhahq/nezha/blob/master/model/config.go)、
[哪吒 TSDB 目录开关](https://nezha.wiki/guide/q15.html)。哪吒的 `NZ_` 环境变量映射和配置
回写属于其自身实现，本项目沿用 FRP 的显式模板机制，避免出现两套覆盖规则。

## SQLite 控制库与节点凭据

新建控制库使用 [schema v13](control/schema.sql)。有效的 v4 至 v12 库在迁移前检查遗留操作，用 `VACUUM INTO` 封存一致副本并同步文件和目录，随后在一个事务中迁移。旧配置审计、操作、节点绑定、地域内分组和客户端隧道记录随旧库保留。服务端历史保留实例 ID，与原时序键对应。完整步骤见[升级及回退](../README.md#从旧版升级及回退)。

| 表 | 内容 |
|---|---|
| `nodes` | 主机资料、公开策略、费用、套餐、今日及周期用量、计数器基线、令牌摘要和修订号 |
| `settings` | 探测任务及版本 |
| `frps_client_events` | 服务端客户端上下线、原生事件序号、缺失事件数和临时身份标记 |
| `tunnels` 及 `tunnel_*` | 服务端代理身份、实例、代际、采集源、事件及清理位置 |

节点 ID 是 SQLite 自增整数，API 返回十进制字符串。删除后不复用，最多 1,024 个节点。


打开时自检一次：数据库直接父目录、数据库及 WAL/SHM 的权限不得对组和其他人开放。
使用 WAL 和 FULL 同步；配置更新与当前流量更新都是普通事务，同一时刻只执行一个。
调用方的 context 只能阻止事务开始，事务开始后返回的就是它提交或回滚的真实结果。
`config_revision` 只随管理员修改递增，采样不修改版本。
控制库是认证和记账的权威来源，失败必须报告不可用，不能作为可选历史后端处理。

节点令牌由至少 32 个随机字节进行无填充 base64url 编码；`token_sha256` 只保存该
编码文本的 SHA256 小写摘要。创建和轮换响应仅返回一次明文，读取接口不返回令牌或摘要。
不复用 FRP/OIDC/Dashboard 凭据。轮换关闭旧监控连接，包括尚未完成 hello 的连接；
删除节点同时清理其探测配置，公开列表和历史入口立即不再提供该节点。
原生 FRP 连接与凭据不随监控凭据操作改变。

客户端连接 `/agent/v1/ws`，通过 `Authorization: Bearer <token>` 握手，禁止浏览器 Origin。
节点归属由数据库凭据确定，正文不允许注册或指定节点。先完成 `hello`，再发送 `report`；
能力为 `metrics.v1`、`frp.v1` 和 agent 显式开启的 `ping.v1`。

## 节点地址来源

`network.addresses.v1` 通过已鉴权升级响应头预告、hello 声明及响应接受后协商。
`network.addresses` 与指标共用 session 和递增 sequence，但独立记录接收时间，不推进
指标新鲜度。管理快照的 `network` 含两族公网观察与连接来源；公开节点 JSON、SSE、
历史接口不返回这些地址。旧 Agent 为 `unsupported`，新 Agent 未报告为 `unavailable`；
离线、接收或成功时间超过两倍刷新周期标记过期，不伪装为新鲜结果。

主控仅默认信任 socket 对端。反代部署按实际最后一跳显式配置，例如：

```toml
[monitor]
trustedProxyCIDRs = ["127.0.0.1/32"]
```

这是示例范围，不代表任何生产拓扑。最多 32 个不重复、规范 CIDR，配置改变后重启。
只有直接对端可信时解析来源头；单个 `X-Forwarded-For` 从右向左剥离可信跳点，最多
16 项/2048 字节，无 XFF 才使用单个 `X-Real-IP`。重复、缺失或畸形头退回直接对端。
来源地址不参与鉴权、连接限额、节点身份或 FRP 归属；不将反代地址用作公网出口。

## 当前流量与校准

系统累计、主控时区今日、套餐周期、FRP 隧道流量分别展示，不相加。
SQLite 只保留当前日和当前套餐周期；跨边界覆盖旧值，不保留历史账本。

- 首个有效样本只建立基线。boot、接口变化或累计回退时重建基线并标记不完整。
- 同一事务保存基线、今日 RX/TX 和周期 RX/TX；失败整体回滚，下一样本从旧基线继续。
- 今日按主控 `time.Local` 的日历零点划分，支持夏令时，不固定按 86400 秒划日。
- 套餐按独立时区每月固定日期重置，日期不存在时取月末；也支持仅手动重置。
  重置清空周期 RX/TX 和校准差额，保留今日与系统基线。
- Max 使用整周期累计 RX/TX 的较大值；total 为两者之和，rx/tx 为对应方向。
  已用量等于原始计费用量加校准差额。管理员输入非负已用值时只重算差额。
- 套餐修改立即生效；切换计费类型时重算差额以保持已用值，再按新类型继续累计。
- 跨边界增量按接收时间比例分摊。中途接入、缺口或基线重建产生的 `partial`
  保留在当前日或套餐周期内，后续正常采样和已用量校准不会补齐此前缺失。
- 新统计范围从零开始，先标为不完整，由第一段跨过边界的增量决定：该段不超过缺口阈值
  （10 秒与 3 个上报间隔中的较大值）即连续上报，范围标为完整；超过阈值或基线重建则保持
  不完整。边界上恰有精确计数器基线时直接完整。节点在边界后一直不上报时保持不完整。
  今日与套餐周期分别判定。

样本先进有界的内存缓冲，由后台协程按到达顺序批量写入，不阻塞 FRP 转发线程。`Healthy()` 在缓冲满或写事务失败时返回 false，
下一次成功的计数器批次可以从持久基线恢复。重启恢复累计，不恢复在线状态。
流量使用精确整数和十进制字符串，不能把未知数据当成零或服务商账单。

## 可选历史与探测

`historyDataPath` 默认空，历史关闭；填写目录后在主控进程内运行
VictoriaMetrics `lib/storage`，不启动额外服务或端口。主控配置 `retentionDays` 默认 7，
允许 1–365；历史目录独立于控制库。历史不可用时实时上报与当前流量记账继续工作。
历史状态区分 `disabled`、`ready`、`degraded`，无样本保持空值，不补零。
TSDB 以浮点数保存曲线指标，不能替代 SQLite 的精确套餐账本。实现细节见
[store/README.md](store/README.md)。

探测完整文档通过管理接口读写，保存到 `settings.probe_json`：

```json
{
  "version": 1,
  "nodes": [{
    "agent_id": "1",
    "tasks": [{"id": "public-service", "name": "服务连通性", "target": "probe.example.invalid:443", "interval": 5}]
  }]
}
```

示例目标不可直接运行。只允许已知节点；每节点最多 64 项，间隔 5–3600 秒。
修改时递增版本并提交完整列表，空列表清空。旧版本在途结果丢弃，未知任务、未来版本和
重复序号拒绝。目标变化使用新的内部任务摘要，避免串接不同目标的历史。
agent 仍会校验解析后的 IP；主控任务配置不能绕过 agent 的目标授权策略。

## 实时与历史 API

`GET /api/public/v1/nodes` 返回 `{nodes, generated_at}`；`GET /events/public` 立即及每两秒
发送同结构 `event: snapshot`。两者复用发布点编码好的同一字节串，不逐请求重新编码。
API/SSE 使用 `Cache-Control: no-store`。公开 SSE 最多 128 并发，管理 SSE 独立最多 64 并发，
互不挤占；管理 SSE 每秒重验会话。管理快照每秒统一投影和编码，GET/SSE 共享缓存；
配置修改使旧缓存立即失效，JSON 编码及网络读写不占用配置锁。后台配置刷新持配置锁读取
数据库并应用，与管理写入串行，读到的不会早于已提交的写入，因此不会恢复已撤销的凭据或旧探测任务。
隐藏节点不进入公开列表或公开历史接口。

公网部署的来源限额由 nginx 执行，见 [反代模板](../packaging/nginx.conf.example) 与
[部署说明](../packaging/README.md#nginx-反代与来源限流)。来源限额不从转发头读取。显式配置的可信反代链用于连接来源展示，并标明哪些对端是反代。程序保留全局 OAuth 发起容量和 SSE 总并发限制。直接连到主控的来源另有各自的 OAuth 发起额度（突发 2 次，此后每 10 秒 1 次，与模板一致），单一地址不能耗尽全局容量；回环和 `trustedProxyCIDRs` 内的对端视为反代，其后的访客无法在程序内区分，只受全局容量约束，由反代按来源限流。模板未安装时，SSE 总量限制不能
防止单一来源占满名额；多来源请求仍受全站容量上限约束。

公开节点包括会话/新鲜度、硬件摘要、实时指标、`public_note`、`traffic_today` 和按公开
策略裁剪的 `billing` / `traffic_plan`。费用默认不公开，套餐默认公开。`traffic_today`
包含 `day/timezone/rx_bytes/tx_bytes/partial`；`traffic_plan` 包含额度、类型、重置设置、
周期起止、RX/TX、已用与不完整标记。系统累计仍在实时 metrics 中，FRP 流量保留自己的口径。
`hardware` 只含 `os/arch/virt/cpu_name/cpu_cores/agent_version`，保留质量标记。
地域主控不附带本地分组。Overview 对公开节点补充唯一的地域标签。`frp` 只保留主机自报的 `control_state`、`proxy_total`、`proxy_running`。

公开投影不含私有备注、主机名、IP、精确内核、boot/interface 标识、FRP 身份/目标和凭据。
实时 uint64 与费用最小单位、流量字节值使用十进制字符串，缺样为 null。

`GET /api/public/v1/nodes/{id}/history?window=1h` 的窗口支持 `1h/6h/24h/7d`，`window` 是唯一参数，其他参数或重复的 `window` 返回 400；
对应 1/1/5/30 分钟步长，最多 500 点。返回 storage 状态、样本数、估计覆盖秒数、字段均值，
以及探测公开标签、延迟、失败率和最新结果；不再从历史接口提供今日流量。
历史查询最多 8 个并发、请求预算 2 秒，匿名访问仍受节点公开策略约束。

## GitHub 管理登录与 API

只接受 github.com OAuth；不提供管理员密码或令牌登录，也没有本地管理员表。
未配置 OAuth 时 `GET /api/admin/v1/auth` 返回 `{provider:"github",enabled:false}`，
管理读写和 SSE 不开放。配置四项 OAuth 参数后，使用 state、短期 cookie 和 PKCE
完成授权码交换；只有 GitHub 返回的数字 ID 属于 `githubAdminIDs` 的个人账号可创建管理会话。
服务端不保存未完成的授权：state、PKCE 校验值和 10 分钟的过期时间密封在 OAuth 临时
Cookie 中，密钥在进程启动时随机生成且只在内存，重启后进行中的登录需要重新发起。
回调解封 Cookie、核对过期时间和 state 后才向 GitHub 换取身份；授权码的一次性由 GitHub 保证。
换取身份的出站请求全站最多同时 4 个，满时回调立即按登录失败返回，不排队。按来源限流由反代完成。
GitHub access token 只用于本次身份查询，不持久化，也不发送给浏览器。

管理会话保存在内存，固定 8 小时过期，最多 64 个；重启需重新登录。
会话 Cookie 为 `frp_monitor_admin`，Path=/、HttpOnly、SameSite=Strict；OAuth 临时
Cookie 为 SameSite=Lax，便于回调。写请求检查同源和 `X-CSRF-Token`，JSON 最大 1 MiB，
拒绝重复、未知、大小写别名字段和非法 null。所有管理响应禁止缓存，不开放 CORS。
同源检查将 HTTPS 443、HTTP 80 与省略默认端口视为相同来源，仍校验协议、Host 和实际端口。

| 方法与路径 | 请求 / 结果 |
|---|---|
| `GET /api/admin/v1/auth` | 查询 GitHub 登录是否可用 |
| `GET /api/admin/v1/auth/github` | 跳转 github.com 授权 |
| `GET /api/admin/v1/auth/github/callback` | 校验回调并建立会话 |
| `GET /api/admin/v1/session` | 当前登录名、CSRF 与过期时间 |
| `POST /api/admin/v1/logout` | 注销当前会话 |
| `GET /api/admin/v1/nodes`、`GET /events/admin` | 节点、状态与独立的 frps 登记表 |
| `POST /api/admin/v1/nodes` | `{name}`，返回数字 ID 字符串及一次性节点 token |
| `PATCH /api/admin/v1/nodes/{id}/settings` | 完整可编辑配置、`config_revision`、可选 `traffic_used_bytes` |
| `POST /api/admin/v1/nodes/{id}/reset-traffic` | `{config_revision}`，重置当前套餐周期 |
| `POST /api/admin/v1/nodes/{id}/rotate` | 返回新的一次性节点 token |
| `DELETE /api/admin/v1/nodes/{id}` | 删除节点及其探测配置 |
| `GET /api/admin/v1/probes` | 当前完整探测文档 |
| `PUT /api/admin/v1/probes` | 提交版本递增的完整探测文档 |

配置和计费修改写入 SQLite，不改外部 JSON 文件。修订冲突返回 409，未知节点 404，
未登录 401，同源/CSRF 拒绝 403，非法输入 400，存储不可用 503。
管理写入不随 HTTP 请求取消，也不设期限：浏览器断开后仍等到控制库给出结果。成功响应表示已提交，
且内存中的凭据和配置在响应前已更新；提交后回读失败时关闭全部节点授权，等下一次刷新成功再恢复。
错误响应表示未提交。只有进程关停会中断等待，此时结果以重启后读到的数据库为准。
管理 DTO 包含 `settings`、费用/流量和私有 Facts/FRP；公开 API 始终使用独立白名单。

## FRP 实时与历史

`StartWithTunnelProvider` 接收本进程 frps 的只读快照和代理实例观察器。后台每秒取样并发布给已登录的管理会话。`GET /api/admin/v1/nodes` 和 `GET /events/admin` 的顶层 `frp` 独立于节点列表。采样忙、截断或超过新鲜度上限时不展示旧登记表。

客户端键由 `serverID`、`user`、原生 `clientID` 或临时运行标识、临时标志共同生成。未提供固定标识的客户端重新登录后可能改变身份。聚合前按同一实例及计数 epoch 比较连续样本，间隔要求 250 毫秒至 5 秒。每个实例先做整数差分，汇总用大整数。连接数、流量与速率分别报告覆盖条数。

以下路径均位于 `/api/admin/v1/` 下，要求同源管理员会话，仅接受 GET。

| 路径 | 查询 |
|---|---|
| `frp/events` | 可选 `client_key`，分页读取客户端上下线 |
| `frp/history` | 可选 `client_key`，缺省为本地主控总趋势。`window` 支持 1h、6h、24h、7d |
| `tunnels` | 可按 `client_key`、`native_instance_id` 过滤实际服务端代理，`kind` 仅支持 proxy |
| `tunnels/{id}/instances` | 获取代理各次登记，返回数据库实例 ID、原生 UUID 及代次 |
| `tunnels/{id}/events` | 可按 `instance_id` 和配对的 `from_ms`、`to_ms` 查询 |
| `tunnels/{id}/history` | 指定 `instance_id` 和 `window`，获取单次登记的连接及流量趋势 |

列表使用 `limit` 和 `cursor`。分页游标与过滤条件绑定。启用历史后按独立的主控、客户端、实例序列落盘，缺失和不支持的指标与有效零值区分。客户端事件从原生 256 条窗口增量写入 SQLite，重试幂等，标记丢失数量。事件按 30 天和条数清理。这些写入与流量记账使用同一种普通事务；在采集器的短期限内轮不到就放弃，留待下一轮重试。没有历史目录也能看实时状态和保留的事件。

## 验证

当前验收命令见 [tests/README.md](../tests/README.md)。核心控制库测试覆盖自增 ID、
凭据唯一性和客户端隔离、精确大整数、主控时区与 DST、月末/手动重置、校准/计费类型切换、
基线重建、事务失败恢复和重启；整体验收还需结合 OAuth、Web、历史后端、真实二进制
与原生 FRP 回归，不能将单个包测试通过视为部署完成。
