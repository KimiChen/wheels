# Web

公开首页采用顶部导航、节点与网络总览、紧凑卡片和可切换横向列表。卡片/表格切换位于
首页工具栏的刷新按钮前，切换后按设计稿展示横向条目。公开页面与侧栏管理工作台
共用取自 web-standard-kit 的控件、主题和图标，业务布局分别由 app.css、node.css、admin.css
负责。桌面卡片按宽度排列。横向列表分为节点信息、四项资源、IN/OUT 实时速率、累计流量、到期与运行时长五栏。采样状态置于左侧节点信息中。
参考列表主题采用约 75px 高的紧凑横条，间隔与圆角均为 8px，不显示 PING/LOSS。
各栏直接与原内容并排，窄屏保持列布局并仅在列表容器内横向滚动。卡片视图按屏幕宽度自动换行。

首页可组合按在线、离线、等待接入、未来 7 天到期、地域和名称筛选，保持服务端节点顺序。
近期到期只读取公开的 billing 数据，已到期和未公开的到期信息
不计入“未来 7 天”。顶部汇总始终基于全部公开节点，筛选不改变汇总范围。
地域主控不提供本地分组。总览根据当前公开节点上的地域标记生成筛选项，选择保存在本次浏览器会话中。失去所选地域时回到全部。

首页通过顶栏搜索入口和 `⌘ / Ctrl K` 对话框提供名称搜索。
三页顶栏内层高度为 48px，随页面正常滚动。管理入口与主题切换共用 36px 图标按钮样式，
通过可访问名称和悬停提示说明用途。工具栏展示地域筛选、卡片/表格和刷新，窄屏按可用宽度换行。
搜索对话框支持方向键、Enter 和 Esc，关闭后焦点返回入口。卡片、表格与搜索结果使用
相同的组合筛选。视图选择可以本地记忆，存储不可用时不影响页面使用。
名称和备注使用管理员配置，不从主机名、IP 等采集字段推断。

卡片显示节点名称、状态、系统摘要、地域、资源使用率、周期流量与双向速率。
卡片资源条为细单色样式，横向列表按设计稿使用 CPU 蓝、内存紫、存储棕、套餐绿的细进度条。
CPU、内存、存储和套餐的缺失值保持未知，有效零仍显示零。横向列表并排显示四项使用率，
附核心数、内存/存储总容量和套餐额度，套餐悬停显示已用/额度，右侧为接收和发送速率。
横向列表的四项资源标题及收发箭头使用同一套线条 SVG 图标。IN 为接收、OUT 为发送，
分别使用绿色和蓝色，以 `B/s × 8 / 1,000,000` 换算为固定两位的 Mbps。数字和单位分开排版。
累计流量读取公开 `metrics.net_rx_total/net_tx_total`，云图标配“↓总 / ↑总”，采用 SI 1000 进制单位 B/KB/MB/GB/TB/PB/EB。
累计量含离线节点最后有效系统采样，重启可能归零，不等同于今日或套餐账本。转换与四舍五入保留 BigInt 精度。
最后一栏展示到期本地日期和系统运行时长，日期悬停保留完整时间、时区及倒计时，七天内或已到期突出显示。
未公开/未设置到期和无效采样显示 —。运行时长不代表监控连续在线时长。
原列表负载、TCP/UDP、进程数、今日/套餐余额/计费/重置明细已移除。保留详情页中的对应信息。
套餐资源仍区分无限、零额度、未知和超额。卡片视图保持原字节速率，不受列表专用格式影响。
两种视图复用同一节点 DOM，切换保持筛选、节点顺序与键盘焦点。旧的表格视图偏好继续生效。
系统摘要采用“系统版本 · 架构”，省略 GNU/Linux、括号内代号和虚拟化类型。详情保留
完整公开系统信息。系统运行时间不代表监控连续在线时长。
网络总览的累计量包含公开节点最后有效的系统计数，重启可能归零。实时速率
仅汇总在线且新鲜的有效样本。字节使用 BigInt，保留大整数精度。

