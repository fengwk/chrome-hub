import { createIcon } from "./icons.js";

let activeCleanup = null;

export function closeModal() {
  if (activeCleanup) {
    const fn = activeCleanup;
    activeCleanup = null;
    fn();
  }
  const root = document.getElementById("modal-root");
  if (root) {
    root.innerHTML = "";
  }
}

export function openModal({
  title = "",
  wide = false,
  customHeader = false,
  closeOnEsc = true,
  renderBody,
  renderFooter,
  onClose,
}) {
  closeModal();
  const root = document.getElementById("modal-root");
  if (!root) return null;

  const backdrop = document.createElement("div");
  backdrop.className = "modal-backdrop";

  const panel = document.createElement("div");
  panel.className = wide ? "modal-panel modal-panel-wide" : "modal-panel";
  panel.setAttribute("role", "dialog");
  panel.setAttribute("aria-modal", "true");

  if (!customHeader) {
    const head = document.createElement("div");
    head.className = "modal-head";

    const heading = document.createElement("h3");
    heading.className = "modal-title";
    heading.textContent = title;

    const closeBtn = document.createElement("button");
    closeBtn.type = "button";
    closeBtn.className = "btn btn-ghost btn-icon";
    closeBtn.setAttribute("aria-label", "关闭");
    closeBtn.appendChild(createIcon("x", "icon"));
    closeBtn.addEventListener("click", closeModal);

    head.append(heading, closeBtn);
    panel.appendChild(head);
  }

  const body = document.createElement("div");
  body.className = wide || customHeader ? "modal-body-flush" : "modal-body";
  renderBody(body, { close: closeModal });
  panel.appendChild(body);

  if (renderFooter) {
    const foot = document.createElement("div");
    foot.className = "modal-foot";
    renderFooter(foot);
    panel.appendChild(foot);
  }

  backdrop.appendChild(panel);
  root.appendChild(backdrop);

  const onKeyDown = (ev) => {
    if (!closeOnEsc) return;
    if (ev.key === "Escape") {
      closeModal();
    }
  };
  const onBackdropClick = (ev) => {
    if (ev.target === backdrop) {
      closeModal();
    }
  };

  window.addEventListener("keydown", onKeyDown);
  backdrop.addEventListener("click", onBackdropClick);

  activeCleanup = () => {
    window.removeEventListener("keydown", onKeyDown);
    backdrop.removeEventListener("click", onBackdropClick);
    if (onClose) onClose();
  };

  return { panel, body, close: closeModal };
}
