// Web Standard Kit —— 零依赖脚本。
//
// 所有监听器都绑在 document 上，靠 data-* 契约匹配元素，不持有任何元素引用；
// 页面片段被替换后（htmx、Turbo 等），调用 wsk.mount(root) 补做初始渲染即可，幂等。
//
// 能交给浏览器的都交给浏览器：弹层的开关是原生 popover + popovertarget，
// 对话框是原生 <dialog>，侧栏折叠组是原生 <details>。脚本只负责：
// 外观偏好、弹层定位、对话框开关、表单校验、集合（筛选 / 排序 / 分页 / 选择）、
// 命令面板、页签、聊天、投票、本页目录和轻提示。

const root = document.documentElement;
root.dataset.js = "true";

const $ = (selector, scope = document) => scope.querySelector(selector);
const $$ = (selector, scope = document) => [...scope.querySelectorAll(selector)];
const within = (selector, scope = document) => [
  ...(scope instanceof Element && scope.matches(selector) ? [scope] : []),
  ...$$(selector, scope),
];

/** 在 document 上委托 type 事件给匹配 selector 的元素；handler(event, 匹配元素) */
function on(type, selector, handler, options) {
  document.addEventListener(
    type,
    (event) => {
      const target = event.target instanceof Element ? event.target.closest(selector) : null;
      if (target) handler(event, target);
    },
    options,
  );
}

const mobileQuery = matchMedia("(max-width: 767px)");
const icon = (name) =>
  `<svg class="wsk-icon" aria-hidden="true"><use href="icons.svg#i-${name}"/></svg>`;
const format = (template = "", values = {}) =>
  template.replace(/\{(\w+)\}/g, (_, key) => values[key] ?? "");
const compare = (a, b) =>
  String(a ?? "").localeCompare(String(b ?? ""), "zh-CN", { numeric: true });

const store = {
  get(key) {
    try { return localStorage.getItem(`wsk-${key}`); } catch { return null; }
  },
  set(key, value) {
    try {
      if (value == null) localStorage.removeItem(`wsk-${key}`);
      else localStorage.setItem(`wsk-${key}`, value);
    } catch {}
  },
};

/* ------------------------------------------------------------------
 * 外观偏好：主题、侧栏样式、折叠方式、侧栏状态、方向、字体
 * <head> 里的内联脚本在首帧前写好属性，这里负责修改与同步控件。
 * ---------------------------------------------------------------- */
const PREFS = {
  theme: { attr: "data-theme", fallback: "system" },
  variant: { attr: "data-sidebar-variant", fallback: "inset" },
  collapsible: { attr: "data-collapsible", fallback: "icon" },
  sidebar: { attr: "data-sidebar-state", fallback: "expanded" },
  dir: { attr: "dir", fallback: "ltr" },
  font: { attr: "data-font", fallback: "system" },
};

const getPref = (name) => root.getAttribute(PREFS[name].attr) || PREFS[name].fallback;

function setPref(name, value) {
  const pref = PREFS[name];
  if (!pref || !value) return;
  if (value === pref.fallback && name !== "dir") root.removeAttribute(pref.attr);
  else root.setAttribute(pref.attr, value);
  store.set(name, value === pref.fallback ? null : value);
  syncPrefControls();
}

function setLayout(value) {
  setPref("collapsible", value === "full" ? "offcanvas" : "icon");
  setPref("sidebar", value === "default" ? "expanded" : "collapsed");
}

function currentPrefs() {
  const prefs = Object.fromEntries(Object.keys(PREFS).map((key) => [key, getPref(key)]));
  prefs.layout =
    prefs.collapsible === "offcanvas" ? "full" : prefs.sidebar === "collapsed" ? "compact" : "default";
  return prefs;
}

/** 同步即时生效的控件；withForms 时连同「提交才生效」的表单初值一起同步 */
function syncPrefControls(scope = document, withForms = false) {
  const prefs = currentPrefs();
  for (const input of within("input[data-pref]", scope)) {
    input.checked = input.value === prefs[input.dataset.pref];
  }
  for (const item of within("[role='menuitemradio'][data-set-theme]", scope)) {
    item.setAttribute("aria-checked", String(item.dataset.setTheme === prefs.theme));
  }
  if (!withForms) return;
  for (const el of within("[data-pref-sync]", scope)) {
    let value = prefs[el.dataset.prefSync];
    if (el.dataset.prefSync === "theme" && value === "system") {
      value = matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light";
    }
    if (el.type === "radio") el.checked = el.value === value;
    else el.value = value;
  }
}

on("change", "input[data-pref]", (_, input) => {
  if (input.dataset.pref === "layout") setLayout(input.value);
  else setPref(input.dataset.pref, input.value);
});
on("click", "[data-set-theme]", (_, item) => setPref("theme", item.dataset.setTheme));
on("click", "[data-prefs-reset]", () => {
  for (const name of ["theme", "variant", "collapsible", "sidebar", "dir"]) {
    setPref(name, PREFS[name].fallback);
  }
});