卡片与表格链接到 `/node/{id}`，支持直接访问和刷新。节点详情标题显式展示在线状态，
系统摘要、地域和采样新鲜度分开呈现。首屏显示 CPU、内存、存储和双向网络当前值。
随后展示资源历史和 TCP 探测，底部按系统配置、运行状态、流量与套餐分区。
今日与系统累计流量分别展示。套餐按服务端已用量、额度、类型和日期范围显示，
未公开套餐时隐藏整个套餐区域。费用、续费说明及公开备注仅在服务端返回时展示。

资源历史包含 CPU、内存、存储、网络速率和系统负载，TCP 探测单独切换。
节点页显示公开 SSE 的 2 秒刷新周期。历史范围旁显示 30 秒刷新周期，页面不可见时暂停。
历史关闭、降级、无样本和请求失败有独立状态，不生成虚构图表或将缺样连成零值。
节点不存在、取消公开或被撤销时清空旧详情并停止历史请求。浏览器断流保留且标注最后快照。

三页共用简洁页脚：左侧“© 2026 FRP Plus · Built with FRP Plus.”，右侧
“KimiChen / frp-plus”链接到 `https://github.com/KimiChen/wheels/tree/main/frp-plus`，
在新标签页打开。窄屏分行，链接保持右对齐。页脚不再展示连接状态、快照或资源统计，列表底部说明行也已移除。
首页和节点页首屏静默加载。请求失败或实时连接中断立即显示顶部警告，收到快照后隐藏。SSE 断开或 10 秒没有
快照时退避重连，重连先 GET，迟到响应不能覆盖新连接。列表刷新复用已有 DOM，
不重置搜索输入。离开页面时取消计时器和请求。应用不生成演示节点或随机实时数据。

## HTML 入口与片段

`index.html`、`node.html`、`admin.html` 是页面入口，使用 Go `html/template` 引用以下独立文件：

| 文件（相对 `web/partials/`） | 职责 |
| --- | --- |
| `header.html`、`footer.html` | 三页共用公共栏，按固定页面类型保留各自操作和实时信息 |
| `admin/dashboard.html` | 工作台统计、关注列表与到期日历 |
| `admin/nodes.html` | 节点管理、搜索筛选及目录 |
| `admin/probes.html` | TCP 探测任务 |
| `admin/frp.html` | FRP 注册表、代理详情、历史与事件 |
| `admin/login-panel.html`、`admin/sidebar.html` | 登录面板与管理导航 |
| `admin/create-dialog.html`、`admin/credential-result.html` | 新建节点与一次性凭据展示 |
| `admin/node-panel.html`、`admin/admin-node-row.html` | 节点编辑弹窗与目录行模板 |

`handler.go` 在启动时解析嵌入的模板，组合三页并缓存结果。浏览器首次响应即包含完整 DOM。
不需要前端片段加载器、额外请求或新依赖。
片段使用明确的 `define` 名称，例如 `admin/nodes.html`，通过 `template` 引用。
新增片段时保持现有 ID、表单关联、初始 hidden 状态和事件属性，避免重复 ID。
后台继续使用 `/admin/#nodes` 等页内导航，片段自身不是新路由。

源码构建会递归包含 `partials/`。公开资源仍使用显式白名单，片段路径返回 404，
管理入口仍为 `no-store`。HTML ETag 根据组合后的实际响应计算。
预览需经过 Web Handler，直接用文件或普通静态服务器打开入口无法展开模板。
部署时应将相同构建的 Handler 输出作为 HTML 哈希基准，CSS/JS 继续与源文件比对。

## 套件副本与业务文件

`assets/style.css` 与 `assets/script.js` 是本项目自己维护的副本，取自本仓库提交
`6d41d588b3537b2d2460d73f999d958fd37eb00d` 的 `web-standard-kit/`，只留下这些页面用到的部分：

