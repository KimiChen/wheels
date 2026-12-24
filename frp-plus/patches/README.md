# 上游补丁

按 [series](series) 顺序向 [upstream.lock](../upstream.lock) 固定的 FRP 提交应用以下补丁。`scripts/frp.py prepare` 每次从原始源码重新组装。不要在打过补丁的工作树上重复应用。

| 补丁 | 职责 |
|---|---|
| `0001-agent-lifecycle.patch` | frpc 的 `--plus-config` 参数和监控生命周期，把登录会话和隧道列表交给监控读取，启动专用配置里的端口转发。原生配置格式和 reload 不变 |
| `0002-storage-dependencies.patch` | 汇总机程序用到的 SQLite 与内嵌 VictoriaMetrics 的 Go 模块和校验文件 |
| `0003-tunnel-counters.patch` | 在 frpc 的 TCP 类、UDP 和 SUDP 转发处调用计数，共十几行，不改变转发本身 |
| `0004-shadowsocks-plugin.patch` | 登记 `shadowsocks` 插件的配置项和校验，让 UDP 隧道也能交给它处理，加入 blake3 模块。UDP 隧道写了别的插件时照旧忽略。插件本身在 `agent/shadowsocks/` |

frps 不打补丁，主控使用官方程序。上游 frpc 负责 Proxy / Visitor 的解析、文件、includes、Store、Dashboard 与运行时更新。没有下发配置通道、写入拦截、远程编译或托管操作。未指定 `--plus-config` 时不启动监控，也不计数。

专用配置只在启动时读取一次，不经过原生配置结构，因此原生 reload 不需要改动。退出沿用上游的取消机制，最多多等 2 秒让监控断开。

原版的两处限制没有在补丁里改，否则要重写它的关闭流程或两端的数据拷贝：

- **UDP 隧道关闭时的数据竞争：** 原版 frpc 和 frps 关闭 UDP 代理时直接关掉发送通道，这时还在发送的协程靠捕获异常结束（`client/proxy/udp.go`、`pkg/proto/udp/udp.go`、`server/proxy/udp.go`）。`shadowsocks` 插件用的是同一个通道，做法相同。竞态检测偶尔报出来，实际结果是这次发送失败、会话结束。适合在上游修，修好后升级即可。
- **TCP 半关闭：** 一个方向结束时，原版把两个方向一起关闭（golib 的 `io.Join`）。路径上只要有原版 frps，在转发和插件里单独支持半关闭就没有作用，所以两者沿用同样的做法。

升级上游需同步更新锁文件和补丁，运行 [构建与互通测试](../tests/README.md)，核对原版 frps、控制传输、TLS、OIDC、热加载和各类隧道的计数。两端版本不必同时升级，原生协议的跨版本兼容由上游保证。
