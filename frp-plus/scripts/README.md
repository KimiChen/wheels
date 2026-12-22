# 构建入口

`scripts/frp.py` 是 Python 3.11+ 标准库 CLI；运行平台为 macOS/Linux，需要 Git、
本机 Go 1.26.6+、Node.js 与 npm。输出包含 SQLite 节点存储、可选 TSDB 与 GitHub 管理登录。
保留原生 frpc/frps 功能和 Dashboard。通过 `--plus-config` 指定专用配置后启用独立采集、存储与网页。

从 `frp-plus/` 运行：

```sh
python3 scripts/frp.py prepare
python3 scripts/frp.py test
python3 scripts/frp.py build --native
python3 tests/smoke.py --agent dist/darwin-arm64/frp-plus-agent --server dist/darwin-arm64/frp-plus-server
python3 tests/monitor_smoke.py --agent dist/darwin-arm64/frp-plus-agent --server dist/darwin-arm64/frp-plus-server
python3 scripts/frp.py build
python3 scripts/frp.py package
```

上例 smoke 路径适用于 Apple Silicon；其他主机使用 `build --native` 返回的目录。
命令成功后 stdout 输出 JSON，进度和编译日志写入 stderr。可从任意工作目录调用脚本。
同时只允许一个 CLI 使用同一缓存，避免准备/构建互相覆盖。

| 命令 | 行为 |
| --- | --- |
| `prepare` | 严格校验锁文件，获取并核验上游 annotated tag 和 Commit，在临时目录应用补丁和映射扩展，成功后发布源码树 |
| `test` | 重新 prepare，运行 `pkg/config/...`、`pkg/msg/...`、`pkg/util/...`、`pkg/metrics/...`、`client/...`（含 Proxy/Visitor）、`server/...` 和所有 `extension/frpmonitor/...` 本机 Go 测试；不运行 Docker/e2e |
| `build` | 重新 prepare，构建原生 frpc/frps Dashboard，再构建 Linux amd64 和 arm64 两套二进制（各含 agent、server、overview 三个程序） |
| `build --native` | 使用本机 OS/架构，供本地 smoke；支持 macOS/Linux amd64/arm64 |
| `build --target linux/amd64` | 只构建指定目标；可重复 `--target`，不能与 `--native` 同用 |
| `package` | 重新完成两个 Linux 目标的构建，为每个目标生成主控和汇总页两个 tar.gz，及外部 `SHA256SUMS` |

## 配置与路径

默认安全读取子项目根 `.env`，仅接受以下三个键；同名进程环境变量优先：

| 键 | 默认值 | 约束 |
| --- | --- | --- |
| `FRP_MONITOR_CACHE_DIR` | `.cache` | 位于本子项目 `.cache/` 内，可为绝对路径或相对路径 |
| `FRP_MONITOR_OUTPUT_DIR` | `dist` | 位于本子项目 `dist/` 内，可为绝对路径或相对路径 |
| `FRP_MONITOR_UPSTREAM_MIRROR` | `upstream.lock` 的官方仓库 | 可省略或留空；也可指定本地 Git 镜像路径或不含凭据的 HTTPS URL |

`.env` 只按 UTF-8 读取字面量赋值，不运行 shell、不执行文件、不展开变量。
接受简单单/双引号和未引用值后的 ` # 注释`；白名单键中的 `$`、反引号及控制字符拒绝。
其他键忽略，因此 Git 凭据或业务配置不会加入构建参数。生成路径规范化后必须位于
对应的已忽略目录内，指向项目外的值会被拒绝。

默认目录：

```text
.cache/upstream/repository.git   固定上游对象缓存
.cache/upstream/worktree/        本次准备的源码，无 .git
.cache/go-build/                 Go 编译缓存
.cache/go-mod/                   Go module 缓存
.cache/npm/                      npm 缓存
.cache/web-assets/               原生 Dashboard 编译结果缓存
dist/linux-amd64/               frp-plus-agent、frp-plus-server、frp-plus-overview、BUILD.json
dist/linux-arm64/               同上
dist/<本机OS>-<本机架构>/         --native 产物
```

