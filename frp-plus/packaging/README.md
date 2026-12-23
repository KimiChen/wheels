# 发布与恢复

`python3 scripts/frp.py package` 为 Linux amd64/arm64 各生成一个发布包 `frp-plus-overview-<版本>-linux-<架构>.tar.gz`，用在汇总机上。节点不需要发布包，Linux 和 Mac 都从汇总机下载；主控使用官方 frps。装好后的汇总机目录是：

```
/opt/frp-plus/
├── frp-plus-overview        汇总机程序
├── frp-plus-overview.toml   配置，初始化时生成
├── data/                    控制库和历史，初始化时生成
├── install/                 给节点下载的安装脚本和三种 frp-plus-agent（Linux 两种架构、macOS arm64）
└── share/                   其余文件
```

`share/` 里是本文、反代模板、地域和 frps 示例、运维工具和控制库 SQL、`.env.example`、许可原文、构建信息、固定上游记录和校验和，路径与源码仓库相同。
包不包含运行时目录、Token、证书、数据库或本地 `.env`。
二进制运行不需要 Node、Python 或 SQLite CLI。初始化和备份工具需要 Python 3.11+
及其标准库 sqlite3。先用外部的 `SHA256SUMS` 校验发布包，解压后再校验包内文件：

```sh
mkdir /opt/frp-plus
tar -xzf frp-plus-overview-<版本>-linux-amd64.tar.gz -C /opt/frp-plus --strip-components=1 --no-same-owner
cd /opt/frp-plus && sha256sum -c --quiet share/SHA256SUMS
```

除“主控”一节外，本文的命令都在 `/opt/frp-plus` 里执行。在源码目录里使用同样的工具时，去掉路径里的 `share/`。

## 主控