/* ------------------------------------------------------------------
 * 侧栏：桌面端折叠 / 展开；移动端由 popovertarget 原生打开抽屉
 * ---------------------------------------------------------------- */
function toggleSidebar() {
  if (mobileQuery.matches) {
    $("#wsk-sidebar")?.togglePopover();
    return;
  }
  setPref("sidebar", getPref("sidebar") === "collapsed" ? "expanded" : "collapsed");
}

on("click", "[data-sidebar-trigger]", (event) => {
  if (mobileQuery.matches) return;
  event.preventDefault();
  toggleSidebar();
});

// 图标栏状态下点折叠组：先展开侧栏再打开该组
on("click", ".wsk-sb-collapsible > summary", (event, summary) => {
  if (mobileQuery.matches || getPref("sidebar") !== "collapsed") return;
  event.preventDefault();
  setPref("sidebar", "expanded");
  summary.parentElement.open = true;
});

mobileQuery.addEventListener("change", () => {
  const sidebar = $("#wsk-sidebar");
  if (!mobileQuery.matches && sidebar?.matches(":popover-open")) sidebar.hidePopover();
});

/** 按 <body data-page> 标出当前导航项，并展开其所在折叠组；data-nav 可写多个页面名，空格分隔 */
function markCurrent(scope = document) {
  const page = document.body.dataset.page;
  for (const link of within("[data-nav]", scope)) {
    const current = link.dataset.nav.split(" ").includes(page);
    if (link.tagName === "OPTION") {
      link.selected = current;
      continue;
    }
    if (current) {
      link.setAttribute("aria-current", "page");
      link.closest("details")?.setAttribute("open", "");
    } else {
      link.removeAttribute("aria-current");
    }
  }
}

on("change", "[data-nav-select]", (_, select) => {
  location.href = select.value;
});

addEventListener(
  "scroll",
  () => $(".wsk-header")?.toggleAttribute("data-scrolled", scrollY > 10),
  { passive: true },
);

/* ------------------------------------------------------------------
 * 弹层定位：开关是原生的，这里只在打开后按触发按钮摆放位置
 * 弹层上可选 data-side="bottom|top|end"、data-align="start|center|end"
 * ---------------------------------------------------------------- */
const invokers = new WeakMap();

document.addEventListener(
  "click",
  (event) => {
    const invoker = event.target instanceof Element ? event.target.closest("[popovertarget]") : null;
    const pop = invoker && document.getElementById(invoker.getAttribute("popovertarget"));
    if (!pop) return;
    // 同一弹层由另一个触发按钮（如另一行的「⋯」）点开：先关掉，让原生切换在新位置重新打开
    const action = invoker.getAttribute("popovertargetaction") || "toggle";
    if (action === "toggle" && pop.matches(":popover-open") && invokers.get(pop) !== invoker) pop.hidePopover();
    invokers.set(pop, invoker);
  },
  true,
);

function place(pop) {
  const anchor = invokers.get(pop);
  const margin = 8;
  const gap = 4;
  const box = pop.getBoundingClientRect();
  let top = (innerHeight - box.height) / 2;
  let left = (innerWidth - box.width) / 2;

  if (anchor?.isConnected) {
    const a = anchor.getBoundingClientRect();
    const rtl = getComputedStyle(anchor).direction === "rtl";
    const side = pop.dataset.side || "bottom";
    const align = pop.dataset.align || "start";
    if ("matchWidth" in pop.dataset) pop.style.minWidth = `${a.width}px`;
    const width = pop.getBoundingClientRect().width;

    if (side === "end") {
      left = rtl ? a.left - width - gap : a.right + gap;
      if (!rtl && left + width > innerWidth - margin) left = a.left - width - gap;
      if (rtl && left < margin) left = a.right + gap;
      top = align === "end" ? a.bottom - box.height : a.top;
    } else {
      const below = a.bottom + gap;
      const above = a.top - box.height - gap;
      top = side === "top" ? above : below;
      if (side === "top" && above < margin) top = below;
      if (side !== "top" && below + box.height > innerHeight - margin && above >= margin) top = above;
      const start = rtl ? a.right - width : a.left;
      const end = rtl ? a.left : a.right - width;
      left = align === "center" ? a.left + (a.width - width) / 2 : align === "end" ? end : start;
    }
    left = Math.min(Math.max(margin, left), innerWidth - width - margin);
  }

  top = Math.min(Math.max(margin, top), innerHeight - box.height - margin);
  pop.style.top = `${Math.round(top)}px`;
  pop.style.left = `${Math.round(left)}px`;
  pop.dataset.placed = "";
}

const menuItems = (menu) =>
  $$("[role^='menuitem']:not(:disabled):not([aria-disabled='true'])", menu).filter(
    (item) => !item.hidden,
  );

