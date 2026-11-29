# init

项目的初始化方式。「按 wheels 的 init 初始化（或迁移）某个项目」时，先读这份 README，再照下面的步骤做；其余文件是要放进那个项目的模板。

包括两部分：

- **local/ 目录**：把一个仓库里所有不进 git 的本机文件集中到 `local/`，包括签名材料、API 密钥、准备资料、发布过的安装包和 Claude Code 的项目记忆。
- **会话规则**：`AGENTS.md`，以及只有一行 `@AGENTS.md` 的 `CLAUDE.md`，让 Claude Code 和其他 agent 读同一份规则。

## 做法

- **一个目录装下所有私有文件**：`.gitignore` 写 `/local/`，再加几条兜底规则（`material/`、`*.p12`、`*.key` 等），文件放错位置也提交不进去。
- **local/ 是唯一正本**：脚本、构建配置和 Claude 都直接读写这里。外部工具非要固定位置的（Claude 的记忆目录、`.claude/launch.json`），就在那里放一个指向 `local/` 的符号链接。
- **会话规则不进 git**：`AGENTS.md`、`CLAUDE.md` 放在仓库根目录，被 `.gitignore` 忽略。它们不在 `local/` 里，`git clone` 拿不到，迁移时要单独复制。
- **路径写相对的**：配置里的路径相对配置文件所在目录写，换目录、换机器都不用改。
- **迁移 = 复制仓库 + 复制 local/ + 复制 AGENTS.md、CLAUDE.md + 重建链接**。

## 文件

| 文件 | 放到项目里的位置 | 内容 |
|---|---|---|
| `gitignore.txt` | 合并进 `.gitignore` | `/local/`、`AGENTS.md`、`CLAUDE.md`、签名材料和密钥的兜底规则，以及系统、编辑器、临时文件、环境配置、常见语言的生成物 |
| `local-README.md` | `local/README.md` | local/ 的说明骨架：里面有什么、密钥在哪、怎么迁移。`<...>` 处按项目填写 |
| `AGENTS.template.md` | `AGENTS.md` | 会话规则骨架：工作约定、代码规范、Git 约定（含 `local/` 那条）。`<...>` 处按项目填写 |
| `CLAUDE.template.md` | `CLAUDE.md` | 只有一行 `@AGENTS.md` |

两个规则模板故意不叫 `AGENTS.md`、`CLAUDE.md`：叫了的话，在 wheels 里打开 `init/` 的会话会把模板当成这个目录自己的规则；而且 wheels 的 `.gitignore` 忽略所有 `CLAUDE.md`。

## 初始化一个项目

总的规矩：

- **不覆盖已有文件**。目标已经存在、两边有同名文件、链接指向别处时，停下来告诉用户要合并什么，等用户决定。
- **只写位置，不写值**。口令、密钥内容、完整的令牌不写进任何文件、记忆或提交信息。
- **可以重复做**。已经做好的步骤核对一下就跳过，迁移后再做一遍就是重建。

下面的 `<repo>` 是项目仓库的根目录，即 `git rev-parse --show-toplevel` 的结果。

1. **建目录**：`local/material`、`local/memory`、`local/prep`。
2. **合并 .gitignore**：把 `gitignore.txt` 的规则合并进 `<repo>/.gitignore`。
   - 已有的规则不重复加；项目用不到的语言段（Node.js、Python、Java）删掉，项目自己的生成物目录补上。
   - 合并后用 `git check-ignore --no-index -v local/README.md AGENTS.md CLAUDE.md` 核对三项都被忽略。要加 `--no-index`：不加的话，已被跟踪的文件不会显示为 ignored。
   - `git ls-files local AGENTS.md CLAUDE.md` 有输出，说明它们还被跟踪。要先问用户再 `git rm --cached`，因为下次提交会把它们从仓库里删掉。
3. **local/README.md**：没有就从 `local-README.md` 复制，然后按项目填写 `<...>`，用不到的行删掉，填不出来的问用户。
4. **AGENTS.md 和 CLAUDE.md**：
   - 两个都没有：`AGENTS.template.md` 复制成 `AGENTS.md`，按项目填写 `<...>`；`CLAUDE.template.md` 复制成 `CLAUDE.md`。
   - 只有 `AGENTS.md`：补上 `CLAUDE.md`。
   - 只有 `CLAUDE.md`：规则写在 `CLAUDE.md` 里，不另起一份 `AGENTS.md`。
   - 已有的不改写。里面没提 `local/` 的话，问用户要不要加上这一条：

     > 不进 git 的本机文件统一放在 `local/`（签名材料 `local/material/`、准备资料 `local/prep/`、发布过的包和符号 `local/release-symbols/`，见 `local/README.md`），不要提交。

   - 模板默认是公开仓库、英文提交信息（小写类型开头，如 `fix:`）、不加 `Co-Authored-By`。和项目情况不符的地方问用户。
