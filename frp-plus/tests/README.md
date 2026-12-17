# 验证 frp-plus

在项目根目录执行。构建工具需要 Python 3.11+、Go 1.26.6+、Git、Node.js、npm 和 OpenSSL。测试使用回环地址、临时证书和独立数据，不读取生产配置。示例路径以 Apple Silicon 为例，其他机器使用本机目标目录。

## 自动测试

```sh
python3 scripts/frp.py build --native
B="$PWD/dist/darwin-arm64"
export FRP_TUNNEL_E2E_AGENT="$B/frp-plus-agent"
export FRP_PLUS_TEST_SERVER="$B/frp-plus-server"
export FRP_SERVER_BACKUP_E2E_AGENT="$B/frp-plus-agent"
export FRP_SERVER_BACKUP_E2E_SERVER="$B/frp-plus-server"
python3 scripts/frp.py test
python3 -m unittest discover -s tests -p '*test*.py'
node --test web/tests/*.test.mjs
```

`scripts/frp.py test` 从锁定源码和 [五个补丁](../patches/series) 组装工作树。测试覆盖原生配置、传输、代理和监控扩展。设置 `FRP_TUNNEL_E2E_AGENT` 后额外运行实际客户端转发、计数及原生重载。需要本地 nginx 和 OpenSSL 才能运行隔离 HTTPS 反代测试。未提供真实二进制路径的脚本用例会跳过，请检查测试报告。

并发或生命周期有改动时，在准备目录运行以下检查。race 需要本机 C 工具链。

```sh
export FRP_MONITOR_COLLECT_FIXTURES="$PWD/tests/fixtures/collect/cases.json"
go -C .cache/upstream/worktree vet -mod=readonly -tags=noweb \
  ./pkg/util/tunnelmonitor ./client/... ./server/... ./cmd/frpc/sub ./cmd/frps ./extension/frpmonitor/...
CGO_ENABLED=1 go -C .cache/upstream/worktree test -mod=readonly -race -count=1 \
  ./pkg/util/tunnelmonitor ./client/... ./server/... ./extension/frpmonitor/...
```

- 主控覆盖 v4 至 v12 升级、封存前后失败、未完恢复阻断、私有权限、节点账本、历史、令牌轮换、探测更新、GitHub ID 允许列表和已退役 API。
- FRP 覆盖稳定和临时客户端、原生注册与关闭、计数重置、范围隔离、部分覆盖和事件缺口。历史按主控、客户端和代理实例分别查询。
- 运维测试覆盖配置、备份、恢复、跨目录转换、旧版本兼容和归档校验。`ops_server_native_test.py` 使用真实二进制、外部依赖、持久时序和回环连接做恢复演练。独立 `metricsServer` 启用 TLS 和基本认证，删除源目录后再验证目标证书、指标和管理接口隔离。

## 真实二进制

```sh
python3 tests/smoke.py --agent "$B/frp-plus-agent" --server "$B/frp-plus-server"
python3 tests/monitor_smoke.py --agent "$B/frp-plus-agent" --server "$B/frp-plus-server"
python3 tests/monitor_smoke.py --agent "$B/frp-plus-agent" --server "$B/frp-plus-server" --history
python3 tests/overview_smoke.py --agent "$B/frp-plus-agent" --server "$B/frp-plus-server" \
  --overview "$B/frp-plus-overview"
```

基础回归验证原生 Dashboard、wire v1/v2、空代理登录、真实 TCP 回显和重连。监控测试验证独立凭据、TLS、公开接口、会话、探测新增与撤销、历史关闭和降级、精确账本及重启。三地测试启动三套独立 TLS 主控、三个 Agent 和一个 Overview，核对相同节点编号的隔离、地域筛选、账单可见范围、SSE、历史归属、单区故障、恢复与转私有。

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

管理页用例检查四个菜单、注册表下钻、时段与实例切换、会话事件、节点资料与一次性令牌、公共地址隐藏、草稿焦点、探测保存、移动布局和退出清理。总览用例检查地域主控不出现本地分组，Overview 可筛选和保留地域，节点链接与历史使用相同的全局 ID。

## 公网地址与实际页面回归

Linux 双栈测试机的 `/etc/hosts` 需要同时将 `localhost` 映射到 `127.0.0.1` 和 `::1`，仅有 `ip6-localhost` 别名不足以完成 Go 的双族解析。

```sh
python3 tests/public_ip_smoke.py \
  --agent dist/linux-amd64/frp-plus-agent \
  --server dist/linux-amd64/frp-plus-server
```

该用例使用临时 TLS 双族查询服务和 WSS 帧接收器，子进程通过 Linux `SSL_CERT_FILE`
信任临时 CA，产品仍按系统 CA 校验证书。验证两族独立成功/失败、保留最后成功值、
拒绝私网响应、显式关闭及缺省零请求、请求失败时指标继续。真实原生 FRP Store/TCP
逐字节转发和多次重启后原生 Store 字节保留。此接收器不是实际主控管理 API。

## 控制传输、TLS 与 OIDC

```sh
python3 tests/frp_transport_smoke.py \
  --agent dist/darwin-arm64/frp-plus-agent \
  --server dist/darwin-arm64/frp-plus-server
python3 tests/frp_oidc_smoke.py \
  --agent dist/darwin-arm64/frp-plus-agent \
  --server dist/darwin-arm64/frp-plus-server
```

