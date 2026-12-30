const ADMIN_KEY_STORAGE = "chrome-hub-admin-key";

export function getStoredAdminKey() {
  try {
    return sessionStorage.getItem(ADMIN_KEY_STORAGE) || "";
  } catch {
    return "";
  }
}

export function setStoredAdminKey(key) {
  try {
    if (key) {
      sessionStorage.setItem(ADMIN_KEY_STORAGE, key);
    } else {
      sessionStorage.removeItem(ADMIN_KEY_STORAGE);
    }
  } catch {
    // Ignore storage quota errors in restricted frames.
  }
}

export class APIError extends Error {
  constructor(status, code, message) {
    super(message || `HTTP ${status}`);
    this.status = status;
    this.code = code || "internal_error";
  }
}

async function request(method, path, body, { auth = true, adminKey = "", signal } = {}) {
  const headers = {};
  if (auth) {
    const key = adminKey || getStoredAdminKey();
    if (key) {
      headers["Authorization"] = `Bearer ${key}`;
    }
  }
  const init = { method, headers, signal };
  if (body !== undefined) {
    headers["Content-Type"] = "application/json";
    init.body = JSON.stringify(body);
  }

  const resp = await fetch(path, init);
  const text = await resp.text();
  let data = null;
  if (text) {
    try {
      data = JSON.parse(text);
    } catch {
      data = null;
    }
  }
  if (!resp.ok) {
    const msg = (data && data.error) || text || `HTTP ${resp.status}`;
    const code = (data && data.code) || "internal_error";
    throw new APIError(resp.status, code, msg);
  }
  return data;
}

export const api = {
  healthz: () => request("GET", "/healthz", undefined, { auth: false }),

  verifyAdminKey: (key) => request("GET", "/v1/admin/browsers", undefined, { auth: true, adminKey: key }),

  listBrowsers: () => request("GET", "/v1/admin/browsers"),
  createBrowser: (payload) => request("POST", "/v1/admin/browsers", payload),
  updateBrowser: (id, payload) => request("PUT", `/v1/admin/browsers/${encodeURIComponent(id)}`, payload),
  deleteBrowser: (id) => request("DELETE", `/v1/admin/browsers/${encodeURIComponent(id)}`),
  startBrowser: (id) => request("POST", `/v1/admin/browsers/${encodeURIComponent(id)}/start`),
  stopBrowser: (id) => request("POST", `/v1/admin/browsers/${encodeURIComponent(id)}/stop`),
  restartBrowser: (id) => request("POST", `/v1/admin/browsers/${encodeURIComponent(id)}/restart`),

  issueVNCTicket: (id, { signal } = {}) =>
    request("POST", `/v1/admin/browsers/${encodeURIComponent(id)}/vnc/ticket`, undefined, { signal }),

  listSessions: (browser = "") => {
    const q = browser ? `?browser=${encodeURIComponent(browser)}` : "";
    return request("GET", `/v1/sessions${q}`);
  },
  stopSession: (browser, session) =>
    request("DELETE", `/v1/browsers/${encodeURIComponent(browser)}/sessions/${encodeURIComponent(session)}`),

  listKeys: () => request("GET", "/v1/admin/keys"),
  createKey: (payload) => request("POST", "/v1/admin/keys", payload),
  updateKey: (id, payload) => request("PUT", `/v1/admin/keys/${encodeURIComponent(id)}`, payload),
  deleteKey: (id) => request("DELETE", `/v1/admin/keys/${encodeURIComponent(id)}`),

  getSetting: (key) => request("GET", `/v1/admin/settings/${encodeURIComponent(key)}`),
  putSetting: (key, value) => request("PUT", `/v1/admin/settings/${encodeURIComponent(key)}`, { value }),
};
