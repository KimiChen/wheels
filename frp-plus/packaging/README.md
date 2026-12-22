# 发布与恢复

`python3 scripts/frp.py package` 为 Linux amd64/arm64 各生成两个发布包，都解压到 `/opt/frp-plus`：

| 发布包 | 用在 | 顶层内容 |
|---|---|---|
| `frp-plus-<版本>-linux-<架构>.tar.gz` | 每个地域的主控 | `frp-plus-server`、`install/`、`share/` |
| `frp-plus-overview-<版本>-linux-<架构>.tar.gz` | 汇总机 | `frp-plus-overview`、`share/` |

顶层只放运行或对外提供的内容，装好后的主控目录是：

```
/opt/frp-plus/
├── frp-plus-server     主控程序
├── frps.toml           原生 FRP 配置，初始化时生成
├── frp-plus.toml       专用配置，初始化时生成
├── data/               控制库和历史，初始化时生成
├── install/            给节点下载的安装脚本和两种架构的 frp-plus-agent
└── share/              其余文件
```

`share/` 里是本文、反代模板、运维工具和控制库 SQL、`.env.example`、许可原文、构建信息、固定上游记录和校验和，路径与源码仓库相同；汇总机的包换成汇总配置示例和它的反代模板，不带运维工具。
包不包含运行时目录、Token、证书、数据库或本地 `.env`。
二进制运行不需要 Node、Python 或 SQLite CLI。初始化和备份工具需要 Python 3.11+
及其标准库 sqlite3。先用外部的 `SHA256SUMS` 校验发布包，解压后再校验包内文件：

```sh
mkdir /opt/frp-plus
tar -xzf frp-plus-<版本>-linux-amd64.tar.gz -C /opt/frp-plus --strip-components=1 --no-same-owner
cd /opt/frp-plus && sha256sum -c --quiet share/SHA256SUMS
```

本文的命令都在 `/opt/frp-plus` 里执行。在源码目录里使用同样的工具时，去掉路径里的 `share/`。

## 服务端初始化

把 `share/.env.example` 复制为 `share/.env`，按需设置 `FRP_SERVER_PORT`（frps 控制端口，默认9737）、
`FRP_MONITOR_PORT`（默认17401）、采样周期和保留天数（1–365天）。这些只影响新生成的配置。
配置与当前流量写入 `control.sqlite`。`FRP_MONITOR_HISTORY_DATA_PATH` 默认留空，关闭指标历史。
填写 `history` 时，初始化工具将其转换为数据目录 `data/` 内的绝对路径。也可以指定 `data/` 内的
其他私有子目录。拒绝目录穿越、运行文件冲突和外部路径。初始化不创建历史目录，
启动主控后才由内嵌 TSDB 建立，无需额外进程。

