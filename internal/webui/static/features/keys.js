import { api } from "../api/client.js";
import { createIcon, createSpinner } from "../components/icons.js";
import { openModal, closeModal } from "../components/modal.js";
import { showToast } from "../components/toast.js";

let newlyCreatedToken = null;

function openCreateKeyModal(browsers, onCreated) {
  let submitBtn = null;

  openModal({
    title: "签发新 API Key",
    renderBody: (body) => {
      const form = document.createElement("form");
      form.id = "create-key-form";
      form.className = "form-stack";

      const nameField = document.createElement("div");
      nameField.className = "field";
      const nameLabel = document.createElement("label");
      nameLabel.textContent = "名称";
      const nameInput = document.createElement("input");
      nameInput.type = "text";
      nameInput.required = true;
      nameInput.placeholder = "如 agent-worker-01";
      nameField.append(nameLabel, nameInput);

      const scopeField = document.createElement("div");
      scopeField.className = "field";
      const scopeLabel = document.createElement("label");
      scopeLabel.textContent = "权限范围";
      const scopeSelect = document.createElement("select");
      const optProfile = document.createElement("option");
      optProfile.value = "profile";
      optProfile.textContent = "Profile 级（仅授权勾选的 Profile）";
      const optGlobal = document.createElement("option");
      optGlobal.value = "global";
      optGlobal.textContent = "Global（允许访问全部 Profile）";
      scopeSelect.append(optProfile, optGlobal);
      scopeField.append(scopeLabel, scopeSelect);

      const browsersField = document.createElement("div");
      browsersField.className = "field";
      const bLabel = document.createElement("label");
      bLabel.textContent = "授权 Profile 列表";
      const cbGrid = document.createElement("div");
      cbGrid.className = "checkbox-grid";

      const checkboxes = [];
      if (browsers.length === 0) {
        const note = document.createElement("span");
        note.className = "field-hint";
        note.textContent = "暂无 Profile，可先选择 Global 或先创建 Profile。";
        cbGrid.appendChild(note);
      } else {
        for (const b of browsers) {
          const lbl = document.createElement("label");
          lbl.className = "checkbox-row mono";
          const cb = document.createElement("input");
          cb.type = "checkbox";
          cb.value = b.id;
          checkboxes.push(cb);
          lbl.append(cb, document.createTextNode(b.id));
          cbGrid.appendChild(lbl);
        }
      }
      browsersField.append(bLabel, cbGrid);

      const syncScopeUI = () => {
        browsersField.classList.toggle("hidden", scopeSelect.value === "global");
      };
      scopeSelect.addEventListener("change", syncScopeUI);
      syncScopeUI();

      const errBox = document.createElement("div");
      errBox.className = "profile-error hidden";

      form.append(nameField, scopeField, browsersField, errBox);

      form.addEventListener("submit", async (ev) => {
        ev.preventDefault();
        errBox.classList.add("hidden");

        const scope = scopeSelect.value;
        const selected = checkboxes.filter((c) => c.checked).map((c) => c.value);
        if (scope === "profile" && selected.length === 0) {
          errBox.textContent = "Profile 级 Key 至少需勾选一个 Profile。";
          errBox.classList.remove("hidden");
          return;
        }

        if (submitBtn) {
          submitBtn.disabled = true;
          submitBtn.replaceChildren(createSpinner(), document.createTextNode("生成中..."));
        }

        try {
          const resp = await api.createKey({
            name: nameInput.value.trim(),
            scope,
            browsers: scope === "global" ? [] : selected,
            enabled: true,
          });
          newlyCreatedToken = {
            name: resp.key.name,
            token: resp.token,
          };
          closeModal();
          showToast(`已签发 API Key "${resp.key.name}"`, "ok");
          await onCreated({ silent: true });
        } catch (err) {
          errBox.textContent = err.message;
          errBox.classList.remove("hidden");
          if (submitBtn) {
            submitBtn.disabled = false;
            submitBtn.textContent = "生成 Key";
          }
        }
      });

      body.appendChild(form);
    },
    renderFooter: (foot) => {
      const cancel = document.createElement("button");
      cancel.type = "button";
      cancel.className = "btn";
      cancel.textContent = "取消";
      cancel.addEventListener("click", closeModal);

      submitBtn = document.createElement("button");
      submitBtn.type = "button";
      submitBtn.className = "btn btn-primary";
      submitBtn.textContent = "生成 Key";
      submitBtn.addEventListener("click", () => {
        const form = document.getElementById("create-key-form");
        if (form) form.requestSubmit();
      });

      foot.append(cancel, submitBtn);
    },
  });
}