- `style.css`：保留的规则、关键帧和令牌与套件原文逐字相同，删掉的是本项目没有对应标记的
  组件（论坛、文章排版、代码面板、菜单、表格分页、开关、骨架屏、提示条等）及只被它们引用的
  关键帧和令牌。现有 47 个组件类和 83 个设计令牌，仍在 `@layer wsk` 内，类名保持 `wsk-` 前缀。
- `script.js`：只保留主题切换、对话框关闭（关闭按钮与点击遮罩）和触屏按压反馈，
  监听器仍统一绑定在 `document` 上。套件的视图切换、菜单、表格筛选排序分页、标签页、
  提示条和 `wsk.mount(root)` 没有页面使用，已去掉。

页面要用到尚未收录的套件组件时，从上述提交取回对应规则或脚本，不从工作区最新版本或 CDN
引入：

```sh
git show 6d41d588b3537b2d2460d73f999d958fd37eb00d:web-standard-kit/style.css
git show 6d41d588b3537b2d2460d73f999d958fd37eb00d:web-standard-kit/script.js
```

首页、节点详情、GitHub 登录和管理工作台统一使用套件的顶栏、卡片、徽章、
分段切换、进度条、按钮、表格、表单、提示和原生对话框。动态创建的历史卡片、
探测表单与 FRP 表格也使用相同组件。保留现有字段和操作，页面布局可独立演进。业务样式
`assets/app.css`、`assets/node.css`、`assets/admin.css` 只补充布局、图表及监控状态，
不重新定义全局主题或基础控件外观。
业务代码使用 `src/` 下的原生 ES Modules。主题使用 `web-standard-kit-theme`
存储键，按 system → light → dark 循环。首帧恢复由 `assets/theme.js` 完成。
页面包含跳转链接、焦点环、具名 progress 和图表文字说明。实时文本使用 `textContent`。

## 实时接口与精度

页面先请求 `GET /api/public/v1/nodes`，再通过 `/events/public` 的 `EventSource`
消费 `event: snapshot`。JSON 与 SSE 使用同一服务端裁剪结构：

```text
{generated_at, nodes: [{
  id, name, groups?: [{id, name}], public_note, session, freshness, last_seen, metrics_at,
  interval_seconds, accounting_state,
  hardware: null | {os, arch, virt, cpu_name, cpu_cores, agent_version},
  metrics: null | {cpu, load, mem_total, mem_used, swap_total, swap_used,
    disk_total, disk_used, net_rx, net_tx, net_rx_total, net_tx_total,
    uptime, tcp, udp, procs},
  frp: {control_state, proxy_total, proxy_running},
  traffic_today: {day, timezone, rx_bytes, tx_bytes, partial},
  traffic_plan?: {quota_bytes, mode, reset_mode, reset_day, reset_timezone,
    period_start_at_ms, period_end_at_ms, rx_bytes, tx_bytes, used_bytes, partial},
  billing?: {price_minor, currency, billing_cycle, expires_at_ms, renewal_note}
}]}
```

页面与主控按同一构建发布，浏览器直接使用服务端给出的结构，不重复校验字段形状，
管理页的各个接口同样如此。请求失败或响应无法解析为 JSON 时按失败处理：
公开页退避重连，管理页提示并保留上次成功的结果。

`id` 是 SQLite 自增正整数，以十进制字符串传输，范围不超过有符号 64 位整数。
节点路由拒绝 0、前导零、负数、溢出值和额外路径片段。
`name` 是管理员保存的名称。仅 Overview 补充含一个地域的 `groups`。
`accounting_state` 由服务端随快照下发（`ready` / `degraded`），当前页面不直接读取：
记账降级时服务端已把 `traffic_today` 与 `traffic_plan` 的 `partial` 置真。
管理页仍可查看完整性提示，公开首页和节点详情不显示「统计不完整」。保留该字段供诊断使用。
硬件与其他实时指标使用 `{value, quality}`：CPU、load 和逻辑核心数为
number，硬件文本为 string，uint64 指标为十进制 string。容量和流量单位为 bytes，
网速为 bytes/s，运行时间为秒。浏览器使用 `BigInt` 处理字节值，避免超过 `2^53`
后的精度损失。累计量允许超过单个系统 uint64 计数器的范围。

