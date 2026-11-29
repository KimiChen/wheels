# 项目说明

<一两句话：项目做什么、和哪些仓库放在一起。构建说明见 `README.md`。>

## 工作约定

- 用中文和用户交流。
- AGENTS.md 使用中文
- README 系列文档使用中文

## 代码规范

- 合理的添加代码注释
- 代码注释、文档等使用英文

## Git 约定

- 这是公开仓库：不要提交签名材料（`.p12`、`.cer`、`.p7b`、`material/`）、API Key、账号凭据或本机绝对路径。
- 不进 git 的本机文件统一放在 `local/`（签名材料 `local/material/`、准备资料 `local/prep/`、发布过的包和符号 `local/release-symbols/`，见 `local/README.md`），不要提交。
- 所有 commit 里不要添加 `Co-Authored-By`，子会话和其他 worktree 分支也一样。
- 用户已要求：以后每次改动后，按改动范围先以 `git pull --rebase` 同步，再 `git add` 和 `git commit`；
- 是否 push 用户会自己决定，不用询问用户；
- 提交只包含本轮相关文件，不要把无关生成物混进去。
- 生成物和依赖目录应保持 ignored，写入.gitignore
- 提交信息用英文，以小写类型开头：`feat:`、`fix:`、`docs:`、`refactor:`、`test:`、`perf:`、`style:`，例如 `fix: keep the reply box open after a failed post`。
