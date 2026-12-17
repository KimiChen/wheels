// Behaviour shared by every page: the theme switch, dialog dismissal and
// press feedback on touch. Every listener is bound once, on `document`, so a
// control rendered later needs no wiring of its own.

const root = document.documentElement;
root.dataset.js = "true";

const closest = (event, selector) =>
  event.target instanceof Element ? event.target.closest(selector) : null;

/* ------------------------------------------------------------------- theme */

const THEME_KEY = "web-standard-kit-theme";
// system -> light -> dark -> system. "system" is the absence of [data-theme]:
// the stylesheet's light-dark() tokens then follow the system on their own,
// so no matchMedia listener is needed here.
const THEME_ORDER = ["system", "light", "dark"];
const THEME_LABELS = {
  system: "主题：跟随系统，切换到浅色",
  light: "主题：浅色，切换到深色",
  dark: "主题：深色，切换到跟随系统",
};

function currentTheme() {
  const value = root.dataset.theme;
  return value === "light" || value === "dark" ? value : "system";
}

function syncThemeButtons() {
  const label = THEME_LABELS[currentTheme()];
  document.querySelectorAll("[data-theme-toggle]").forEach((button) => {
    button.setAttribute("aria-label", label);
    button.setAttribute("title", label);
  });
}

function applyTheme(nextTheme) {
  if (nextTheme === "system") delete root.dataset.theme;
  else root.dataset.theme = nextTheme;
  syncThemeButtons();
  try {
    if (nextTheme === "system") localStorage.removeItem(THEME_KEY);
    else localStorage.setItem(THEME_KEY, nextTheme);
  } catch {
    // The selected theme still applies to the current page.
  }
}

document.addEventListener("click", (event) => {
  if (closest(event, "[data-theme-toggle]")) {
    const index = THEME_ORDER.indexOf(currentTheme());
    applyTheme(THEME_ORDER[(index + 1) % THEME_ORDER.length]);
  }
});

/* ------------------------------------------------------------------ dialog */

document.addEventListener("click", (event) => {
  closest(event, "[data-dialog-close]")?.closest("dialog")?.close();
  // A click landing on the <dialog> itself is a click on its backdrop.
  if (event.target instanceof HTMLDialogElement) event.target.close();
});

/* ---------------------------------------------------------- press feedback */

const PRESS_TARGETS = [
  ".wsk-panel:not(form)",
  ".wsk-auth-card:not(form)",
  ".wsk-empty-state",
  ".wsk-table-wrap",
].join(",");

const INTERACTIVE =
  "button, input, select, textarea, a, [role='button'], [role='link']";

document.addEventListener(
  "pointerdown",
  (event) => {
    if (event.pointerType === "mouse") return;
    const target = closest(event, PRESS_TARGETS);
    if (target && !event.target.closest(INTERACTIVE)) {
      target.classList.add("wsk-is-pressed");
    }
  },
  { passive: true },
);

const releasePress = (event) =>
  closest(event, PRESS_TARGETS)?.classList.remove("wsk-is-pressed");
document.addEventListener("pointerup", releasePress, { passive: true });
document.addEventListener("pointercancel", releasePress, { passive: true });
// pointerleave does not bubble; pointerout does, so check the pointer really
// left the pressed element rather than moving between its children.
document.addEventListener(
  "pointerout",
  (event) => {
    const target = closest(event, PRESS_TARGETS);
    if (target && !target.contains(event.relatedTarget)) {
      target.classList.remove("wsk-is-pressed");
    }
  },
  { passive: true },
);

if (document.readyState === "loading") {
  document.addEventListener("DOMContentLoaded", syncThemeButtons, { once: true });
} else {
  syncThemeButtons();
}