传输脚本在 wire v1/v2 上分别验证 TCP/KCP/QUIC/WS/WSS，每例建立四条 TCP 业务连接，
逐字节比较约 64 KiB 的加密/压缩载荷。另测关闭复用、双向 TLS、不信任 CA、名称不匹配、
Token 错误和缺少客户端证书。两种 wire 均验证 `transport.tls.useSystemCa` 同时支持系统与显式 CA，并验证仅信任系统 CA 时拒绝临时自签证书。TLS 拒绝例关闭复用以保留明确证书校验错误。不会将“连接关闭”
或无关进程退出当作通过。已登记代理后的载荷超时、截断或改变直接失败，不自动重试。

锁定原生 frps 只接收 WS。WSS 按上游测试拓扑，由第二个原生 frpc 的 `https2http` 插件
终止 TLS，再经仅回环 WS 到 frps。这一场景的 frps `transport.tls.force=false`，其余场景
均为 `true`。客户端验证终止端证书。这不是 frps 直接支持 WSS 或公网明文跳转的证明。

OIDC 脚本启动仅回环 HTTP 的一次性身份服务，真实执行 discovery、client credentials、
JWKS 和 RS256 签名验证。两种 wire 均检查正常业务，以及 audience、issuer、过期、签名、
客户端凭据错误的明确拒绝。FRP 控制连接仍校验证书并使用 TLS。身份服务不是生产 IdP，
该测试不覆盖外部 IdP 可用性、复杂 NAT 或长时间稳定性。脚本首先记录二进制 SHA256，
不读取生产账号，临时秘密保持私有并在退出时清理。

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
原生 Dashboard。矩阵覆盖增强/增强、原版/增强、增强/原版三种组合，各测 wire v1/v2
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

## 旧版 Plus 滚动升级兼容

用含以下提交的 Git 仓库重建两组旧 Plus。每组都使用归档内的补丁、Overlay 和数据库初始化器。构建时如果本地上游缓存只有新标签，工具会从配置的上游镜像或官方仓库获取旧标签。

| `--baseline` | 固定提交 | 旧主控 → 新主控 |
|---|---|---|
| `v0.71.0` | `940606386b0c150b9887df68b2915bd50213f911`，上游升级前，含 Overview | v13 → v13 |
| `pre-detail`（默认） | `23851a2298eac85e384c8ba61cb9ba89710d24e5`，早期监控 | v6 → v13 |

```sh
python3 tests/build_compat_baseline.py --baseline v0.71.0
python3 tests/frp_compat_smoke.py --baseline v0.71.0 \
  --agent dist/darwin-arm64/frp-plus-agent \
  --server dist/darwin-arm64/frp-plus-server \
  --old-agent .cache/compat-v0.71.0/project/dist/darwin-arm64/frp-plus-agent \
  --old-server .cache/compat-v0.71.0/project/dist/darwin-arm64/frp-plus-server
```

以下命令保留早期监控的兼容验证。

```sh
python3 tests/build_compat_baseline.py
python3 tests/frp_compat_smoke.py \
  --agent dist/darwin-arm64/frp-plus-agent \
  --server dist/darwin-arm64/frp-plus-server \
  --old-agent .cache/compat-baseline/project/dist/darwin-arm64/frp-plus-agent \
  --old-server .cache/compat-baseline/project/dist/darwin-arm64/frp-plus-server
```

执行前核对固定归档、两端各自的上游锁、补丁、Overlay 和实际二进制摘要。修改源文件后需要重建当前版本。新/新、新/旧、旧/新、旧/旧分别在私有
回环 TLS 环境连续观察 12 秒：指标和 last_seen 持续推进、TCP 载荷正确，监控必须保持
一个连接且没有关闭/重连。监控桥只统计 TLS 连接，不截取凭据或解密流量。
此检查验证版本组合稳定性，不代替持续负载或真实公网升级演练。

### v12 停机升级与回退

用 `e635035` 的 Agent 和 `b00ab2f` 的主控做一次真实旧库演练。可分别从 `git archive e635035:frp-plus`、`git archive b00ab2f:frp-plus` 解压到两个空目录，在各目录执行 `python3 scripts/frp.py build --native`。以下路径按旧版构建目录替换，新版二进制使用本页开头的两个 `FRP_SERVER_BACKUP_E2E_*` 环境变量。

```sh
export FRP_V12_E2E_AGENT=/path/to/old-agent/dist/darwin-arm64/frp-plus-agent
export FRP_V12_E2E_SERVER=/path/to/old-server/dist/darwin-arm64/frp-plus-server
python3 -m unittest discover -s tests -p v12_upgrade_test.py -v
```

测试使用旧版结构、临时凭据和真实双端进程。先在旧版关闭空 Store 托管，产生主机、探测和代理记录，再验证新版 Agent 接入旧主控。停机保存整套目录后，用新版主控升级并依次接入旧、新 Agent。每次连接都要求新的监控时间戳和 TCP 回显。检查私有归档、外键、流量校准、时序和实例编号，最后切回旧目录并复测 TCP 转发。

## Linux 实机对照

在运行 agent 的同一主机和命名空间执行：

```sh
python3 tests/linux_acceptance.py \
  --url https://127.0.0.1:17401 --ca /private/test/tls.crt --seconds 15
```

此工具只读公开 API 与本机 `/proc`，不需要管理/节点 token。多节点时用 `--node-id`，
显式网卡筛选使用相同 `--iface`。HTTPS 不跳过校验，HTTP 仅允许回环，不使用环境代理。
采样周期 1–10 秒、至少 3 个 API 样本。观察时长至少 `4 × 周期 + 4` 秒。

静态容量要求精确一致，网络累计计数须处于本地采样包络。CPU 容差 5 个百分点，
内存 used 容差为 0.5% 总量或 8 MiB，其他动态项使用工具输出的容差。
该检查验证取值与量级，不证明容器数据属于宿主机。报告仅输出脱敏固定字段。
`linux_acceptance_test.py` 验证算法、过滤与错误脱敏。
