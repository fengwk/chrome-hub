import { api } from "../api/client.js";
import { openModal, closeModal } from "../components/modal.js";
import { showToast } from "../components/toast.js";
import { openVNCViewer } from "./vnc.js";

function statusTone(status) {
  switch (status) {
    case "running":
      return "ok";
    case "starting":
      return "warn";
    case "error":
      return "danger";
    default:
      return "muted";
  }
}

function makeBadge(label, tone) {
  const span = document.createElement("span");
  span.className = `badge badge-${tone}`;
  const dot = document.createElement("span");
  dot.className = "badge-dot";
  const text = document.createTextNode(label);
  span.append(dot, text);
  return span;
}

function makeMetricCard(label, value) {
  const card = document.createElement("div");
  card.className = "metric-card";
  const l = document.createElement("div");
  l.className = "metric-label";
  l.textContent = label;
  const v = document.createElement("div");
  v.className = "metric-value";
  v.textContent = String(value);
  card.append(l, v);
  return card;
}

function makeButton(label, cls, onClick, disabled = false) {
  const btn = document.createElement("button");
  btn.type = "button";
  btn.className = cls;
  btn.textContent = label;
  btn.disabled = disabled;
  btn.addEventListener("click", onClick);
  return btn;
}

function openProfileFormModal(existing, onSaved) {
  const isEdit = Boolean(existing);
  openModal({
    title: isEdit ? `编辑 Profile · ${existing.id}` : "新建 Profile",
    renderBody: (body) => {
      const form = document.createElement("form");
      form.id = "profile-form";
      form.className = "form-stack";

      const row1 = document.createElement("div");
      row1.className = "form-row";

      const idField = buildField("Profile ID", "id", {
        value: existing ? existing.id : "",
        placeholder: "如 work / jimeng-jp",
        mono: true,
        required: true,
        disabled: isEdit,
        hint: "小写字母、数字与短横线（1-32 位）",
      });
      const nameField = buildField("显示名称", "name", {
        value: existing ? existing.name : "",
        placeholder: "如 主工作账号",
        required: true,
      });
      row1.append(idField.wrap, nameField.wrap);

      const descField = buildTextareaField("用途描述（供 Agent 选择 Profile）", "description", {
        value: existing ? existing.description : "",
        placeholder: "例如：已登录 ChatGPT Plus 与 Slack 绘图 Bot，日本节点",
      });

      const row2 = document.createElement("div");
      row2.className = "form-row";
      const tagsField = buildField("标签（逗号分隔）", "tags", {
        value: existing && existing.tags ? existing.tags.join(", ") : "",
        placeholder: "ai, jp, plus",
        mono: true,
      });
      const maxSessField = buildField("最大并发 Session", "maxSessions", {
        type: "number",
        value: existing ? String(existing.maxSessions) : "4",
        min: "1",
        max: "32",
        required: true,
        mono: true,
      });
      row2.append(tagsField.wrap, maxSessField.wrap);

      const proxyField = buildField("代理地址（可选，修改后需重启生效）", "proxy", {
        value: existing ? existing.proxy : "",
        placeholder: "http://127.0.0.1:7890 或 socks5://127.0.0.1:1080",
        mono: true,
      });

      const enabledRow = document.createElement("label");
      enabledRow.className = "checkbox-row";
      const enabledCb = document.createElement("input");
      enabledCb.type = "checkbox";
      enabledCb.name = "enabled";
      enabledCb.checked = existing ? Boolean(existing.enabled) : true;
      enabledRow.append(enabledCb, document.createTextNode("服务启动时自动拉起此 Profile"));

      let startNowCb = null;
      const startRow = document.createElement("label");
      if (!isEdit) {
        startRow.className = "checkbox-row";
        startNowCb = document.createElement("input");
        startNowCb.type = "checkbox";
        startNowCb.checked = true;
        startRow.append(startNowCb, document.createTextNode("创建后立即启动 Chrome"));
      }

      const errBox = document.createElement("div");
      errBox.className = "profile-error hidden";

      form.append(row1, descField.wrap, row2, proxyField.wrap, enabledRow);
      if (!isEdit) form.append(startRow);
      form.append(errBox);

      form.addEventListener("submit", async (ev) => {
        ev.preventDefault();
        errBox.classList.add("hidden");

        const tags = tagsField.input.value
          .split(",")
          .map((t) => t.trim())
          .filter(Boolean);
        const maxSessions = parseInt(maxSessField.input.value, 10) || 4;
        const payload = {
          name: nameField.input.value.trim(),
          description: descField.input.value.trim(),
          tags,
          maxSessions,
          proxy: proxyField.input.value.trim(),
          enabled: enabledCb.checked,
        };

        try {
          if (isEdit) {
            await api.updateBrowser(existing.id, payload);
            showToast(`已更新 Profile ${existing.id}`, "ok");
          } else {
            await api.createBrowser({
              id: idField.input.value.trim(),
              ...payload,
              start: Boolean(startNowCb && startNowCb.checked),
            });
            showToast(`已创建 Profile ${idField.input.value.trim()}`, "ok");
          }
          closeModal();
          await onSaved();
        } catch (err) {
          errBox.textContent = err.message;
          errBox.classList.remove("hidden");
        }
      });

      body.appendChild(form);
    },
    renderFooter: (foot) => {
      foot.append(
        makeButton("取消", "btn", closeModal),
        makeButton(isEdit ? "保存修改" : "创建 Profile", "btn btn-primary", () => {
          const form = document.getElementById("profile-form");
          if (form) form.requestSubmit();
        }),
      );
    },
  });
}