## 固定来源与构建边界

- `upstream.lock` 必须完整且只有当前 schema 字段。标签对象和它解引用后的 Commit
  必须与锁文件里的完整对象 ID 一致。Git replace refs 被禁用；镜像只能提供锁文件
  指定的对象，不能改变版本。
- 源码由 `git archive` 导出锁定提交，再用 `tar` 解包。内容按提交 ID 信任，不逐项
  检查路径和文件类型。每次 prepare 先删除上一份源码树再重新组装，组装或补丁失败
  不会留下可用的半成品。锁文件或配置解析失败发生在删除之前，旧树可能保留，但命令
  仍失败。
- `patches/series` 按列出的顺序用 `git apply` 应用补丁，空行和 `#` 开头的行忽略。
  补丁有问题时由 `git apply` 报错。
- 仅将 `agent/`、`monitor/`、`shared/`、`web/`、`overview/` 映射到
  `extension/frpmonitor/`；使用上游 `github.com/fatedier/frp` module。
  `frp-plus-overview` 从 `extension/frpmonitor/overview/cmd/frp-plus-overview` 构建，
  不带 frpc/frps 构建标签，复用标准库、共享公开数据类型和内嵌公开网页。
  这五个目录下的文件全部复制，包括各自的 README。
- 原生 Dashboard 来自同一固定上游源码的 `web/frpc` 与 `web/frps`，使用该树
  的 `web/package-lock.json` 执行 `npm ci` 及两个 workspace 的 `npm run build`。
  不使用 `noweb`。缓存按全部网页源文件摘要、Node/npm 版本分组；使用前重新
  计算两个完整 dist 树的摘要，缺文件、额外文件或内容变化会触发重建。
- Go 使用本机工具链，显式 `GOTOOLCHAIN=local`、`GOENV=off`、`GOWORK=off`、
  `CGO_ENABLED=0`、`-mod=readonly`、`-trimpath`、`-buildvcs=false` 和空 build ID。
  清除影响架构、实验功能、默认调试行为及模块下载/校验来源（`GOPATH`、`GOPROXY`、
  `GOSUMDB`、`GONOPROXY`、`GONOSUMDB`、`GOPRIVATE`、`GOVCS`）的 Go 环境选项，
  不自动下载 Go 工具链。
  工具链必须满足补丁后的 `go.mod`，内嵌 VictoriaMetrics 要求 Go 1.26.6+；`BUILD.json` 记录本次 Go/Node/npm 版本、上游身份、
  构建脚本/补丁/扩展摘要、原生网页资源摘要以及二进制摘要。
- 重现构建要求相同源码、依赖、操作系统、Go/Node/npm 工具链及构建条件；不承诺
  不同工具链版本逐字节相同。tar.gz 文件排序、权限、所有者和时间戳固定。
- 每个架构的三个二进制均成功后才替换其目录。构建失败时旧架构产物可能保留，
  多架构构建也可能只完成前一个目标；应以命令退出码和最终 JSON 为成功依据，
  不将失败后残留目录当作本轮成功产物。

主控的发布包顶层是 `frp-plus-server`、`install/` 和 `share/`，汇总页的是 `frp-plus-overview` 和 `share/`，解压后就是安装目录。其余文件都在 `share/`，保持仓库里的相对路径：两种包都有 `BUILD.json`、锁文件、许可证、部署说明和校验清单；`SERVER_FILES` 列明的初始化和备份脚本、控制库 SQL 与反代模板只在主控包，`OVERVIEW_FILES` 列明的配置示例与反代模板只在汇总页包。`install/` 是节点的下载目录，由主控的反向代理对外提供：安装脚本 `agent.sh`（源码在 `packaging/install-agent.sh`）、两种架构的 `frp-plus-agent` 和它们的 `SHA256SUMS`，两个架构的主控包里这个目录内容相同。构建不会打包 `.env`、本地运行数据、上游临时树或 npm 依赖。`package` 失败时不能沿用残留发布包。

