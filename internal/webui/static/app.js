import { api, APIError, getStoredAdminKey, setStoredAdminKey } from "./api/client.js";
import { initThemeSwitcher } from "./components/theme.js";
import { showToast } from "./components/toast.js";
import { renderProfilesView } from "./features/profiles.js";
import { renderKeysView } from "./features/keys.js";

const POLL_INTERVAL_MS = 5000;

const state = {
  authed: false,
  activeView: "profiles",
  browsers: [],
  sessions: [],
  keys: [],
  pollTimer: null,
};

const els = {
  version: document.getElementById("hub-version"),
  mainNav: document.getElementById("main-nav"),
  themeSwitcher: document.getElementById("theme-switcher"),
  logoutBtn: document.getElementById("logout-btn"),
  authGate: document.getElementById("auth-gate"),
  authForm: document.getElementById("auth-form"),
  adminKeyInput: document.getElementById("admin-key-input"),
  authError: document.getElementById("auth-error"),
  viewProfiles: document.getElementById("view-profiles"),
  viewKeys: document.getElementById("view-keys"),
};

initThemeSwitcher(els.themeSwitcher);

async function loadHealthz() {
  try {
    const info = await api.healthz();
    if (info && info.version) {
      els.version.textContent = `v${info.version}`;
    }
  } catch {
    // Non-fatal.
  }
}

function setAuthedUI(authed) {
  state.authed = authed;
  els.authGate.classList.toggle("hidden", authed);
  els.mainNav.classList.toggle("hidden", !authed);
  els.logoutBtn.classList.toggle("hidden", !authed);
  if (!authed) {
    els.viewProfiles.classList.add("hidden");
    els.viewKeys.classList.add("hidden");
    stopPolling();
  } else {
    renderActiveView();
    startPolling();
  }
}

function renderActiveView() {
  if (!state.authed) return;
  for (const btn of els.mainNav.querySelectorAll("[data-view]")) {
    btn.classList.toggle("active", btn.dataset.view === state.activeView);
  }
  els.viewProfiles.classList.toggle("hidden", state.activeView !== "profiles");
  els.viewKeys.classList.toggle("hidden", state.activeView !== "keys");

  if (state.activeView === "profiles") {
    renderProfilesView(els.viewProfiles, {
      browsers: state.browsers,
      sessions: state.sessions,
      onRefresh: refreshAll,
    });
  } else {
    renderKeysView(els.viewKeys, {
      keys: state.keys,
      browsers: state.browsers,
      onRefresh: refreshAll,
    });
  }
}

async function refreshAll() {
  if (!state.authed) return;
  try {
    const [bResp, sResp, kResp] = await Promise.all([
      api.listBrowsers(),
      api.listSessions(),
      api.listKeys(),
    ]);
    state.browsers = (bResp && bResp.browsers) || [];
    state.sessions = (sResp && sResp.sessions) || [];
    state.keys = (kResp && kResp.keys) || [];
    renderActiveView();
  } catch (err) {
    if (err instanceof APIError && (err.status === 401 || err.status === 403)) {
      setStoredAdminKey("");
      setAuthedUI(false);
      showToast("Admin Key 已失效，请重新登录", "error");
      return;
    }
    showToast(`刷新失败: ${err.message}`, "error");
  }
}

function startPolling() {
  stopPolling();
  state.pollTimer = window.setInterval(() => {
    if (!document.hidden && state.authed && !document.querySelector(".modal-backdrop")) {
      refreshAll();
    }
  }, POLL_INTERVAL_MS);
}

function stopPolling() {
  if (state.pollTimer) {
    window.clearInterval(state.pollTimer);
    state.pollTimer = null;
  }
}

els.mainNav.addEventListener("click", (ev) => {
  const btn = ev.target.closest("[data-view]");
  if (!btn) return;
  state.activeView = btn.dataset.view;
  renderActiveView();
});

els.logoutBtn.addEventListener("click", () => {
  setStoredAdminKey("");
  els.adminKeyInput.value = "";
  setAuthedUI(false);
});

els.authForm.addEventListener("submit", async (ev) => {
  ev.preventDefault();
  els.authError.classList.add("hidden");
  const key = els.adminKeyInput.value.trim();
  if (!key) return;
  try {
    await api.verifyAdminKey(key);
    setStoredAdminKey(key);
    setAuthedUI(true);
    await refreshAll();
  } catch (err) {
    els.authError.textContent = err.message || "Admin Key 验证失败";
    els.authError.classList.remove("hidden");
  }
});

async function boot() {
  await loadHealthz();
  const existing = getStoredAdminKey();
  if (!existing) {
    setAuthedUI(false);
    return;
  }
  try {
    await api.verifyAdminKey(existing);
    setAuthedUI(true);
    await refreshAll();
  } catch {
    setStoredAdminKey("");
    setAuthedUI(false);
  }
}

boot();
