# 发布与恢复

`python3 scripts/frp.py package` 生成 Linux amd64/arm64 发布包，包含三个二进制
（`frp-plus-agent`、`frp-plus-server` 及可选使用的 `frp-plus-overview`）、
固定上游记录、构建信息、校验和、许可原文、下列运维工具、控制库 SQL、备份清单、三地 Overview 和反代模板及 `.env.example`。
包不包含运行时目录、Token、证书、数据库或本地 `.env`。
二进制运行不需要 Node、Python 或 SQLite CLI。初始化和备份工具需要 Python 3.11+
及其标准库 sqlite3。运行前校验发布目录和包内的 `SHA256SUMS`。

## 服务端初始化

在解压目录复制 `.env.example` 为 `.env`，按需设置 `FRP_SERVER_PORT`（默认17000）、
`FRP_MONITOR_PORT`（默认17401）、采样周期和保留天数（1–365天）。这些只影响新生成的配置。
配置与当前流量写入 `control.sqlite`。`FRP_MONITOR_HISTORY_DATA_PATH` 默认留空，关闭指标历史。
填写 `history` 时，初始化工具将其转换为运行目录内的绝对路径。也可以指定其他运行目录内
的私有子目录。拒绝目录穿越、符号链接、运行文件冲突和外部路径。初始化不创建历史目录，
启动主控后才由内嵌 TSDB 建立，无需额外进程。

主控与 agent 各使用一个原生 FRP 配置文件，监控配置直接放在对应 `monitor` / `telemetry`
节中。运行时支持 TOML、YAML 和 JSON。工具生成 TOML，`historyDataPath` 非空即启用
指标历史，留空即关闭，没有独立的历史开关或额外监控配置文件。
准备正确匹配访问主机名的 TLS 证书/私钥，将输入文件权限设为0600。

```sh
python3 scripts/ops.py server-init \
  --directory /var/lib/frp-plus \
  --tls-cert /secure/input/tls.crt --tls-key /secure/input/tls.key \
  --server-id primary
```

目标目录必须不存在，父目录必须存在。路径不接受符号链接。工具生成0700目录和0600文件，
独立随机生成 FRP token，初始化空节点列表和探测配置到 `control.sqlite`。它默认绑定
`0.0.0.0`，可用 `--bind` 改为其他IP。FRP端口和监控TLS端口各自配置防火墙。
原生 Dashboard 和独立的 `metricsServer` 默认关闭。Plus 主机采集和 FRP 连接页均可独立工作。
如果需要原生 Prometheus 采集，建议将 `metricsServer.addr` 保持为回环地址，设置独立的端口和凭据。
`/healthz` 不要求 HTTP 基本认证。避免将该监听器暴露到公网。

管理员只通过 github.com 的 OAuth 登录。初始化前在 `.env` 设置以下四项：

- `FRP_GITHUB_CLIENT_ID`：GitHub OAuth App 的 Client ID。
- `FRP_GITHUB_CLIENT_SECRET_FILE`：保存 Client Secret 的0600文件路径。去除首尾空白后须为8–256字节，不能含空格、制表符、换行或 NUL。工具复制为运行目录 `github.secret`。
- `FRP_GITHUB_CALLBACK_URL`：公开 HTTPS 地址，路径必须为 `/api/admin/v1/auth/github/callback`，与 GitHub App 设置完全一致。
- `FRP_GITHUB_ADMIN_IDS`：已核验的 GitHub 数字账户 ID，用英文逗号分隔。最多 32 项，禁止零、负数与重复值。

四项一起填写。全部留空时可以运行公开监控，管理页面显示登录尚未配置。没有管理员令牌
登录或备用密码。白名单写在主控 `server.toml` 的 `monitor.githubAdminIDs`，修改后重启主控。
不要把 Client Secret 内容放入 `.env`、命令行或公开仓库。管理员在 `/admin/` 登录后创建节点、
维护费用及套餐、安全保存只显示一次的 agent token。
节点 ID 为自增数字，详情地址为 `/node/1`。节点令牌与 GitHub 登录凭据独立。

## nginx 反代与来源限流

