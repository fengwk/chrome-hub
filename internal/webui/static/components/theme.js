const THEME_KEY = "chrome-hub-theme";
const VALID = new Set(["light", "dark", "system"]);

function getPreference() {
  try {
    const v = localStorage.getItem(THEME_KEY);
    return VALID.has(v) ? v : "system";
  } catch {
    return "system";
  }
}

function resolveTheme(pref) {
  if (pref === "light" || pref === "dark") {
    return pref;
  }
  const prefersDark =
    window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches;
  return prefersDark ? "dark" : "light";
}

function applyTheme(pref, container) {
  document.documentElement.setAttribute("data-theme", resolveTheme(pref));
  if (!container) return;
  for (const btn of container.querySelectorAll("[data-theme-pref]")) {
    btn.classList.toggle("active", btn.dataset.themePref === pref);
  }
}

export function initThemeSwitcher(container) {
  let current = getPreference();
  applyTheme(current, container);

  if (container) {
    container.addEventListener("click", (ev) => {
      const btn = ev.target.closest("[data-theme-pref]");
      if (!btn) return;
      const next = btn.dataset.themePref;
      if (!VALID.has(next)) return;
      current = next;
      try {
        localStorage.setItem(THEME_KEY, next);
      } catch {
        // Ignore storage failures.
      }
      applyTheme(current, container);
    });
  }

  if (window.matchMedia) {
    const mq = window.matchMedia("(prefers-color-scheme: dark)");
    const onChange = () => {
      if (current === "system") {
        applyTheme(current, container);
      }
    };
    if (mq.addEventListener) {
      mq.addEventListener("change", onChange);
    }
  }
}
