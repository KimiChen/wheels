# SQLite 与其他依赖许可来源

随发布包附带本目录完整内容。许可文件来自 Go module 校验和锁定的源包。SQLite 向量扩展未启用，仍附其许可。libc 的第三方许可集合必须一并保留。

## SQLite

| 模块 | 版本 | 文件 |
|---|---|---|
| [modernc.org/sqlite](https://pkg.go.dev/modernc.org/sqlite@v1.59.0) | `v1.59.0` | `modernc-sqlite/LICENSE`, `modernc-sqlite/LICENSE-SQLITE`, `modernc-sqlite/LICENSE-SQLITE_VEC`, `modernc-sqlite/AUTHORS` |
| [modernc.org/libc](https://pkg.go.dev/modernc.org/libc@v1.75.7) | `v1.75.7` | `modernc-libc/LICENSE`, `modernc-libc/LICENSE-3RD-PARTY.md`, `modernc-libc/AUTHORS` |
| [modernc.org/mathutil](https://pkg.go.dev/modernc.org/mathutil@v1.7.1) | `v1.7.1` | `modernc-mathutil/LICENSE`, `modernc-mathutil/AUTHORS` |
| [modernc.org/memory](https://pkg.go.dev/modernc.org/memory@v1.12.1) | `v1.12.1` | `modernc-memory/LICENSE`, `modernc-memory/AUTHORS` |
| [github.com/dustin/go-humanize](https://pkg.go.dev/github.com/dustin/go-humanize@v1.0.1) | `v1.0.1` | `dustin-go-humanize/LICENSE` |
| [github.com/mattn/go-isatty](https://pkg.go.dev/github.com/mattn/go-isatty@v0.0.24) | `v0.0.24` | `mattn-go-isatty/LICENSE` |
| [github.com/ncruces/go-strftime](https://pkg.go.dev/github.com/ncruces/go-strftime@v1.0.0) | `v1.0.0` | `ncruces-go-strftime/LICENSE` |
| [github.com/remyoudompheng/bigfft](https://pkg.go.dev/github.com/remyoudompheng/bigfft@v0.0.0-20230129092748-24d4a6f8daec) | `v0.0.0-20230129092748-24d4a6f8daec` | `remyoudompheng-bigfft/LICENSE` |
| [github.com/google/pprof](https://pkg.go.dev/github.com/google/pprof@v0.0.0-20260802141513-ef3492d7dac3) | `v0.0.0-20260802141513-ef3492d7dac3` | `google-pprof/LICENSE` |
| [golang.org/x/net](https://pkg.go.dev/golang.org/x/net@v0.65.0) | `v0.65.0` | `golang-net/LICENSE`, `golang-net/PATENTS` |
| [golang.org/x/tools](https://pkg.go.dev/golang.org/x/tools@v0.53.0) | `v0.53.0` | `golang-tools/LICENSE`, `golang-tools/PATENTS` |

sqlite 标签提交：`c96a4e6cb22254bf70026502a781a54a053c2cf0`。
go.mod 保持 sqlite 所要求的 `modernc.org/libc v1.75.7`。其他联动版本见 [TSDB-SOURCES.md](TSDB-SOURCES.md)。

## 配置与连接复用

| 模块 | 版本 | 文件 |
|---|---|---|
| [go.yaml.in/yaml/v3](https://pkg.go.dev/go.yaml.in/yaml/v3@v3.0.5) | `v3.0.5` | `go.yaml.in-yaml-v3/LICENSE`, `go.yaml.in-yaml-v3/NOTICE` |
| [github.com/fatedier/yamux](https://pkg.go.dev/github.com/fatedier/yamux@v0.3.1) | `v0.3.1` | `fatedier-yamux/LICENSE` |

## Shadowsocks 插件

`agent/shadowsocks/` 的报文格式和校验规则参考 shadowsocks-rust，用 Go 重新编写，保守按移植附上它的 MIT 许可。

| 来源 | 版本 | 文件 |
|---|---|---|
| [lukechampine.com/blake3](https://pkg.go.dev/lukechampine.com/blake3@v1.5.3) | `v1.5.3` | `lukechampine-blake3/LICENSE` |
| [shadowsocks-rust](https://github.com/shadowsocks/shadowsocks-rust/tree/v1.25.0) | `v1.25.0` | `shadowsocks-rust/LICENSE` |