每个地域一台，只跑官方 [frp v0.72.1](https://github.com/fatedier/frp/releases/tag/v0.72.1) 发布包里的 `frps`。下载后用同一页面的 `frp_sha256_checksums.txt` 核对。

```
/opt/frps/
├── frps
└── frps.toml
```

```sh
useradd --system --user-group --no-create-home --shell /usr/sbin/nologin frps
install -d -m 755 /opt/frps
install -m 755 frps /opt/frps/frps
install -m 640 -o root -g frps frps.toml /opt/frps/frps.toml
/opt/frps/frps verify -c /opt/frps/frps.toml
systemctl daemon-reload
systemctl enable --now frps.service
```

配置从 [frps.example.toml](frps.example.toml) 开始，每个地域用 `openssl rand -hex 32` 生成自己的 token；`allowPorts` 改成该地域自己的一千个[隧道端口](../README.md#隧道端口)，`bindPort` 是其中第一个；服务单元取自 [frps.service.example](frps.service.example)。防火墙开放 `allowPorts` 的范围，TCP 和 UDP 都要放行，控制端口也在里面。

改 `allowPorts` 要重启 frps，该地域的隧道断开几秒后自动恢复。范围之外的隧道重启后会被拒绝，先把它们换到新端口再改。

- 主控不需要域名证书、443 端口、数据库和备份。`frps.toml` 另存一份即可。
- 原生 Dashboard 和 `metricsServer` 默认关闭，frp-plus 不需要它们。要用时保持回环监听，设置独立的端口和凭据。
- 需要 HTTP 隧道时，用[业务泛域名模板](nginx-vhost.conf.example)处理 `*.hk.example.invalid`。为根域及泛域分别提供匹配证书或覆盖两者的证书。frps 设置 `subDomainHost = "hk.example.invalid"` 和 `vhostHTTPPort = 18081`，按实际端口调整。仅允许反代接入该 vhost 端口。若调整 `proxyBindAddr`，同步核对其他 TCP / UDP 隧道监听。
- 想看主控机器自己的 CPU 和流量，就在上面也装一个节点，两者的用户和目录互不相干。

## 汇总机初始化

把 `share/.env.example` 复制为 `share/.env`，按需设置 `FRP_MONITOR_PORT`（默认7402）、上报间隔（1–60 秒，默认 5）和保留天数（1–365天）。这些只影响新生成的配置。
`FRP_MONITOR_HISTORY_DATA_PATH` 默认留空，关闭指标历史。
填写 `history` 时，初始化工具将其转换为数据目录 `data/` 内的绝对路径。也可以指定 `data/` 内的
其他私有子目录。拒绝目录穿越、运行文件冲突和外部路径。初始化不创建历史目录，
启动后才由内嵌 TSDB 建立，无需额外进程。

地域写在单独的文件里，从 [regions.example.toml](regions.example.toml) 复制到仓库外，填入每个地域的编号和 frps 的地址、端口、token，权限设为 0600：

```sh
python3 share/scripts/ops.py init --directory /opt/frp-plus --regions /secure/input/regions.toml
/opt/frp-plus/frp-plus-overview verify -c /opt/frp-plus/frp-plus-overview.toml
```

工具在这个目录里新建两项，其中任何一项已经存在就停下，不改动任何文件：

| 路径 | 内容 | 权限 |
|---|---|---|
| `/opt/frp-plus/frp-plus-overview.toml` | 监听、控制库、历史、GitHub Client Secret、各地域的 FRP token、可选的 Shadowsocks 密钥 | 0600，[交给服务时](#systemd)改为 0640 |
| `/opt/frp-plus/data/` | 控制库 `control.sqlite`（空节点列表），启用后还有历史 | 目录 0700，文件 0600 |

默认绑定 `127.0.0.1`，前面放 [nginx](#nginx-反代与来源限流)。不用反代时用 `--bind`、`--tls-cert` 和 `--tls-key` 直接对外提供 HTTPS，证书复制到 `data/`；安装脚本和节点程序要另外找地方提供。初始化后增减地域直接改配置并重启。

管理员只通过 github.com 的 OAuth 登录。初始化前在 `share/.env` 设置以下四项：

- `FRP_GITHUB_CLIENT_ID`：GitHub OAuth App 的 Client ID。
- `FRP_GITHUB_CLIENT_SECRET_FILE`：保存 Client Secret 的0600文件路径。去除首尾空白后须为8–256字节，不能含空格、制表符、换行或 NUL。工具把内容写进配置的 `githubClientSecret`，之后不再需要这个文件。
- `FRP_GITHUB_CALLBACK_URL`：汇总机的公开 HTTPS 地址，路径必须为 `/api/admin/v1/auth/github/callback`。GitHub 要求它与 App 上登记的某一条完全一致（除非打开 Allow wildcard matching，见 [GitHub 文档](https://docs.github.com/en/apps/oauth-apps/building-oauth-apps/authorizing-oauth-apps)）。
- `FRP_GITHUB_ADMIN_IDS`：已核验的 GitHub 数字账户 ID，用英文逗号分隔。最多 32 项，禁止零、负数与重复值。

四项一起填写。全部留空时可以运行公开监控，管理页面显示登录尚未配置。没有管理员令牌
登录或备用密码。白名单写在 `githubAdminIDs`，修改后重启。登录时汇总机要能访问 `github.com` 与 `api.github.com`，这两个请求遵循进程的 `HTTPS_PROXY` 环境变量。
不要把 Client Secret 内容放入 `.env`、命令行或公开仓库。

## nginx 反代与来源限流

使用包内 [share/packaging/nginx.conf.example](nginx.conf.example) 时，将其包含在 nginx 的 `http {}` 中，
替换域名和证书路径。模板以 HTTPS 443 对外提供网页、SSE 与 WSS，上游
为 `127.0.0.1:7402`。代理保留外部 Host（含端口），
GitHub callback 使用公开 HTTPS 地址，节点使用 `wss://status.example.invalid/agent/v1/ws`。

模板以连接来源 `$binary_remote_addr` 计数，返回 429 表示触发限制：

| 入口 | 来源限额 |
|---|---|
| OAuth 发起 | 每 IP 每分钟 6 次，允许 1 次突发。回调不占此额度 |
| OAuth 回调 | 每 IP 每分钟 6 次，允许 1 次突发。与发起额度各自独立 |
| 公开 SSE | 每 IP 4 路、全站 96 路。新连接每 IP 每秒 1 次，允许 4 次突发 |
| 公开 API | 每 IP 每秒 10 次，允许 20 次突发 |
| 节点注册 | 每 IP 每分钟 6 次，允许 5 次突发。每台机器从自己的地址注册，正常接入碰不到 |

模板的 `location /install/` 把发布包的 `install` 目录作为静态文件提供，默认指向 `/opt/frp-plus/install/`，
发布包解压到别处时改 `alias`。目录里只有安装脚本、三种节点程序和校验和，不含凭据；nginx 的运行用户要能读它。

模板对 `/api/public/` 和 `/events/public` 开启 gzip。这两处每次应答都是整份公开快照，一个公开节点约 1.5 KB，
压缩后整份快照约为原来的五分之一。事件流关闭了代理缓冲，nginx 逐帧压缩并立即发出，不会攒帧。
登录后的页面和管理接口不压缩：响应里同时有机密和外人能影响的内容时，压缩后的大小会泄露机密。
Debian、Ubuntu 自带的 `nginx.conf` 在 `http` 块里开了 gzip，模板因此在站点里写明 `gzip off`，只在这两处再打开；合并到现有站点时保留这一行。

程序仍保留 OAuth 回调向 GitHub 出站请求的全站并发上限（4 个）和公开 SSE 的 128 路上限；OAuth 的来源限额只由反代执行，不经反代直接连到程序的来源不受上表约束。公开 SSE 按上报间隔推送。
这些限制控制请求与连接数，不是固定的每秒字节带宽保证。共享 NAT 的访客共用来源额度，
部署者可按实际访问量调整。nginx 之前另有 CDN/代理时，只通过 `set_real_ip_from` 信任其
明确的地址段，再配置 `real_ip_header`。禁止信任所有地址或直接按客户端传来的 XFF 限流。
后端仅回环监听，避免绕过 nginx。详见 nginx 官方的
[请求限流](https://nginx.org/en/docs/http/ngx_http_limit_req_module.html) 和
[连接限额](https://nginx.org/en/docs/http/ngx_http_limit_conn_module.html)说明。

合并到现有站点后执行 `nginx -t`，成功后再 reload。源码测试
`python3 -m unittest discover -s tests -p nginx_test.py -v` 使用隔离 nginx 和临时证书，
验证来源限额、回调、伪造 XFF、WSS 升级、安装目录、注册限流和公开数据的压缩；隔离 nginx 的 `http` 块开着 gzip，以确认登录后的应答仍不压缩。不会修改正在运行的 nginx。

汇总机上已有面板管理的 nginx 时，把限流区放进 `http` 块、各 location 放进该站点，不改面板生成的文件。面板默认打开的代理缓存要对这些 location 关掉；站点文件里按扩展名匹配静态文件的正则会抢走 `.js` 和 `.css`，转发规则要排在它前面；`/.well-known/` 留给面板验证证书。

## 节点接入

节点不需要发布包，也不需要 Python。在汇总机的管理页“节点管理 → 接入节点”选择地域、生成安装命令，在要接入的 Linux 机器或 Mac 上执行，两者用同一条命令：

```sh
curl -fsSL https://status.example.invalid/install/agent.sh | sh -s -- https://status.example.invalid <安装密钥>
```

上例域名是占位符，管理页生成的命令已带汇总机的地址和该地域的安装密钥。脚本（源码 [install-agent.sh](install-agent.sh)）依次做下面几步，以 Linux 为例，Mac 的不同之处见[在 Mac 上](#在-mac-上)。

命令里没有 `sudo`：用 root 执行时不需要它。普通用户执行时，脚本自己通过 `sudo` 重新运行，按提示输入密码即可；这时系统可能提示 `sudo: unable to resolve host …`，意思是那台机器的主机名没有写进 `/etc/hosts`，不影响安装。


1. 检查 Linux、root 权限、处理器架构（amd64 或 arm64）和所需命令（curl、sha256sum、systemctl、useradd）。已经装过的机器拒绝重复安装。
2. 从 `/install/` 下载对应架构的 `frp-plus-agent` 并核对校验和。校验和与程序来自同一地址，只用来发现下载损坏，来源由 TLS 保证。
3. 建立无登录系统用户 `frp-plus-agent`，程序装到 `/opt/frp-plus-agent/`。目录和程序归 root，运行用户不能替换自己的程序。
4. 向 `/agent/v1/enroll` 提交命令里的密钥和主机名。用[转发机](../README.md#转发线路)的密钥时，汇总机只发回编号和令牌，脚本不写 `frpc.toml`，在专用配置里加上 `[forwarding]` 并建立归运行用户的 `state/`，服务以 `relay` 方式运行，其余步骤相同。汇总机新建属于该地域的节点（重装命令则找回原节点），发回节点编号、节点令牌、`clientID`（`node-<节点编号>`），以及该地域 frps 的地址、端口和 token。
5. 在同一目录写入原生配置 `frpc.toml` 和专用配置 `frp-plus-agent.toml`（0600，归运行用户），两份令牌就在这两个文件里；写入 `/etc/systemd/system/frp-plus-agent.service` 并启用、启动。

第 4 步之前失败不会留下节点，修正后重新执行即可。

| 项目 | 说明 |
|---|---|
| 安装密钥 | 每个地域一把，转发机另有一把，长期有效，可在多台机器上使用。密钥决定接入哪个地域。汇总机只存摘要，只在生成时显示一次。在管理页重新生成后旧密钥立即失效，已接入的节点不受影响 |
| FRP token | 注册的回复里带着该地域的 FRP token，该地域的节点拿到的是同一份。持有安装密钥就能拿到它，安装密钥泄露时一并评估是否更换；更换时改主控 `frps.toml` 的 `auth.token`、汇总机配置里该地域的 `token`，再改该地域每个节点 `/opt/frp-plus-agent/frpc.toml` 的 `auth.token`，各自重启 |
| 节点令牌 | 每个节点一份，安装时直接写到节点上。在节点详情里轮换后，把新令牌填到 `/opt/frp-plus-agent/frp-plus-agent.toml` 的 `token`，再 `systemctl restart frp-plus-agent` |
| 名称与公开 | 新节点以主机名为名称，默认公开，转发机默认私有。在节点详情里改名或改为私有 |
| 隧道 | 按原生 FRP 语法追加到 `/opt/frp-plus-agent/frpc.toml`，重启服务 |
| 出口地址 | 需要时在 `frp-plus-agent.toml` 里加 `[publicIP]`，见 [Agent 配置](../agent/README.md) |
| 卸载 | 把安装命令末尾的地址和密钥换成 `uninstall`，用 root 执行，普通用户把命令里的 `sh` 写成 `sudo sh`：停止并删除服务和整个 `/opt/frp-plus-agent/`，手工加的隧道也在里面，需要的先把 `frpc.toml` 里的 `[[proxies]]` 另存。节点记录留在汇总机上，可以用重装命令装回来，不再使用的在管理页撤销 |
| 重新安装 | 节点失联、卸载过或换机器时，在节点详情的“重装与凭据”里生成重装命令，到机器上执行。装好后仍是原来的编号和地域，设置、套餐账本和历史都保留，原来的令牌失效。命令一小时内有效，只能用一次；机器上还装着节点程序的先卸载，手工加的隧道配置要重新加。用普通的安装命令重装会得到新的节点编号 |

前提和脚本不处理的情况：

- 主控的 `frps.toml` 要用 token 认证。地域的地址、端口、token 取自汇总机配置，写错时节点能上报但连不上主控，管理页显示“未连主控”；改正配置后还要改已装节点的 `frpc.toml`。
- 只支持带 systemd 的 Linux，以及 Apple 芯片、macOS 15 起的 Mac。证书按系统 CA 校验，脚本不跳过验证；汇总机使用私有 CA 时，先把 CA 加入节点的系统信任库再执行安装命令。
- 安装密钥在命令行上，执行期间本机其他用户能在进程列表里看到，也会留在 shell 历史里。
- 新节点默认公开，名称是主机名。不适合公开的主机名在安装前改掉，或装好后立即在节点详情里处理。

### 在 Mac 上

安装、卸载和重装的命令与 Linux 相同，程序和配置同样在 `/opt/frp-plus-agent/`。用平时的用户执行，脚本自己请求 `sudo`；直接以 root 执行会被拒绝，因为脚本要知道用谁的身份运行。

| 项目 | Mac 上的做法 |
|---|---|
| 运行身份 | 执行安装命令的那个用户。两份配置（0600）和日志目录归这个用户，目录和程序归 root。不新建系统用户，因为 macOS 可能为此要求在系统设置里授权 |
| 服务 | `/Library/LaunchDaemons/frp-plus-agent.plist`，开机就运行，不用等人登录；异常退出后自动重启 |
| 改隧道 | 直接编辑 `frpc.toml`，不用 `sudo`，然后 `sudo launchctl kickstart -k system/frp-plus-agent` 重启 |
| 查看状态 | `launchctl print system/frp-plus-agent` |
| 日志 | `/opt/frp-plus-agent/logs/frp-plus-agent.log`，每天换一个文件，留 7 天。配置写错等启动失败的原因在同目录的 `launchd.log` |
| 卸载 | `curl -fsSL https://status.example.invalid/install/agent.sh \| sudo sh -s -- uninstall`，等服务完全停下后才删除文件，之后可以立即重装 |

使用者需要知道的几点：

- 节点程序能读到这个用户的文件，这个用户运行的其他程序也能读到两份令牌。删掉这个用户后节点无法启动，要用另一个用户卸载再重装。
- 装好后 macOS 会提示新增了后台项目。在“系统设置 → 通用 → 登录项与扩展”里关掉它，节点就会离线。
- Mac 睡眠时节点离线、隧道中断，唤醒后自动恢复。要一直在线的机器需关闭自动睡眠。
- 开了 FileVault 的 Mac 重启后，要先有人输入密码解锁磁盘，节点才会启动。
- 脚本在服务启动那一步失败时，节点已经登记，配置也已写好。先卸载，再用重装命令装回同一个节点。

## systemd

生成的 systemd 单元设置 `UMask=0077`。若在终端手动启动，先执行 `umask 077`，避免时序库产生同组可写的文件。

汇总机程序使用专用无登录用户 `frp-plus`，将发布包解压到root持有且运行用户不可写的
`/opt/frp-plus`，配置也在这里，归 root，运行用户只能通过用户组读取（0640）。数据目录 `data/` 归运行用户（0700，文件0600）。
控制库和历史不直接放在 `/opt/frp-plus` 下：nginx 要进这个目录读 `install/`，而程序发现控制库所在目录对其他用户开放时拒绝启动。
节点的服务由[安装脚本](#节点接入)写入，与汇总机程序互不相干。

```sh
# init 和 restore 以 root 执行，生成的文件归 root。启动前把数据目录交给运行用户，
# 配置只让它的用户组读。
useradd --system --user-group --no-create-home --shell /usr/sbin/nologin frp-plus
chown -R frp-plus:frp-plus /opt/frp-plus/data
chown root:frp-plus /opt/frp-plus/frp-plus-overview.toml
chmod 640 /opt/frp-plus/frp-plus-overview.toml
python3 share/scripts/ops.py systemd > /etc/systemd/system/frp-plus-overview.service
systemctl daemon-reload
systemctl enable --now frp-plus-overview.service
systemctl status frp-plus-overview.service
```

生成器只输出unit，安装/启用由操作者执行。
启动前用 `verify` 检查配置，异常退出5秒后重试、限制一分钟五次。TERM最多等待10秒，给当前计数器和历史
尾批持久化留出时间。单元限制系统目录写入，流量累计和可选历史只写 `data/`。节点的单元保留宿主挂载/网络视图，避免沙箱改变
采集口径，仍以无特权用户运行。替换二进制前停服务，保留旧包和私有备份。配置和运行数据与程序在同一个 `/opt/frp-plus`，替换程序时只换 `frp-plus-overview`、`install/` 和 `share/`，不要删除整个目录。不提供自动升级。

发布前分别验证目标架构的构建、配置与采样，见 [tests/README.md](../tests/README.md)。
测试机地址与凭据不写入公开文档。

## 一致备份与恢复

备份含敏感材料，输出目录的权限必须是 0700，否则工具拒绝写入；存放时校验 SHA256。先保留旧程序、`share/BUILD.json`、服务单元、私有配置、证书及全部外部依赖。

`ops.py backup` 收录汇总机的配置、`data/` 里的证书和一份一致的控制库快照，程序运行时也能做。配置里有全部地域的 FRP token 和 GitHub Client Secret。它不含历史目录，趋势曲线不在备份里。`ops.py restore` 把备份还原到指定目录，目录里可以已经有发布包的程序，但不能已有配置或 `data/`。配置里的路径随目录改写，还原时核对每个文件的摘要、控制库的完整性和版本（只接受 v17）。还原后按 [systemd](#systemd) 一节设置属主和权限。

```sh
python3 share/scripts/ops.py backup --directory /opt/frp-plus \
  --output /secure/backup/overview.tar.gz
python3 share/scripts/ops.py restore --directory /opt/frp-plus \
  --archive /secure/backup/overview.tar.gz
```

YAML/JSON 或带模板的配置不在范围内，要另做备份。配置引用了 `data/` 以外的证书时，备份会报错停下。主控的 `frps.toml` 和节点的 `frpc.toml` 在各自的机器上，单独保存。

### 连同历史整机搬迁

要带走趋势曲线时不用备份工具：停掉程序，打包配置和整个 `data/`，在目标机的同一绝对路径解开。工具不参与这一步，程序是否已停由操作者自己确认；运行时打包得到的控制库和历史目录不可用。

```sh
systemctl stop frp-plus-overview.service
tar -C /opt/frp-plus -czpf /secure/backup/overview-full.tar.gz frp-plus-overview.toml data
sha256sum /secure/backup/overview-full.tar.gz
# 目标机，发布包已解压到 /opt/frp-plus，其中还没有配置和 data/
tar -C /opt/frp-plus -xzpf /secure/backup/overview-full.tar.gz
```

解开后确认 `data/` 的属主仍是运行用户、权限 0700，配置仍归 root、运行用户能读。未验证目标前保留源目录且禁止源服务自动重启。

换机器后把汇总机域名指向新机器，节点会自己连上，隧道全程不受影响。依次检查配置、历史目录、节点首报、账本和管理登录，确保只有一份程序在写入。回退时先停目标，再切回旧机器的成套程序和数据。
