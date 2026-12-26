export function showToast(message, tone = "info", durationMs = 3600) {
  const stack = document.getElementById("toast-stack");
  if (!stack) return;

  const el = document.createElement("div");
  el.className = `toast ${tone === "error" ? "toast-error" : tone === "ok" ? "toast-ok" : ""}`;
  el.textContent = message;
  stack.appendChild(el);

  window.setTimeout(() => {
    el.remove();
  }, durationMs);
}