// toggle 事件不冒泡，只能在捕获阶段统一接
document.addEventListener(
  "toggle",
  (event) => {
    const pop = event.target;
    if (!(pop instanceof HTMLElement) || !pop.classList.contains("wsk-pop")) return;
    if (event.newState !== "open") {
      delete pop.dataset.placed;
      return;
    }
    place(pop);
    if (pop.getAttribute("role") === "menu") menuItems(pop)[0]?.focus();
    else $("input:not([type='hidden'])", pop)?.focus();
  },
  true,
);

const replaceOpen = () => $$(".wsk-pop[data-placed]").forEach(place);
addEventListener("resize", replaceOpen);
addEventListener("scroll", replaceOpen, { capture: true, passive: true });

// 菜单：方向键 / Home / End 在项之间移动，选中后关闭
on("keydown", ".wsk-pop[role='menu']", (event, menu) => {
  const items = menuItems(menu);
  const index = items.indexOf(document.activeElement);
  const next = {
    ArrowDown: items[(index + 1) % items.length],
    ArrowUp: items[(index - 1 + items.length) % items.length],
    Home: items[0],
    End: items.at(-1),
  }[event.key];
  if (!next) return;
  event.preventDefault();
  next.focus();
});

on("click", ".wsk-pop [role^='menuitem']", (_, item) => {
  if (item.closest("[data-keep-open]")) return;
  item.closest(".wsk-pop")?.hidePopover();
});

/* ------------------------------------------------------------------
 * 对话框与抽屉：[data-dialog-open="id"] 打开，[data-dialog-close] 关闭，点遮罩关闭
 * 打开时会记下触发它的行（行菜单、批量栏），供编辑预填与删除确认使用
 * ---------------------------------------------------------------- */
const dialogContext = new WeakMap();

function rowFor(opener) {
  const pop = opener.closest(".wsk-pop");
  return (pop ? invokers.get(pop) : opener)?.closest("[data-row]") ?? null;
}

function fillForm(form, values) {
  for (const el of form.elements) {
    const key = el.name?.replace(/-(\w)/g, (_, c) => c.toUpperCase());
    if (!key || !(key in values)) continue;
    if (el.type === "radio" || el.type === "checkbox") el.checked = el.value === values[key];
    else el.value = values[key];
  }
}

function resetForm(form) {
  form.reset();
  for (const el of $$("[aria-invalid]", form)) el.removeAttribute("aria-invalid");
  for (const el of $$(".wsk-field-error", form)) el.textContent = "";
}

function openDialog(dialog, opener) {
  const collection = opener?.closest("[data-collection]") ?? null;
  const row = opener ? rowFor(opener) : null;
  const targets =
    opener && "bulk" in opener.dataset ? selectedRows(collection) : row ? [row] : [];
  dialogContext.set(dialog, { collection, targets });

  if (opener?.dataset.dialogMode) dialog.dataset.mode = opener.dataset.dialogMode;
  // 只属于某一模式的字段在另一模式下禁用，免得被校验
  for (const el of $$("fieldset[data-mode-create], fieldset[data-mode-edit]", dialog)) {
    el.disabled = !(`mode${dialog.dataset.mode === "edit" ? "Edit" : "Create"}` in el.dataset);
  }
  const form = $("form", dialog);
  if (form) {
    resetForm(form);
    if (dialog.dataset.mode === "edit" && row) fillForm(form, row.dataset);
  }
  for (const el of $$("[data-confirm-text]", dialog)) {
    el.textContent =
      targets.length > 1
        ? format(el.dataset.many, { count: targets.length })
        : format(el.dataset.one, targets[0]?.dataset);
  }
  dialog.showModal();
}

on("click", "[data-dialog-open]", (event, opener) => {
  const dialog = document.getElementById(opener.dataset.dialogOpen);
  if (!(dialog instanceof HTMLDialogElement)) return;
  event.preventDefault();
  openDialog(dialog, opener);
});

on("click", "[data-dialog-close]", (_, button) => button.closest("dialog")?.close());

on("click", "dialog.wsk-dialog", (event, dialog) => {
  if (event.target !== dialog) return;
  const r = dialog.getBoundingClientRect();
  const inside =
    event.clientX >= r.left && event.clientX <= r.right && event.clientY >= r.top && event.clientY <= r.bottom;
  if (!inside) dialog.close();
});

on("click", "[data-confirm-delete]", (_, button) => {
  const dialog = button.closest("dialog");
  const { collection, targets = [] } = dialogContext.get(dialog) ?? {};
  for (const row of targets) row.remove();
  dialog.close();
  if (collection) renderCollection(collection);
  toast(format(button.dataset.done || "已删除 {count} 项", { count: targets.length }));
});

/* ------------------------------------------------------------------
 * 轻提示：容器是 manual popover，每次重新显示以压在已打开的模态框之上
 * ---------------------------------------------------------------- */
const TOAST_ICONS = { success: "circle-check", info: "info", warning: "triangle-alert", danger: "circle-alert" };

