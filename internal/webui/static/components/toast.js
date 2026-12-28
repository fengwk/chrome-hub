import { createIcon } from "./icons.js";

export function showToast(message, tone = "info", durationMs) {
  const stack = document.getElementById("toast-stack");
  if (!stack) return;

  const ms = durationMs ?? (tone === "error" ? 5500 : 4000);
  const el = document.createElement("div");
  const toneCls =
    tone === "error"
      ? "toast-error"
      : tone === "ok"
        ? "toast-ok"
        : tone === "warn"
          ? "toast-warn"
          : "";
  el.className = `toast ${toneCls}`.trim();
  el.setAttribute("role", tone === "error" ? "alert" : "status");

  const iconWrap = document.createElement("span");
  iconWrap.className = "toast-icon";
  const iconName =
    tone === "ok" ? "check" : tone === "error" || tone === "warn" ? "alert" : "info";
  iconWrap.appendChild(createIcon(iconName, "icon"));

  const msg = document.createElement("span");
  msg.className = "toast-msg";
  msg.textContent = message;

  const closeBtn = document.createElement("button");
  closeBtn.type = "button";
  closeBtn.className = "toast-close";
  closeBtn.setAttribute("aria-label", "关闭提示");
  closeBtn.appendChild(createIcon("x", "icon icon-sm"));

  let removed = false;
  const dismiss = () => {
    if (removed) return;
    removed = true;
    el.classList.add("is-leaving");
    window.setTimeout(() => el.remove(), 150);
  };

  closeBtn.addEventListener("click", dismiss);
  el.append(iconWrap, msg, closeBtn);
  stack.appendChild(el);

  // Keep toast stack crisp (at most 4 visible)
  while (stack.children.length > 4) {
    stack.firstElementChild.remove();
  }

  window.setTimeout(dismiss, ms);
}