## 离线脚本测试

```sh
python3 -m unittest discover -s tests -p pipeline_test.py -v
```

测试用临时本地 Git 仓库构造 annotated tag，不联网或运行 Go/npm；覆盖锁文件字段与
Tag/Commit 不匹配、`.env` 白名单、生成路径范围、重复 prepare、成功和失败补丁、
Git replace refs 隔离、原生网页缓存完整性、Go 环境清理、固定发布包内容及校验和。
FRP 实际转发与重连验收另见 `tests/README.md`。

## 本地演示

`python3 scripts/local.py init` 读取以下 `.env` 配置，进程环境变量优先：

| 配置 | 默认值 / 用途 |
|---|---|
| `FRP_MONITOR_PORT` / `FRP_SERVER_PORT` | 17401 / 9737，两个端口必须不同 |
| `FRP_MONITOR_INTERVAL_SECONDS` | 1，范围 1–3600 |
| `FRP_MONITOR_HISTORY_DATA_PATH` | 空为关闭；目录非空启用，相对路径按本次安装的 `data/` 目录解析 |
| `FRP_MONITOR_RETENTION_DAYS` | 7，范围 1–365 |
| `FRP_AGENT_NAME` / `FRP_AGENT_IFACE` | 本地演示节点 / 空接口筛选 |
| `FRP_GITHUB_CLIENT_ID` | GitHub OAuth App 的客户端 ID |
| `FRP_GITHUB_CLIENT_SECRET_FILE` | 保存 Client Secret 的私有文件路径，内容写进生成的 `frp-plus.toml` |
| `FRP_GITHUB_CALLBACK_URL` | 管理入口 HTTPS callback |
| `FRP_GITHUB_ADMIN_IDS` | 逗号分隔的 GitHub 数字账户 ID，最多 32 项 |

OAuth 四项一起配置；全部留空时管理登录不可用，公开监控和节点上报仍可运行。
工具只按 UTF-8 读取字面量，不执行 shell 或展开凭据。其他 `.env` 键不传入运行进程。
`.env` 最多读取 1 MiB。

初始化在 `data/local/` 生成四份配置：主控的 `frps.toml`、`frp-plus.toml`，节点的 `frpc.toml`、
`frp-plus-agent.toml`，其中写好独立随机的 FRP token 和节点令牌。里面的 `data/` 目录放
`control.sqlite`（预置自增数字 ID 的本地节点和令牌摘要）与带回环 SAN 的 30 天自签证书。
目录 0700，文件 0600；不覆盖已有目录，新建库使用 v15，主控不打开其他版本的库。可用
`--directory data/another-demo` 新建安装；`--http` 显式选择回环明文开发。
证书不加入系统信任，也不跳过 TLS 验证。

历史默认关闭；初始化将非空历史目录写到 `frp-plus.toml` 的 `historyDataPath`，没有单独开关。
目录不是 SQLite 文件，不需要独立服务。
管理员在 `/admin/` 选择 GitHub 登录。只有配置的数字 ID 可以登录，初始化不生成管理员令牌。

初始化只生成配置，不启动程序。用 `dist/<OS>-<ARCH>/` 的 `frp-plus-server -c <目录>/frps.toml --plus-config <目录>/frp-plus.toml` 和
`frp-plus-agent -c <目录>/frpc.toml --plus-config <目录>/frp-plus-agent.toml` 分别启动，启动前可在程序名后加 `verify` 校验两份配置。
回环证书 30 天后过期，过期后在新目录重新初始化；HTTP 演示没有证书。已有安装不会随 `.env` 自动更新；
TOML、OAuth 允许列表与启动密钥修改后重启，节点业务通过管理界面即时更新。

`ops.py` 提供 server/agent 私有配置初始化、控制库在线备份、恢复验证和 systemd 模板。
控制库快照覆盖当前配置及账本，不含 TSDB 历史；连同历史搬迁要停机后打包两份配置和整个 `data/`。
工具不安装服务、不执行远程命令，完整命令见
[发布与恢复](../packaging/README.md)。
