import { api } from "../api/client.js";
import { createIcon, createSpinner } from "../components/icons.js";
import { openModal, closeModal } from "../components/modal.js";
import { createTagInput } from "../components/tag-input.js";
import { showToast } from "../components/toast.js";
import { openVNCViewer } from "./vnc.js";

// Per-profile in-flight action map so UI keeps unmistakable feedback across re-renders.
const busyProfiles = new Map();

const PROXY_DIRECT = "direct";

function proxyModeOf(proxy) {
  if (!proxy) return "inherit";
  if (proxy.toLowerCase() === PROXY_DIRECT) return "direct";
  return "custom";
}

function resolveEffectiveProxy(profileProxy, defaultProxy) {
  const mode = proxyModeOf(profileProxy);
  if (mode === "direct") return "";
  if (mode === "custom") return profileProxy.trim();
  return (defaultProxy || "").trim();
}

function formatProxyMeta(p, defaultProxy) {
  const mode = proxyModeOf(p.proxy);
  const effective = typeof p.effectiveProxy === "string"
    ? p.effectiveProxy
    : resolveEffectiveProxy(p.proxy, defaultProxy);
  if (mode === "direct") {
    return { text: "强制直连", title: "强制直连（忽略全局代理）" };
  }
  if (mode === "custom") {
    return { text: p.proxy, title: `独立代理：${p.proxy}` };
  }
  if (effective) {
    return { text: `全局 · ${effective}`, title: `跟随全局代理：${effective}` };
  }
  return { text: "全局 · 直连", title: "跟随全局代理（当前全局未设置，直连）" };
}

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
  const text = document.createElement("span");
  text.className = "badge-label";
  text.textContent = label;
  span.append(dot, text);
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