function toast(title, { description = "", variant = "success", data } = {}) {
  let region = $(".wsk-toaster");
  if (!region) {
    region = document.createElement("section");
    region.className = "wsk-toaster";
    region.popover = "manual";
    region.setAttribute("aria-live", "polite");
    region.setAttribute("aria-label", "通知");
    document.body.append(region);
  }
  const item = document.createElement("div");
  item.className = "wsk-toast";
  item.dataset.variant = variant;
  item.setAttribute("role", "status");
  item.innerHTML = icon(TOAST_ICONS[variant] || "info");
  const body = document.createElement("div");
  body.className = "wsk-grow";
  const heading = document.createElement("div");
  heading.className = "wsk-toast-title";
  heading.textContent = title;
  body.append(heading);
  if (description) {
    const desc = document.createElement("div");
    desc.className = "wsk-toast-desc";
    desc.textContent = description;
    body.append(desc);
  }
  if (data) {
    const pre = document.createElement("pre");
    pre.textContent = JSON.stringify(data, null, 2);
    body.append(pre);
  }
  item.append(body);
  region.append(item);
  if (region.matches(":popover-open")) region.hidePopover();
  region.showPopover();
  setTimeout(() => {
    item.remove();
    if (!region.children.length && region.matches(":popover-open")) region.hidePopover();
  }, data ? 6000 : 4000);
}

on("click", "[data-toast]", (_, el) =>
  toast(el.dataset.toast, { variant: el.dataset.toastVariant, description: el.dataset.toastDesc }),
);

/* ------------------------------------------------------------------
 * 表单：原生约束校验 + 中文提示，错误写进同一 .wsk-field 里的 .wsk-field-error
 * 有脚本时才加 novalidate，无脚本时仍由浏览器校验
 * ---------------------------------------------------------------- */
const MESSAGES = {
  valueMissing: (el) => el.dataset.msgRequired || (el.type === "radio" ? "请选择一项" : "此项为必填项"),
  typeMismatch: (el) => (el.type === "email" ? "请输入有效的邮箱地址" : el.type === "url" ? "请输入有效的网址" : "格式不正确"),
  tooShort: (el) => `至少需要 ${el.minLength} 个字符`,
  tooLong: (el) => `最多 ${el.maxLength} 个字符`,
  patternMismatch: (el) => el.dataset.msgPattern || "格式不正确",
  customError: (el) => el.validationMessage,
};

function validateField(el) {
  if (!el.willValidate) return true;
  const form = el.form;
  if (el.dataset.match && form) {
    const other = form.elements.namedItem(el.dataset.match);
    el.setCustomValidity(other && el.value !== other.value ? "两次输入的密码不一致" : "");
  }
  const group = el.closest("[data-min-checked]");
  if (group && el.type === "checkbox") {
    const boxes = $$("input[type='checkbox']", group);
    const enough = boxes.filter((box) => box.checked).length >= Number(group.dataset.minChecked);
    boxes.forEach((box) => box.setCustomValidity(enough ? "" : group.dataset.msg || "至少选择一项"));
  }
  const valid = el.checkValidity();
  if (valid) el.removeAttribute("aria-invalid");
  else el.setAttribute("aria-invalid", "true");
  const error = el.closest(".wsk-field")?.querySelector(".wsk-field-error");
  if (error) {
    const key = Object.keys(MESSAGES).find((name) => el.validity[name]);
    error.textContent = valid ? "" : MESSAGES[key]?.(el) ?? el.validationMessage;
  }
  return valid;
}

function formValues(form) {
  const values = {};
  for (const [key, value] of new FormData(form)) {
    const field = form.elements.namedItem(key);
    let shown = value;
    if (value instanceof File) shown = value.name || "（未选择文件）";
    else if (field?.type === "password") shown = "••••••••";
    values[key] = key in values ? [].concat(values[key], shown) : shown;
  }
  return values;
}

on("submit", "form[data-form]", (event, form) => {
  event.preventDefault();
  let firstInvalid = null;
  for (const el of form.elements) {
    if (!validateField(el) && !firstInvalid) firstInvalid = el;
  }
  if (firstInvalid) {
    firstInvalid.focus();
    return;
  }
  if (form.dataset.redirect) {
    location.href = form.dataset.redirect;
    return;
  }
  const values = formValues(form);
  if (form.dataset.form === "appearance") {
    setPref("theme", values.theme);
    setPref("font", values.font);
  }
  form.closest("dialog")?.close();
  toast(form.dataset.success || "已提交以下数据：", { data: values });
});

on("input", "[aria-invalid='true']", (_, el) => validateField(el));
on("change", "[aria-invalid='true'], [data-min-checked] input", (_, el) => {
  if (el.form && $$("[aria-invalid]", el.form).length) validateField(el);
});

on("click", "[data-password-toggle]", (_, button) => {
  const input = button.parentElement.querySelector("input");
  const show = input.type === "password";
  input.type = show ? "text" : "password";
  button.setAttribute("aria-pressed", String(show));
  button.setAttribute("aria-label", show ? "隐藏密码" : "显示密码");
});