主控有两份配置：`frps.toml` 是原生 frps 配置，`frp-plus.toml` 是 frp-plus 自己的配置，分工见
[配置与管理](../README.md#配置与管理)。运行时支持 TOML、YAML 和 JSON，工具生成 TOML。`historyDataPath` 非空即启用
指标历史，留空即关闭，没有独立的历史开关。
准备正确匹配访问主机名的 TLS 证书/私钥，将输入文件权限设为0600。

```sh
python3 share/scripts/ops.py server-init \
  --directory /opt/frp-plus \
  --tls-cert /secure/input/tls.crt --tls-key /secure/input/tls.key \
  --server-id primary
```

工具在这个目录里新建三项，其中任何一项已经存在就停下，不改动任何文件：

| 路径 | 内容 | 权限 |
|---|---|---|
| `/opt/frp-plus/frps.toml` | 原生 frps 配置，含随机生成的 FRP token | 0600，[交给服务时](#systemd)改为 0640 |
| `/opt/frp-plus/frp-plus.toml` | 专用配置，含 GitHub Client Secret | 同上 |
| `/opt/frp-plus/data/` | 控制库 `control.sqlite`（空节点列表）和 TLS 证书、私钥，启用后还有历史 | 目录 0700，文件 0600 |

FRP token 只写在 `frps.toml` 的 `auth.token`，节点注册时主控把同一个值发给节点。FRP 和监控都默认绑定
`0.0.0.0`，可用 `--bind` 改为其他IP。FRP端口和监控TLS端口各自配置防火墙。
原生 Dashboard 和独立的 `metricsServer` 默认关闭。Plus 主机采集和 FRP 连接页均可独立工作。
如果需要原生 Prometheus 采集，建议将 `metricsServer.addr` 保持为回环地址，设置独立的端口和凭据。
`/healthz` 不要求 HTTP 基本认证。避免将该监听器暴露到公网。

管理员只通过 github.com 的 OAuth 登录。初始化前在 `share/.env` 设置以下四项：

- `FRP_GITHUB_CLIENT_ID`：GitHub OAuth App 的 Client ID。
- `FRP_GITHUB_CLIENT_SECRET_FILE`：保存 Client Secret 的0600文件路径。去除首尾空白后须为8–256字节，不能含空格、制表符、换行或 NUL。工具把内容写进 `frp-plus.toml` 的 `githubClientSecret`，之后不再需要这个文件。
- `FRP_GITHUB_CALLBACK_URL`：本主控的公开 HTTPS 地址，路径必须为 `/api/admin/v1/auth/github/callback`。与 GitHub 上登记的回调完全一致；多个地域[共用一个 App](../README.md#github-登录) 时，把每个地域的回调逐个登记在这个 App 上。
- `FRP_GITHUB_ADMIN_IDS`：已核验的 GitHub 数字账户 ID，用英文逗号分隔。最多 32 项，禁止零、负数与重复值。

四项一起填写。全部留空时可以运行公开监控，管理页面显示登录尚未配置。没有管理员令牌
登录或备用密码。白名单写在 `frp-plus.toml` 的 `githubAdminIDs`，修改后重启主控。
不要把 Client Secret 内容放入 `.env`、命令行或公开仓库。管理员在 `/admin/` 登录后生成节点安装命令、
维护费用及套餐。
节点 ID 为自增数字，详情地址为 `/node/1`。安装密钥、节点令牌与 GitHub 登录凭据相互独立。

## nginx 反代与来源限流

使用包内 [share/packaging/nginx.conf.example](nginx.conf.example) 时，将其包含在 nginx 的 `http {}` 中，
替换域名、证书路径及上游端口。模板以 HTTPS 443 对外提供网页、SSE 与 WSS，监控上游
为 `127.0.0.1:17401`。`frp-plus.toml` 的 `bindAddr` 应为 `127.0.0.1`，使用回环 HTTP 时删去
`certFile` 和 `keyFile`。FRP 的监听和 TLS 配置保持独立。代理保留外部 Host（含端口），
GitHub callback 使用公开 HTTPS 地址，节点使用 `wss://monitor.example.invalid/agent/v1/ws`。

模板以连接来源 `$binary_remote_addr` 计数，返回 429 表示触发限制：

| 入口 | 来源限额 |
|---|---|
| OAuth 发起 | 每 IP 每分钟 6 次，允许 1 次突发。回调不占此额度 |
| OAuth 回调 | 每 IP 每分钟 6 次，允许 1 次突发。与发起额度各自独立 |
| 公开 SSE | 每 IP 4 路、全站 96 路。新连接每 IP 每秒 1 次，允许 4 次突发 |
| 公开 API | 每 IP 每秒 10 次，允许 20 次突发 |
| 节点注册 | 每 IP 每分钟 6 次，允许 5 次突发。每台机器从自己的地址注册，正常接入碰不到 |

模板的 `location /install/` 把发布包的 `install` 目录作为静态文件提供，默认指向 `/opt/frp-plus/install/`，
发布包解压到别处时改 `alias`。目录里只有安装脚本、两种架构的节点程序和校验和，不含凭据；nginx 的运行用户要能读它。

模板对 `/api/public/` 和 `/events/public` 开启 gzip。这两处每次应答都是整份公开快照，一个公开节点约 1.5 KB，
压缩后整份快照约为原来的五分之一。事件流关闭了代理缓冲，nginx 逐帧压缩并立即发出，不会攒帧。
登录后的页面和管理接口不压缩：响应里同时有机密和外人能影响的内容时，压缩后的大小会泄露机密。
Debian、Ubuntu 自带的 `nginx.conf` 在 `http` 块里开了 gzip，模板因此在站点里写明 `gzip off`，只在这两处再打开；合并到现有站点时保留这一行。

程序仍保留 OAuth 回调向 GitHub 出站请求的全站并发上限（4 个）和公开 SSE 的 128 路上限；OAuth 的来源限额只由反代执行，不经反代直接连到主控的来源不受上表约束。公开 SSE 每两秒推送。
这些限制控制请求与连接数，不是固定的每秒字节带宽保证。共享 NAT 的访客共用来源额度，
部署者可按实际访问量调整。nginx 之前另有 CDN/代理时，只通过 `set_real_ip_from` 信任其
明确的地址段，再配置 `real_ip_header`。禁止信任所有地址或直接按客户端传来的 XFF 限流。
后端仅回环监听，避免绕过 nginx。详见 nginx 官方的
[请求限流](https://nginx.org/en/docs/http/ngx_http_limit_req_module.html) 和
[连接限额](https://nginx.org/en/docs/http/ngx_http_limit_conn_module.html)说明。

合并到现有站点后执行 `nginx -t`，成功后再 reload。源码测试
`python3 -m unittest discover -s tests -p nginx_test.py -v` 使用隔离 nginx 和临时证书，
验证来源限额、回调、伪造 XFF、WSS 升级、安装目录、注册限流和公开数据的压缩；隔离 nginx 的 `http` 块开着 gzip，以确认登录后的应答仍不压缩。不会修改正在运行的 nginx。

### 独立地域与汇总机

- 每地域使用独立机器。精确域名、证书和 GitHub 回调一一对应。`server-init --bind` 会同时影响原生监听与监控监听。使用反代时只把 `frp-plus.toml` 改为回环 HTTP，`frps.toml` 保留原生控制端口和业务代理的必要监听。
- 只让 Overview 读取数据时，在 `nginx.conf.example` 的 `/events/public` 与 `/api/public/` 两处一起启用 `allow` 和 `deny all`。将文档地址替换为汇总机的真实出口，必要时补充 IPv6 和授权运维来源。这会同时限制直接打开地域公开页的用户。管理会话和 WSS 路径仍各自鉴权。
- [业务泛域名模板](nginx-vhost.conf.example) 用于 `*.hk.example.invalid` 的 HTTP 服务。为根域及泛域分别提供匹配证书或覆盖两者的证书。原生 frps 设置 `subDomainHost = "hk.example.invalid"` 和 `vhostHTTPPort = 18081`，按实际端口调整。仅允许反代接入该 vhost 端口。若调整 `proxyBindAddr`，同步核对其他 TCP / UDP 代理监听。
- [总览反代模板](nginx-overview.conf.example) 放在独立的汇总机上。默认只列出文档网段，实际使用前替换为可信访问来源。上游为 `127.0.0.1:7402`。模板清除 Cookie 与 Authorization，禁止缓存及 SSE 缓冲，并对全部应答开启 gzip。
- 每台机器将对应示例放入 nginx 的 `http` 块，先在隔离端口执行 `nginx -t`，再验证实际主机名、访问控制、SSE、WSS 和回调。模板内的示例地址和证书路径都需要替换。

## 节点接入

节点不需要发布包，也不需要 Python。在该地域的管理页“节点管理 → 接入节点”生成安装命令，在要接入的 Linux 机器上执行：

```sh
curl -fsSL https://monitor.example.invalid/install/agent.sh | sh -s -- https://monitor.example.invalid <安装密钥>
```

上例域名是占位符，管理页生成的命令已带本地域的地址和安装密钥。脚本（源码 [install-agent.sh](install-agent.sh)）依次做下面几步。

命令里没有 `sudo`：用 root 执行时不需要它。普通用户执行时，脚本自己通过 `sudo` 重新运行，按提示输入密码即可；这时系统可能提示 `sudo: unable to resolve host …`，意思是那台机器的主机名没有写进 `/etc/hosts`，不影响安装。


1. 检查 Linux、root 权限、处理器架构（amd64 或 arm64）和所需命令（curl、sha256sum、systemctl、useradd）。已经装过的机器拒绝重复安装。
2. 从 `/install/` 下载对应架构的 `frp-plus-agent` 并核对校验和。校验和与程序来自同一地址，只用来发现下载损坏，来源由 TLS 保证。
3. 建立无登录系统用户 `frp-plus-agent`，程序装到 `/opt/frp-plus-agent/`。目录和程序归 root，运行用户不能替换自己的程序。
4. 向 `/agent/v1/enroll` 提交命令里的密钥和主机名。主控新建节点（重装命令则找回原节点），发回节点编号、节点令牌、`clientID`（`node-<节点编号>`）、frps 端口和本地域的 FRP token。
5. 在同一目录写入原生配置 `frpc.toml` 和专用配置 `frp-plus-agent.toml`（0600，归运行用户），两份令牌就在这两个文件里；写入 `/etc/systemd/system/frp-plus-agent.service` 并启用、启动。

第 4 步之前失败不会留下节点，修正后重新执行即可。

| 项目 | 说明 |
|---|---|
| 安装密钥 | 每个地域一把，长期有效，可在多台机器上使用。主控只存摘要，只在生成时显示一次。在管理页重新生成后旧密钥立即失效，已接入的节点不受影响 |
| FRP token | 注册的回复里带着本地域的 FRP token，所有节点拿到的是同一份。持有安装密钥就能拿到它，安装密钥泄露时一并评估是否更换；更换时改主控 `frps.toml` 的 `auth.token`，再改每个节点 `/opt/frp-plus-agent/frpc.toml` 的 `auth.token`，各自重启 |
| 节点令牌 | 每个节点一份，安装时直接写到节点上。在节点详情里轮换后，把新令牌填到 `/opt/frp-plus-agent/frp-plus-agent.toml` 的 `token`，再 `systemctl restart frp-plus-agent` |
| 名称与公开 | 新节点以主机名为名称，默认公开。在节点详情里改名或改为私有 |
| 隧道 | 按原生 FRP 语法追加到 `/opt/frp-plus-agent/frpc.toml`，重启服务 |
| 出口地址 | 需要时在 `frp-plus-agent.toml` 里加 `[publicIP]`，见 [Agent 配置](../agent/README.md) |
| 卸载 | 把安装命令末尾的地址和密钥换成 `uninstall`，用 root 执行，普通用户把命令里的 `sh` 写成 `sudo sh`：停止并删除服务和整个 `/opt/frp-plus-agent/`，手工加的隧道也在里面，需要的先把 `frpc.toml` 里的 `[[proxies]]` 另存。节点记录留在主控上，可以用重装命令装回来，不再使用的在管理页撤销 |
| 重新安装 | 节点失联、卸载过或换机器时，在节点详情的“重装与凭据”里生成重装命令，到机器上执行。装好后仍是原来的编号，设置、套餐账本和历史都保留，原来的令牌失效。命令一小时内有效，只能用一次；机器上还装着节点程序的先卸载，手工加的隧道配置要重新加。用普通的安装命令重装会得到新的节点编号 |

前提和脚本不处理的情况：

- 主控的 `frps.toml` 要用 token 认证并设置 `auth.token`（`server-init` 生成的配置自带），否则注册返回 503。
- 节点用同一个域名连 FRP 控制端口和监控 WSS，端口取主控 frps 的 `bindPort`。FRP 入口用别的域名或经过端口映射时，装好后手工改 `frpc.toml` 的 `serverAddr` / `serverPort` 并重启服务。
- 只支持带 systemd 的 Linux。证书按系统 CA 校验，脚本不跳过验证；主控使用私有 CA 时，先把 CA 加入节点的系统信任库再执行安装命令。
- 安装密钥在命令行上，执行期间本机其他用户能在进程列表里看到，也会留在 shell 历史里。
- 新节点默认公开，名称是主机名。不适合公开的主机名在安装前改掉，或装好后立即在节点详情里处理。

## systemd

生成的 systemd 单元设置 `UMask=0077`。若在终端手动启动，先执行 `umask 077`，避免时序库产生同组可写的文件。

主控使用专用无登录用户 `frp-plus`，将发布包解压到root持有且运行用户不可写的
`/opt/frp-plus`，两份配置也在这里，归 root，运行用户只能通过用户组读取（0640）。数据目录 `data/` 归运行用户（0700，文件0600）。端口默认均大于1024，模板不授予低端口绑定特权。
控制库和历史不直接放在 `/opt/frp-plus` 下：nginx 要进这个目录读 `install/`，而主控发现控制库所在目录对其他用户开放时拒绝启动。
节点的服务单元由[安装脚本](#节点接入)写入，使用自己的用户和目录，可以和主控装在同一台机器上。

```sh
# server-init 和 restore 以 root 执行，生成的文件归 root。启动前把数据目录交给运行用户，
# 配置只让它的用户组读。
chown -R frp-plus:frp-plus /opt/frp-plus/data
chown root:frp-plus /opt/frp-plus/frps.toml /opt/frp-plus/frp-plus.toml
chmod 640 /opt/frp-plus/frps.toml /opt/frp-plus/frp-plus.toml
python3 share/scripts/ops.py systemd \
  --directory /opt/frp-plus --binary-directory /opt/frp-plus \
  > /etc/systemd/system/frp-plus-server.service
systemctl daemon-reload
systemctl enable --now frp-plus-server.service
systemctl status frp-plus-server.service
```

生成器只输出主控的unit，安装/启用由操作者执行。
启动前用 `verify` 检查两份配置，异常退出5秒后重试、限制一分钟五次。TERM最多等待10秒，给当前计数器和历史
尾批持久化留出时间。主控的单元限制系统目录写入。节点的单元保留宿主挂载/网络视图，避免沙箱改变
采集口径，仍以无特权用户运行。采集权限缺失会呈现质量状态。服务端业务配置、流量累计和可选历史只写 `data/`。替换二进制前停服务，保留旧包和私有备份。配置和运行数据与程序在同一个 `/opt/frp-plus`，替换程序时只换 `frp-plus-server`、`install/` 和 `share/`，不要删除整个目录。不提供自动升级。

发布前分别验证目标架构的构建、配置与采样。源码 `tests/monitor_smoke.py` 验证控制库、
数字节点 ID、公开接口、凭安装密钥注册和 agent 接入；`tests/install_test.py` 用替身命令把安装脚本跑一遍。GitHub OAuth 与管理权限由服务端测试覆盖。
测试机地址与凭据不写入公开文档。

## 多主控汇总面板

单独准备一台机器，把 `frp-plus-overview` 的发布包解压到 `/opt/frp-plus`，配置从 [share/packaging/overview.example.json](overview.example.json) 复制到 `/opt/frp-plus/overview.json`。只加入已上线的地域，其余条目先删掉；编号固定为香港 1、东京 2、西雅图 3、新加坡 4、法兰克福 5、广州 6。`endpoint` 填地域公开入口的根地址。使用私有 CA 时补充 `caFile`。管理链接用 `adminURL`，不向汇总机提供任何地域密钥。

```sh
/opt/frp-plus/frp-plus-overview verify -c /opt/frp-plus/overview.json
/opt/frp-plus/frp-plus-overview -c /opt/frp-plus/overview.json
```

`ops.py systemd` 只生成主控的单元，汇总程序使用下面的最小 unit。它没有
运行目录，只需读取配置文件：

```ini
[Unit]
Description=frp-plus overview
After=network-online.target
Wants=network-online.target

[Service]
User=frp-plus
ExecStartPre=/opt/frp-plus/frp-plus-overview verify -c /opt/frp-plus/overview.json
ExecStart=/opt/frp-plus/frp-plus-overview -c /opt/frp-plus/overview.json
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
- 汇总程序按 `pushIntervalSeconds`（默认 5 秒）向每个主控请求一次 `/api/public/v1/nodes`，
  并按同一周期刷新总览页面。访客的历史查询也从它的 IP 转发，两者共用主控模板对单一来源的限额。

`GET /api/overview/v1/regions` 返回各地域的数据状态（`connecting`、`live`、`stale`），
可供外部监控对主控失联报警。

## 一致备份与恢复

备份含敏感材料，输出目录的权限必须是 0700，否则工具拒绝写入；存放时校验 SHA256。先保留旧程序、`share/BUILD.json`、服务单元、私有配置、证书及全部外部依赖。

`ops.py backup` 收录两份配置、`data/` 里的证书和一份一致的控制库快照，主控运行时也能做。它不含历史目录，趋势曲线不在备份里。`ops.py restore` 把备份还原到指定目录，目录里可以已经有发布包的程序，但不能已有配置或 `data/`。配置里的路径随目录改写，还原时核对每个文件的摘要、控制库的完整性和版本（只接受 v15）。还原后按 [systemd](#systemd) 一节设置属主和权限。

```sh
python3 share/scripts/ops.py backup --directory /opt/frp-plus \
  --output /secure/backup/region.tar.gz
python3 share/scripts/ops.py restore --directory /opt/frp-plus \
  --archive /secure/backup/region.tar.gz
```

手工加入的外部依赖不在范围内：原生 Store、includes、`tokenSource`、插件、独立指标监听器的证书、YAML/JSON 或带模板的配置要另做备份。配置引用了 Store、includes、`tokenSource` 或 `data/` 以外的证书时，备份会报错停下。

### 连同历史整机搬迁

要带走趋势曲线时不用备份工具：停掉主控，打包两份配置和整个 `data/`，在目标机的同一绝对路径解开。工具不参与这一步，主控是否已停由操作者自己确认；主控运行时打包得到的控制库和历史目录不可用。

```sh
systemctl stop frp-plus-server.service
tar -C /opt/frp-plus -czpf /secure/backup/region-full.tar.gz frps.toml frp-plus.toml data
sha256sum /secure/backup/region-full.tar.gz
# 目标机，发布包已解压到 /opt/frp-plus，其中还没有配置和 data/
tar -C /opt/frp-plus -xzpf /secure/backup/region-full.tar.gz
```

解开后确认 `data/` 的属主仍是运行用户、权限 0700，两份配置仍归 root、运行用户能读。未验证目标前保留源目录且禁止源服务自动重启。

主控切换后依次检查配置、历史目录、节点首报、账本、原生业务回显和管理登录。确保只有一个活动写入主控。回退时先停目标，记录并对账新增写入，再切回旧机器的成套程序和数据。
