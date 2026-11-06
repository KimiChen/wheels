// proxy-manager 控制台 · 真实数据层
//
// 与 app.js 的分工：app.js 管导航、主题与**原型模式**；本文件只在**真实模式**下工作。
// 模式靠一次 `GET /api/v1/me` 探测——它成功就说明页面是被主控服务出来的，
// 而不是从仓库里直接打开的静态原型。
//
// 三条纪律，都是 C3 在前端的延伸：
//
// 1. **字节一律以十进制字符串到达，用 BigInt 解析。** 全文件不出现任何把字节
//    转成浮点的调用——u64 的高位会被静默削掉，而削掉之后的数字看起来完全正常。
//    这条由 tests/m4/assets.rs 机械断言，不靠人眼。
// 2. **晚到的旧响应不得覆盖新选择。** 筛选器变化会并发发请求，
//    所以每个渲染目标带一个请求序号，序号旧的直接丢弃。
// 3. **片段替换后调用 `wsk.mount(root)`**，否则新节点是死控件。

// 全文件包在 IIFE 里，**顶层一个全局都不留**，唯一的出口是最后那句 `window.pm`。
// 不这样做的话：三个脚本（kit、app.js、本文件）共用同一个全局词法作用域，
// 同名的 `const` 直接抛 SyntaxError，而同名的 `function` 更糟——
// 它不报错，只是后加载的那个把全局绑定悄悄换掉，
// 于是 kit 内部调自己的 `renderCollection` 时拿到的是本文件的同名函数。
// 这是本轮真的踩到的：分页和集合渲染因此坏掉，页面上没有任何报错。