// 动态添加一行同构输入框（个人资料里的链接列表）
on("click", "[data-add-field]", (_, button) => {
  const list = document.getElementById(button.dataset.addField);
  const clone = list?.lastElementChild?.cloneNode(true);
  if (!clone) return;
  for (const input of $$("input", clone)) input.value = "";
  list.append(clone);
  $("input", clone)?.focus();
});

on("click", "[data-history-back]", (event) => {
  if (history.length > 1) {
    event.preventDefault();
    history.back();
  }
});

/* ------------------------------------------------------------------
 * 页签（WAI-ARIA：左右方向键、Home、End）
 * ---------------------------------------------------------------- */
function selectTab(tab, focus = false) {
  const list = tab.closest("[role='tablist']");
  for (const item of $$("[role='tab']", list)) {
    const selected = item === tab;
    item.setAttribute("aria-selected", String(selected));
    item.tabIndex = selected ? 0 : -1;
    const panel = document.getElementById(item.getAttribute("aria-controls"));
    if (panel) panel.hidden = !selected;
  }
  if (focus) tab.focus();
}

on("click", "[role='tab']", (_, tab) => selectTab(tab));
on("keydown", "[role='tablist']", (event, list) => {
  const tabs = $$("[role='tab']:not(:disabled)", list);
  const index = tabs.indexOf(document.activeElement);
  const step = getComputedStyle(list).direction === "rtl" ? -1 : 1;
  const next = {
    ArrowRight: tabs[(index + step + tabs.length) % tabs.length],
    ArrowLeft: tabs[(index - step + tabs.length) % tabs.length],
    Home: tabs[0],
    End: tabs.at(-1),
  }[event.key];
  if (!next) return;
  event.preventDefault();
  selectTab(next, true);
});

/* ------------------------------------------------------------------
 * 集合：表格与卡片流共用。结构契约：
 *   [data-collection]                 作用域（含控件、行、行菜单、批量栏）
 *   [data-rows] 或 <tbody>             行容器；行是任意 [data-row] 元素
 *   [data-empty]                      空态（放在行容器内时作排序插入锚点）
 * 控件：[data-filter-text="字段?"]、[data-facet="字段"]、[data-filter-select="字段"]、
 *   [data-sort-key]、[data-sort-select]、[data-filter-reset]、[data-facet-clear]、
 *   [data-page-size]、[data-page-nav]、[data-page-numbers]、[data-page-status]、[data-select-all]、
 *   [data-select-row]、[data-selection-status]、[data-bulk-bar]、[data-col-toggle]
 * [data-filter-select] 可以是 <select>，也可以是一组单选（只算选中的那个，值为空表示全部）。
 * 状态存在作用域的 dataset 上（page、sortBy、sortDir），可见可查。
 * ---------------------------------------------------------------- */
const rowsOf = (collection) => $$("[data-row]", collection);
const selectedRows = (collection) =>
  collection ? rowsOf(collection).filter((row) => $("[data-select-row]", row)?.checked) : [];

function renderCollection(collection) {
  const rows = rowsOf(collection);
  const host = $("[data-rows]", collection) || $("tbody", collection);
  const empty = $("[data-empty]", collection);
  const search = $("[data-filter-text]", collection);
  const text = (search?.value || "").trim().toLowerCase();
  const facets = {};
  for (const box of $$("[data-facet]:checked", collection)) {
    (facets[box.dataset.facet] ??= new Set()).add(box.value);
  }
  const selects = $$("[data-filter-select]", collection).filter(
    (control) => control.value && (control.type !== "radio" || control.checked),
  );

  const matches = new Set(
    rows.filter((row) => {
      const field = search?.dataset.filterText;
      const haystack = (field ? row.dataset[field] : row.textContent) || "";
      if (text && !haystack.toLowerCase().includes(text)) return false;
      for (const [key, values] of Object.entries(facets)) if (!values.has(row.dataset[key])) return false;
      for (const select of selects) if (row.dataset[select.dataset.filterSelect] !== select.value) return false;
      return true;
    }),
  );

  const { sortBy, sortDir } = collection.dataset;
  const ordered = [...rows].sort((a, b) =>
    sortBy && sortDir
      ? compare(a.dataset[sortBy], b.dataset[sortBy]) * (sortDir === "desc" ? -1 : 1)
      : a.dataset.index - b.dataset.index,
  );
  const anchor = empty?.parentElement === host ? empty : null;
  for (const row of ordered) host?.insertBefore(row, anchor);

  const visible = ordered.filter((row) => matches.has(row));
  const sizeControl = $("select[data-page-size]", collection);
  const size = Number(sizeControl?.value || collection.dataset.pageSize) || Infinity;
  const pages = Math.max(1, Math.ceil(visible.length / size));
  const page = Math.min(Math.max(1, Number(collection.dataset.page) || 1), pages);
  collection.dataset.page = page;
  for (const row of rows) row.hidden = true;
  visible.forEach((row, i) => {
    row.hidden = i < (page - 1) * size || i >= page * size;
  });
  if (empty) empty.hidden = visible.length > 0;
  collection.dataset.matched = visible.length;

  for (const el of $$("[data-page-status]", collection)) el.textContent = `第 ${page} / ${pages} 页`;
  for (const button of $$("[data-page-nav]", collection)) {
    const nav = button.dataset.pageNav;
    button.disabled = nav === "first" || nav === "prev" ? page === 1 : page === pages;
  }
  for (const host of $$("[data-page-numbers]", collection)) host.replaceChildren(...pageNumbers(page, pages));
  for (const badge of $$("[data-facet-count]", collection)) {
    const count = facets[badge.dataset.facetCount]?.size || 0;
    badge.textContent = count;
    badge.hidden = count === 0;
  }
  for (const el of $$("[data-facet-total]", collection)) {
    const [key, value] = el.dataset.facetTotal.split(":");
    el.textContent = rows.filter((row) => row.dataset[key] === value).length;
  }
  const filtered = Boolean(text || Object.keys(facets).length || selects.length);
  for (const button of $$("[data-filter-reset]", collection)) button.hidden = !filtered;
  for (const button of $$("[data-sort-key]", collection)) {
    const state =
      button.dataset.sortKey === sortBy && sortDir ? (sortDir === "asc" ? "ascending" : "descending") : "none";
    button.closest("th")?.setAttribute("aria-sort", state);
  }
  renderSelection(collection);
}