function openGlobalProxyModal({ defaultProxy = "", browsers = [], onSaved }) {
  const inheriting = browsers.filter((b) => proxyModeOf(b.proxy) === "inherit");
  const runningInheriting = inheriting.filter((b) => b.status === "running");

  let saveBtn = null;
  let saveRestartBtn = null;
  let proxyInput = null;
  let errBox = null;
  let submitting = false;

  const submit = async (restartRunning) => {
    if (submitting) return;
    submitting = true;
    errBox.classList.add("hidden");

    const nextProxy = proxyInput.value.trim();
    const setBusy = (busy) => {
      if (saveBtn) saveBtn.disabled = busy;
      if (saveRestartBtn) saveRestartBtn.disabled = busy;
      proxyInput.disabled = busy;
    };
    setBusy(true);
    const activeBtn = restartRunning && saveRestartBtn ? saveRestartBtn : saveBtn;
    if (activeBtn) {
      activeBtn.replaceChildren(
        createSpinner(),
        document.createTextNode(restartRunning ? "保存并重启中..." : "保存中..."),
      );
    }

    try {
      await api.putSetting("default_proxy", nextProxy);
      if (restartRunning && runningInheriting.length > 0) {
        const results = await Promise.allSettled(
          runningInheriting.map((b) => api.restartBrowser(b.id)),
        );
        const failed = results
          .map((r, i) => (r.status === "rejected" ? `${runningInheriting[i].id}: ${r.reason?.message || r.reason}` : null))
          .filter(Boolean);
        if (failed.length > 0) {
          showToast(`全局代理已保存，部分实例重启失败：${failed.join("；")}`, "warn");
        } else {
          showToast(
            nextProxy
              ? `全局代理已更新为 ${nextProxy}，已重启 ${runningInheriting.length} 个实例`
              : `已清空全局代理，已重启 ${runningInheriting.length} 个实例`,
            "ok",
          );
        }
      } else {
        showToast(
          nextProxy
            ? `全局代理已更新为 ${nextProxy}${runningInheriting.length > 0 ? "（运行中实例重启后生效）" : ""}`
            : `已清空全局代理（默认直连）${runningInheriting.length > 0 ? "（运行中实例重启后生效）" : ""}`,
          "ok",
        );
      }
      closeModal();
      await onSaved({ silent: true });
    } catch (err) {
      errBox.textContent = err.message;
      errBox.classList.remove("hidden");
      submitting = false;
      setBusy(false);
      if (saveBtn) saveBtn.textContent = runningInheriting.length > 0 ? "仅保存" : "保存";
      if (saveRestartBtn) saveRestartBtn.textContent = `保存并重启 (${runningInheriting.length})`;
    }
  };

  openModal({
    title: "全局默认代理",
    renderBody: (body) => {
      const form = document.createElement("form");
      form.id = "global-proxy-form";
      form.className = "form-stack";

      const field = buildField("全局代理地址（留空表示默认直连）", "defaultProxy", {
        value: defaultProxy,
        placeholder: "http://127.0.0.1:7890 或 socks5://127.0.0.1:1080",
        mono: true,
        hint: "支持 http / https / socks4 / socks5，不含用户名密码与路径",
      });
      proxyInput = field.input;

      const note = document.createElement("div");
      note.className = "info-note";
      note.appendChild(createIcon("info", "icon icon-sm"));
      const noteText = document.createElement("div");
      if (inheriting.length === 0) {
        noteText.textContent = "所有设为「跟随全局代理」的 Profile 在启动或重启时都会使用此代理；设为「独立代理」或「强制直连」的 Profile 不受影响。";
      } else {
        noteText.textContent = `当前共有 ${inheriting.length} 个 Profile 跟随全局代理（其中 ${runningInheriting.length} 个正在运行）。修改代理后，运行中的 Chrome 需重启才会应用新代理。`;
      }
      note.appendChild(noteText);

      errBox = document.createElement("div");
      errBox.className = "profile-error hidden";

      form.append(field.wrap, note, errBox);
      form.addEventListener("submit", (ev) => {
        ev.preventDefault();
        submit(false);
      });
      body.appendChild(form);
    },
    renderFooter: (foot) => {
      foot.appendChild(makeButton("取消", "btn", closeModal));
      if (runningInheriting.length > 0) {
        saveBtn = makeButton("仅保存", "btn", () => submit(false));
        saveRestartBtn = makeButton(
          `保存并重启 (${runningInheriting.length})`,
          "btn btn-primary",
          () => submit(true),
          { title: `保存全局代理并立即重启 ${runningInheriting.length} 个跟随全局代理的运行中 Profile` },
        );
        foot.append(saveBtn, saveRestartBtn);
      } else {
        saveBtn = makeButton("保存", "btn btn-primary", () => submit(false));
        foot.appendChild(saveBtn);
      }
    },
  });
}