(function () {
  "use strict";

  const API_BASE = "/api/v1";

  // ---- 字节格式化：全程 BigInt ----

  // 顶到 EiB：u64 字节的上界约 16 EiB，止步 PiB 的话上界会显示成
  // 「16,383.99 PiB」——不算错，但没人这么读数。
  const UNITS = [
    ["EiB", 1152921504606846976n],
    ["PiB", 1125899906842624n],
    ["TiB", 1099511627776n],
    ["GiB", 1073741824n],
    ["MiB", 1048576n],
    ["KiB", 1024n],
  ];

  // 千分位分组。纯字符串操作——**不经 Number**，所以 u64 上界也不会失真。
  function groupDigits(text) {
    return String(text).replace(/\B(?=(\d{3})+(?!\d))/g, ",");
  }

  // 人读的量级。除法在 BigInt 里做，小数位用取模拼字符串。
  function formatBytes(decimalText) {
    let value;
    try {
      value = BigInt(decimalText);
    } catch {
      return "—";
    }
    for (const [unit, size] of UNITS) {
      if (value >= size) {
        const whole = value / size;
        const fraction = ((value * 100n) / size) % 100n;
        return `${groupDigits(whole)}.${String(fraction).padStart(2, "0")} ${unit}`;
      }
    }
    return `${groupDigits(value)} B`;
  }

  // 精确字节数，给「大字下面那行小字」用。§4.11 要求指标卡大字放量级，
  // 而精确值仍然要能看到——否则对账时没法用。
  function exactBytes(decimalText) {
    try {
      return `${groupDigits(BigInt(decimalText))} 字节`;
    } catch {
      return "—";
    }
  }

  // ---- 取数 ----

  async function getJson(path) {
    const response = await fetch(`${API_BASE}${path}`, {
      credentials: "same-origin",
      headers: { accept: "application/json" },
    });
    const body = await response.json().catch(() => null);
    if (!response.ok) {
      const error = new Error(body?.error?.message ?? `HTTP ${response.status}`);
      error.code = body?.error?.code ?? "unknown";
      error.status = response.status;
      throw error;
    }
    return body;
  }

  // 写请求。**CSRF 在这里统一带上**，不在各个调用点手写——
  // 漏一处就是一个安静的漏洞，而漏了也不会有任何症状，直到有人利用它。
  async function sendJson(method, path, body) {
    const csrf = readCookie("__Host-pm_csrf");
    if (!csrf) {
      const error = new Error("会话已失效，请重新登录");
      error.code = "csrf_invalid";
      throw error;
    }
    const init = {
      method,
      credentials: "same-origin",
      headers: { accept: "application/json", "x-csrf-token": csrf },
    };
    if (body !== undefined) {
      init.headers["content-type"] = "application/json";
      init.body = JSON.stringify(body);
    }
    const response = await fetch(`${API_BASE}${path}`, init);
    const payload = await response.json().catch(() => null);
    if (!response.ok) {
      // **服务端的话原样用。** 它区分了「格式错」「重名」「不是你的」，
      // 前端再编一句「操作失败」就把这些区分全抹掉了。
      const error = new Error(payload?.error?.message ?? `HTTP ${response.status}`);
      error.code = payload?.error?.code ?? "unknown";
      error.status = response.status;
      throw error;
    }
    return payload;
  }

  // 按点号路径取值。取不到返回 undefined，调用方决定显示什么。
  function pick(source, path) {
    return path.split(".").reduce((value, key) => (value == null ? value : value[key]), source);
  }

  // ---- 声明式绑定 ----
  //
  // 页面上用三个属性描述「这一格显示什么」，脚本里不维护第二份字段表——
  // 两份表一定会漂移，这是本项目自己的纪律。
  //
  //   data-pm="a.b"        → 文本
  //   data-pm-bytes="a.b"  → 量级（大字）
  //   data-pm-exact="a.b"  → 精确字节数（小字）

  // 表单控件要写 `.value`，其余写 `textContent`。少了这一支，
  // 绑到 `<input>` 上的值会变成一段看不见的文本节点——页面上什么都没变，
  // 而且不报错，是最难发现的那种。
  function setText(node, text) {
    if (node instanceof HTMLInputElement || node instanceof HTMLTextAreaElement) {
      node.value = text;
    } else {
      node.textContent = text;
    }
  }

  // 布尔值直接 String() 会变成 `true` / `false` 出现在界面上。
  // 它不算错，但那是 JSON 的词，不是给人看的词。
  function display(value) {
    if (value == null) return "—";
    if (typeof value === "boolean") return value ? "是" : "否";
    return String(value);
  }

  // **包含根元素自己**，不只是后代。
  //
  // `querySelectorAll` 只找后代。而行渲染时 root 就是那个 `<tr>`，
  // 写在 `<tr>` 上的绑定因此被整个跳过——比如 kit 排序要读的
  // `data-node`：属性写了、用例（查 HTML 文本的那种）也绿，
  // 而页面上排序按钮一点反应都没有，因为每行的键都取到 undefined。
  // 2026-09-22 就是这么撞上的，静态断言看不出来，跑一遍才看得出来。
  function within(root, selector) {
    const found = Array.from(root.querySelectorAll(selector));
    if (root instanceof Element && root.matches(selector)) found.unshift(root);
    return found;
  }

  function applyBindings(root, data) {
    within(root, "[data-pm]").forEach((node) => {
      setText(node, display(pick(data, node.dataset.pm)));
    });
    // 属性绑定：`data-pm-attr="data-id:id data-name:name"`。
    //
    // 行里的按钮需要知道自己属于哪一条，而那个值不能写进可见文本。
    // 做成通用绑定而不是在页面脚本里逐个 querySelector：后者要在两处维护
    // 同一份字段表，而两份表一定会漂移——这是本项目自己的纪律。
    within(root, "[data-pm-attr]").forEach((node) => {
      for (const pair of node.dataset.pmAttr.split(/\s+/)) {
        if (!pair) continue;
        const separator = pair.indexOf(":");
        const attr = pair.slice(0, separator);
        const value = pick(data, pair.slice(separator + 1));
        if (value == null) node.removeAttribute(attr);
        else node.setAttribute(attr, String(value));
      }
    });
    within(root, "[data-pm-bytes]").forEach((node) => {
      const value = pick(data, node.dataset.pmBytes);
      setText(node, value == null ? "—" : formatBytes(value));
    });
    // 纯数字（千分位，无单位后缀）。整列都是字节时，每格再写一遍「字节」
    // 会把列挤到换行，而列头已经说明了单位。
    within(root, "[data-pm-digits]").forEach((node) => {
      const value = pick(data, node.dataset.pmDigits);
      setText(node, value == null ? "—" : groupDigits(value));
    });
    within(root, "[data-pm-exact]").forEach((node) => {
      const value = pick(data, node.dataset.pmExact);
      setText(node, value == null ? "—" : exactBytes(value));
    });
    // 紧凑时刻：`2026-09-19T14:37:20+08:00` → `09-19 14:37`，完整串放进 title。
    //
    // **截串，不解析成 Date。** 服务端已经按 `[quota] display_timezone` 渲染好了
    // （`bucket::to_rfc3339_at`），这里再走一遍 Date 就会按**浏览器**时区重算，
    // 把服务端刚定好的口径覆盖掉——同一条记录于是在不同人的机器上显示成不同时刻，
    // 而列头还统一写着服务端那个时区。这里只负责把它变短。
    //
    // 时区由服务端随数据一起给（`display_timezone`），列头照它写，见下面的
    // `data-pm-audit-tz`。**页面不写死时区**：写死的话改了配置，
    // 界面会继续宣称一个它已经不再使用的时区。
    within(root, "[data-pm-time]").forEach((node) => {
      const value = pick(data, node.dataset.pmTime);
      if (value == null) {
        setText(node, "—");
        node.removeAttribute("title");
        return;
      }
      const text = String(value);
      setText(node, text.length >= 16 ? `${text.slice(5, 10)} ${text.slice(11, 16)}` : text);
      node.setAttribute("title", text);
    });
    // 属性绑定：`data-pm-attr="user_id -> data-audit-user, login_name -> data-audit-login"`。
    //
    // **只许写 `data-*`。** 目标属性名来自 HTML 而不是数据，所以它本身不是注入面；
    // 但值来自服务端，而 `href="javascript:…"` 这类属性能把一个值变成代码。
    // 限死在 `data-*` 上，这条路就不存在——需要别的属性时，应当再想一次
    // 那个值凭什么可以直接落进 DOM 属性。
    within(root, "[data-pm-attr]").forEach((node) => {
      for (const pair of node.dataset.pmAttr.split(",")) {
        const [source, target] = pair.split("->").map((part) => part.trim());
        if (!source || !target || !target.startsWith("data-")) continue;
        const value = pick(data, source);
        if (value == null) node.removeAttribute(target);
        else node.setAttribute(target, String(value));
      }
    });
  }

  // 行渲染：把 `<template data-pm-template>` 按集合复制一遍。
  //
  // 替换完**必须** `wsk.mount(container)`，否则新行里的排序、分页、对话框
  // 都是死控件——kit 的监听器挂在 document 上，但初始渲染要靠 mount。
  function renderRows(container, items, emptyText) {
    const template = container.querySelector("[data-pm-template]");
    if (!template) return;
    const body = template.parentElement;
    // 清空**所有**既有行，不只是上一轮插进去的。页面里躺着的是原型示例行，
    // 只删 data-pm-row 的话，真实模式下真行会追加在假行后面——
    // 混排出来的表格每一格都长得像真的，是本轮最容易漏的错。
    for (const child of Array.from(body.children)) {
      if (child !== template && !child.hasAttribute("data-table-empty")) child.remove();
    }

    if (!items.length) {
      const empty = body.querySelector("[data-table-empty]");
      if (empty) {
        empty.hidden = false;
        const cell = empty.querySelector("[data-pm-empty-text]");
        if (cell && emptyText) cell.textContent = emptyText;
      }
      return;
    }
    const empty = body.querySelector("[data-table-empty]");
    if (empty) empty.hidden = true;

    for (const item of items) {
      const clone = template.content.firstElementChild.cloneNode(true);
      clone.setAttribute("data-pm-row", "");
      applyBindings(clone, item);
      body.insertBefore(clone, template);
    }
    // 片段替换之后让 kit 完成初始渲染。幂等，可重复调用。
    window.wsk?.mount?.(container);
  }

  // ---- 请求序号门禁 ----
  //
  // 筛选器变化会并发发请求。**晚到的旧响应不得覆盖新选择**——
  // 没有这道门禁，快速切两次筛选器就可能停在第一次的结果上，
  // 而界面上显示的是第二次的筛选条件。

  const sequences = new Map();

  async function guarded(key, loader, render) {
    const next = (sequences.get(key) ?? 0) + 1;
    sequences.set(key, next);
    let data;
    try {
      data = await loader();
    } catch (error) {
      // 旧失败也不能盖掉新结果，否则重试成功后仍会跳出上一轮的错误。
      if (sequences.get(key) !== next) return;
      throw error;
    }
    if (sequences.get(key) !== next) return; // 旧响应，丢弃
    render(data);
  }

  // ---- 各页面 ----

  // 每页拆成 `load`（取数）与 `render`（落到 DOM）两段——
  // 中间隔着请求序号门禁。写成一个函数的话门禁就是摆设：
  // 渲染发生在比对序号之前，晚到的旧响应照样覆盖界面。

  const PAGES = {
    // 首页。登录后在同一个 URL 上多出订阅地址与入口清单——
    // 与原站逐字相同的口径：一个地址，登录前后两套内容。
    //
    // **只取 `/me/subscription` 一个端点。** 这一页要的四样东西
    // （地址、入口清单、身份名、本周期已用）它全都带着；
    // 再拉一个 `/me` 只会多一次往返，并多一处两边字段对不对得上的风险
    // （me.html 的那条注释记着这个坑是怎么炸的）。
    "index.html": {
      load: () => getJson("/me/subscription"),
      render: (sub) => {
        applyBindings(document, sub);
        renderCollection("subscriptions", sub.enabled ? sub.subscriptions : [], "还没有订阅地址");
        // 入口清单**只在这份订阅真的能用时才列**。没有身份或缺凭据时
        // 订阅正文是 `proxies: []`，那时列出一排入口名就是在告诉人
        // 「你有这些节点」——而他一条都连不上。
        renderCollection(
          "home-entries",
          sub.enabled && sub.usable ? sub.entries : [],
          "还没有可用的入口，详情见个人中心"
        );
        toggle("[data-pm-sub-disabled]", !sub.enabled);
        toggle("[data-pm-sub-ready]", sub.enabled && sub.usable);
        toggle("[data-pm-sub-blocked]", sub.enabled && !sub.usable);
      },
    },

    "me.html": {
      // 启动时已取到 `/me`：额度立即显示，不重复请求，也不等待节点统计。
      initialize: (me) => {
        applyBindings(document.querySelector("[data-pm-me-quota]"), me);
        document.querySelector("[data-pm-retry-nodes]")?.addEventListener("click", loadMeNodes);
      },
      errorRoot: "[data-pm-me-subscription]",
      background: loadMeNodes,
      load: () => getJson("/me/subscription"),
      render: (sub) => {
        // 订阅和节点分别渲染；不能再对整页 applyBindings，覆盖另一块已完成的数据。
        renderCollection("subscriptions", sub.enabled ? sub.subscriptions : [], "还没有订阅地址");

        // 三种状态各说各的话。**不要合并成一句「订阅不可用」**——
        // 「服务端没配」「你还没分到身份」「加载失败」要做的事完全不同。
        toggle("[data-pm-sub-disabled]", !sub.enabled);
        // 徽标说的是状态，不是装饰。**没有地址就不许说「有效」**，
        // 不可用的时候也不该顶着一个绿勾——那两种写法都会让人
        // 把一次真实的缺失读成「页面没加载出来」，然后反复刷新。
        // 「有效」说的是**这份订阅现在能不能用**，不是「地址这一格有没有字」。
        // 凭据缺失时地址照样下载得到，下载到的却是一份空配置——
        // 那时还挂着绿色「有效」，就是在页面上同时给出两个相反的结论。
        toggle("[data-pm-sub-valid]", sub.enabled && sub.usable);
        toggle("[data-pm-entries-included]", sub.enabled && sub.usable);
        // 不可用的理由由服务端给，页面只负责挑出对应的那一条文案。
        // **不在前端推导理由**：服务端知道的比页面多（凭据文件读不读得到），
        // 而两边各推一次的结果一定会在某个状态上分叉。
        document.querySelectorAll("[data-pm-unusable]").forEach((node) => {
          const reasons = node.dataset.pmUnusable.split(/\s+/);
          node.hidden = !sub.enabled || !sub.unusable_reason ||
            !reasons.includes(sub.unusable_reason);
        });
      },
    },

    "me-custom.html": {
      load: () => getJson("/me/custom"),
      render: (data) => {
        toggle("[data-pm-custom-disabled]", !data.enabled);
        toggle("[data-pm-custom-enabled]", data.enabled);
        if (!data.enabled) return;

        // 服务器与端口合成一格显示。**在这里拼而不是让服务端拼**：
        // 服务端回的是结构化字段，页面决定怎么展示——反过来会让
        // 「换个展示方式」变成一次后端改动。
        const withEndpoint = (rows) =>
          rows.map((row) => ({ ...row, endpoint: `${row.server}:${row.port}` }));
        customSocks5Rows = data.socks5 ?? [];
        renderCollection("custom-proxies", withEndpoint(data.proxies), "还没有自定义上游。");
        renderCollection("custom-socks5", withEndpoint(customSocks5Rows), "还没有 SOCKS5 落地。");

        // 前置候选。**每次渲染都重建**：刚加的那条上游要立刻能被选中，
        // 而刚删掉的那条不能还留在选项里。
        document.querySelectorAll("[data-pm-dialer-options]").forEach((select) => {
          const previous = select.value;
          select.textContent = "";
          for (const name of data.dialer_options ?? []) {
            const option = document.createElement("option");
            option.value = name;
            option.textContent = name;
            select.append(option);
          }
          if (previous && (data.dialer_options ?? []).includes(previous)) select.value = previous;
        });

        bindCustomNodes();
      },
    },

    "me-custom-rules.html": {
      load: () => getJson("/me/custom/rules"),
      render: (data) => {
        toggle("[data-pm-rules-disabled]", !data.enabled);
        toggle("[data-pm-rules-enabled]", data.enabled);
        applyBindings(document, data);
        if (!data.enabled) return;

        // **本地留一份当前规则表。** 上移/下移/删除都是「算出新的整份表再提交」，
        // 而不是让服务端理解「把第 3 条往上挪」——顺序的语义只在一个地方，
        // 两处各实现一遍迟早会对「第 3 条」是谁有不同的理解。
        ruleState = data.rules ?? [];
        const rows = ruleState.map((rule, index) => ({
          ...rule,
          position: index + 1,
          kind_label: RULE_LABELS[rule.kind] ?? rule.kind,
          label: `${RULE_LABELS[rule.kind] ?? rule.kind} ${rule.value}`,
        }));
        renderCollection("custom-rules", rows, "还没有规则。");
        document.querySelectorAll("[data-pm-rule-count]").forEach((node) => {
          node.textContent = String(ruleState.length);
        });

        bindCustomRules();
      },
    },

    "me-usage.html": {
      load: () => getJson("/me/usage"),
      render: (usage) => {
        renderCollection("me-usage", usage.nodes, "本周期还没有入账记录");
        renderCollection("me-sources", usage.sources, "本周期还没有入账记录");
      },
    },

    "overview.html": {
      load: async () => {
        const [alerts, nodes] = await Promise.all([getJson("/alerts"), getJson("/nodes")]);
        return { alerts, nodes };
      },
      render: ({ alerts, nodes }) => {
        applyBindings(document, {
          criteria: alerts.acceptance_criteria,
          counts: alerts.counts,
          nodes: { total: nodes.nodes.length },
        });
        markCriteria(alerts.acceptance_criteria);
        // 页头那枚徽标**不能**走 markCriteria：它用 Number.isFinite 取值，
        // 而 all_zero 是 bool，Number.isFinite(true) 为 false 会回落成 0，
        // 于是徽标被永久焊死在绿色上。这里按布尔值直接决定露哪一个。
        toggle("[data-pm-healthy]", alerts.acceptance_criteria?.all_zero === true);
        toggle("[data-pm-unhealthy]", alerts.acceptance_criteria?.all_zero === false);
        renderCollection("nodes", nodes.nodes, "还没有配置任何节点");
      },
    },

    "alerts.html": {
      load: () => getJson("/alerts"),
      render: (alerts) => {
        applyBindings(document, { counts: alerts.counts, criteria: alerts.acceptance_criteria });
        markCriteria(alerts.acceptance_criteria);
      },
    },

    "nodes.html": {
      load: () => getJson("/nodes"),
      render: (data) => {
        // 节点数从真实响应来。原来那一格写死着 6，而一共只有四个。
        applyBindings(document, { nodes: { total: data.nodes.length } });
        renderCollection("nodes", data.nodes, "还没有配置任何节点");
      },
    },

    "users.html": {
      load: async () => {
        const [users, identities] = await Promise.all([
          getJson("/users"),
          getJson("/identities"),
        ]);
        return { users, identities };
      },
      render: ({ users, identities }) => {
        renderCollection("users", users.users, "还没有用户");
        // 档位是闭集（D23），**一个人都没有的也要列**：页面上看不出
        // 「这个档存在但没人」与「这个档不存在」的区别时，前者才是常态。
        renderCollection("user-groups", users.groups ?? [], "还没有档位");
        renderCollection("identities", identities.identities, "还没有登记的计费身份");
        bindAdminAudit();
        bindGroupExpand();
      },
    },

    "me-audit.html": {
      // 时间范围从页面上那组分段控件读。**读 DOM 而不是记在模块变量里**：
      // 切换时重新走 load/render，两者之间隔着请求序号门禁，
      // 而门禁比对的是「这一次请求发出时的选择」——把选择记在别处，
      // 晚到的旧响应会带着旧范围覆盖新选择，页面上就出现
      // 「单选框指着 24h、表格是 30d 的数据」。
      load: () =>
        getJson(
          `/me/audit/access?range=${auditRange()}&node=${encodeURIComponent(auditNode())}`
        ),
      render: renderAudit,
      reloadOn: "input[name='audit-range'], select[name='audit-node']",
    },

    "usage.html": {
      // 初次装载与筛选器变化共用同一条路径（见 chart.js），
      // 这里只负责把节点下拉框填成真实节点。
      load: () => getJson("/nodes"),
      render: (data) => {
        const select = document.querySelector("#usage-node");
        if (!select) return;
        select.textContent = "";
        const all = document.createElement("option");
        all.value = "";
        all.textContent = "全部节点";
        select.append(all);
        for (const node of data.nodes) {
          const option = document.createElement("option");
          option.value = node.node_id;
          option.textContent = node.node_id;
          select.append(option);
        }
        window.dispatchEvent(new CustomEvent("pm:usage-ready"));
      },
    },

    "settings.html": {
      load: () => getJson("/settings/quota"),
      render: (settings) => {
        applyBindings(document, settings);
        // 四档来自库里，**页面上不写死**：写死的那一份会在某次调档之后
        // 与库里分家，而分家之后没有任何东西会报错。
        renderCollection("quota-groups", settings.groups, "还没有档位");
        renderCollection("quota-nodes", settings.nodes, "还没有待下发的节点任务");
      },
    },
  };

  // ---- 出站目标审计 ----

  function auditRange() {
    const picked = document.querySelector("input[name='audit-range']:checked");
    return picked?.value ?? "7d";
  }

  // 与 auditRange 同一条理由：**读 DOM，不记在模块变量里**。
  // 记在别处的话，晚到的旧响应会带着旧筛选覆盖新选择，
  // 页面上就出现「下拉框指着 A、表格是 B 的数据」。
  function auditNode() {
    return document.querySelector("select[name='audit-node']")?.value ?? "";
  }

  /// 把筛选下拉框填成「这个人真的有记录的那些节点」。
  //
  // **每次渲染都重建，但保留当前选择。** 服务端给的 `nodes` 是筛选**之前**
  // 算的，所以选中某一台之后它不会缩成一项——那会把人锁死在一个选项里。
  // 列头上那个时区标签。三处时刻列共用一份，取自服务端。
  //
  // **空值时留着 HTML 里的字面量不动**，不要清成空字符串：清空之后列头变成
  // 「首次记录」后面跟一个空的 `<small>`，读者说不清那是「没配时区」
  // 还是页面坏了。服务端在任何一条返回路径上都会给出标签（连 `empty()` 都给），
  // 所以走到这个分支本身就说明数据不对劲，此时保守显示旧值。
  function renderAuditTimezone(label) {
    if (!label) return;
    for (const node of document.querySelectorAll("[data-pm-audit-tz]")) {
      setText(node, label);
    }
  }

  function renderAuditNodes(nodes) {
    const select = document.querySelector("select[name='audit-node']");
    if (!select) return;
    const previous = select.value;
    select.textContent = "";
    const all = document.createElement("option");
    all.value = "";
    all.textContent = "全部节点";
    select.append(all);
    for (const node of nodes ?? []) {
      const option = document.createElement("option");
      option.value = node;
      option.textContent = node;
      select.append(option);
    }
    // 选中的那一台如果这次不在清单里（比如换了时间范围之后它没有记录了），
    // 回落到「全部」——留着一个选不中的值，表格会一直是空的而没人知道为什么。
    select.value = (nodes ?? []).includes(previous) ? previous : "";
  }

  // 「最近记录」那一列的排序。
  //
  // **在前端排是对的，因为审计聚合行是全量返回的**（服务端不分页，
  // `rows` 就是这段时间里的全部目标）。分页的表在前端排序才是那种
  // 「看起来排好了、其实只排了当前这一页」的坑——那种错不报错，
  // 而且第一页通常恰好是对的，所以没人会发现。
  //
  // **默认就是「最近的在前」。** 这一页要回答的问题是「我最近访问过哪些域名和
  // IP」——那句话本身就是按时刻倒序的。服务端给的是「次数多的在前」，
  // 那回答的是另一个问题（我最常去哪），放在这一页的第一屏是答非所问。
  //
  // 次数那一列仍然在，只是不再决定顺序。
  let auditState = { rows: [], data: null, order: "desc" };

  function applyAuditSort() {
    const { rows, data, order } = auditState;
    const sorted = order
      ? [...rows].sort((a, b) => {
          const left = a.last_seen ?? "";
          const right = b.last_seen ?? "";
          // 时刻是 RFC3339 定宽串，**直接比大小**即时间序。
          //
          // 不用 localeCompare：它在某些区域设置下把 `-` `:` 当成可忽略标点，
          // 而这里比的是机器格式的时间戳，没有任何理由让它受区域设置影响。
          const cmp = left < right ? -1 : left > right ? 1 : 0;
          return order === "desc" ? -cmp : cmp;
        })
      : rows;
    renderCollection("audit", sorted, emptyAuditText(data));
    const header = document.querySelector("[data-audit-sort-header]");
    if (header) header.setAttribute("aria-sort", order === "desc" ? "descending" : order === "asc" ? "ascending" : "none");
  }

  document.addEventListener("click", (event) => {
    if (!event.target?.closest?.("[data-audit-sort]")) return;
    auditState.order = auditState.order === "desc" ? "asc" : "desc";
    applyAuditSort();
  });

  function renderAudit(data) {
    // 行是已经裁剪过的（C35 在服务端做，而且在聚合之前）。页面不再过滤，
    // 拿到什么显示什么——在这里补一层「过滤」只会造出第二套规则。
    // 重新取数时**保留当前排序**：切时间范围之后表格突然跳回默认顺序，
    // 会让人以为自己点错了地方。
    auditState.rows = data.rows ?? [];
    auditState.data = data;
    renderAuditTimezone(data.display_timezone);
    renderAuditNodes(data.nodes);
    applyAuditSort();
    renderCollection("audit-gaps", data.gaps ?? [], "没有缺口");
    const gaps = (data.gaps ?? []).length > 0;
    toggle("[data-pm-state='gaps']", gaps);
    toggle("[data-pm-state='no-gaps']", !gaps);
    // 「同步还没跑过」单独说。它与「查过了没有记录」要做的事不一样。
    toggle("[data-pm-state='unavailable']", data.archive_state === "unavailable");
    renderExcluded(data.excluded);
  }

  // 「哪些目标不记录」。**读不出规则时整块不显示**，而不是显示一个空名单——
  // 空名单会被读成「什么都记录」，而真相可能只是「这些记录写下来时文件已经开着」。
  function renderExcluded(excluded) {
    const observed = excluded?.observed === true;
    toggle("[data-pm-state='excluded']", observed);
    if (!observed) return;
    toggle("[data-pm-state='excluded-changed']", excluded.consistent === false);
    setText(
      document.querySelector("[data-pm-excluded-hosts]"),
      (excluded.hosts ?? []).join("、") || "（没有域名规则）",
    );
    setText(
      document.querySelector("[data-pm-excluded-ips]"),
      (excluded.ips ?? []).join("、") || "（没有网段规则）",
    );
    setText(
      document.querySelector("[data-pm-excluded-ports]"),
      (excluded.ports ?? []).join("、") || "（没有端口规则）",
    );
  }

  // 空表要说清楚是哪一种空。三种情况在页面上的含义完全不同：
  // 没同步过 / 这段时间没有记录 / 有记录但一条都判不了归属。
  function emptyAuditText(data) {
    if (data.archive_state === "unavailable") return "还没有同步过记录";
    // 只问「有没有被裁掉的」，不算总数——也不做任何数值转换：
    // C3 那条禁令是一刀切的，而这里本来就不需要转换（JSON 的数字就是数字）。
    const dropped = data.dropped ?? {};
    if (Object.values(dropped).some((n) => n > 0)) {
      // **不说「没有访问」。** 有记录，只是都归不到你名下——那时说「没有访问」
      // 是一句假话，而且会让真正的归属问题彻底看不见。
      return "这段时间有记录，但没有一条能确定归属到你";
    }
    return "这段时间里没有已同步到的记录";
  }

  // ---- 管理员按用户查审计 ----
  //
  // 与本人页走**同一个端点族、同一套裁剪**，只是主体来自被点的那一行。
  // 门禁的 key 带上 user_id：连点两个人时，先点那个的响应不得覆盖后点的。

  function bindAdminAudit() {
    const panel = document.querySelector("[data-audit-panel]");
    if (!panel) return;
    let current = null;

    async function load() {
      if (!current) return;
      const range = panel.querySelector("[data-audit-range]")?.value ?? "7d";
      await guarded(
        `user-audit:${current.id}`,
        () => getJson(`/users/${current.id}/audit/access?range=${range}`),
        (data) => {
          panel.querySelector("[data-audit-error]").hidden = true;
          // **管理员这一页与本人页同一个时区。** 两边走的是同一个
          // `audit::query::access`，所以时刻的口径本来就一样；漏掉这一行
          // 的后果不是「还是旧的」，是列头写着 UTC 而格子里是 +08:00——
          // 比改之前更错，因为改之前它至少是自洽的。
          renderAuditTimezone(data.display_timezone);
          renderCollection("user-audit", data.rows ?? [], emptyAuditText(data));
          panel.querySelector("[data-audit-gaps]").hidden = (data.gaps ?? []).length === 0;
          // 看别人的明细同样是不完整的，同一条纪律、同一个函数。
          renderExcluded(data.excluded);
        },
      );
    }

    document.addEventListener("click", (event) => {
      const button = event.target?.closest?.("[data-audit-user]");
      if (!button) return;
      current = {
        id: button.getAttribute("data-audit-user"),
        login: button.getAttribute("data-audit-login") ?? "",
      };
      panel.hidden = false;
      panel.open = true;
      setText(panel.querySelector("[data-audit-title]"), current.login);
      // 先清空再取数：留着上一个人的行，等于在标题已经换人之后还显示着
      // 另一个人的访问记录——那是这一页最不该出现的一种错。
      renderCollection("user-audit", [], "正在加载…");
      panel.querySelector("[data-audit-error]").hidden = true;
      load().catch((error) => {
        const banner = panel.querySelector("[data-audit-error]");
        banner.hidden = false;
        setText(
          banner.querySelector("[data-audit-error-text]"),
          error.code === "audit_not_enabled" ? "该能力尚未启用。" : `加载失败：${error.message}`,
        );
        renderCollection("user-audit", [], "没能取到数据");
      });
    });

    panel.addEventListener("change", (event) => {
      if (event.target?.matches?.("[data-audit-range]")) load().catch(() => {});
    });
  }

  // `hidden` 而不是 `style.display`：前者是语义属性，辅助技术据此跳过，
  // 而且不会与 kit 自己的显示规则打架。
  function toggle(selector, visible) {
    document.querySelectorAll(selector).forEach((node) => {
      node.hidden = !visible;
    });
  }

  // 退出登录。
  //
  // 服务端这条一直是实现好的（`POST /api/v1/auth/logout`，走 `WriteSubject` 的双提交
  // CSRF，成功后清掉两个 cookie），而十个页面的退出按钮一直是一句
  // `data-toast="原型页面不执行退出。"` ——**点一下弹个提示，会话原封不动**。
  // 共用设备上的人会以为自己退了。
  //
  // CSRF 走双提交：token 在 `__Host-pm_csrf` 这个**非 HttpOnly** 的 cookie 里，
  // 脚本读得到，随 `x-csrf-token` 头一起发回去；服务端比对两者并核对库里的哈希。
  document.addEventListener("click", async (event) => {
    const button = event.target.closest?.("[data-pm-logout]");
    if (!button) return;
    event.preventDefault();
    const csrf = readCookie("__Host-pm_csrf");
    if (!csrf) {
      // 没有 CSRF cookie 说明本来就没有会话——直接回登录页，别报错吓人。
      location.href = "/login.html";
      return;
    }
    button.disabled = true;
    try {
      const response = await fetch(`${API_BASE}/auth/logout`, {
        method: "POST",
        credentials: "same-origin",
        headers: { "x-csrf-token": csrf, accept: "application/json" },
      });
      if (!response.ok) throw new Error(`HTTP ${response.status}`);
      // **整页跳转，不是原地改状态。** 退出要把内存里那份数据也一起丢掉——
      // 留在当前页等于会话没了、屏幕上还挂着上一个人的订阅地址与用量。
      location.href = "/login.html";
    } catch (error) {
      button.disabled = false;
      window.wsk?.showToast?.(`退出失败：${error.message}`, "danger");
    }
  });

  function readCookie(name) {
    return document.cookie
      .split("; ")
      .find((part) => part.startsWith(`${name}=`))
      ?.slice(name.length + 1);
  }

  // 复制订阅地址。
  //
  // **只复制看起来像地址的东西**：原型模式下那一格是脱敏占位符，
  // 复制它会得到一串圆点，而用户会把它粘进客户端然后说「订阅坏了」。
  //
  // **失败要留一条能走的路。** `navigator.clipboard.writeText` 会在非安全上下文里
  // 根本不存在，也会在权限被拒时抛 NotAllowedError（企业策略、无痕窗口、
  // 自动化环境都会）。那时只说一句「请手动选中复制」是不够的——
  // 那一格是一串 64 位十六进制，手工拖选很容易少选一头，
  // 而少选一头得到的是一个看起来对、导进去 404 的地址。所以替他选好。
  //
  // **判据是「有没有跑在真实模式下」，不是「这串字符像不像 URL」。**
  // 第一版写的是 `text.startsWith("http")`，它挡不住原型页面里那个脱敏占位符
  // ——`https://<控制台域名>/sub/Proxy-••••.yaml` 也是以 http 开头的，
  // 于是点一下就把一串圆点复制走了，而它看起来完全像个地址。
  // 这是在浏览器里真跑一遍才发现的：读代码时那个判断看着是对的。
  document.addEventListener("click", async (event) => {
    const button = event.target.closest?.("[data-pm-copy], [data-pm-copy-self]");
    if (!button) return;
    if (document.body.dataset.pmMode !== "live") {
      window.wsk?.showToast?.("这是原型页面，上面的地址是示例。", "warning");
      return;
    }
    // `data-pm-copy-self` 复制**同一块里**的那个地址：一页上有多种拨法，
    // 一个写死选择器的复制按钮会让三个按钮都复制第一条。
    const node = button.hasAttribute("data-pm-copy-self")
      ? button.closest(".pm-subscription-entry")?.querySelector("code")
      : document.querySelector(button.dataset.pmCopy);
    const text = node?.textContent?.trim() ?? "";
    if (!/^https:\/\/[^\s<>\u2022]+$/.test(text)) {
      window.wsk?.showToast?.("还没有可复制的订阅地址。", "warning");
      return;
    }
    try {
      await navigator.clipboard.writeText(text);
      window.wsk?.showToast?.("订阅地址已复制。请勿转发给他人。");
    } catch {
      // 不把地址写进任何日志——它是凭据。
      selectText(node);
      window.wsk?.showToast?.("这台设备不允许自动复制，已替你选中，按 Ctrl/Cmd+C。", "warning");
    }
  });

  function selectText(node) {
    if (!node) return;
    const selection = window.getSelection?.();
    if (!selection) return;
    const range = document.createRange();
    range.selectNodeContents(node);
    selection.removeAllRanges();
    selection.addRange(range);
  }

  // 点开一个档位，列出它的成员。
  //
  // **成员从服务端按 `?group=` 取，不在前端按已加载的那一页筛。**
  // 用户列表是分页的，而档位人数是对全表 GROUP BY 数出来的——
  // 两者口径不一致时，页面上会出现「这个组写着 37 人，点开只有 20 个」，
  // 而那看起来像丢数据，不像分页。
  let groupExpandBound = false;
  // 规则类型的显示名。**与服务端那个闭集一一对应**——
  // 服务端加一种而这里没加，页面上会显示成原始的 kebab-case 串。
  const RULE_LABELS = {
    "domain-suffix": "域名及子域",
    domain: "仅此域名",
    "domain-keyword": "含关键字",
    "ip-cidr": "IPv4 网段",
    "ip-cidr6": "IPv6 网段",
  };

  let ruleState = [];
  let customRulesBound = false;

  function bindCustomRules() {
    if (customRulesBound) return;
    customRulesBound = true;

    const status = document.querySelector("[data-pm-rules-status]");
    const say = (text, ok) => {
      if (!status) return;
      status.hidden = false;
      status.textContent = text;
      status.classList.toggle("wsk-success", ok === true);
      status.classList.toggle("wsk-danger", ok === false);
    };

    // **每一次改动立刻提交整份表。** 不做「改完再保存」：那会多一个
    // 「编辑了但没保存就离开」的失败模式，而规则改得不频繁，
    // 多几次请求换掉一整类丢数据的可能是划算的。
    const submit = async (label, next) => {
      try {
        await sendJson("PUT", "/me/custom/rules", { rules: next });
        const entry = PAGES["me-custom-rules.html"];
        await guarded("me-custom-rules.html", entry.load, entry.render);
        say(`${label}成功。改完记得在客户端里重新拉一次订阅。`, true);
      } catch (error) {
        say(`${label}失败：${error.message}`, false);
      }
    };

    document.addEventListener("submit", (event) => {
      const form = event.target;
      if (!form?.matches?.("[data-pm-add-rule]")) return;
      event.preventDefault();
      const data = new FormData(form);
      const next = ruleState.concat([
        { kind: String(data.get("kind") ?? ""), value: String(data.get("value") ?? "") },
      ]);
      submit("添加", next).then(() => form.reset());
    });

    document.addEventListener("click", (event) => {
      const button = event.target?.closest?.("[data-pm-rule-move], [data-pm-rule-delete]");
      if (!button) return;
      // **按「类型 + 内容」定位，不按下标。** 下标在渲染与点击之间会失效
      // （另一个标签页改了规则、上一次提交刚好回来），而失效的下标不会报错，
      // 它会安静地删掉或挪动**另一条**规则。这两个字段服务端保证唯一。
      const kind = button.getAttribute("data-kind");
      const value = button.getAttribute("data-value");
      const index = ruleState.findIndex((rule) => rule.kind === kind && rule.value === value);
      if (index < 0) return;
      const next = ruleState.slice();
      if (button.hasAttribute("data-pm-rule-delete")) {
        const label = button.getAttribute("data-label") ?? "";
        if (!window.confirm(`删除规则「${label}」？`)) return;
        next.splice(index, 1);
        submit("删除", next);
        return;
      }
      // 换位。到顶到底就什么都不做——**不回绕**：回绕会让一次误点
      // 把最高优先级的规则扔到最低。
      const step = button.getAttribute("data-pm-rule-move") === "up" ? -1 : 1;
      const target = index + step;
      if (target < 0 || target >= next.length) return;
      [next[index], next[target]] = [next[target], next[index]];
      submit("调整顺序", next);
    });
  }

  let customNodesBound = false;
  let customSocks5Rows = [];

  /// 自定义节点页的写操作。
  //
  // **一处报结果，成功与失败共用同一个位置。** 分两处的话，一次成功提示
  // 会留在页面上，而下一次失败显示在别处——两条相反的结论同时在屏幕上。
  function bindCustomNodes() {
    if (customNodesBound) return;
    customNodesBound = true;

    const socksForm = document.querySelector("[data-pm-add-socks]");
    let pending = false;
    const setSocksForm = (row = null) => {
      if (!socksForm) return;
      socksForm.reset();
      if (row) {
        socksForm.dataset.editId = String(row.id);
        for (const key of ["name", "server", "port", "username", "dialer_proxy"]) {
          socksForm.elements.namedItem(key).value = row[key] ?? "";
        }
      } else {
        delete socksForm.dataset.editId;
      }
      // 列表不返回口令；编辑时留空表示保留，清空必须明确勾选。
      socksForm.elements.namedItem("password").value = "";
      socksForm.elements.namedItem("password").disabled = pending;
      socksForm.querySelector("[data-pm-socks-heading]").textContent = row
        ? `编辑 SOCKS5 落地：${row.name}` : "添加 SOCKS5 落地";
      socksForm.querySelector("[data-pm-socks-submit]").textContent = row ? "保存修改" : "添加节点";
      socksForm.querySelector("[data-pm-cancel-socks]").hidden = !row;
      socksForm.querySelector("[data-pm-socks-clear-password]").hidden = !row?.has_password;
      socksForm.querySelector("[data-pm-socks-password-label]").textContent = row
        ? "新口令（留空保留原值）" : "口令（可留空）";
      const hint = socksForm.querySelector("[data-pm-socks-password-hint]");
      hint.hidden = !row;
      hint.textContent = row?.has_password
        ? "已保存口令。输入新口令可替换；如需移除认证，请同时清空用户名并勾选清除口令。"
        : "当前未设置口令，可留空。";
    };

    socksForm?.addEventListener("change", (event) => {
      if (event.target.name === "clear_password") {
        socksForm.elements.namedItem("password").disabled = event.target.checked;
      }
    });

    const status = document.querySelector("[data-pm-custom-status]");
    const say = (text, ok) => {
      if (!status) return;
      status.hidden = false;
      status.textContent = text;
      status.classList.toggle("wsk-success", ok === true);
      status.classList.toggle("wsk-danger", ok === false);
    };

    // 每次写完都重新取一遍，**不在前端拼接结果**：服务端才知道改完之后
    // 拨号候选长什么样、名字最终是什么。前端自己拼一份迟早与服务端分叉。
    const refresh = async () => {
      const entry = PAGES["me-custom.html"];
      await guarded("me-custom.html", entry.load, entry.render);
    };

    const run = async (label, action) => {
      if (pending) return;
      pending = true;
      const controls = Array.from(document.querySelectorAll(
        "[data-pm-custom-enabled] input, [data-pm-custom-enabled] select, [data-pm-custom-enabled] button"
      )).map((node) => [node, node.disabled]);
      controls.forEach(([node]) => { node.disabled = true; });
      try {
        await action();
        try {
          await refresh();
          say(`${label}成功。改完记得在客户端里重新拉一次订阅。`, true);
        } catch (error) {
          say(`${label}成功，但列表刷新失败：${error.message}。请刷新页面。`, false);
        }
      } catch (error) {
        say(`${label}失败：${error.message}`, false);
      } finally {
        pending = false;
        controls.forEach(([node, disabled]) => { node.disabled = disabled; });
        if (socksForm) {
          socksForm.elements.namedItem("password").disabled = socksForm.elements.namedItem("clear_password").checked;
        }
      }
    };

    document.addEventListener("submit", (event) => {
      const form = event.target;
      if (form?.matches?.("[data-pm-add-proxy]")) {
        event.preventDefault();
        const data = new FormData(form);
        run("添加上游", async () => {
          await sendJson("POST", "/me/custom/proxies", {
            name: String(data.get("name") ?? ""),
            share_url: String(data.get("share_url") ?? ""),
          });
          form.reset();
        });
      } else if (form?.matches?.("[data-pm-add-socks]")) {
        event.preventDefault();
        if (pending) return;
        const id = form.dataset.editId;
        const data = new FormData(form);
        const password = String(data.get("password") ?? "");
        const body = {
          name: String(data.get("name") ?? ""),
          server: String(data.get("server") ?? ""),
          port: String(data.get("port") ?? ""),
          username: String(data.get("username") ?? ""),
          dialer_proxy: String(data.get("dialer_proxy") ?? ""),
        };
        if (id && data.has("clear_password")) body.password = "";
        else if (!id || password !== "") body.password = password;
        run(id ? "修改 SOCKS5" : "添加 SOCKS5", async () => {
          await sendJson(id ? "PUT" : "POST", id ? `/me/custom/socks5/${id}` : "/me/custom/socks5", body);
          setSocksForm();
        });
      }
    });

    document.addEventListener("click", (event) => {
      const button = event.target?.closest?.(
        "[data-pm-delete-proxy], [data-pm-rename-proxy], [data-pm-delete-socks], [data-pm-edit-socks], [data-pm-cancel-socks]"
      );
      if (!button || pending) return;
      const id = button.getAttribute("data-id");
      const name = button.getAttribute("data-name") ?? "";
      if (button.hasAttribute("data-pm-delete-proxy")) {
        // 删除是不可逆的，而这一条的配置**页面上取不回来**（列表不回链接）。
        // 所以必须问一次，而且要把名字念出来。
        if (!window.confirm(`删除自定义上游「${name}」？删掉之后要重新贴一次链接才能恢复。`)) return;
        run("删除上游", () => sendJson("DELETE", `/me/custom/proxies/${id}`));
      } else if (button.hasAttribute("data-pm-rename-proxy")) {
        const next = window.prompt(`把「${name}」改成什么名字？`, name);
        if (next == null || next === name) return;
        // 只传 name：服务端据此判定「只改名字，配置原样保留」。
        run("改名", () => sendJson("PUT", `/me/custom/proxies/${id}`, { name: next }));
      } else if (button.hasAttribute("data-pm-edit-socks")) {
        const row = customSocks5Rows.find((row) => String(row.id) === id);
        if (!row || !socksForm) return;
        setSocksForm(row);
        if (status) status.hidden = true;
        socksForm.scrollIntoView({ block: "center" });
        socksForm.elements.namedItem("name").focus({ preventScroll: true });
      } else if (button.hasAttribute("data-pm-cancel-socks")) {
        setSocksForm();
        socksForm?.elements.namedItem("name").focus();
      } else {
        if (!window.confirm(`删除 SOCKS5 落地「${name}」？`)) return;
        run("删除 SOCKS5", async () => {
          await sendJson("DELETE", `/me/custom/socks5/${id}`);
          if (socksForm?.dataset.editId === id) setSocksForm();
        });
      }
    });
  }

  function bindGroupExpand() {
    const panel = document.querySelector("[data-group-panel]");
    if (!panel || groupExpandBound) return;
    groupExpandBound = true;
    document.addEventListener("click", async (event) => {
      const button = event.target?.closest?.("[data-group-expand]");
      if (!button) return;
      const group = button.getAttribute("data-group-expand");
      panel.hidden = false;
      panel.open = true;
      setText(panel.querySelector("[data-group-title]"), group);
      panel.querySelector("[data-group-error]").hidden = true;
      // 先清空再取数：留着上一个档位的行，等于在标题已经换了之后
      // 还显示着另一个档位的人。
      renderCollection("group-members", [], "正在加载…");
      try {
        const data = await getJson(`/users?group=${encodeURIComponent(group)}`);
        renderCollection("group-members", data.users ?? [], "这个档位还没有人");
      } catch (error) {
        const banner = panel.querySelector("[data-group-error]");
        banner.hidden = false;
        setText(banner.querySelector("[data-group-error-text]"), `加载失败：${error.message}`);
        renderCollection("group-members", [], "没能取到数据");
      }
    });
  }

  function renderCollection(name, items, emptyText) {
    const container = document.querySelector(`[data-pm-collection="${name}"]`);
    if (container) renderRows(container, items ?? [], emptyText);
  }

  // 四项判据非 0 是 P0：账本已经不可信。这里只改语义色，不自己发明文案。
  function markCriteria(criteria) {
    document.querySelectorAll("[data-pm-criteria]").forEach((node) => {
      const key = node.dataset.pmCriteria;
      const value = Number.isFinite(criteria?.[key]) ? criteria[key] : 0;
      node.classList.toggle("wsk-danger", value !== 0);
      node.classList.toggle("wsk-success", value === 0);
    });
  }

  // 节点统计独立加载与重试。只在自己的区域报告失败，订阅和额度继续可用。
  function loadMeNodes() {
    const root = document.querySelector("[data-pm-me-usage]");
    const retry = root.querySelector("[data-pm-retry-nodes]");
    root.querySelector("[data-pm-error]").hidden = true;
    root.setAttribute("aria-busy", "true");
    retry.hidden = true;
    renderCollection("me-nodes-usage", [], "正在加载节点用量…");
    return guarded("me-nodes-usage", () => getJson("/me/usage"), (usage) => {
      renderCollection("me-nodes-usage", usage.nodes ?? [], "还没有入账记录");
      root.setAttribute("aria-busy", "false");
    }).catch((error) => {
      reportError(error, root);
      root.setAttribute("aria-busy", "false");
      retry.hidden = false;
    });
  }

  // ---- 启动 ----

  // **服务端说了这是真实模式，就先把页面上那些编的值清掉。**
  //
  // 这些示例值（839 GiB、两张入口卡、`user0000`）本来只在原型里有意义。
  // 不清的话有两个后果，第二个才是致命的：
  //
  // 1. 取数成功前的那几百毫秒，屏幕上是一份看起来完全正常的假数据；
  // 2. **取数失败时它们就永远留在那儿了**——`render()` 一行都不会执行，
  //    而 `reportError()` 只加一条红条。使用者看到的是「有一条报错，
  //    但我的数据都在」，其中没有一个数字是真的。他会据此以为自己
  //    这个月用掉了 839 GiB。
  //
  // 判据取 `<body>` 上服务端盖的那个属性（`src/web/mod.rs::stamp`），
  // 它与页面同步到达，不需要等任何一次 fetch——而这正是关键：
  // 要是等 `/me` 回来才清，那 `/me` 失败的那一路就又清不掉了。
  function neutralize() {
    if (document.body.dataset.pmMode !== "live") return;
    for (const attr of ["data-pm", "data-pm-bytes", "data-pm-exact", "data-pm-digits"]) {
      document.querySelectorAll(`[${attr}]`).forEach((node) => {
        // `<template>` 里的绑定是给行渲染用的，不能动：它们是模板不是内容。
        if (node.closest("template")) return;
        setText(node, "—");
      });
    }
    // 由数据决定显隐的元素一律先藏起来。露出来的每一个都必须是 render 决定的。
    document.querySelectorAll("[data-pm-state], [data-pm-unusable]").forEach((node) => {
      node.hidden = true;
    });
    // 集合里的示例行同样是编的。清掉之后先显示「加载中」，
    // 失败时由 reportError 改成说清楚的那句。
    document.querySelectorAll("[data-pm-collection]").forEach((container) => {
      const template = container.querySelector("[data-pm-template]");
      if (!template) return;
      const body = template.parentElement;
      for (const child of Array.from(body.children)) {
        if (child !== template && !child.hasAttribute("data-table-empty")) child.remove();
      }
      const empty = body.querySelector("[data-table-empty]");
      if (empty) {
        empty.hidden = false;
        const cell = empty.querySelector("[data-pm-empty-text]");
        if (cell) cell.textContent = "加载中…";
      }
    });
  }

  async function start() {
    // SSO 回调失败时服务端跳的是 `/login.html?login=failed`（`src/api/auth.rs`）。
    // 页面不认这个参数的话，那个人看到的是一张**和第一次完全一样的登录页**——
    // 他会再点一次、再失败一次，而屏幕上从头到尾没有出现过任何异常。
    if (new URLSearchParams(location.search).get("login") === "failed") {
      const banner = document.querySelector("[data-pm-login-failed]");
      if (banner) banner.hidden = false;
    }

    neutralize();

    // 首页是公开页，服务端已经把「这一次有没有会话」盖在 `<body>` 上。
    // 没有会话时不必再问一次 `/me`：那只会换回一个 401，
    // 而登录后才有的那几块由 CSS 按同一个属性藏着。
    if (document.body.dataset.pmAuth === "off") return;

    let me;
    try {
      me = await getJson("/me");
    } catch {
      // 取不到 `/me`（401、被直接从仓库打开、主控没起）→ 这是**原型模式**。
      // 让 app.js 的原型分流照旧工作，本文件从此不碰页面。
      return;
    }

    // 真实模式：角色来自服务端这一次求值，**不是页面上的选择器**。
    document.body.dataset.principal = me.role;
    document.body.dataset.pmMode = "live";
    window.dispatchEvent(new CustomEvent("pm:principal", { detail: me }));

    const page = location.pathname.split("/").pop() || "index.html";
    const entry = PAGES[page];
    if (!entry) return;
    entry.initialize?.(me);
    const errorRoot = entry.errorRoot ? document.querySelector(entry.errorRoot) : document;
    const showError = (error) => reportError(error, errorRoot);
    // 筛选器变化时重新取数。**走的是同一条 load/render**，中间同样隔着
    // 请求序号门禁——另写一条「刷新」路径的话，两条路径会在某次改动里分家，
    // 而分家之后只有其中一条还带着门禁。
    if (entry.reloadOn) {
      document.addEventListener("change", (event) => {
        if (!event.target?.closest?.(entry.reloadOn)) return;
        guarded(page, entry.load, entry.render).catch(showError);
      });
    }
    // 先启动主内容请求；独立区域不加入同一个 Promise.all，也不阻塞主内容渲染。
    const primary = guarded(page, entry.load, entry.render).catch(showError);
    entry.background?.();
    await primary;
  }

  // 失败要可见。静默失效的界面比报错的界面糟得多——
  // 它让人以为「没有数据」，而真相是「没取到数据」。
  function reportError(error, root = document) {
    // 「加载中…」停在那儿等于把一次失败显示成一次还没结束的加载。
    root.querySelectorAll("[data-table-empty] [data-pm-empty-text]").forEach((cell) => {
      cell.textContent = "没能取到数据";
    });
    const banner = root.querySelector("[data-pm-error]");
    if (banner) {
      banner.hidden = false;
      const text = banner.querySelector("[data-pm-error-text]") ?? banner;
      text.textContent =
        error.code === "audit_not_enabled"
          ? "该能力尚未启用。"
          : `加载失败：${error.message}`;
    } else {
      console.error("[proxy-manager] 加载失败", error);
    }
  }

  // 给 `chart.js` 的接缝。无构建步骤、无包管理器（§5），所以模块边界只能靠一个
  // 明确的全局对象——比让图表自己再实现一遍字节格式化好：
  // 那会变成第二份 C3 纪律，而两份纪律里总有一份会先松掉。
  window.pm = { getJson, guarded, formatBytes, exactBytes, groupDigits, applyBindings, renderRows };

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", start, { once: true });
  } else {
    start();
  }

})();
