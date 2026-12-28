import { api } from "../api/client.js";
import { createIcon, createSpinner } from "../components/icons.js";
import { openModal, closeModal } from "../components/modal.js";
import { createTagInput } from "../components/tag-input.js";
import { showToast } from "../components/toast.js";
import { openVNCViewer } from "./vnc.js";

// Per-profile in-flight action map so UI keeps unmistakable feedback across re-renders.
const busyProfiles = new Map();

const BUSY_LABELS = {
  restarting: "重启中...",
  starting: "启动中...",
  stopping: "停止中...",
  deleting: "删除中...",
};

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
  span.append(dot, document.createTextNode(label));
  return span;
}

function makeMetricCard(iconName, label, value) {
  const card = document.createElement("div");
  card.className = "metric-card";

  const iconBox = document.createElement("div");
  iconBox.className = "metric-icon";
  iconBox.appendChild(createIcon(iconName, "icon"));

  const body = document.createElement("div");
  body.className = "metric-body";
  const l = document.createElement("div");
  l.className = "metric-label";
  l.textContent = label;
  const v = document.createElement("div");
  v.className = "metric-value";
  v.textContent = String(value);
  body.append(l, v);

  card.append(iconBox, body);
  return card;
}

function makeButton(label, cls, onClick, { disabled = false, icon = "", loading = false, title = "" } = {}) {
  const btn = document.createElement("button");
  btn.type = "button";
  btn.className = cls;
  btn.disabled = disabled || loading;
  if (title) btn.title = title;
  if (loading) {
    btn.appendChild(createSpinner());
  } else if (icon) {
    btn.appendChild(createIcon(icon, "icon icon-sm"));
  }
  if (label) {
    btn.appendChild(document.createTextNode(label));
  }
  btn.addEventListener("click", onClick);
  return btn;
}