function buildField(labelText, name, opts = {}) {
  const wrap = document.createElement("div");
  wrap.className = "field";
  const label = document.createElement("label");
  label.textContent = labelText;
  const input = document.createElement("input");
  input.type = opts.type || "text";
  input.name = name;
  input.value = opts.value || "";
  if (opts.placeholder) input.placeholder = opts.placeholder;
  if (opts.mono) input.className = "mono";
  if (opts.required) input.required = true;
  if (opts.disabled) input.disabled = true;
  if (opts.min) input.min = opts.min;
  if (opts.max) input.max = opts.max;
  wrap.append(label, input);
  if (opts.hint) {
    const hint = document.createElement("div");
    hint.className = "field-hint";
    hint.textContent = opts.hint;
    wrap.appendChild(hint);
  }
  return { wrap, input };
}

function buildTextareaField(labelText, name, opts = {}) {
  const wrap = document.createElement("div");
  wrap.className = "field";
  const label = document.createElement("label");
  label.textContent = labelText;
  const input = document.createElement("textarea");
  input.name = name;
  input.rows = 2;
  input.value = opts.value || "";
  if (opts.placeholder) input.placeholder = opts.placeholder;
  wrap.append(label, input);
  return { wrap, input };
}

export function renderProfilesView(container, { browsers, sessions, onRefresh }) {
  container.innerHTML = "";

  const header = document.createElement("div");
  header.className = "section-header";

  const titleGroup = document.createElement("div");
  const title = document.createElement("h2");
  title.className = "section-title";
  title.textContent = "Browser Profiles";
  const sub = document.createElement("p");
  sub.className = "section-subtitle";
  sub.textContent = "每个 Profile 对应独立的 Chrome 用户目录、登录态与代理配置，可通过 VNC 人工登录。";
  titleGroup.append(title, sub);

  const actions = document.createElement("div");
  actions.className = "vnc-toolbar-group";
  actions.append(
    makeButton("刷新", "btn", onRefresh),
    makeButton("+ 新建 Profile", "btn btn-primary", () => openProfileFormModal(null, onRefresh)),
  );
  header.append(titleGroup, actions);
  container.appendChild(header);

  // Summary strip
  const runningCount = browsers.filter((b) => b.status === "running").length;
  const totalSessions = browsers.reduce((acc, b) => acc + (b.load ? b.load.sessions : 0), 0);
  const totalTabs = browsers.reduce((acc, b) => acc + (b.load ? b.load.tabs : 0), 0);
  const totalMem = browsers.reduce((acc, b) => acc + (b.load ? b.load.memoryMb : 0), 0);

  const summary = document.createElement("div");
  summary.className = "summary-grid";
  summary.append(
    makeMetricCard("运行中 / 总 Profile", `${runningCount} / ${browsers.length}`),
    makeMetricCard("活跃 Session", totalSessions),
    makeMetricCard("打开页面 Tab", totalTabs),
    makeMetricCard("Chrome 总内存", `${totalMem} MB`),
  );
  container.appendChild(summary);

  if (browsers.length === 0) {
    const empty = document.createElement("div");
    empty.className = "card empty-state";
    empty.textContent = "尚无 Profile。点击右上角「+ 新建 Profile」创建第一个浏览器实例。";
    container.appendChild(empty);
  } else {
    const grid = document.createElement("div");
    grid.className = "profile-grid";
    for (const p of browsers) {
      grid.appendChild(renderProfileCard(p, onRefresh));
    }
    container.appendChild(grid);
  }

  // Active Sessions table
  const sessHeader = document.createElement("div");
  sessHeader.className = "section-header";
  const sessTitle = document.createElement("h3");
  sessTitle.className = "section-title";
  sessTitle.style.fontSize = "17px";
  sessTitle.textContent = `活跃 Session (${sessions.length})`;
  sessHeader.appendChild(sessTitle);
  container.appendChild(sessHeader);

  if (sessions.length === 0) {
    const emptySess = document.createElement("div");
    emptySess.className = "card empty-state";
    emptySess.textContent = "当前没有活跃中的远程 Session。";
    container.appendChild(emptySess);
  } else {
    const wrap = document.createElement("div");
    wrap.className = "table-wrap";
    const table = document.createElement("table");
    const thead = document.createElement("thead");
    const hr = document.createElement("tr");
    for (const col of ["Profile", "Session", "剩余空闲时间", "操作"]) {
      const th = document.createElement("th");
      th.textContent = col;
      hr.appendChild(th);
    }
    thead.appendChild(hr);

    const tbody = document.createElement("tbody");
    for (const s of sessions) {
      const tr = document.createElement("tr");
      const c1 = document.createElement("td");
      c1.className = "mono";
      c1.textContent = s.browser;
      const c2 = document.createElement("td");
      c2.className = "mono";
      c2.textContent = s.name;
      const c3 = document.createElement("td");
      c3.className = "mono";
      c3.textContent = `${s.idleRemainingSeconds}s`;
      const c4 = document.createElement("td");
      c4.appendChild(
        makeButton("强制关闭", "btn btn-sm btn-danger", async () => {
          try {
            await api.stopSession(s.browser, s.name);
            showToast(`已关闭 Session ${s.browser}/${s.name}`, "ok");
            await onRefresh();
          } catch (err) {
            showToast(err.message, "error");
          }
        }),
      );
      tr.append(c1, c2, c3, c4);
      tbody.appendChild(tr);
    }
    table.append(thead, tbody);
    wrap.appendChild(table);
    container.appendChild(wrap);
  }
}

