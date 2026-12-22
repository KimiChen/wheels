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

`scripts/frp.py test` 从锁定源码和 [四个补丁](../patches/series) 组装工作树。测试覆盖原生配置、传输、代理和监控扩展。设置 `FRP_TUNNEL_E2E_AGENT` 后额外运行实际客户端转发、计数及原生重载。需要本地 nginx 和 OpenSSL 才能运行隔离 HTTPS 反代测试。`install_test.py` 用 PATH 上的替身命令和临时目录把节点安装脚本跑一遍，下载、校验和、注册请求和写出的文件都是真实执行；设置了 `FRP_TUNNEL_E2E_AGENT` 时还用真实的 Agent 校验脚本生成的配置。useradd 和 systemd 两步只能在 Linux 目标机上验证。未提供真实二进制路径的用例会跳过，请检查测试报告。

并发或生命周期有改动时，在准备目录运行以下检查。race 需要本机 C 工具链。

```sh
export FRP_MONITOR_COLLECT_FIXTURES="$PWD/tests/fixtures/collect/cases.json"
go -C .cache/upstream/worktree vet -mod=readonly -tags=noweb \
  ./pkg/util/tunnelmonitor ./client/... ./server/... ./cmd/frpc/sub ./cmd/frps ./extension/frpmonitor/...
CGO_ENABLED=1 go -C .cache/upstream/worktree test -mod=readonly -race -count=1 \
  ./pkg/util/tunnelmonitor ./client/... ./server/... ./extension/frpmonitor/...
```

- 主控覆盖拒绝其他版本的控制库、私有权限、节点账本、历史、安装密钥与节点注册、重装密钥（保留原节点、单次使用、过期、并发）、令牌轮换、GitHub ID 允许列表和已退役 API。
- FRP 覆盖稳定和临时客户端、原生注册与关闭、计数重置、范围隔离、部分覆盖和上下线记录的缺口。趋势按主控、客户端和代理名称分别查询，代理重新登记后接续同一条曲线。
- 运维测试覆盖配置、备份、恢复到新目录和归档校验。

## 真实二进制

```sh
python3 tests/smoke.py --agent "$B/frp-plus-agent" --server "$B/frp-plus-server"
python3 tests/monitor_smoke.py --agent "$B/frp-plus-agent" --server "$B/frp-plus-server"
python3 tests/monitor_smoke.py --agent "$B/frp-plus-agent" --server "$B/frp-plus-server" --history
python3 tests/overview_smoke.py --agent "$B/frp-plus-agent" --server "$B/frp-plus-server" \
  --overview "$B/frp-plus-overview"
```

基础回归验证原生 Dashboard、wire v1/v2、空代理登录、真实 TCP 回显和重连。监控测试验证独立凭据、TLS、公开接口、会话、历史关闭和降级、精确账本及重启。三地测试启动三套独立 TLS 主控、三个 Agent 和一个 Overview，核对相同节点编号的隔离、地域筛选、账单可见范围、SSE、历史归属、单区故障、恢复与转私有。

## 实际浏览器

准备现有 Node、Playwright 和 Chromium，按本机路径设置。测试使用隔离的 GitHub 身份响应和实际服务端会话，不需要生产账号。

```sh
export FRP_BROWSER_NODE="$(command -v node)"
export FRP_NETWORK_BROWSER_HELPER="$PWD/tests/network_browser_e2e.mjs"
export FRP_TUNNEL_BROWSER_HELPER="$PWD/tests/tunnel_browser_e2e.mjs"
export PLAYWRIGHT_MODULE=/path/to/playwright-core/index.mjs
export BROWSER_EXECUTABLE=/path/to/chromium
go -C .cache/upstream/worktree test -count=1 -v -run 'Test(Tunnel|Network)BrowserEndToEnd' ./extension/frpmonitor/monitor
python3 tests/overview_smoke.py --agent "$B/frp-plus-agent" --server "$B/frp-plus-server" \
  --overview "$B/frp-plus-overview" --browser "$FRP_BROWSER_NODE"
```

管理页用例检查三个菜单、注册表下钻、三层趋势与时段切换、没有登记的代理名称、上下线记录、安装命令的生成与凭它注册节点、重装命令接替原节点、节点资料与一次性令牌、公共地址隐藏、草稿焦点、移动布局和退出清理。总览用例检查地域主控不出现本地分组，Overview 可筛选和保留地域，节点链接与历史使用相同的全局 ID。

## 原版 FRP 互通矩阵

```sh
python3 tests/build_original.py
python3 tests/frp_smoke.py \
  --agent dist/darwin-arm64/frp-plus-agent \
  --server dist/darwin-arm64/frp-plus-server \
  --original-agent .cache/original/bin/darwin-arm64/frpc \
  --original-server .cache/original/bin/darwin-arm64/frps
```

原版二进制必须来自 `upstream.lock` 固定 commit，未经 Overlay 或监控补丁，并保留
原生 Dashboard。先用原版两端校验初始化工具生成的 `frps.toml` 和 `frpc.toml`，确认原生配置里没有专用设置。矩阵覆盖增强/增强、原版/增强、增强/原版三种组合，各测 wire v1/v2
的 TCP、UDP、HTTP 虚拟主机和 STCP visitor。关闭监控的增强版不能冒充原版。
`build_original.py` 从固定 Git archive 独立构建，记录源码、工具链、双 Dashboard 与产物
摘要，构建前后检查源码未变更。互通脚本默认读取原版二进制同目录 `BUILD.json`，
强制匹配锁定身份、空补丁/Overlay 清单和实际二进制 SHA。分离存放时显式指定
`--original-manifest`。`--monitor-version` 仅作额外检查。本地清单校验不是签名信任证明。
临时标识、不同 user 的同名 clientID、适配器忙锁和快照过期另有 Go 回归。

### 上游自带的跨版本套件

用 `scripts/frp.py build --native` 生成当前程序并保留已准备的源码目录。下例在隔离的测试机中运行上游 `test/e2e/compatibility`。`OLD` 应指向已经核验版本和校验和的原版程序目录。切换版本时同时调整 `V` 和 `OLD`。

```sh
B="$PWD/dist/$(go env GOOS)-$(go env GOARCH)"
V=0.71.0
OLD="/path/to/frp_$V"
go -C .cache/upstream/worktree test -mod=readonly -count=1 -v ./test/e2e/compatibility -args \
  -current-frpc-path="$B/frp-plus-agent" -current-frps-path="$B/frp-plus-server" \
  -baseline-frpc-path="$OLD/frpc" -baseline-frps-path="$OLD/frps" \
  -baseline-version="$V" -run-current-current=true -ginkgo.no-color
```

上游 `Makefile` 默认覆盖最近 8 个发布版本，另有最低基线 v0.61.0。v0.69.1 之前的对端不支持普通 UDP 的 v2 帧格式，上游会跳过对应的两个方向，仍验证默认 UDP。完整上游套件可在相同环境运行 `go -C .cache/upstream/worktree test -mod=readonly -count=1 -timeout=30m -v ./test/e2e -args -frpc-path="$B/frp-plus-agent" -frps-path="$B/frp-plus-server"`。

控制传输（TCP、KCP、QUIC、WS、WSS）、TLS、压缩和 OIDC 认证由这套完整上游用例覆盖，本项目不另设冒烟脚本。
