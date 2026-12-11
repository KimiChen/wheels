# Web Standard Kit

按 [shadcn-admin](https://github.com/satnaing/shadcn-admin) 的页面结构与交互整理的网页组件与页面套件，零依赖、零构建：每个功能一个 HTML 页面，共用 `style.css` / `script.js` / `icons.svg` 三个文件，复制即用。

页面有两种外壳：带侧栏的**后台模板**，和顶栏导航、居中版心的**站点页面**（标准组件、数据中台参考、社区论坛参考）。两者用同一套组件和令牌。

配色沿用 shadcn 的中性色，主色是靛蓝：浅色 `#4F46E5`，深色 `#808BF9`。

本套件取代了旧版 web-standard-kit（单页 `default.html` 加 `wsk-` 组件）。站点页面沿用旧版「顶栏切换三个视图」的结构，内容按新写法重做。新旧两版前缀都是 `wsk-`，但类名、令牌和脚本契约不兼容，迁移前先看[与旧版的关系](#与旧版的关系)。

## 快速开始

```bash
python3 -m http.server 8000 --bind 127.0.0.1
```

启动后访问 <http://127.0.0.1:8000/default.html>（标准组件）或 <http://127.0.0.1:8000/manage.html>（后台仪表盘）。

图标是外部雪碧图（`<use href="icons.svg#…">`），Chrome 不允许 `file://` 页面引用外部 SVG，所以请用 http 服务打开，直接双击 HTML 会缺图标。

## 项目结构

| 文件 | 说明 |
| --- | --- |
| `*.html` | 30 个页面，平铺在同一目录，相对链接在每个文件里完全一致 |
| `style.css` | 全部样式，置于单个 `@layer wsk` 低优先级层；顶部 `:root` 集中定义令牌 |
| `script.js` | 零依赖脚本，全部监听器绑在 `document` 上，导出 `wsk.mount()` / `wsk.toast()` / `wsk.setPref()` |
| `icons.svg` | 图标雪碧图（取自 Lucide）与外观设置里的示意图 |

## 页面

| 分组 | 页面 |
| --- | --- |
| 通用 | `manage.html` 仪表盘（概览 / 分析页签）、`tasks.html` 任务、`apps.html` 应用、`chats.html` 聊天、`users.html` 用户 |
| 认证 | `sign-in.html` 登录、`sign-in-2.html` 双栏登录、`sign-up.html` 注册、`forgot-password.html` 忘记密码、`otp.html` 验证码 |
| 错误（带侧栏） | `errors-unauthorized.html`、`errors-forbidden.html`、`errors-not-found.html`、`errors-internal-server-error.html`、`errors-maintenance-error.html` |
| 错误（独立） | `401.html`、`403.html`、`404.html`、`500.html`、`503.html`，不含侧栏，可直接配给 Web 服务器做错误页 |
| 设置 | `settings.html` 个人资料、`settings-account.html` 账户、`settings-appearance.html` 外观、`settings-notifications.html` 通知、`settings-display.html` 显示 |
| 其他 | `help-center.html` 帮助中心（即将推出）；侧栏另有「标准组件」入口，通往站点页面 |
| 站点 | `default.html` 标准组件（操作、表单、导航、反馈与状态、数据表格、社区组件、正文排版 7 节，左侧文档式导航）、`reference.html` 数据中台参考（总览加数据目录、数据治理、交换任务、服务编排、接入规范 5 节，左侧文档式导航）、`forum.html` 社区论坛参考、`forum-post.html` 主题详情 |

演示数据（任务、用户、应用、聊天、数据资产、主题）都写在 HTML 里，增删改只在页面内生效，刷新即还原。

站点页面取自旧版，对应关系：

| 旧版视图 | 新版页面 |
| --- | --- |
| 标准组件视图的 8 节 | `default.html` 的 7 节（「系统状态」并入「反馈与状态」） |
| 数据中台参考视图的 7 节 | `reference.html`；「认证入口」是接入规范里的一小节，直接链到 `sign-in.html` / `sign-up.html` |
| 社区论坛参考、帖子正文两个视图 | `forum.html`、`forum-post.html` |

## 站点外壳

站点页面在 `<body class="wsk-site">` 上换掉后台外壳：没有侧栏，顶栏 `.wsk-site-header` 放品牌、三个视图切换和「后台模板」入口，`<main class="wsk-site-main">` 居中、最宽 80rem，底部 `.wsk-site-footer`。外观与后台一致：白底、卡片细边框，视图切换与后台顶栏的分区导航同款，不另加装饰和令牌。

- 视图切换是普通链接，当前项由脚本按 `data-nav` 标出；一个链接可以对应多个页面，例如 `data-nav="forum forum-post"`。
- 页面标题用 `.wsk-site-hero`，里面的 `.wsk-site-title` 只比后台页头大一级；论坛页沿用通用页头 `.wsk-page-head`，字号与之相同。
- 长页面分节用 `<section class="wsk-section wsk-site-section">`，节与节之间用分隔线隔开；节头 `.wsk-section-intro` 里放 `.wsk-section-heading`（标题加可选的状态徽章）和说明 `.wsk-section-desc`。
- 文档式布局用 `.wsk-docs`（`.wsk-docs-aside` 加 `.wsk-docs-content`）：宽屏是 13rem 吸顶左导航，条目与后台侧栏项同款，窄屏收成横向滚动条；导航放在 `nav.wsk-docs-nav[data-scrollspy]` 里，滚动时自动高亮当前一节，分组小标题用 `.wsk-docs-label`。

## 共享块与批量替换

各页面相同的部分用成对注释标出，块内容在所有文件里**逐字节一致**：

| 块名 | 内容 | 所在页面 |
| --- | --- | --- |
| `head` | viewport、首帧外观脚本、样式与脚本引用 | 全部 |
| `sidebar` | 侧栏：团队切换、导航、账户菜单 | 带侧栏的 16 页 |
| `header` | 顶栏：侧栏开关、仪表盘分区导航、搜索、主题、外观设置、账户菜单 | 带侧栏的 16 页 |
| `overlays` | 命令面板、外观设置抽屉、退出登录确认 | 带侧栏的 16 页 |
| `site-header` | 站点顶栏：品牌、视图切换、后台模板入口、主题 | 站点 4 页 |
| `site-footer` | 站点页脚：版权、备案号占位、项目地址 | 站点 4 页 |
| `settings-nav` | 设置页标题与分区导航 | 设置 5 页 |

```html
<!-- wsk:shared sidebar start -->
…
<!-- wsk:shared sidebar end -->
```

块外的内容属于各页自己：`<title>`、`<body data-page="…">`（当前导航项由脚本按它高亮）和 `<main>`。

改共享块时，先改好其中一个文件，再用下面的命令把它同步到其余页面（`NAME` 为块名，`SRC` 为改好的文件；不含该块的页面不受影响）：

```bash
NAME=sidebar SRC=manage.html perl -0777 -i -pe '
  BEGIN {
    $re = qr/<!-- wsk:shared \Q$ENV{NAME}\E start -->.*?<!-- wsk:shared \Q$ENV{NAME}\E end -->/s;
    open my $f, "<", $ENV{SRC} or die "$ENV{SRC}: $!\n";
    local $/; ($blk) = <$f> =~ /($re)/ or die "$ENV{SRC} 里没有共享块 $ENV{NAME}\n";
  }
  s/$re/$blk/;
' *.html
```

同步后可用 `git diff --stat` 确认改动的文件数符合预期。

## 主题与令牌

令牌沿用 shadcn 的变量名，另加 `--success`、`--warning`、`--info` 三个状态色。每个主题化变量写成一行 `light-dark(浅色值, 深色值)`，样式表里没有深色覆盖块：

```css
--primary: light-dark(oklch(0.511 0.23 277), oklch(0.677 0.162 277)); /* #4F46E5 / #808BF9 */
```

| 组 | 变量 |
| --- | --- |
| 表面 | `--background`、`--foreground`、`--card(-foreground)`、`--popover(-foreground)` |
| 语义 | `--primary(-foreground)`、`--secondary(-foreground)`、`--muted(-foreground)`、`--accent(-foreground)`、`--destructive` |
| 状态 | `--success`、`--warning`、`--info` |
| 边框 | `--border`、`--input`、`--ring` |
| 图表 | `--chart-1` … `--chart-5`（`--chart-1` 即主色） |
| 侧栏 | `--sidebar`、`--sidebar-foreground`、`--sidebar-primary(-foreground)`、`--sidebar-accent(-foreground)`、`--sidebar-border`、`--sidebar-ring` |
| 其他 | `--radius`、`--font-sans`、`--font-mono`、`--shadow-xs` … `--shadow-xl`、`--sidebar-width`、`--sidebar-width-icon`、`--header-height` |

几点约定：

- shadcn 的 `--accent` 是**中性**的悬停底色，不是品牌色；品牌色只有 `--primary`。
- 深色主色 `#808BF9` 与浅色 `#4F46E5` 同色相（oklch 277°）。它配白字对比度不足，所以深色下 `--primary-foreground` 取深色，对比度 6.7:1。
- 主题由 `color-scheme` 决定：没有 `data-theme` 时跟随系统，所以**禁用 JavaScript 时深色仍然生效**。
- 方位一律用逻辑属性（`inline-start` / `inline-end`），从右到左排版不需要另写一套；有方向含义的图标加 `.wsk-flip` 自动镜像。
- 焦点不用主色：`--ring` 取中性灰蓝（与 `--muted-foreground` 同值，对白底 4.8:1），输入类控件（输入框、下拉、文本域、验证码、输入组、聊天输入）聚焦只加深边框、不加光圈，高对比模式下补系统高亮描边；按钮、复选框、开关、分段只在键盘聚焦时显示淡光圈；主色留给主按钮、勾选状态、当前导航和链接。
- 不为站点页面另加令牌：板块、头像的类别色 `.wsk-hue-1` … `4` 取自图表色，文字色由类别色与前景色混出；代码语法色 `.wsk-tok-keyword|string|number|name|comment` 复用主色、状态色与 `--muted-foreground`。
- `.wsk-prose` 放在容器上，里面的标题、列表、引用、表格、行内代码与代码块自动取令牌，适合直接承接 Markdown 渲染结果；代码块（`.wsk-prose pre`、`.wsk-code`）始终从左到右排。

## 外观设置

外观设置抽屉（顶栏齿轮）与外观设置页写到 `<html>` 的属性上，并存进 `localStorage`。`<head>` 里的内联脚本在首帧前恢复这些属性，页面不闪烁；值等于默认时会移除属性和存储。

| 设置 | `<html>` 属性 | 存储键 | 取值（首项为默认） |
| --- | --- | --- | --- |
| 主题 | `data-theme` | `wsk-theme` | 跟随系统（无属性） / `light` / `dark` |
| 侧栏样式 | `data-sidebar-variant` | `wsk-variant` | `inset` / `floating` / `sidebar` |
| 折叠方式 | `data-collapsible` | `wsk-collapsible` | `icon` / `offcanvas` |
| 侧栏状态 | `data-sidebar-state` | `wsk-sidebar` | `expanded` / `collapsed` |
| 方向 | `dir` | `wsk-dir` | `ltr` / `rtl` |
| 字体 | `data-font` | `wsk-font` | 系统字体（无属性） / `inter` / `manrope`，只用本机已安装的字体 |

抽屉里的「布局」是两个属性的组合：默认 = `icon` + `expanded`，紧凑 = `icon` + `collapsed`，全宽 = `offcanvas` + `collapsed`。侧栏开关与 `⌘B` / `Ctrl+B` 只切换侧栏状态。

## 交互与 data-* 契约

能交给浏览器的都交给浏览器：

- **弹层**（下拉菜单、筛选、视图切换）是原生 `popover`，用 `popovertarget` 开关、点外部或按 Esc 关闭，无需脚本；脚本只负责把它摆到触发按钮旁边。同一个弹层可以由多个按钮触发（表格每行的「⋯」共用一个行菜单）。
- **对话框与抽屉**是原生 `<dialog>` + `showModal()`。
- **侧栏折叠组**是原生 `<details>`；移动端侧栏本身也是一个 `popover`，从起始边滑出。
- **表单校验**用原生约束（`required`、`type`、`minlength`、`pattern`），脚本只把错误换成中文提示写进 `.wsk-field-error`。
- **验证码输入**是一个原生输入框，等宽字距加分格背景，零脚本。

| 功能 | 契约 |
| --- | --- |
| 外观 | `input[data-pref="theme\|variant\|layout\|dir"]`、`[data-set-theme]`、`[data-prefs-reset]`、表单初值 `[data-pref-sync]` |
| 侧栏 | `#wsk-sidebar[popover]`、开关 `[data-sidebar-trigger]`、导航项 `[data-nav="<页面标识>"]`（可写多个，空格分隔；站点顶栏同样适用） |
| 对话框 | `[data-dialog-open="<id>"]`（可选 `data-dialog-mode="create\|edit"`、`data-bulk`）、`[data-dialog-close]`；按模式显示 `[data-mode-create]` / `[data-mode-edit]` |
| 删除确认 | `[data-confirm-text]`（`data-one` / `data-many` 模板）、`[data-confirm-delete]`（可选 `data-done`） |
| 命令面板 | `#wsk-command`，`⌘K` / `Ctrl+K` 或 `[data-command-open]` 打开 |
| 表单 | `form[data-form]`（可选 `data-redirect`、`data-success`）、`[data-match="<字段名>"]`、`[data-min-checked]`、`[data-password-toggle]`、`[data-add-field="<列表 id>"]` |
| 页签 | `[role="tablist"]` > `[role="tab"][aria-controls]` + `[role="tabpanel"]` |
| 轻提示 | `[data-toast]`（可选 `data-toast-variant="success\|info\|warning\|danger"`、`data-toast-desc`），或脚本 `wsk.toast(title, { description, variant, data })` |
| 聊天 | `[data-chat-target]` ↔ `[data-chat-pane]`、`[data-chat-back]`、`form[data-chat-form]` |
| 投票 | `[data-vote]` 组里的 `button[data-vote-step="1\|-1"][aria-pressed]` 互斥切换，`[data-vote-count]` 随之增减 |
| 本页目录 | `nav[data-scrollspy]` 里的锚点链接，滚动时给当前一节加 `aria-current="location"` |
| 其他 | `[data-history-back]`、`[data-nav-select]`、`[data-team]`、`[data-toggle-connect]` |

### 集合：筛选、排序、分页、选择

表格和卡片流共用一套机制，不假设 `<table>` 结构：

| 角色 | 写法 |
| --- | --- |
| 作用域 | `[data-collection]`（可选 `data-page-size`、`data-sort-by`、`data-sort-dir`） |
| 行容器 / 行 | `[data-rows]` 或 `<tbody>` / 任意 `[data-row]` 元素，字段写在行的 `data-*` 上 |
| 空态 | `[data-empty]`，放在行容器内时兼作排序插入锚点 |
| 筛选 | `[data-filter-text="<字段>"]`、分面复选框 `[data-facet="<字段>"]`、`[data-filter-select="<字段>"]`（`<select>` 或一组单选，值为空表示全部）、`[data-filter-reset]`、`[data-facet-clear]`、计数 `[data-facet-count]` / `[data-facet-total="<字段>:<值>"]` |
| 排序 | 表头 `[data-sort-key="<字段>"]`（状态写在 `<th aria-sort>`）、`select[data-sort-select]`（值为 `字段:asc\|desc`） |
| 分页 | `select[data-page-size]`、`[data-page-nav="first\|prev\|next\|last"]`、页码 `[data-page-numbers]`（脚本生成，首末页常驻、中间折叠成省略号）、`[data-page-status]` |
| 选择 | `[data-select-all]`、`[data-select-row]`、`[data-selection-status]`、批量栏 `[data-bulk-bar]`、`[data-bulk-count]`、`[data-bulk-clear]`、`[data-bulk-toast]` |
| 列显隐 | `[data-col-toggle="<列>"]` 控制所有 `[data-col="<列>"]` 单元格 |
| 表格密度 | `[data-density]` 里一组单选，选中 `value="compact"` 时表格变紧凑，纯 CSS |
| 行操作 | 行菜单里的 `[data-dialog-open]` 会把触发它的行带进对话框：`edit` 模式按行的 `data-*` 预填表单，删除确认按行替换文案 |

组件状态存在作用域的 `dataset` 上（页码、排序字段与方向），可见可查。排序用 `localeCompare("zh-CN", { numeric: true })`，中文按拼音、数字按数值排序。

页面片段被替换后（htmx、Turbo 等），调用一次即可补做初始渲染，幂等：

```js
document.body.addEventListener("htmx:afterSwap", (event) => wsk.mount(event.target));
```

## 与旧版的关系

旧版最后一版在本仓库提交 `6d41d58`，文件可用 `git show 6d41d58:web-standard-kit/<文件名>` 取回。sing-box-plus-manager、frp-plus、web-site 各自保存了旧版副本，不读本目录，新版怎么改都不影响它们。

旧版页面不能直接换上新版的 `style.css` / `script.js`：前缀相同，但写错的类名不会报错，只会悄悄没有样式。主要差别：

- **令牌**：旧版自定的 128 个令牌（`--canvas`、`--surface`、`--accent` 等）换成 shadcn 体系（`--background`、`--card`、`--primary` 等）。
- **脚本**：入口仍是 `wsk.mount(root)`，但 `data-*` 契约重写了，例如排序由旧版的 `[data-sort]` 改为集合里的 `[data-sort-key]`。主题偏好的存储键由 `web-standard-kit-theme` 改为 `wsk-theme`。
- **同名类不等于同一个组件**：`wsk-alert`、`wsk-badge`、`wsk-field`、`wsk-section`、`wsk-table`、`wsk-page-head` 等两版都有，结构和样式都不同，要逐个核对。

常用组件的对应：

| 旧版 | 新版 |
| --- | --- |
| `wsk-button`，修饰 `wsk-secondary` / `wsk-quiet` / `wsk-danger` | `wsk-btn`，修饰 `wsk-btn-secondary` / `wsk-btn-ghost` / `wsk-btn-destructive` |
| `wsk-icon-button` | `wsk-btn wsk-btn-ghost wsk-btn-icon` |
| `wsk-panel`、`wsk-panel-title` | `wsk-card`、`wsk-card-title` |
| `wsk-metric` | `wsk-stat`，数值用 `wsk-stat-value` |
| `wsk-control` | `wsk-input` |
| `wsk-help` | `wsk-field-desc` |
| `wsk-topbar` | 站点页面用 `wsk-site-header`，后台用 `wsk-header` |
| `wsk-page` | 站点页面用 `wsk-site-main`，后台用 `wsk-main` |
| `wsk-skip-link` | `wsk-skip` |
| `wsk-toast-region` | `wsk-toaster`，或直接调 `wsk.toast()` |
| 徽章状态修饰 `wsk-success` / `wsk-warning` / `wsk-danger` | `wsk-tone-success` / `wsk-tone-warning` / `wsk-tone-danger` |
| 内联雪碧图 `wsk-icon-sprite` | 外部 `icons.svg` |
| 间距工具类 `wsk-mt-*` | 无，用 `wsk-stack` 等布局类自带的间距 |

## 浏览器支持

最低版本：**Chrome / Edge 125、Firefox 125、Safari 18**。主要依赖：

- `light-dark()`、`color-mix()`、`oklch()`、`:has()`、原生 CSS 嵌套、`@layer`
- Popover API（`popover` / `popovertarget`）、`<dialog>` + `showModal()`
- `overflow: clip`、`100dvh`

没有用到 CSS 锚点定位（Firefox 147 才支持）、Invoker Commands（`command` / `commandfor`）和 `<dialog closedby>`（Safari 不支持），这几项由脚本补齐。

## 致谢

- 页面结构与交互参考 [shadcn-admin](https://github.com/satnaing/shadcn-admin)（MIT License，© satnaing），配色令牌参考 [shadcn/ui](https://ui.shadcn.com)（MIT License）。
- 图标取自 [Lucide](https://lucide.dev)（ISC License）。
