# 上游补丁

按 [series](series) 顺序向 [upstream.lock](../upstream.lock) 固定的 FRP 提交应用以下补丁。`scripts/frp.py prepare` 每次从原始源码重新组装。不要在打过补丁的工作树上重复应用。

| 补丁 | 职责 |
|---|---|
| `0001-monitor-lifecycle.patch` | 两端配置段和生命周期、客户端只读状态、保留原生 reload 与禁用条目的统计 |
| `0002-storage-dependencies.patch` | SQLite 与内嵌 VictoriaMetrics 对应的 Go 模块和校验文件 |
| `0003-persistence-shutdown.patch` | 监控启用时处理退出信号，关闭当前流量和可选时序存储 |
| `0004-frps-observation.patch` | 从 frps 实际注册表与代理生命周期取样，记录连接、流量、入口和事件，附协议覆盖测试 |
| `0005-server-backup-context.patch` | 主控离线 `server-maintenance` 命令，对显式授权的依赖做捕获和路径转换 |

上游 frpc 负责 Proxy / Visitor 的解析、文件、includes、Store、Dashboard 与运行时更新。Plus 无下发配置通道、写入拦截、远程编译、Agent 托管操作或审计插件。服务端采样使用有界窗口和独立监控协程。未开启监控时无需创建监控数据库。

在 v0.72.1 上，客户端在原生 reload 锁内检查监控配置变动，文件重载和运行时更新走同一检查。退出沿用上游监听器的取消机制。保留上游 `github.com/fatedier/yamux`、登录前连接限制和独立 `metricsServer`。备份扩展使用与上游一致的 `go.yaml.in/yaml/v3`。

升级上游需同步更新锁文件和补丁，运行 [构建与互通测试](../tests/README.md)，核对原版两端、旧版 Plus、控制传输、TLS、OIDC、热加载、计数口径和恢复流程。