function openProfileFormModal(existing, { defaultProxy = "", onSaved }) {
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

      const initialProxyMode = existing ? proxyModeOf(existing.proxy) : "inherit";
      const row2 = document.createElement("div");
      row2.className = "form-row";

      const proxyModeWrap = document.createElement("div");
      proxyModeWrap.className = "field";
      const proxyModeLabel = document.createElement("label");
      proxyModeLabel.textContent = "代理策略（修改后需重启生效）";
      const proxyModeSelect = document.createElement("select");
      proxyModeSelect.name = "proxyMode";
      for (const opt of [
        { value: "inherit", text: `跟随全局代理（当前：${defaultProxy || "直连"}）` },
        { value: "custom", text: "自定义独立代理" },
        { value: "direct", text: "强制直连（忽略全局代理）" },
      ]) {
        const el = document.createElement("option");
        el.value = opt.value;
        el.textContent = opt.text;
        proxyModeSelect.appendChild(el);
      }
      proxyModeSelect.value = initialProxyMode;
      proxyModeWrap.append(proxyModeLabel, proxyModeSelect);

      const maxSessField = buildField("最大并发 Session", "maxSessions", {
        type: "number",
        value: existing ? String(existing.maxSessions) : "4",
        min: "1",
        max: "32",
        required: true,
        mono: true,
      });
      row2.append(proxyModeWrap, maxSessField.wrap);

      const proxyField = buildField("自定义代理地址", "proxy", {
        value: initialProxyMode === "custom" && existing ? existing.proxy : "",
        placeholder: "http://127.0.0.1:7890 或 socks5://127.0.0.1:1080",
        mono: true,
        hint: "支持 http / https / socks4 / socks5，不含用户名密码与路径",
      });
      const syncProxyFieldVisibility = () => {
        const isCustom = proxyModeSelect.value === "custom";
        proxyField.wrap.classList.toggle("hidden", !isCustom);
        proxyField.input.required = isCustom;
      };
      proxyModeSelect.addEventListener("change", syncProxyFieldVisibility);
      syncProxyFieldVisibility();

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

      form.append(row1, descField.wrap, tagsWrap, row2, proxyField.wrap, enabledRow);
      if (!isEdit) form.append(startRow);
      form.append(errBox);

      form.addEventListener("submit", async (ev) => {
        ev.preventDefault();
        errBox.classList.add("hidden");

        const idVal = idField.input.value.trim();
        const nameVal = nameField.input.value.trim() || idVal;
        const maxSessions = parseInt(maxSessField.input.value, 10) || 4;
        const mode = proxyModeSelect.value;
        const proxyVal = mode === "direct"
          ? PROXY_DIRECT
          : mode === "custom"
            ? proxyField.input.value.trim()
            : "";
        if (mode === "custom" && !proxyVal) {
          errBox.textContent = "请填写自定义代理地址，或切换为「跟随全局代理」/「强制直连」";
          errBox.classList.remove("hidden");
          return;
        }
        const payload = {
          name: nameVal,
          description: descField.input.value.trim(),
          tags: tagInput.getValues(),
          maxSessions,
          proxy: proxyVal,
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
            const prevEff = typeof existing.effectiveProxy === "string"
              ? existing.effectiveProxy
              : resolveEffectiveProxy(existing.proxy, defaultProxy);
            const nextEff = resolveEffectiveProxy(proxyVal, defaultProxy);
            const needsRestart = existing.status === "running" && prevEff !== nextEff;
            showToast(
              needsRestart
                ? `已更新 Profile ${existing.id}（代理变更需重启实例生效）`
                : `已更新 Profile ${existing.id}`,
              "ok",
            );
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

export function renderProfilesView(container, { browsers, sessions, defaultProxy = "", refreshing = false, onRefresh }) {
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

  const proxyBtn = document.createElement("button");
  proxyBtn.type = "button";
  proxyBtn.className = defaultProxy ? "btn btn-proxy is-active" : "btn btn-proxy";
  proxyBtn.title = defaultProxy ? `全局默认代理：${defaultProxy}（点击配置）` : "配置全局默认代理";
  proxyBtn.appendChild(createIcon("globe", "icon icon-sm"));
  const proxyBtnLabel = document.createElement("span");
  proxyBtnLabel.className = "btn-proxy-label";
  proxyBtnLabel.textContent = defaultProxy ? `全局代理 · ${defaultProxy}` : "全局代理";
  proxyBtn.appendChild(proxyBtnLabel);
  proxyBtn.addEventListener("click", () => openGlobalProxyModal({ defaultProxy, browsers, onSaved: onRefresh }));

  actions.append(
    proxyBtn,
    makeButton(refreshing ? "刷新中..." : "刷新", "btn", () => onRefresh(), {
      icon: "refresh",
      loading: refreshing,
    }),
    makeButton("新建 Profile", "btn btn-primary", () => openProfileFormModal(null, { defaultProxy, onSaved: onRefresh }), {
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
      grid.appendChild(renderProfileCard(p, { browsers, sessions, defaultProxy, refreshing, onRefresh, container }));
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

function makeProfileTags(tags) {
  const row = document.createElement("div");
  row.className = "profile-tags";
  const visibleLimit = 3;
  for (const tag of tags.slice(0, visibleLimit)) {
    const chip = document.createElement("span");
    chip.className = "profile-tag";
    chip.textContent = tag;
    chip.title = tag;
    row.appendChild(chip);
  }
  if (tags.length > visibleLimit) {
    const more = makeButton(`+${tags.length - visibleLimit}`, "profile-tag profile-tag-more", () => {
      const title = "Profile 标签";
      const modal = openModal({
        title,
        renderBody(body) {
          const list = document.createElement("ul");
          list.className = "profile-tag-list";
          for (const tag of tags) {
            const item = document.createElement("li");
            item.textContent = tag;
            list.appendChild(item);
          }
          body.appendChild(list);
        },
        onClose: () => more.focus(),
      });
      modal?.panel.setAttribute("aria-label", title);
      modal?.panel.querySelector("button").focus();
    }, { title: tags.join("\n") });
    more.setAttribute("aria-label", `查看全部 ${tags.length} 个标签`);
    more.setAttribute("aria-haspopup", "dialog");
    row.appendChild(more);
  }
  return row;
}

function renderProfileCard(p, ctx) {
  const { onRefresh } = ctx;
  const busyAction = busyProfiles.get(p.id) || (["starting", "stopping"].includes(p.status) ? p.status : "");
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

  const heading = document.createElement("div");
  heading.className = "profile-heading";
  const head = document.createElement("div");
  head.className = "profile-head";

  const name = document.createElement("h3");
  name.className = "profile-name";
  name.textContent = p.name || p.id;
  name.title = name.textContent;
  const badge = isBusy
    ? makeBadge(BUSY_LABELS[busyAction] || "处理中...", "warn")
    : makeBadge(p.status, statusTone(p.status));
  head.append(name, badge);

  const subinfo = document.createElement("div");
  subinfo.className = "profile-subinfo";
  if (p.name && p.name !== p.id) {
    const id = document.createElement("span");
    id.className = "profile-id";
    id.textContent = p.id;
    id.title = p.id;
    subinfo.appendChild(id);
  }
  if (p.description) {
    const desc = document.createElement("span");
    desc.className = "profile-desc";
    desc.textContent = p.description;
    desc.title = p.description;
    subinfo.appendChild(desc);
  }
  heading.append(head, subinfo, makeProfileTags(p.tags || []));
  card.appendChild(heading);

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

  const proxyInfo = formatProxyMeta(p, ctx.defaultProxy);
  const proxyItem = document.createElement("span");
  proxyItem.className = "meta-item";
  proxyItem.title = proxyInfo.title;
  proxyItem.append(createIcon("globe", "icon icon-sm"));
  const proxyText = document.createElement("span");
  proxyText.className = "meta-item-text";
  proxyText.textContent = proxyInfo.text;
  proxyItem.appendChild(proxyText);

  meta.appendChild(proxyItem);
  const isRunning = p.status === "running";
  const effectiveProxy = typeof p.effectiveProxy === "string"
    ? p.effectiveProxy
    : resolveEffectiveProxy(p.proxy, ctx.defaultProxy);
  if (isRunning && typeof p.appliedProxy === "string" && p.appliedProxy !== effectiveProxy) {
    const pendingBadge = makeBadge("代理待重启", "warn");
    pendingBadge.title = `当前运行实例使用：${p.appliedProxy || "直连"}；重启后切换为：${effectiveProxy || "直连"}`;
    meta.appendChild(pendingBadge);
  }
  if (!p.enabled) {
    const autoBadge = document.createElement("span");
    autoBadge.className = "badge badge-muted";
    const autoLabel = document.createElement("span");
    autoLabel.className = "badge-label";
    autoLabel.textContent = "手动启动";
    autoBadge.appendChild(autoLabel);
    meta.appendChild(autoBadge);
  }
  card.appendChild(meta);

  if (p.lastError) {
    const errEl = document.createElement("div");
    errEl.className = "profile-error";
    errEl.textContent = p.lastError;
    card.appendChild(errEl);
  }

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
    makeButton("", "btn btn-ghost btn-icon", () => openProfileFormModal(p, { defaultProxy: ctx.defaultProxy, onSaved: onRefresh }), {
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
  v.title = value;
  cell.append(l, v);
  return cell;
}