export function renderKeysView(container, { keys, browsers, onRefresh }) {
  container.innerHTML = "";

  const header = document.createElement("div");
  header.className = "section-header";

  const left = document.createElement("div");
  const title = document.createElement("h2");
  title.className = "section-title";
  title.textContent = "API Keys";
  const sub = document.createElement("p");
  sub.className = "section-subtitle";
  sub.textContent = "数据库仅保存 SHA-256 哈希，明文 Key 仅在签发时展示一次";
  left.append(title, sub);

  const right = document.createElement("div");
  right.className = "action-group";
  const createBtn = document.createElement("button");
  createBtn.type = "button";
  createBtn.className = "btn btn-primary";
  createBtn.append(createIcon("plus", "icon icon-sm"), document.createTextNode("签发 API Key"));
  createBtn.addEventListener("click", () => openCreateKeyModal(browsers, onRefresh));
  right.appendChild(createBtn);

  header.append(left, right);
  container.appendChild(header);

  if (newlyCreatedToken) {
    const banner = document.createElement("div");
    banner.className = "token-banner";
    const bt = document.createElement("div");
    bt.className = "token-banner-title";
    bt.textContent = `新签发的 API Key（${newlyCreatedToken.name}）— 请立即复制保存，关闭后不可再次查看`;
    const code = document.createElement("code");
    code.className = "token-code";
    code.textContent = newlyCreatedToken.token;

    const snippet = document.createElement("code");
    snippet.className = "token-code";
    snippet.textContent = `export CHROME_HUB_URL="${window.location.origin}"\nexport CHROME_HUB_KEY="${newlyCreatedToken.token}"`;

    const row = document.createElement("div");
    row.className = "action-group";
    const copyBtn = document.createElement("button");
    copyBtn.type = "button";
    copyBtn.className = "btn btn-sm btn-primary";
    copyBtn.append(createIcon("copy", "icon icon-sm"), document.createTextNode("复制明文 Key"));
    copyBtn.addEventListener("click", async () => {
      try {
        await navigator.clipboard.writeText(newlyCreatedToken.token);
        copyBtn.replaceChildren(createIcon("check", "icon icon-sm"), document.createTextNode("已复制"));
        showToast("API Key 已复制到剪贴板", "ok");
        window.setTimeout(() => {
          copyBtn.replaceChildren(createIcon("copy", "icon icon-sm"), document.createTextNode("复制明文 Key"));
        }, 1800);
      } catch {
        showToast("无法访问剪贴板，请手动复制", "error");
      }
    });
    const dismissBtn = document.createElement("button");
    dismissBtn.type = "button";
    dismissBtn.className = "btn btn-sm";
    dismissBtn.textContent = "我已保存，隐藏";
    dismissBtn.addEventListener("click", () => {
      newlyCreatedToken = null;
      renderKeysView(container, { keys, browsers, onRefresh });
    });
    row.append(copyBtn, dismissBtn);
    banner.append(bt, code, snippet, row);
    container.appendChild(banner);
  }

  if (keys.length === 0) {
    const empty = document.createElement("div");
    empty.className = "card empty-state";
    empty.textContent = "尚无 API Key，点击右上角「签发 API Key」创建调用凭证。";
    container.appendChild(empty);
    return;
  }

  const wrap = document.createElement("div");
  wrap.className = "table-wrap";
  const table = document.createElement("table");
  const thead = document.createElement("thead");
  const hr = document.createElement("tr");
  for (const col of ["名称", "前缀", "范围", "授权 Profile", "状态", "操作"]) {
    const th = document.createElement("th");
    th.textContent = col;
    hr.appendChild(th);
  }
  thead.appendChild(hr);

  const tbody = document.createElement("tbody");
  for (const k of keys) {
    const tr = document.createElement("tr");

    const cName = document.createElement("td");
    cName.textContent = k.name;

    const cPrefix = document.createElement("td");
    cPrefix.className = "mono";
    cPrefix.textContent = `${k.prefix}...`;

    const cScope = document.createElement("td");
    const scopeBadge = document.createElement("span");
    scopeBadge.className = `badge ${k.scope === "global" ? "badge-info" : "badge-muted"}`;
    const scopeLabel = document.createElement("span");
    scopeLabel.className = "badge-label";
    scopeLabel.textContent = k.scope;
    scopeBadge.appendChild(scopeLabel);
    cScope.appendChild(scopeBadge);

    const cBrowsers = document.createElement("td");
    cBrowsers.className = "mono";
    cBrowsers.textContent = k.scope === "global" ? "*" : (k.browsers || []).join(", ");

    const cEnabled = document.createElement("td");
    const enBadge = document.createElement("span");
    enBadge.className = `badge ${k.enabled ? "badge-ok" : "badge-danger"}`;
    const dot = document.createElement("span");
    dot.className = "badge-dot";
    const enLabel = document.createElement("span");
    enLabel.className = "badge-label";
    enLabel.textContent = k.enabled ? "启用" : "停用";
    enBadge.append(dot, enLabel);
    cEnabled.appendChild(enBadge);

    const cActions = document.createElement("td");
    const actRow = document.createElement("div");
    actRow.className = "action-group";

    const toggleBtn = document.createElement("button");
    toggleBtn.type = "button";
    toggleBtn.className = "btn btn-sm";
    toggleBtn.textContent = k.enabled ? "停用" : "启用";
    toggleBtn.addEventListener("click", async () => {
      toggleBtn.disabled = true;
      toggleBtn.replaceChildren(createSpinner(), document.createTextNode("处理中..."));
      try {
        await api.updateKey(k.id, { enabled: !k.enabled });
        showToast(`${k.name} 已${k.enabled ? "停用" : "启用"}`, "ok");
        await onRefresh({ silent: true });
      } catch (err) {
        showToast(err.message, "error");
        toggleBtn.disabled = false;
        toggleBtn.textContent = k.enabled ? "停用" : "启用";
      }
    });

    const delBtn = document.createElement("button");
    delBtn.type = "button";
    delBtn.className = "btn btn-sm btn-danger";
    delBtn.textContent = "吊销删除";
    delBtn.addEventListener("click", async () => {
      if (!window.confirm(`确认永久吊销 API Key "${k.name}"？`)) return;
      delBtn.disabled = true;
      delBtn.replaceChildren(createSpinner(), document.createTextNode("删除中..."));
      try {
        await api.deleteKey(k.id);
        showToast(`已吊销删除 ${k.name}`, "ok");
        await onRefresh({ silent: true });
      } catch (err) {
        showToast(err.message, "error");
        delBtn.disabled = false;
        delBtn.textContent = "吊销删除";
      }
    });

    actRow.append(toggleBtn, delBtn);
    cActions.appendChild(actRow);
    tr.append(cName, cPrefix, cScope, cBrowsers, cEnabled, cActions);
    tbody.appendChild(tr);
  }

  table.append(thead, tbody);
  wrap.appendChild(table);
  container.appendChild(wrap);
}