function renderProfileCard(p, onRefresh) {
  const card = document.createElement("article");
  card.className = "profile-card";

  const head = document.createElement("div");
  head.className = "profile-head";
  const left = document.createElement("div");
  const name = document.createElement("h3");
  name.className = "profile-name";
  name.textContent = p.name;
  const idLine = document.createElement("div");
  idLine.className = "profile-id";
  idLine.textContent = p.id;
  left.append(name, idLine);
  head.append(left, makeBadge(p.status, statusTone(p.status)));

  const desc = document.createElement("p");
  desc.className = "profile-desc";
  desc.textContent = p.description || "未填写用途描述";

  card.append(head, desc);

  if (p.tags && p.tags.length > 0) {
    const tagRow = document.createElement("div");
    tagRow.className = "tag-row";
    for (const t of p.tags) {
      const tag = document.createElement("span");
      tag.className = "tag";
      tag.textContent = `#${t}`;
      tagRow.appendChild(tag);
    }
    card.appendChild(tagRow);
  }

  const load = p.load || { sessions: 0, maxSessions: p.maxSessions, tabs: 0, memoryMb: 0 };
  const loadGrid = document.createElement("div");
  loadGrid.className = "load-grid";
  loadGrid.append(
    makeLoadCell("Sessions", `${load.sessions} / ${load.maxSessions}`),
    makeLoadCell("Tabs", String(load.tabs)),
    makeLoadCell("Memory", `${load.memoryMb} MB`),
  );
  card.appendChild(loadGrid);

  const meta = document.createElement("div");
  meta.className = "profile-meta";
  meta.textContent = `代理: ${p.proxy || "直连"} · 自启: ${p.enabled ? "是" : "否"}`;
  card.appendChild(meta);

  if (p.lastError) {
    const errEl = document.createElement("div");
    errEl.className = "profile-error";
    errEl.textContent = p.lastError;
    card.appendChild(errEl);
  }

  const isRunning = p.status === "running";
  const actions = document.createElement("div");
  actions.className = "profile-actions";

  actions.appendChild(
    makeButton("VNC 登录", "btn btn-sm btn-primary", () => openVNCViewer(p), !isRunning),
  );

  if (isRunning) {
    actions.appendChild(
      makeButton("重启", "btn btn-sm", async () => {
        try {
          await api.restartBrowser(p.id);
          showToast(`已重启 ${p.id}`, "ok");
          await onRefresh();
        } catch (err) {
          showToast(err.message, "error");
        }
      }),
    );
    actions.appendChild(
      makeButton("停止", "btn btn-sm", async () => {
        try {
          await api.stopBrowser(p.id);
          showToast(`已停止 ${p.id}`, "ok");
          await onRefresh();
        } catch (err) {
          showToast(err.message, "error");
        }
      }),
    );
  } else {
    actions.appendChild(
      makeButton("启动", "btn btn-sm", async () => {
        try {
          await api.startBrowser(p.id);
          showToast(`已启动 ${p.id}`, "ok");
          await onRefresh();
        } catch (err) {
          showToast(err.message, "error");
        }
      }),
    );
  }

  actions.appendChild(
    makeButton("编辑", "btn btn-sm", () => openProfileFormModal(p, onRefresh)),
  );
  actions.appendChild(
    makeButton("删除", "btn btn-sm btn-danger", async () => {
      if (!window.confirm(`确认删除 Profile "${p.id}"？运行中的实例将被停止。`)) return;
      try {
        await api.deleteBrowser(p.id);
        showToast(`已删除 ${p.id}`, "ok");
        await onRefresh();
      } catch (err) {
        showToast(err.message, "error");
      }
    }),
  );

  card.appendChild(actions);
  return card;
}

function makeLoadCell(label, value) {
  const cell = document.createElement("div");
  const l = document.createElement("div");
  l.className = "load-cell-label";
  l.textContent = label;
  const v = document.createElement("div");
  v.className = "load-cell-value";
  v.textContent = value;
  cell.append(l, v);
  return cell;
}
