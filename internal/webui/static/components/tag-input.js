import { createIcon } from "./icons.js";

/**
 * Modern tag chip input component inspired by kk-studio's TagInput.
 * Supports Enter / comma commit, paste splitting, Backspace removal, and flush-on-submit.
 */
export function createTagInput({ initialTags = [], placeholder = "输入标签后按 Enter 添加" } = {}) {
  let tags = normalizeTags(initialTags);

  const container = document.createElement("div");
  container.className = "ui-tag-input";

  const input = document.createElement("input");
  input.type = "text";
  input.className = "ui-tag-input-field mono";
  input.autocomplete = "off";

  const updatePlaceholder = () => {
    input.placeholder = tags.length === 0 ? placeholder : "继续添加...";
  };

  const renderChips = () => {
    for (const chip of Array.from(container.querySelectorAll(".ui-tag-item"))) {
      chip.remove();
    }
    for (let i = 0; i < tags.length; i += 1) {
      const value = tags[i];
      const chip = document.createElement("span");
      chip.className = "ui-tag-item";

      const label = document.createElement("span");
      label.textContent = value;

      const removeBtn = document.createElement("button");
      removeBtn.type = "button";
      removeBtn.className = "ui-tag-remove";
      removeBtn.setAttribute("aria-label", `移除标签 ${value}`);
      removeBtn.appendChild(createIcon("x", "icon icon-xs"));
      removeBtn.addEventListener("click", (ev) => {
        ev.stopPropagation();
        tags = tags.filter((_, idx) => idx !== i);
        renderChips();
        input.focus();
      });

      chip.append(label, removeBtn);
      container.insertBefore(chip, input);
    }
    updatePlaceholder();
  };

  const addRaw = (raw) => {
    const parts = splitTagText(raw);
    if (parts.length === 0) return;
    const seen = new Set(tags);
    let changed = false;
    for (const part of parts) {
      if (!seen.has(part)) {
        seen.add(part);
        tags.push(part);
        changed = true;
      }
    }
    if (changed) {
      renderChips();
    }
  };

  const flush = () => {
    if (!input.value.trim()) {
      input.value = "";
      return;
    }
    addRaw(input.value);
    input.value = "";
  };

  container.addEventListener("click", () => {
    input.focus();
  });

  input.addEventListener("keydown", (ev) => {
    if (ev.isComposing) return;
    if (ev.key === "Enter" || ev.key === "," || ev.key === "，") {
      if (input.value.trim() || ev.key !== "Enter") {
        ev.preventDefault();
        flush();
      }
      return;
    }
    if (ev.key === "Backspace" && input.value === "" && tags.length > 0) {
      ev.preventDefault();
      tags = tags.slice(0, -1);
      renderChips();
    }
  });

  input.addEventListener("input", () => {
    if (/[,，\n]/.test(input.value)) {
      const pieces = input.value.split(/[,，\n]/);
      const tail = pieces.pop() || "";
      addRaw(pieces.join(","));
      input.value = tail;
    }
  });

  input.addEventListener("paste", (ev) => {
    const text = ev.clipboardData && ev.clipboardData.getData("text");
    if (text && /[,，;\n\r]/.test(text)) {
      ev.preventDefault();
      addRaw(text);
    }
  });

  input.addEventListener("blur", () => {
    flush();
  });

  container.appendChild(input);
  renderChips();

  return {
    element: container,
    input,
    flush,
    getValues: () => {
      flush();
      return [...tags];
    },
  };
}

function splitTagText(raw) {
  return String(raw || "")
    .split(/[,，;\n\r]+/)
    .map((s) => s.trim())
    .filter(Boolean);
}

function normalizeTags(list) {
  if (!Array.isArray(list)) return [];
  const seen = new Set();
  const out = [];
  for (const item of list) {
    const s = String(item || "").trim();
    if (s && !seen.has(s)) {
      seen.add(s);
      out.push(s);
    }
  }
  return out;
}
