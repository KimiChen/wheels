# claude-cleanup

Claude Code / Claude Desktop 本机状态清理与上下文用量分析工具。基于 [suyuan2022/suyuan-skill 的 claude-cleanup](https://github.com/suyuan2022/suyuan-skill/tree/58533ecc52d67f739b8298f8f1e06d774b401820/claude-cleanup) 建立，保留原有 Python CLI、Skill、参考说明和测试。

## 功能与运行环境

- 本机清理：macOS；审计缓存、日志、桌面端数据和进程，交互选择操作，备份后将选定文件移入废纸篓。
- 上下文分析：macOS、Windows；统计工具、MCP、Skill 用量，列出实际配置路径；可调用 Claude CLI 测量开局上下文。
- 依赖：Python 3.10+，仅使用标准库，无需安装 Python 包。`--measure`、`--probe` 额外需要已安装且完成登录或接口配置的 `claude` CLI。

## 快速开始

以下命令在本子项目根目录执行。Windows 可用 `py -3` 替代 `python3`。

```bash
# 首次配置；已有 .env 时保留现有内容
cp -n .env.example .env

python3 scripts/claude_cleanup.py --help

# 只读本机审计（macOS）
python3 scripts/claude_cleanup.py --audit

# 只读本地日志统计，不启动 Claude、不请求模型
python3 scripts/claude_cleanup.py --context

# 临时覆盖统计天数
python3 scripts/claude_cleanup.py --context --days 30
```

项目默认配置放在本目录的 `.env`，按脚本位置查找，不依赖当前工作目录。

| 配置 | 默认值 | 作用 |
| --- | --- | --- |
| `CLAUDE_CLEANUP_DAYS` | `60` | `--context` 统计最近多少天，必须为正整数 |

优先级：命令行 `--days` > 同名进程环境变量 > 本项目 `.env` > 内置默认值。`.env` 只读取支持的配置键，不执行 shell 命令、不展开变量；不在其中配置自动清理、自动确认或凭据。真实 `.env`、报告、备份和缓存均不提交，只提交无秘密的 `.env.example`。

## 命令与副作用

| 命令 | 行为 |
| --- | --- |
| `--audit` | 只读显示清理候选数量、进程和时区摘要，仅 macOS |
| `--context [--days N]` | 只读统计本地会话日志和配置 |
| `--measure` | 启动 Claude CLI，使用临时设置测量基线和候选项；可与 `--context` 合用 |
| `--backup-settings` | 在 `settings.json` 旁写一份带时间戳的备份 |
| `--check-settings` | 检查设置 JSON 及 `env` 结构 |
| `--probe` | 实际发送一句模型请求验证接口，可能产生费用 |
| 不带操作参数 | 进入 macOS 交互清理，需要真实终端和最终输入 `CONFIRM` |

`--measure` 不修改持久设置，但会启动当前环境中的 Claude 和已配置的 MCP；CLI 自身可能访问网络、写入缓存和本地状态。只需离线检查时使用 `--context`。上下文设置的选择和修改流程见 [Skill 入口](SKILL.md) 与 [上下文瘦身说明](references/context-slim.md)。脚本本身不会自动替你应用这些设置。

`--audit` 不能与其他操作混用；报告参数 `--context`、`--measure` 可组合，设置辅助参数 `--backup-settings`、`--check-settings`、`--probe` 可组合，但两组不能互相混用。冲突参数会在读取用户状态前被拒绝。

需要实际清理时，在普通终端运行：

```bash
python3 scripts/claude_cleanup.py
```

脚本先显示审计和选项，最后列出执行清单。确认前不写盘；取消返回 `1`，成功返回 `0`，配置、校验或执行失败返回 `2`。无参数是交互清理入口，自动化调用应显式指定所需操作；不提供跳过确认的开关。

## 数据保护与恢复

- 首个写操作备份 `~/.claude` 和现存的 `~/.claude.json` 到 `~/ClaudeBackups/claude-cleanup-<时间戳>/`，逐文件比较 SHA-256、相对路径及符号链接目标，备份目录中的 `manifest.json` 记录校验信息。校验失败保留 `.partial` 副本并停止清理。
- 清理项移到 `~/.Trash/claude-cleanup-<时间戳>/`，不清空废纸篓。桌面端数据包含 Code 会话列表、临时工作区和 Cowork 数据，选择重置前应查看终端清单。
- 会话、历史、Skills、Hooks、插件、项目和设置在保护范围内。身份轮换会单独改写身份文件及其内部备份；钥匙串删除、应用移除、时区修改均需单独选择。
- 从 Claude Code 启动时只允许清理模式的 `--audit`；实际清理请在普通终端或 Codex 中进行。上下文分析可在 Claude Code 中运行。
- 中途失败可能已完成部分步骤，应按终端报告检查备份和废纸篓。退出 Claude 后可从备份目录复制需要恢复的文件；废纸篓项带序号前缀，按原执行清单移回原位置。钥匙串退出登录需重新登录，时区需单独恢复。

清理模式固定处理默认的 `~/.claude` 与 `~/.claude.json`。上游的 `CLAUDE_CONFIG_DIR`、`CLAUDE_USER_DATA_DIR` 仅由上下文分析及设置辅助功能使用；自定义配置目录不要当作清理目标。参考文档中的具体 Claude 功能与开关来自上游版本，使用时以已安装 CLI 的实际报告为准。

## 测试

```bash
python3 -m unittest discover -s tests -v
```

单元测试使用临时目录及模拟的进程、模型调用，覆盖数据保护、取消与拒绝执行、身份同步、用量统计、测量输出以及项目配置，不需要真实账号或模型请求。`tests/sim/` 保留上游的假网关、假 MCP 和环境生成器，供进一步集成测试使用；`make_home.py` 会写入指定目录，只能使用专门的临时测试目录。

## 来源与本地适配

- 上游仓库：[suyuan2022/suyuan-skill](https://github.com/suyuan2022/suyuan-skill)。
- 导入提交：[`58533ecc52d67f739b8298f8f1e06d774b401820`](https://github.com/suyuan2022/suyuan-skill/commit/58533ecc52d67f739b8298f8f1e06d774b401820)。
- 保留 MIT 许可证及原作者署名，见 [LICENSE](LICENSE)。
- 本地适配：子项目 README、`.env` 统计天数配置、参数冲突校验、逐文件备份校验、不覆盖的设置备份、相关测试和生成物忽略规则。后续更新应对比固定提交，保留这些改动。

这是仓库内的独立子项目，`SKILL.md` 可作为 Agent 的入口；创建项目不会自动安装 Skill 或修改用户的 Claude 配置。
