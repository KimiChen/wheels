# 验证 frp-plus

在项目根目录执行。构建工具需要 Python 3.11+、Go 1.26.6+、Git、Node.js、npm 和 OpenSSL。测试使用回环地址、临时证书和独立数据，不读取生产配置。示例路径以 Apple Silicon 为例，其他机器使用本机目标目录。

## 自动测试

```sh
python3 scripts/frp.py build --native
B="$PWD/dist/darwin-arm64"
export FRP_TUNNEL_E2E_AGENT="$B/frp-plus-agent"
python3 scripts/frp.py test
python3 -m unittest discover -s tests -p '*test*.py'
node --test web/tests/*.test.mjs
```

`scripts/frp.py test` 从锁定源码和 [四个补丁](../patches/series) 组装工作树。测试覆盖原生配置、传输、代理和监控扩展，其中 `agent/tunnels` 的转发测试在同一进程里启动 frps 和打过补丁的 frpc，用真实的 TCP、加密压缩、UDP、HTTP、插件和 STCP 流量核对每条隧道的字节数和连接数，再让 frps 停掉重启。`agent/shadowsocks` 的测试覆盖两个方向的 TCP 和 UDP、每一种不合法的请求、重放、时钟偏差、会话换地址、按网卡和 IP 版本选择出口，以及隧道计数。`agent/forward` 的测试让两跳各占一个回环地址，覆盖 TCP、UDP、端口被占用后重试、下一跳暂时不在、会话上限，隔着一跳检查终点，以及列表变化时只动有变化的端口、重启后沿用上一份列表。需要本地 nginx 和 OpenSSL 才能运行隔离 HTTPS 反代测试。`install_test.py` 用 PATH 上的替身命令和临时目录把节点安装脚本的 Linux 和 macOS 两个分支各跑一遍，下载、校验和、注册请求和写出的文件都是真实执行；设置了 `FRP_TUNNEL_E2E_AGENT` 时用真实的 Agent 校验脚本生成的配置。useradd、systemd 和 launchd 这几步只能在目标机上验证。未提供真实二进制路径的用例会跳过，请检查测试报告。

并发或生命周期有改动时，在准备目录运行以下检查。race 需要本机 C 工具链。

```sh
export FRP_MONITOR_COLLECT_FIXTURES="$PWD/tests/fixtures/collect/cases.json"
go -C .cache/upstream/worktree vet -mod=readonly -tags=noweb \
  ./client/... ./cmd/frpc/... ./extension/frpmonitor/...
CGO_ENABLED=1 go -C .cache/upstream/worktree test -mod=readonly -race -count=1 \
  ./client/... ./extension/frpmonitor/...
```

