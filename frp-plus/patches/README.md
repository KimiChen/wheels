# 上游补丁

按 [series](series) 顺序向 [upstream.lock](../upstream.lock) 固定的 FRP 提交应用以下补丁。`scripts/frp.py prepare` 每次从原始源码重新组装。不要在打过补丁的工作树上重复应用。

| 补丁 | 职责 |
|---|---|
| `0001-monitor-lifecycle.patch` | 两端的 `--plus-config` 参数和监控生命周期，把 frps 的登录 token 交给主控供节点注册。原生配置格式和 reload 不变 |
| `0002-storage-dependencies.patch` | SQLite 与内嵌 VictoriaMetrics 对应的 Go 模块和校验文件 |
| `0003-persistence-shutdown.patch` | 监控启用时处理退出信号，等已接收的样本写完再退出，关闭当前流量和可选时序存储 |
| `0004-frps-observation.patch` | 从 frps 实际注册表取样，按每次代理登记累计连接和流量，附带入口和客户端上下线，含协议覆盖测试 |

上游 frpc 负责 Proxy / Visitor 的解析、文件、includes、Store、Dashboard 与运行时更新。Plus 无下发配置通道、写入拦截、远程编译、Agent 托管操作或审计插件。服务端采样使用有界窗口和独立监控协程。未开启监控时无需创建监控数据库。

专用配置只在启动时读取一次，不经过原生配置结构，因此原生 reload 不需要改动。退出沿用上游监听器的取消机制。保留上游 `github.com/fatedier/yamux`、登录前连接限制和独立 `metricsServer`。

升级上游需同步更新锁文件和补丁，运行 [构建与互通测试](../tests/README.md)，核对原版两端、控制传输、TLS、OIDC、热加载、计数口径和恢复流程。