// 页码按钮：首页、末页、当前页前后各一页，其余折叠成省略号
function pageNumbers(page, pages) {
  const keep = new Set([1, pages, page - 1, page, page + 1]);
  const items = [];
  for (let n = 1; n <= pages; n++) {
    if (keep.has(n)) items.push(n);
    else if (items.at(-1) !== "…") items.push("…");
  }
  return items.map((n) => {
    if (n === "…") {
      const gap = document.createElement("span");
      gap.className = "wsk-pager-gap";
      gap.setAttribute("aria-hidden", "true");
      gap.textContent = "…";
      return gap;
    }
    const button = document.createElement("button");
    button.type = "button";
    button.className = "wsk-btn wsk-btn-ghost wsk-btn-icon";
    button.dataset.pageTo = n;
    button.textContent = n;
    button.setAttribute("aria-label", `第 ${n} 页`);
    if (n === page) button.setAttribute("aria-current", "page");
    return button;
  });
}

function renderSelection(collection) {
  const rows = rowsOf(collection);
  const selected = selectedRows(collection);
  const onPage = rows.filter((row) => !row.hidden);
  const checkedOnPage = onPage.filter((row) => $("[data-select-row]", row)?.checked).length;
  for (const all of $$("[data-select-all]", collection)) {
    all.checked = checkedOnPage > 0 && checkedOnPage === onPage.length;
    all.indeterminate = checkedOnPage > 0 && checkedOnPage < onPage.length;
  }
  for (const el of $$("[data-selection-status]", collection)) {
    el.textContent = `已选择 ${selected.length} / 共 ${collection.dataset.matched} 行`;
  }
  for (const bar of $$("[data-bulk-bar]", collection)) bar.hidden = selected.length === 0;
  for (const el of $$("[data-bulk-count]", collection)) el.textContent = selected.length;
}

function refresh(control, resetPage = true) {
  const collection = control.closest("[data-collection]");
  if (!collection) return;
  if (resetPage) collection.dataset.page = 1;
  renderCollection(collection);
}

on("input", "[data-filter-text]", (_, input) => refresh(input));
// 作用域自身也可带 data-page-size（默认每页行数），所以控件要限定为 select
on("change", "[data-facet], [data-filter-select], select[data-page-size]", (_, control) => refresh(control));

on("click", "[data-sort-key]", (_, button) => {
  const collection = button.closest("[data-collection]");
  const same = collection.dataset.sortBy === button.dataset.sortKey;
  const next = !same || !collection.dataset.sortDir ? "asc" : collection.dataset.sortDir === "asc" ? "desc" : "";
  collection.dataset.sortBy = next ? button.dataset.sortKey : "";
  collection.dataset.sortDir = next;
  renderCollection(collection);
});
on("change", "[data-sort-select]", (_, select) => {
  const collection = select.closest("[data-collection]");
  const [key = "", dir = ""] = select.value.split(":");
  collection.dataset.sortBy = key;
  collection.dataset.sortDir = dir;
  renderCollection(collection);
});

on("click", "[data-filter-reset]", (_, button) => {
  const collection = button.closest("[data-collection]");
  for (const input of $$("[data-filter-text]", collection)) input.value = "";
  for (const box of $$("[data-facet]", collection)) box.checked = false;
  for (const control of $$("[data-filter-select]", collection)) {
    if (control.type === "radio") control.checked = !control.value;
    else control.value = "";
  }
  refresh(button);
});
on("click", "[data-facet-clear]", (_, button) => {
  const collection = button.closest("[data-collection]");
  for (const box of $$(`[data-facet="${button.dataset.facetClear}"]`, collection)) box.checked = false;
  refresh(button);
});