首页（卡片和表格）与节点详情不展示 FRP 连接、代理数量或隧道流量。
公开接口保留 `frp` 字段，供现有 API 客户端使用。
无效质量或缺失指标显示 `—`，有效 0 仍显示 0。管理页未报告 FRP 或控制状态未知时，
不显示虚假的 `0 / 0` 隧道数。监控会话、数据新鲜度、FRP 控制连接各自独立。

管理页主机只显示客户端自报的控制状态、代理总数和运行数。服务器实时注册表和代理流量独立于节点，按 FRP 连接查看。

## 四种流量与当前套餐

| 统计项目 | 数据来源 | 时间边界 |
|---|---|---|
| 系统累计 | 最新有效 Metrics 的网卡 RX/TX 累计值 | 可随主机重启、接口变化归零 |
| 今日流量 | SQLite 保存的有效系统计数器增量，随实时快照下发 | 主控机器系统时区当天零点至次日零点 |
| 套餐用量 | SQLite 当前周期 RX/TX 与管理员校准差额 | 套餐重置方式、日期和时区 |
| FRP 隧道流量（仅管理页展示） | 本进程 frps 实际代理观测 | 按当前登记实例累计 |

今日和套餐数据直接读取实时快照，不依赖历史接口或 TSDB。
`partial` 表示统计不完整，例如中途接入、计数器重置、观察缺口或记账降级。
初始累计为 0 不代表接入前用量已知。系统累计、今日、套餐和 FRP 流量不会相加。
FRP 接收方向为公网访客 → frpc，发送为 frpc → 公网访客，协议覆盖范围分别标注。
公开接口不包含代理名、私有目标或 FRP 原始身份。管理页不可观测的值显示未知。

套餐类型支持 `max`、`total`、`rx`、`tx`：分别对整个周期累计收发取较大值、相加、
仅接收或仅发送，再加校准差额。公开页使用服务端 `used_bytes`，不自行推断账本。
未设置额度（`quota_bytes: null`）表示无限流量，显示 `∞`，有效已用量对应使用率为
0%。未公开套餐或数据缺失显示 `—`，不当作无限流量。零额度是实际 0，百分比留空。
非零额度允许显示超过 100% 和超出量，进度条最多填满 100%。

套餐默认无限流量、每月 1 日按套餐时区重置。支持每月固定日期和手动重置。
月内没有指定日期时取月末。
修改套餐立即生效，切换计费类型保留当前显示已用量并继续累计。
今日统计、当前套餐与基线合并在节点行中，不提供历史每日或历史套餐账本。
费用、到期和续费说明由管理员维护，不自动扣款或延期。

业务时间戳为 UTC 毫秒。快照、到期和周期时间在浏览器按本地时区显示。
今日统计的日期和时区直接采用主控返回值，套餐重置时区独立显示。

## 可选指标历史与 TCP 探测

指标历史使用服务进程内嵌的 VictoriaMetrics TSDB，不需要额外进程。原生 FRP 配置的
`monitor.historyDataPath` 默认为空，表示关闭。配置非空目录即启用，没有独立开关。
只有存在且当前可见的独立节点详情页请求
`GET /api/public/v1/nodes/{id}/history?window=1h`，之后每 30 秒刷新，单次请求
10 秒超时。支持 1 小时、6 小时、24 小时和 7 天范围。首页不轮询历史。
离开页面、进入后台或节点消失时取消请求。切换范围拒绝旧响应。
刷新失败保留上次成功结果，并标注范围、更新时间和失败提示。
实时连接与历史请求分别维护状态。

