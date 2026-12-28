import { api, APIError, getStoredAdminKey, setStoredAdminKey } from "./api/client.js";
import { createSpinner } from "./components/icons.js";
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
  refreshing: false,
  pollTimer: null,
};

const els = {
  version: document.getElementById("hub-version"),
  mainNav: document.getElementById("main-nav"),
  logoutBtn: document.getElementById("logout-btn"),
  authGate: document.getElementById("auth-gate"),
  authForm: document.getElementById("auth-form"),
  authSubmitBtn: document.getElementById("auth-submit-btn"),
  adminKeyInput: document.getElementById("admin-key-input"),
  authError: document.getElementById("auth-error"),
  viewProfiles: document.getElementById("view-profiles"),
  viewKeys: document.getElementById("view-keys"),
};

async function loadHealthz() {
  try {
    const info = await api.healthz();
    if (info && info.version) {
      els.version.textContent = info.version.startsWith("v") ? info.version : `v${info.version}`;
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
      refreshing: state.refreshing,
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

async function refreshAll({ silent = false } = {}) {
  if (!state.authed) return;
  if (!silent) {
    state.refreshing = true;
    renderActiveView();
  }
  try {
    const [bResp, sResp, kResp] = await Promise.all([
      api.listBrowsers(),
      api.listSessions(),
      api.listKeys(),
    ]);
    state.browsers = (bResp && bResp.browsers) || [];
    state.sessions = (sResp && sResp.sessions) || [];
    state.keys = (kResp && kResp.keys) || [];
  } catch (err) {
    if (err instanceof APIError && (err.status === 401 || err.status === 403)) {
      setStoredAdminKey("");
      setAuthedUI(false);
      showToast("Admin Key 已失效，请重新登录", "error");
      return;
    }
    if (!silent) {
      showToast(`刷新失败: ${err.message}`, "error");
    }
  } finally {
    state.refreshing = false;
    if (state.authed) {
      renderActiveView();
    }
  }
}

function startPolling() {
  stopPolling();
  state.pollTimer = window.setInterval(() => {
    if (!document.hidden && state.authed && !document.querySelector(".modal-backdrop")) {
      refreshAll({ silent: true });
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

  els.authSubmitBtn.disabled = true;
  els.authSubmitBtn.replaceChildren(createSpinner(), document.createTextNode("验证中..."));

  try {
    await api.verifyAdminKey(key);
    setStoredAdminKey(key);
    setAuthedUI(true);
    await refreshAll({ silent: true });
  } catch (err) {
    els.authError.textContent = err.message || "Admin Key 验证失败";
    els.authError.classList.remove("hidden");
  } finally {
    els.authSubmitBtn.disabled = false;
    els.authSubmitBtn.textContent = "验证并进入";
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
    await refreshAll({ silent: true });
  } catch {
    setStoredAdminKey("");
    setAuthedUI(false);
  }
}

boot();
