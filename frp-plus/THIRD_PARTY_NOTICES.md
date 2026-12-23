# Third-Party Notices

## frp

本项目通过固定源码构建和 Overlay 扩展以下上游项目：

- Project: frp
- Source: https://github.com/fatedier/frp
- Version: `v0.72.1`
- Tag object: `24975b3ba9f8062222a778171d343c39a56392d1`
- Source commit: `e5b06c767f624883bfde83313ff244100d73630b`
- License: Apache-2.0

完整上游源码不保存在本仓库中。准备构建时，工具必须取得上述固定提交并验证身份，
然后在临时工作树中应用 `patches/`，并映射本项目扩展源码。当前目录迁移与构建方案
以根目录 `README.md` 为准。

[补丁清单](patches/README.md) 记录上游改动。扩展源码映射到
`extension/frpmonitor/{agent,monitor,shared,web}`。

- `0001` 为 frpc 增加 `--plus-config`、独立版本输出、监控生命周期和端口转发的启动，提供只读状态快照和独立 WSS 上报，保留原生配置更新。
- `0002` 引入 SQLite 和可选的内嵌 VictoriaMetrics，锁定 Go 依赖和校验值。
- `0003` 在 frpc 的转发处调用隧道计数。
- `0004` 登记 `shadowsocks` 插件的配置项和校验，让 UDP 隧道也能交给它处理，引入 blake3。

扩展提供 Linux 和 macOS 主机采集、节点凭据、独立监听的网页和 API、GitHub OAuth
管理入口及独立的只读地域汇总服务。

上游使用 [github.com/fatedier/yamux v0.3.1](https://github.com/fatedier/yamux/tree/v0.3.1)
进行多路复用。本项目使用该模块的未修改源码。上游配置解析依赖的
`go.yaml.in/yaml/v3 v3.0.5` 的许可一并收录。模块来源和许可见 [SOURCES.md](monitor/store/licenses/SOURCES.md)。

## monitor-probe 设计参考

以下 MIT 项目用作设计和算法参考：

- https://github.com/monitor-probe/agent
  - Commit: `cebc5383abb5963abeb722877a2d82c1a7aea5c6`
- https://github.com/monitor-probe/monitor
  - Commit: `fb4c4a4ce0b3a665ab7a4bd491d2dd447a78e6bc`

上述源码的版权声明为 `Copyright (c) 2026 stqfdyr`。`agent/collect` 使用
独立 Go 实现移植 agent 的 `collect.rs` 算法与过滤/拓扑规则，保守按算法移植保留
完整 MIT 许可于 `agent/collect/LICENSE.monitor-probe`，二进制发布包同样附带。
未复制 monitor 的服务端实现。各采集文件保留来源说明。
持久化与流量事务为本项目实现，没有复制 monitor 数据库源码。
`tests/fixtures/collect/cases.json` 的样本输入为本项目自行构造；参考函数、
预期值单位与有意的质量语义差异见同目录 README。

## Shadowsocks 插件

`agent/shadowsocks` 实现 Shadowsocks 2022 服务端，报文格式和校验规则参考以下 MIT 项目，
用 Go 重新编写，保守按移植附上它的许可：

- https://github.com/shadowsocks/shadowsocks-rust
  - Version: `v1.25.0`，`Copyright (c) 2017 Y. T. CHUNG`

密钥派生使用 MIT 许可的 `lukechampine.com/blake3 v1.5.3`。UDP 重放窗口使用上游 frp 已依赖的
`golang.zx2c4.com/wireguard`。前两者的许可原文在 `monitor/store/licenses/`，发布包保留为 `share/licenses/`。

## 端口转发

`agent/forward` 的 UDP 会话方式参考 Docker 的 [docker-proxy](https://github.com/moby/moby/tree/master/cmd/docker-proxy)
（Apache-2.0）：每个访问者一个到下一跳的套接字，空闲后关闭。代码独立编写，没有复制源码。

## web-standard-kit

网页复用本仓库 `web-standard-kit/`，参考快照为
`6d41d588b3537b2d2460d73f999d958fd37eb00d` 中的该目录。
`web/assets/style.css` 取自该快照，只保留本项目页面用到的规则，保留的规则与原文相同；
`web/assets/script.js` 按该快照的行为只保留主题切换、对话框关闭和按压反馈。业务样式与代码单独维护。
收录范围和取回原文的命令见 `web/README.md`，资源不在运行时跨项目读取。

## SQLite 与新增依赖

配置和当前流量账本使用 `modernc.org/sqlite v1.59.0`，锁定其要求的
`modernc.org/libc v1.75.7`，保持 CGO 关闭的 Linux amd64/arm64 构建。
完整模块版本、来源、许可原文与第三方许可保存在
`monitor/store/licenses/SOURCES.md` 及相邻目录，发布包保留为 `share/licenses/`。
SQLite 核心的公开领域声明与 Go 封装/依赖的许可证分别保留，不将整个依赖链视作公开领域。


## VictoriaMetrics 与时序存储依赖

可选历史后端直接使用下列项目的 `lib/storage` 和 `lib/prompb`，与 frps 同进程：

- Project: VictoriaMetrics
- Source: https://github.com/VictoriaMetrics/VictoriaMetrics
- Version: `v1.151.0`
- License: Apache-2.0
- Dependency patch: `patches/0002-storage-dependencies.patch`

完整模块图和校验值由该补丁中的 `go.mod` / `go.sum` 固定，构建需要 Go 1.26.6
或更高。TSDB 新增依赖包括 VictoriaMetrics 的 easyproto、fastcache、metrics、
metricsql，以及 xxhash、snappy、klauspost/compress 和 valyala 工具库。与 FRP 共同使用的 Prometheus、
WebSocket、Kubernetes、YAML 等依赖按合并后的模块图选取版本。

逐项版本、官方来源及许可证原文见
`monitor/store/licenses/TSDB-SOURCES.md` 和对应 `tsdb-*` 目录。该清单同时覆盖
CGO 关闭时实际使用的存储依赖和完整 FRP 模块图的联动更新；压缩库附带的第三方
版权说明一并保留。发布包须包含这些来源清单与许可文件。

架构参考哪吒的[内嵌 TSDB 方案](https://nezha.wiki/guide/q15.html)，本项目自行实现
有界采样队列、质量过滤、缺口和字段覆盖率查询、错误状态及生命周期适配，没有
复制哪吒的服务端业务代码。SQLite 精确流量账本与 TSDB 浮点历史曲线独立维护。