使用包内 [nginx.conf.example](nginx.conf.example) 时，将其包含在 nginx 的 `http {}` 中，
替换域名、证书路径及上游端口。模板以 HTTPS 443 对外提供网页、SSE 与 WSS，监控上游
为 `127.0.0.1:17401`。主控 `monitor.bindAddr` 应为 `127.0.0.1`，使用回环 HTTP 时清空
`monitor.certFile/keyFile`。FRP 的监听和 TLS 配置保持独立。代理保留外部 Host（含端口），
GitHub callback 使用公开 HTTPS 地址，节点使用 `wss://monitor.example.invalid/agent/v1/ws`。

模板以连接来源 `$binary_remote_addr` 计数，返回 429 表示触发限制：

| 入口 | 来源限额 |
|---|---|
| OAuth 发起 | 每 IP 每分钟 6 次，允许 1 次突发。回调不占此额度 |
| OAuth 回调 | 每 IP 每分钟 6 次，允许 1 次突发。与发起额度各自独立 |
| 公开 SSE | 每 IP 4 路、全站 96 路。新连接每 IP 每秒 1 次，允许 4 次突发 |
| 管理 SSE | 每 IP 8 路，独立于公开 SSE 配额 |
| 公开 API | 每 IP 每秒 10 次，允许 20 次突发 |