```text
{node_id, generated_at, window, step_seconds,
 storage: {state: ready|disabled|degraded, dropped},
 probes_state: disabled|waiting|ready|degraded,
 points: [{at, samples, cpu, mem_used, mem_total, disk_used, disk_total,
   net_rx, net_tx, load}],
 probes: [{id, name, interval_seconds, latest_at, latency_ms,
   samples, failures, failure_rate,
   points: [{at, latency_ms, samples, failures}]}]}
```

关闭历史时保留资源卡片的实时值并提示暂无曲线，今日与套餐仍独立累计。后端降级时标注记录可能
不完整。后端正常但没有样本时显示空状态。TSDB 不能恢复人工校准后的套餐用量。

CPU、内存、存储、负载和收发速率使用 SVG 折线。图表只读取相应指标的有效采样，
显式 null、无样本时段和时间断层均留出缺口，真实 0 保留。单点仍可见。
图表提供纵轴刻度和时间边界，最近有效历史值及样本摘要通过 SVG title/desc 支持
辅助技术，与卡片标题的实时值区分。绘图只将归一化后的有界比例转换为 number，
字节格式化保持整数精度。

公开探测只包含任务 ID 和公开名称，不含目标地址。TCP 建连失败率是所选范围的
失败次数占比，不是 IP 丢包率。`latency_ms: -1` 表示建连失败，null 表示未知。
耗时曲线只统计成功建连。未配置、等待节点启用、可执行和配置降级分别提示。


## 管理工作台

四个导航入口使用页内路由。`admin.mjs` 管理会话、视图、节点编辑、凭据和探测。`admin-frp.mjs` 绘制服务端指标和注册表，`admin-tunnels.mjs` 把趋势和事件放在对应详情下。

| 路由 | 内容 |
|---|---|
| `#dashboard` | 当前 frps 的速率、累计和连接、在线 frpc 数以及 60 秒趋势，随后为主机状态、到期日历与提醒 |
| `#frp` | 实际客户端、收发量和速率、在线时长、连接数、登记入口和事件。两级子路径使用客户端键和原生实例 UUID |
| `#nodes` | 接入说明、新建、IP 与资料、费用和套餐、公开策略、凭据管理 |
| `#probes` | 独立 TCP 探测任务管理，修改后按版本保存完整文档 |

FRP 页对实时 SSE 和 REST 样本按时间去重。主控和客户端趋势分别请求 `frp/history`。单条代理用 `native_instance_id` 定位对应代次，再按数据库实例 ID 请求历史。计数未知、部分覆盖和有效 0 区别显示。没有可用速率时保留连接历史。趋势和事件每 30 秒刷新，保留所选实例和时段。页面隐藏、翻看更早记录或展开采样表时暂停对应刷新。路由切换、会话失效或退出使迟到响应失效。

节点资料与套餐按 `config_revision` 保存。发生冲突需重新读取。校准及周期重置放在高级设置。创建和轮换时令牌只显示一次，关闭后从 DOM 清除。撤销节点前提示同时删除资料、账本和相关探测。

管理登录通过 GitHub。数字 ID 允许列表由地域主控验证，用户名只显示。管理员请求使用同源 Cookie，写入带 CSRF。网页不保存转发配置，不提供 Plus 规则写入口。公开 JSON/SSE 经服务端裁剪，Overview 只读取公开数据。详见[主控 API](../monitor/README.md#github-管理登录与-api)。

## 验证

```sh
node --test web/tests/*.test.mjs
python3 scripts/frp.py test
```

真实桌面与移动端交互见[浏览器验收](../tests/README.md#实际浏览器)。公开页面与管理页面均采用内嵌静态资源。修改模板、ES Modules 或样式后需重新构建对应程序。