5. **收紧权限**：`local/material/` 及其子目录 700，里面的文件 600，符号链接不动：

   ```bash
   find local/material -type d -exec chmod 700 {} +
   find local/material -type f -exec chmod 600 {} +
   ```

6. **Claude 记忆链接**：记忆目录是 `~/.claude/projects/<repo 的绝对路径，非字母数字的字符都换成 ->/memory`，比如 `/Users/me/work/app` 对应 `~/.claude/projects/-Users-me-work-app/memory`。
   - 已经是指向 `<repo>/local/memory` 的符号链接：跳过。
   - 是指向别处的符号链接：停下问用户。
   - 是普通目录：两边有同名文件就停下问用户；没有就把里面的东西（包括隐藏文件）挪进 `local/memory/`，删掉空目录。
   - 最后用绝对路径建链接：`ln -s <repo>/local/memory <记忆目录>`（上级目录不存在就先建）。
7. **.claude/launch.json**（Claude Code 的预览服务器配置）：项目里有才处理。
   - 已经是指向 `../local/.claude/launch.json` 的符号链接：跳过；指向别处：停下问用户。
   - 是普通文件：`local/.claude/launch.json` 也存在就停下问用户；否则挪过去，在原位置建相对链接（挪动仓库后仍然有效）：`ln -s ../local/.claude/launch.json .claude/launch.json`。
8. **核对**：
   - `git status --ignored` 里 `local/`、`AGENTS.md`、`CLAUDE.md` 显示为 ignored；
   - `git ls-files local AGENTS.md CLAUDE.md` 没有输出；
   - `ls -l ~/.claude/projects/<改写后的路径>/memory` 是指向 `<repo>/local/memory` 的符号链接；
   - `ls -l local/material` 里文件是 600、目录是 700。
9. **提交**：只提交 `.gitignore`。`local/`、`AGENTS.md`、`CLAUDE.md` 都不提交。
10. **移入私有文件**：找出项目里还散在各处的私有文件，列给用户确认后再挪：
    - 签名和密钥放 `local/material/`
    - 资料放 `local/prep/`
    - 发布包放 `local/release-symbols/`
    - 部署配置放 `local/<name>.env`

    然后把脚本和构建配置改成从 `local/` 读取，签名配置里的路径写成相对配置文件所在目录的形式，并补进 `local/README.md` 的表格。

## 迁移到新机器

1. 复制仓库；复制 `local/`，保留符号链接和权限（`cp -a`、`rsync -a`）；单独复制根目录的 `AGENTS.md`、`CLAUDE.md`。
2. 在新位置重做上面第 1–8 步：做好的会跳过，记忆链接和 `launch.json` 链接按新路径重建。
3. 其余照 `local/README.md` 第五节做。

## 经验

- **迁移后一定要重建记忆链接**。记忆目录按仓库的绝对路径命名，换了机器或目录就是一个新位置。曾有项目换机器后漏了这一步，记忆目录空了 11 天都没人发现，各会话一直是手动去 `local/memory/` 找记忆的。漏了的话 Claude 会在原位置新建一个空的记忆目录，不会报错。
- **路径里有符号链接时要核对**：比如 macOS 的 `/tmp` 实际是 `/private/tmp`。`git rev-parse --show-toplevel` 给的是解析后的真实路径，而 Claude 用的是打开会话时的路径，两者可能对不上，建好后用 `ls` 核对。
- **符号链接要原样复制**：用 `cp -a` 或 `rsync -a`。用 Finder 拖拽可能把链接变成普通文件。
- **用兜底的忽略规则**：`material/`、`*.p12` 这类规则不加 `/` 锚定，私密文件放错了目录也不会被提交。
- **只写位置，不写值**：README、记忆、提交信息里都不写口令、密钥内容和完整的令牌。
- **定期清理**：发布包每个产物留最近两个版本；被替换下来的旧文件，确认没用就删，不要在 `local/` 里越积越多。