on("click", "[data-page-nav]", (_, button) => {
  const collection = button.closest("[data-collection]");
  const page = Number(collection.dataset.page) || 1;
  collection.dataset.page =
    { first: 1, prev: page - 1, next: page + 1, last: Number.MAX_SAFE_INTEGER }[button.dataset.pageNav];
  renderCollection(collection);
});

on("click", "[data-page-to]", (_, button) => {
  const collection = button.closest("[data-collection]");
  collection.dataset.page = button.dataset.pageTo;
  renderCollection(collection);
  // 页码按钮整组重建过，把焦点还给新的当前页
  $("[data-page-to][aria-current]", collection)?.focus();
});

on("change", "[data-select-all]", (_, all) => {
  const collection = all.closest("[data-collection]");
  for (const row of rowsOf(collection).filter((r) => !r.hidden)) {
    const box = $("[data-select-row]", row);
    if (box) box.checked = all.checked;
  }
  renderSelection(collection);
});
on("change", "[data-select-row]", (_, box) => renderSelection(box.closest("[data-collection]")));
on("click", "[data-bulk-clear]", (_, button) => {
  const collection = button.closest("[data-collection]");
  for (const box of $$("[data-select-row]", collection)) box.checked = false;
  renderSelection(collection);
});
on("click", "[data-bulk-toast]", (_, button) => {
  const count = selectedRows(button.closest("[data-collection]")).length;
  toast(format(button.dataset.bulkToast, { count }), { variant: "info" });
});

on("change", "[data-col-toggle]", (_, box) => {
  const collection = box.closest("[data-collection]");
  for (const cell of $$(`[data-col="${box.dataset.colToggle}"]`, collection)) cell.hidden = !box.checked;
});

// 不需要对话框的行操作：复制、收藏等，直接提示
on("click", "[data-row-toast]", (_, item) => {
  const row = rowFor(item);
  toast(format(item.dataset.rowToast, row?.dataset), { variant: "info" });
});

// 应用卡片：连接 / 断开
on("click", "[data-toggle-connect]", (_, button) => {
  const row = button.closest("[data-row]");
  const connected = row.dataset.connected !== "true";
  row.dataset.connected = String(connected);
  button.classList.toggle("wsk-btn-connected", connected);
  button.textContent = connected ? "已连接" : "连接";
  toast(`${connected ? "已连接" : "已断开"}「${row.dataset.name}」`, { variant: "info" });
  refresh(button, false);
});

/* ------------------------------------------------------------------
 * 命令面板：⌘K / Ctrl+K 或 [data-command-open] 打开；输入过滤，方向键选择，回车执行
 * ---------------------------------------------------------------- */
let commandId = 0;

function setCommandActive(dialog, item) {
  for (const el of $$(".wsk-command-item[aria-selected='true']", dialog)) el.setAttribute("aria-selected", "false");
  const input = $("input", dialog);
  if (!item) {
    input.removeAttribute("aria-activedescendant");
    return;
  }
  item.setAttribute("aria-selected", "true");
  input.setAttribute("aria-activedescendant", item.id);
  item.scrollIntoView({ block: "nearest" });
}

function filterCommand(dialog, query) {
  const q = query.trim().toLowerCase();
  let first = null;
  for (const group of $$(".wsk-command-group", dialog)) {
    let any = false;
    for (const item of $$(".wsk-command-item", group)) {
      const haystack = `${item.textContent} ${item.dataset.keywords || ""}`.toLowerCase();
      item.hidden = Boolean(q) && !haystack.includes(q);
      if (!item.hidden) {
        any = true;
        first ??= item;
      }
    }
    group.hidden = !any;
  }
  $(".wsk-command-empty", dialog).hidden = Boolean(first);
  setCommandActive(dialog, first);
}

function openCommand() {
  const dialog = $("#wsk-command");
  if (!dialog || dialog.open) return;
  const input = $("input", dialog);
  input.value = "";
  filterCommand(dialog, "");
  dialog.showModal();
  input.focus();
}

on("click", "[data-command-open]", (event) => {
  event.preventDefault();
  openCommand();
});
on("input", "#wsk-command input", (_, input) => filterCommand(input.closest("dialog"), input.value));
on("pointermove", ".wsk-command-item", (_, item) => {
  if (item.getAttribute("aria-selected") !== "true") setCommandActive(item.closest("dialog"), item);
});
on("keydown", "#wsk-command", (event, dialog) => {
  const items = $$(".wsk-command-item", dialog).filter((item) => !item.hidden && !item.closest("[hidden]"));
  const active = $(".wsk-command-item[aria-selected='true']", dialog);
  const index = items.indexOf(active);
  if (event.key === "ArrowDown" || event.key === "ArrowUp") {
    event.preventDefault();
    const step = event.key === "ArrowDown" ? 1 : -1;
    setCommandActive(dialog, items[(index + step + items.length) % items.length]);
  } else if (event.key === "Enter" && active) {
    event.preventDefault();
    active.click();
  }
});
on("click", ".wsk-command-item", (_, item) => item.closest("dialog")?.close());