function openProfileFormModal(existing, onSaved) {
  const isEdit = Boolean(existing);
  let submitBtn = null;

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
        placeholder: isEdit ? "显示名称" : "留空默认同 Profile ID",
        required: isEdit,
      });
      row1.append(idField.wrap, nameField.wrap);

      const descField = buildTextareaField("用途描述（供 Agent 选择 Profile）", "description", {
        value: existing ? existing.description : "",
        placeholder: "例如：已登录 ChatGPT Plus 与 Slack 绘图 Bot，日本节点",
      });

      const tagsWrap = document.createElement("div");
      tagsWrap.className = "field";
      const tagsLabel = document.createElement("label");
      tagsLabel.textContent = "标签（供代码/CLI 按标签检索 Profile）";
      const tagInput = createTagInput({
        initialTags: existing && existing.tags ? existing.tags : [],
        placeholder: "输入标签后按 Enter 或逗号添加，如 chatgpt-agent",
      });
      const tagsHint = document.createElement("div");
      tagsHint.className = "field-hint";
      tagsHint.textContent = "按 Enter / 逗号添加，Backspace 删除最后一个；可通过 chrome-hub-cli browsers --tag 筛选";
      tagsWrap.append(tagsLabel, tagInput.element, tagsHint);

      const row2 = document.createElement("div");
      row2.className = "form-row";
      const proxyField = buildField("代理地址（可选，修改后需重启生效）", "proxy", {
        value: existing ? existing.proxy : "",
        placeholder: "http://127.0.0.1:7890 或 socks5://127.0.0.1:1080",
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
      row2.append(proxyField.wrap, maxSessField.wrap);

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

      form.append(row1, descField.wrap, tagsWrap, row2, enabledRow);
      if (!isEdit) form.append(startRow);
      form.append(errBox);

      form.addEventListener("submit", async (ev) => {
        ev.preventDefault();
        errBox.classList.add("hidden");

        const idVal = idField.input.value.trim();
        const nameVal = nameField.input.value.trim() || idVal;
        const maxSessions = parseInt(maxSessField.input.value, 10) || 4;
        const payload = {
          name: nameVal,
          description: descField.input.value.trim(),
          tags: tagInput.getValues(),
          maxSessions,
          proxy: proxyField.input.value.trim(),
          enabled: enabledCb.checked,
        };

        if (submitBtn) {
          submitBtn.disabled = true;
          submitBtn.replaceChildren(
            createSpinner(),
            document.createTextNode(isEdit ? "保存中..." : "创建中..."),
          );
        }

        try {
          if (isEdit) {
            await api.updateBrowser(existing.id, payload);
            showToast(`已更新 Profile ${existing.id}`, "ok");
          } else {
            await api.createBrowser({
              id: idVal,
              ...payload,
              start: Boolean(startNowCb && startNowCb.checked),
            });
            showToast(`已创建 Profile ${idVal}`, "ok");
          }
          closeModal();
          await onSaved({ silent: true });
        } catch (err) {
          errBox.textContent = err.message;
          errBox.classList.remove("hidden");
          if (submitBtn) {
            submitBtn.disabled = false;
            submitBtn.textContent = isEdit ? "保存修改" : "创建 Profile";
          }
        }
      });

      body.appendChild(form);
    },
    renderFooter: (foot) => {
      submitBtn = makeButton(isEdit ? "保存修改" : "创建 Profile", "btn btn-primary", () => {
        const form = document.getElementById("profile-form");
        if (form) form.requestSubmit();
      });
      foot.append(makeButton("取消", "btn", closeModal), submitBtn);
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

export function renderProfilesView(container, { browsers, sessions, refreshing = false, onRefresh }) {
  container.innerHTML = "";

  const header = document.createElement("div");
  header.className = "section-header";

  const titleGroup = document.createElement("div");
  const title = document.createElement("h2");
  title.className = "section-title";
  title.textContent = "Browser Profiles";
  const sub = document.createElement("p");
  sub.className = "section-subtitle";
  sub.textContent = "独立 Chrome 用户目录、代理与远程登录态管理";
  titleGroup.append(title, sub);

  const actions = document.createElement("div");
  actions.className = "action-group";
  actions.append(
    makeButton(refreshing ? "刷新中..." : "刷新", "btn", () => onRefresh(), {
      icon: "refresh",
      loading: refreshing,
    }),
    makeButton("新建 Profile", "btn btn-primary", () => openProfileFormModal(null, onRefresh), {
      icon: "plus",
    }),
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
    makeMetricCard("monitor", "运行中 / 总 Profile", `${runningCount} / ${browsers.length}`),
    makeMetricCard("layers", "活跃 Session", totalSessions),
    makeMetricCard("window", "打开页面 Tab", totalTabs),
    makeMetricCard("cpu", "Chrome 内存", `${totalMem} MB`),
  );
  container.appendChild(summary);

  if (browsers.length === 0) {
    const empty = document.createElement("div");
    empty.className = "card empty-state";
    empty.textContent = "尚无 Profile，点击右上角「新建 Profile」创建第一个浏览器实例。";
    container.appendChild(empty);
  } else {
    const grid = document.createElement("div");
    grid.className = "profile-grid";
    for (const p of browsers) {
      grid.appendChild(renderProfileCard(p, { browsers, sessions, refreshing, onRefresh, container }));
    }
    container.appendChild(grid);
  }

  // Active Sessions: compact quiet bar when empty, full table when active sessions exist.
  if (sessions.length === 0) {
    const strip = document.createElement("div");
    strip.className = "sessions-strip";
    const stripLeft = document.createElement("span");
    stripLeft.className = "sessions-strip-title";
    stripLeft.append(createIcon("layers", "icon icon-sm"), document.createTextNode("活跃 Session"));
    const stripRight = document.createElement("span");
    stripRight.textContent = "当前无远程执行中的 Session";
    strip.append(stripLeft, stripRight);
    container.appendChild(strip);
    return;
  }

  const sessHeader = document.createElement("div");
  sessHeader.className = "section-header";
  sessHeader.style.marginBottom = "12px";
  const sessTitle = document.createElement("h3");
  sessTitle.className = "section-title section-title-sm";
  sessTitle.textContent = `活跃 Session (${sessions.length})`;
  sessHeader.appendChild(sessTitle);
  container.appendChild(sessHeader);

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
    const stopBtn = makeButton("强制关闭", "btn btn-sm btn-danger", async () => {
      stopBtn.disabled = true;
      stopBtn.replaceChildren(createSpinner(), document.createTextNode("关闭中..."));
      try {
        await api.stopSession(s.browser, s.name);
        showToast(`已关闭 Session ${s.browser}/${s.name}`, "ok");
        await onRefresh({ silent: true });
      } catch (err) {
        showToast(err.message, "error");
        stopBtn.disabled = false;
        stopBtn.textContent = "强制关闭";
      }
    });
    c4.appendChild(stopBtn);
    tr.append(c1, c2, c3, c4);
    tbody.appendChild(tr);
  }
  table.append(thead, tbody);
  wrap.appendChild(table);
  container.appendChild(wrap);
}

function renderProfileCard(p, ctx) {
  const { onRefresh } = ctx;
  const busyAction = busyProfiles.get(p.id) || "";
  const isBusy = Boolean(busyAction);

  const runAction = async (actionKey, fn, okMessage) => {
    if (busyProfiles.has(p.id)) return;
    busyProfiles.set(p.id, actionKey);
    renderProfilesView(ctx.container, ctx);
    try {
      await fn();
      showToast(okMessage, "ok");
    } catch (err) {
      showToast(err.message, "error");
    } finally {
      busyProfiles.delete(p.id);
      await onRefresh({ silent: true });
    }
  };

  const card = document.createElement("article");
  card.className = isBusy ? "profile-card is-busy" : "profile-card";

  const head = document.createElement("div");
  head.className = "profile-head";
  const identity = document.createElement("div");
  identity.className = "profile-identity";

  const name = document.createElement("h3");
  name.className = "profile-name";
  name.textContent = p.name || p.id;
  name.title = p.name || p.id;
  identity.appendChild(name);

  if (p.name && p.name !== p.id) {
    const idLine = document.createElement("div");
    idLine.className = "profile-id";
    idLine.textContent = p.id;
    identity.appendChild(idLine);
  }

  const badge = isBusy
    ? makeBadge(BUSY_LABELS[busyAction] || "处理中...", "warn")
    : makeBadge(p.status, statusTone(p.status));
  head.append(identity, badge);
  card.appendChild(head);

  if (p.description) {
    const desc = document.createElement("p");
    desc.className = "profile-desc";
    desc.textContent = p.description;
    desc.title = p.description;
    card.appendChild(desc);
  }

  if (p.tags && p.tags.length > 0) {
    const tagRow = document.createElement("div");
    tagRow.className = "profile-tags";
    for (const t of p.tags) {
      const chip = document.createElement("span");
      chip.className = "profile-tag";
      chip.textContent = t;
      chip.title = t;
      tagRow.appendChild(chip);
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

  const proxyItem = document.createElement("span");
  proxyItem.className = "meta-item";
  proxyItem.title = p.proxy || "直连";
  proxyItem.append(createIcon("globe", "icon icon-sm"));
  const proxyText = document.createElement("span");
  proxyText.className = "meta-item-text";
  proxyText.textContent = p.proxy || "直连";
  proxyItem.appendChild(proxyText);

  meta.appendChild(proxyItem);
  if (!p.enabled) {
    const autoBadge = document.createElement("span");
    autoBadge.className = "badge badge-muted";
    autoBadge.textContent = "手动启动";
    meta.appendChild(autoBadge);
  }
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
    makeButton("VNC", "btn btn-sm btn-primary", () => openVNCViewer(p, { onRefresh }), {
      icon: "monitor",
      disabled: !isRunning || isBusy,
      title: "打开远程 VNC 桌面",
    }),
  );

  if (isRunning) {
    actions.appendChild(
      makeButton(
        busyAction === "restarting" ? "重启中..." : "重启",
        "btn btn-sm",
        () => runAction("restarting", () => api.restartBrowser(p.id), `已重启 Profile ${p.id}`),
        { icon: "refresh", loading: busyAction === "restarting", disabled: isBusy },
      ),
    );
    actions.appendChild(
      makeButton(
        busyAction === "stopping" ? "停止中..." : "停止",
        "btn btn-sm",
        () => runAction("stopping", () => api.stopBrowser(p.id), `已停止 Profile ${p.id}`),
        { icon: "square", loading: busyAction === "stopping", disabled: isBusy },
      ),
    );
  } else {
    actions.appendChild(
      makeButton(
        busyAction === "starting" ? "启动中..." : "启动",
        "btn btn-sm",
        () => runAction("starting", () => api.startBrowser(p.id), `已启动 Profile ${p.id}`),
        { icon: "play", loading: busyAction === "starting", disabled: isBusy },
      ),
    );
  }

  const endGroup = document.createElement("div");
  endGroup.className = "profile-actions-end";

  endGroup.appendChild(
    makeButton("", "btn btn-ghost btn-icon", () => openProfileFormModal(p, onRefresh), {
      icon: "edit",
      disabled: isBusy,
      title: "编辑 Profile",
    }),
  );

  endGroup.appendChild(
    makeButton(
      busyAction === "deleting" ? "" : "",
      "btn btn-danger-quiet btn-icon",
      () => {
        if (!window.confirm(`确认删除 Profile "${p.id}"？运行中的实例将被停止。`)) return;
        runAction("deleting", () => api.deleteBrowser(p.id), `已删除 Profile ${p.id}`);
      },
      {
        icon: "trash",
        loading: busyAction === "deleting",
        disabled: isBusy,
        title: "删除 Profile",
      },
    ),
  );

  actions.appendChild(endGroup);
  card.appendChild(actions);
  return card;
}

function makeLoadCell(label, value) {
  const cell = document.createElement("div");
  cell.className = "load-cell";
  const l = document.createElement("div");
  l.className = "load-cell-label";
  l.textContent = label;
  const v = document.createElement("div");
  v.className = "load-cell-value";
  v.textContent = value;
  cell.append(l, v);
  return cell;
}
