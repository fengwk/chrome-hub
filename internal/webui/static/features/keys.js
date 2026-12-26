import { api } from "../api/client.js";
import { openModal, closeModal } from "../components/modal.js";
import { showToast } from "../components/toast.js";

let newlyCreatedToken = null;

function openCreateKeyModal(browsers, onCreated) {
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
          await onCreated();
        } catch (err) {
          errBox.textContent = err.message;
          errBox.classList.remove("hidden");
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

      const submit = document.createElement("button");
      submit.type = "button";
      submit.className = "btn btn-primary";
      submit.textContent = "生成 Key";
      submit.addEventListener("click", () => {
        const form = document.getElementById("create-key-form");
        if (form) form.requestSubmit();
      });

      foot.append(cancel, submit);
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
  sub.textContent = "数据库仅存储 SHA-256 哈希；明文 Key 仅在签发时展示一次。";
  left.append(title, sub);

  const right = document.createElement("div");
  right.className = "vnc-toolbar-group";
  const createBtn = document.createElement("button");
  createBtn.type = "button";
  createBtn.className = "btn btn-primary";
  createBtn.textContent = "+ 签发 API Key";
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
    row.className = "vnc-toolbar-group";
    const copyBtn = document.createElement("button");
    copyBtn.type = "button";
    copyBtn.className = "btn btn-sm btn-primary";
    copyBtn.textContent = "复制明文 Key";
    copyBtn.addEventListener("click", async () => {
      try {
        await navigator.clipboard.writeText(newlyCreatedToken.token);
        showToast("已复制到剪贴板", "ok");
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
    empty.textContent = "尚无 API Key。点击右上角「+ 签发 API Key」创建调用凭证。";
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
    scopeBadge.textContent = k.scope;
    cScope.appendChild(scopeBadge);

    const cBrowsers = document.createElement("td");
    cBrowsers.className = "mono";
    cBrowsers.textContent = k.scope === "global" ? "*" : (k.browsers || []).join(", ");

    const cEnabled = document.createElement("td");
    const enBadge = document.createElement("span");
    enBadge.className = `badge ${k.enabled ? "badge-ok" : "badge-danger"}`;
    enBadge.textContent = k.enabled ? "启用" : "停用";
    cEnabled.appendChild(enBadge);

    const cActions = document.createElement("td");
    const actRow = document.createElement("div");
    actRow.className = "vnc-toolbar-group";

    const toggleBtn = document.createElement("button");
    toggleBtn.type = "button";
    toggleBtn.className = "btn btn-sm";
    toggleBtn.textContent = k.enabled ? "停用" : "启用";
    toggleBtn.addEventListener("click", async () => {
      try {
        await api.updateKey(k.id, { enabled: !k.enabled });
        showToast(`${k.name} 已${k.enabled ? "停用" : "启用"}`, "ok");
        await onRefresh();
      } catch (err) {
        showToast(err.message, "error");
      }
    });

    const delBtn = document.createElement("button");
    delBtn.type = "button";
    delBtn.className = "btn btn-sm btn-danger";
    delBtn.textContent = "吊销删除";
    delBtn.addEventListener("click", async () => {
      if (!window.confirm(`确认永久吊销 API Key "${k.name}"？`)) return;
      try {
        await api.deleteKey(k.id);
        showToast(`已删除 ${k.name}`, "ok");
        await onRefresh();
      } catch (err) {
        showToast(err.message, "error");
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