程序仍保留 OAuth 回调向 GitHub 出站请求的全站并发上限（4 个）和公开/管理 SSE 的 128/64 路上限；OAuth 的来源限额只由反代执行，不经反代直接连到主控的来源不受上表约束。公开 SSE 每两秒推送。
这些限制控制请求与连接数，不是固定的每秒字节带宽保证。共享 NAT 的访客共用来源额度，
部署者可按实际访问量调整。nginx 之前另有 CDN/代理时，只通过 `set_real_ip_from` 信任其
明确的地址段，再配置 `real_ip_header`。禁止信任所有地址或直接按客户端传来的 XFF 限流。
后端仅回环监听，避免绕过 nginx。详见 nginx 官方的
[请求限流](https://nginx.org/en/docs/http/ngx_http_limit_req_module.html) 和
[连接限额](https://nginx.org/en/docs/http/ngx_http_limit_conn_module.html)说明。

合并到现有站点后执行 `nginx -t`，成功后再 reload。源码测试
`python3 -m unittest discover -s tests -p nginx_test.py -v` 使用隔离 nginx 和临时证书，
验证来源限额、回调、伪造 XFF 和 WSS 升级。不会修改正在运行的 nginx。

### 独立地域与汇总机

- 每地域使用独立机器。精确域名、证书和 GitHub 回调一一对应。`server-init --bind` 会同时影响原生监听与监控监听。使用反代时只把生成配置的 `[monitor]` 段改为回环 HTTP，保留原生控制端口和业务代理的必要监听。
- 只让 Overview 读取数据时，在 `nginx.conf.example` 的 `/events/public` 与 `/api/public/` 两处一起启用 `allow` 和 `deny all`。将文档地址替换为汇总机的真实出口，必要时补充 IPv6 和授权运维来源。这会同时限制直接打开地域公开页的用户。管理会话和 WSS 路径仍各自鉴权。
- [业务泛域名模板](nginx-vhost.conf.example) 用于 `*.hk.example.invalid` 的 HTTP 服务。为根域及泛域分别提供匹配证书或覆盖两者的证书。原生 frps 设置 `subDomainHost = "hk.example.invalid"` 和 `vhostHTTPPort = 18081`，按实际端口调整。仅允许反代接入该 vhost 端口。若调整 `proxyBindAddr`，同步核对其他 TCP / UDP 代理监听。
- [总览反代模板](nginx-overview.conf.example) 放在独立的汇总机上。默认只列出文档网段，实际使用前替换为可信访问来源。上游为 `127.0.0.1:7402`。模板清除 Cookie 与 Authorization，禁止缓存及 SSE 缓冲。
- 每台机器将对应示例放入 nginx 的 `http` 块，先在隔离端口执行 `nginx -t`，再验证实际主机名、访问控制、SSE、WSS 和回调。模板内的示例地址和证书路径都需要替换。

## Agent 接入

在所属地域添加节点后，安全传递独立的监控令牌和原生 FRP 令牌文件，权限为 0600。`--server-id` 与目标地域相同。`--client-id` 作为原生客户端标识，建议在对应用户下固定且唯一，主机监控无须预绑定。端口取自新安装的 `.env`。下例使用反代 WSS。

```sh
python3 scripts/ops.py agent-init \
  --directory /var/lib/frp-plus \
  --server-addr frp.example.invalid \
  --monitor-url wss://monitor.example.invalid/agent/v1/ws \
  --server-id primary --client-id node-stable-id \
  --agent-token /secure/input/agent.token --frp-token /secure/input/frp.token
```

上例域名是占位符。端口默认来自解压目录的 `.env`。私有CA增加 `--ca /secure/input/ca.crt`。
不指定则使用系统CA。工具不跳过证书验证。TCP探测通过 `--probes` 启用，确需探测私网时再
增加 `--allow-private-probes`。链路本地/元数据等保留地址仍拒绝。代理和visitor配置按原生FRP
语法追加到 `agent.toml`。接入配置使用文件引用，不在TOML写明文token。

## systemd

生成的 systemd 单元设置 `UMask=0077`。若在终端手动启动，先执行 `umask 077`，避免时序库产生同组可写的文件。备份工具拒绝同组或其他用户可写的时序材料，已有目录应在停机后按实际属主逐项核验。

使用专用无登录用户 `frp-plus`，将发布包解压到root持有且运行用户不可写的
`/opt/frp-plus`，私有运行目录归运行用户持有（0700，文件0600）。两角色一般位于不同机器。
同机部署时用不同运行目录。端口默认均大于1024，模板不授予低端口绑定特权。

```sh
python3 /opt/frp-plus/scripts/ops.py systemd --role server \
  --directory /var/lib/frp-plus --binary-directory /opt/frp-plus \
  > /etc/systemd/system/frp-plus-server.service
systemctl daemon-reload
systemctl enable --now frp-plus-server.service
systemctl status frp-plus-server.service
```

Agent 将两处 `server` 改为 `agent`。生成器只输出unit，安装/启用由操作者执行。
启动前运行原生 `verify`，异常退出5秒后重试、限制一分钟五次。TERM最多等待10秒，给当前计数器和历史
尾批持久化留出时间。服务端限制系统目录写入。agent保留宿主挂载/网络视图，避免沙箱改变
采集口径，仍以无特权用户运行。采集权限缺失会呈现质量状态。服务端业务配置、流量累计和可选历史只写运行目录。替换二进制前停服务，保留旧包和私有备份。不提供自动升级。

发布前分别验证目标架构的构建、配置与采样。源码 `tests/monitor_smoke.py` 验证控制库、
数字节点 ID、公开接口和 agent 接入。GitHub OAuth 与管理权限由服务端测试覆盖。
测试机地址与凭据不写入公开文档。

## 多主控汇总面板

单独准备一台机器，配置从 [overview.example.json](overview.example.json) 复制到 `/etc/frp-plus/overview.json`。只加入已可用的地域，保留香港 1、日本 2、美国 3 的编号。`endpoint` 填地域公开入口的根地址。使用私有 CA 时补充 `caFile`。管理链接用 `adminURL`，不向汇总机提供任何地域密钥。

```sh
/opt/frp-plus/frp-plus-overview verify -c /etc/frp-plus/overview.json
/opt/frp-plus/frp-plus-overview -c /etc/frp-plus/overview.json
```

`ops.py systemd` 只生成 server/agent 两种角色，汇总程序使用下面的最小 unit。它没有
运行目录，只需读取配置文件：

```ini
[Unit]
Description=frp-plus overview
After=network-online.target
Wants=network-online.target

[Service]
User=frp-plus
ExecStartPre=/opt/frp-plus/frp-plus-overview verify -c /etc/frp-plus/overview.json
ExecStart=/opt/frp-plus/frp-plus-overview -c /etc/frp-plus/overview.json
Restart=on-failure
RestartSec=5
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true

[Install]
WantedBy=multi-user.target
```

部署时注意三点：

- 页面没有登录。程序默认只监听回环，对外提供时放在 HTTPS 反代后面并按需加来源白名单
  或统一登录。`/events/public` 需关闭代理缓冲，写法与主控模板中的同名 location 相同。
- 只有设为公开的节点才会出现在总览里。若不希望主控的公开接口对所有人开放，在各主控的
  nginx 上把 `/api/public/` 与 `/events/public` 限定为只放行汇总程序所在机器的 IP。
- 汇总程序对每个主控保持 1 条 SSE 连接，访客的历史查询都从它的 IP 转发，共用主控模板
  对单一来源的限额。

`GET /api/overview/v1/regions` 返回各地域的数据状态（`connecting`、`live`、`stale`），
可供外部监控对主控失联报警。

## 一致备份与恢复

备份含敏感材料，应存放在受保护目录并校验 SHA256。先保留旧程序、BUILD、服务单元、私有配置、证书及全部外部依赖。停机检查点需要人工确认服务已停止，`--offline` 不会向服务发送信号。目标必须是未占用的路径。多机器可复制 [备份清单](backup-set.example.json) 到仓库外，按实际角色调整。

| 方式 | 范围 |
|---|---|
| 普通 format2 | 工具生成的安装文件与一致的 SQLite 快照，支持在线数据库备份。无 TSDB |
| `--complete --offline` | 工具生成的主控按 format4 保存 SQLite 与 TSDB，按原绝对路径离线恢复。简单 Agent 沿用 format2 |
| `--server-binary` 与 `--policy` | 显式指定主控外部依赖和跨目录映射，使用 format4 的 server manifest v2 |

普通包的 Agent 文件清单有限。原生 Store、includes、插件及其他外部依赖要另做一致备份。不要用普通包替代完整运行目录备份。原托管版本的归档和未完成恢复应使用对应旧版工具处理。

### 原目录换机

以下命令在不同机器上运行，先停止源服务，校验受保护的备份文件后再在目标机还原。私有备份目录需预先准备。未验证目标前保留源目录且禁止源服务自动重启。

```sh
python3 scripts/ops.py backup --directory /var/lib/frp-plus \
  --output /secure/backup/region.tar.gz --complete --offline
python3 scripts/ops.py restore --directory /var/lib/frp-plus \
  --archive /secure/backup/region.tar.gz --offline
```

主控切换后依次检查配置、历史目录、节点首报、账本、原生业务回显和管理登录。确保只有一个活动写入主控。回退时先停目标，记录并对账新增写入，再切回旧机器的成套程序和数据。

### 主控跨目录恢复

源和目标分别提供 0600 的 JSON 策略。配置文件和工作目录使用绝对路径。根之间互不重叠，精确文件不能重复授权。同一依赖在源和目标保留相同的 ID 及类型。示例中全部依赖均在安装根内。

使用独立指标监听器时，将 `metricsServer.tls.certFile`、`keyFile` 和 `trustedCaFile` 中实际引用的文件也纳入授权范围。迁移会按目标策略重写这些路径。恢复后验证 TLS、`/healthz` 和带凭据的 `/metrics`。

```json
{
  "version": 1,
  "config_file": "/srv/region/server.toml",
  "working_dir": "/srv/region",
  "roots": [{"id":"install","path":"/srv/region"}],
  "files": []
}
```

```sh
python3 scripts/ops.py backup --offline --directory /srv/region \
  --output /secure/backup/explicit.tar.gz --server-binary /opt/frp-plus/frp-plus-server \
  --policy /secure/source.json
python3 scripts/ops.py restore --offline --directory /srv/target \
  --archive /secure/backup/explicit.tar.gz --server-binary /opt/frp-plus/frp-plus-server \
  --source-policy /secure/source.json --policy /secure/target.json
```

模板值只通过本机 0600 JSON 的 `--env-file` 和恢复时的 `--source-env-file` 提供。只允许静态 `.Envs.NAME` 或字面量索引。策略覆盖原生配置、令牌文件、TLS、GitHub 私钥、数据库及历史目录。转换只重写已知路径并核对其他配置语义。遇到未授权的依赖、执行型令牌源、动态模板、外部网页目录或旧恢复标记时停止，先按原发布版处理。`installed` 表示材料已就位，仍需验证并启动服务。

### 切换 v13

先在原发布版完成未决托管操作和恢复，退出托管后保留原生 Store。把服务端旧登录名白名单替换为数字 ID，原版本与新版本的私有配置分别保管。v4 至 v12 控制库会先生成权限为 0600 的 `*.pre-v13-v*-*.sqlite` 一致副本，再迁移。请另行保管该副本，旧审计、分组、绑定和托管数据只在旧库查阅。失败回退需使用升级前匹配的数据库、历史目录、凭据、配置和旧程序。