- 汇总机覆盖拒绝其他版本的控制库、私有权限、节点账本、历史、每个地域的安装密钥与节点注册、不属于地域的转发机、线路端口的校验与下发、重装密钥（保留原节点、单次使用、过期、并发）、令牌轮换、GitHub ID 允许列表和已退役 API。
- 隧道覆盖相邻上报求差、计数重置、离线节点、地域合计、四层趋势的隔离、上下线记录的去重和两次上报之间的短暂中断。
- 运维测试覆盖配置、备份、恢复到新目录和归档校验。
- 在 Mac 上，采集测试另把真实读数与 `sysctl`、`vm_stat`、`df`、`netstat -ib`、`ps` 对照。连接数不在其中：由测试程序启动的 `netstat` 只得到空列表，要在终端里手工比较，原因见 [Agent](../agent/README.md#macos)。同样的原因，用 Python 脚本启动的节点在 macOS 上 TCP、UDP 显示为暂不可用。

## 真实二进制

主控一侧用原版 frps。先构建一次，锁文件不变就不用重来：

```sh
python3 tests/build_original.py
O="$PWD/.cache/original/bin/darwin-arm64"
python3 tests/smoke.py --agent "$B/frp-plus-agent" --server "$O/frps"
python3 tests/line_smoke.py --agent "$B/frp-plus-agent" --server "$O/frps" --overview "$B/frp-plus-overview"
python3 tests/shadowsocks_smoke.py --agent "$B/frp-plus-agent" --server "$O/frps" --client /path/to/sslocal
python3 tests/monitor_smoke.py --agent "$B/frp-plus-agent" --frps "$O/frps" --overview "$B/frp-plus-overview"
python3 tests/monitor_smoke.py --agent "$B/frp-plus-agent" --frps "$O/frps" --overview "$B/frp-plus-overview" --history
python3 tests/regions_smoke.py --agent "$B/frp-plus-agent" --frps "$O/frps" --overview "$B/frp-plus-overview"
```

几条命令互不依赖，可以同时跑。

- `smoke.py` 验证原生 Dashboard、wire v1/v2、空代理登录、真实 TCP 回显和重连。
- `line_smoke.py` 让真实的节点程序经过转发机（`relay`）组成的线路连原版 frps，端口由真实的汇总机下发：TCP、UDP、线路检查、汇总机停机时重启转发机、主控停掉和恢复。端口预先写在控制库里；管理页上的增减在 `monitor/forwards_test.go` 里用节点程序的代码验证，因为只有那里能登录管理员。各跳端口号相同，每跳要占一个回环地址，所以 Linux 上跑两跳，macOS 上只有一跳。
- `shadowsocks_smoke.py` 用真实的 Shadowsocks 客户端验证插件：三种加密、wire v1/v2，按地址和按名称访问的 TCP 与 UDP，错误的密钥，reload 换密钥，日志里没有密钥，以及按网卡和 IP 版本选择出口、网卡不存在时不改走别处。客户端是 [shadowsocks-rust 发布包](https://github.com/shadowsocks/shadowsocks-rust/releases)里的 `sslocal`，下载后核对同名 `.sha256` 文件；v1.25.0 已实测。
- `monitor_smoke.py` 验证独立凭据、TLS、公开接口、frpc 断开主控的上报、汇总机停机时隧道不断、历史关闭和降级、精确账本及重启。
- `regions_smoke.py` 启动三个 frps、一个汇总机程序和三个节点，按地域密钥注册，再加一台不连主控的转发机，核对地域归属、单区 frps 故障只影响该区、汇总机重启期间全部隧道可用和节点自动恢复。

## 实际浏览器

准备现有 Node、Playwright 和 Chromium，按本机路径设置。测试使用隔离的 GitHub 身份响应和实际服务端会话，不需要生产账号。

```sh
export FRP_BROWSER_NODE="$(command -v node)"
export FRP_NETWORK_BROWSER_HELPER="$PWD/tests/network_browser_e2e.mjs"
export FRP_TUNNEL_BROWSER_HELPER="$PWD/tests/tunnel_browser_e2e.mjs"
export PLAYWRIGHT_MODULE=/path/to/playwright-core/index.mjs
export BROWSER_EXECUTABLE=/path/to/chromium
go -C .cache/upstream/worktree test -count=1 -v -run 'Test(Tunnel|Network)BrowserEndToEnd' ./extension/frpmonitor/monitor
```

用例检查公开页的地域筛选、管理页三个菜单、从地域到单条隧道的下钻、四层趋势与时段切换、已经没有的隧道名称、离线节点、上下线记录、添加和删除转发、按地域生成安装命令与凭它注册节点、重装命令接替原节点、节点资料与一次性令牌、公共地址隐藏、草稿焦点、移动布局和退出清理。

## 原版 FRP 互通

```sh
python3 tests/frp_smoke.py \
  --agent dist/darwin-arm64/frp-plus-agent \
  --original-agent .cache/original/bin/darwin-arm64/frpc \
  --original-server .cache/original/bin/darwin-arm64/frps
```

原版二进制必须来自 `upstream.lock` 固定 commit，未经 Overlay 或监控补丁，并保留
原生 Dashboard。先用原版两端校验初始化工具生成的 `frps.toml` 和 `frpc.toml`，确认原生配置里没有专用设置。
然后都经过原版 frps，各测 wire v1/v2 的 TCP、UDP、HTTP 虚拟主机和 STCP：一次由 `frp-plus-agent` 做节点、原版 frpc 做 visitor，
一次反过来。前一种情况下汇总机地址故意不可达，转发必须照常。关闭监控的 `frp-plus-agent` 不能冒充原版。
`build_original.py` 从固定 Git archive 独立构建，记录源码、工具链、双 Dashboard 与产物
摘要，构建前后检查源码未变更。互通脚本默认读取原版二进制同目录 `BUILD.json`，
强制匹配锁定身份、空补丁/Overlay 清单和实际二进制 SHA。分离存放时显式指定
`--original-manifest`。`--monitor-version` 仅作额外检查。本地清单校验不是签名信任证明。

### 上游自带的跨版本套件

用 `scripts/frp.py build --native` 生成当前程序并保留已准备的源码目录。下例在隔离的测试机中运行上游 `test/e2e/compatibility`。`OLD` 应指向已经核验版本和校验和的原版程序目录。切换版本时同时调整 `V` 和 `OLD`。

```sh
B="$PWD/dist/$(go env GOOS)-$(go env GOARCH)"
O="$PWD/.cache/original/bin/$(go env GOOS)-$(go env GOARCH)"
V=0.71.0
OLD="/path/to/frp_$V"
go -C .cache/upstream/worktree test -mod=readonly -count=1 -v ./test/e2e/compatibility -args \
  -current-frpc-path="$B/frp-plus-agent" -current-frps-path="$O/frps" \
  -baseline-frpc-path="$OLD/frpc" -baseline-frps-path="$OLD/frps" \
  -baseline-version="$V" -run-current-current=true -ginkgo.no-color
```

上游 `Makefile` 默认覆盖最近 8 个发布版本，另有最低基线 v0.61.0。v0.69.1 之前的对端不支持普通 UDP 的 v2 帧格式，上游会跳过对应的两个方向，仍验证默认 UDP。完整上游套件可在相同环境运行 `go -C .cache/upstream/worktree test -mod=readonly -count=1 -timeout=30m -v ./test/e2e -args -frpc-path="$B/frp-plus-agent" -frps-path="$O/frps"`。

控制传输（TCP、KCP、QUIC、WS、WSS）、TLS、压缩和 OIDC 认证由这套完整上游用例覆盖，本项目不另设冒烟脚本。