/* ------------------------------------------------------------------
 * 聊天：切换会话、移动端返回列表、发送消息
 * ---------------------------------------------------------------- */
on("click", "[data-chat-target]", (_, button) => {
  const chat = button.closest(".wsk-chat");
  for (const item of $$("[data-chat-target]", chat)) {
    item.setAttribute("aria-current", String(item === button));
  }
  for (const pane of $$("[data-chat-pane]", chat)) {
    pane.toggleAttribute("data-active", pane.dataset.chatPane === button.dataset.chatTarget);
  }
  chat.setAttribute("data-open", "");
});
on("click", "[data-chat-back]", (_, button) => button.closest(".wsk-chat")?.removeAttribute("data-open"));
on("submit", "form[data-chat-form]", (event, form) => {
  event.preventDefault();
  const input = $("input", form);
  const text = input.value.trim();
  if (!text) return;
  const bubble = document.createElement("div");
  bubble.className = "wsk-bubble wsk-bubble-me";
  const time = document.createElement("time");
  time.textContent = new Date().toLocaleTimeString("zh-CN", { hour: "2-digit", minute: "2-digit" });
  bubble.append(text, time);
  form.closest("[data-chat-pane]").querySelector(".wsk-chat-messages").append(bubble);
  input.value = "";
});

/* ------------------------------------------------------------------
 * 团队切换
 * ---------------------------------------------------------------- */
on("click", "[data-team]", (_, item) => {
  const button = $("[data-team-button]");
  if (!button) return;
  $("[data-team-name]", button).textContent = item.dataset.team;
  $("[data-team-plan]", button).textContent = item.dataset.plan;
  $("[data-team-logo] use", button)?.setAttribute("href", `icons.svg#i-${item.dataset.logo}`);
});

/* ------------------------------------------------------------------
 * 全局快捷键
 * ---------------------------------------------------------------- */
document.addEventListener("keydown", (event) => {
  if (!(event.metaKey || event.ctrlKey) || event.altKey) return;
  const key = event.key.toLowerCase();
  if (key === "k" && $("#wsk-command")) {
    event.preventDefault();
    openCommand();
  } else if (key === "b" && $(".wsk-sidebar")) {
    event.preventDefault();
    toggleSidebar();
  }
});

/* ------------------------------------------------------------------
 * 投票：[data-vote] 组里的 [data-vote-step="1|-1"] 按钮互斥，计数随之增减
 * ---------------------------------------------------------------- */
on("click", "[data-vote-step]", (_, button) => {
  const group = button.closest("[data-vote]");
  const buttons = $$("[data-vote-step]", group);
  const score = () =>
    buttons.reduce((sum, b) => sum + (b.getAttribute("aria-pressed") === "true" ? Number(b.dataset.voteStep) : 0), 0);
  const before = score();
  const pressed = button.getAttribute("aria-pressed") !== "true";
  for (const item of buttons) item.setAttribute("aria-pressed", String(item === button && pressed));
  const count = $("[data-vote-count]", group);
  if (count) count.textContent = Number(count.textContent) + score() - before;
});

/* ------------------------------------------------------------------
 * 本页目录：[data-scrollspy] 里的锚点链接，滚动时标出当前所在一节
 * ---------------------------------------------------------------- */
function spy(scope = document) {
  for (const nav of within("[data-scrollspy]", scope)) {
    const links = $$("a[href^='#']", nav);
    let current = links[0];
    for (const link of links) {
      const target = document.getElementById(decodeURIComponent(link.hash.slice(1)));
      if (target && target.getBoundingClientRect().top <= 120) current = link;
    }
    const page = document.scrollingElement;
    if (page.scrollTop > 0 && page.scrollTop + page.clientHeight >= page.scrollHeight - 2) current = links.at(-1);
    for (const link of links) {
      if (link === current) link.setAttribute("aria-current", "location");
      else link.removeAttribute("aria-current");
    }
  }
}
let spyQueued = false;
document.addEventListener(
  "scroll",
  () => {
    if (spyQueued) return;
    spyQueued = true;
    requestAnimationFrame(() => {
      spyQueued = false;
      spy();
    });
  },
  { capture: true, passive: true },
);

/* ------------------------------------------------------------------
 * 初始渲染（幂等）
 * ---------------------------------------------------------------- */
function mount(scope = document) {
  for (const form of within("form[data-form]", scope)) form.noValidate = true;
  markCurrent(scope);
  for (const item of within(".wsk-command-item", scope)) item.id ||= `wsk-command-${++commandId}`;
  for (const collection of within("[data-collection]", scope)) {
    rowsOf(collection).forEach((row, i) => {
      row.dataset.index ??= i;
    });
    renderCollection(collection);
  }
  syncPrefControls(scope, true);
  spy(scope);
}

window.wsk = { mount, toast, setPref };
mount();
