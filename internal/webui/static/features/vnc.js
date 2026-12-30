import RFBModule from "../vendor/novnc-rfb.js";
import { api } from "../api/client.js";
import { createIcon, createSpinner } from "../components/icons.js";
import { openModal } from "../components/modal.js";
import { showToast } from "../components/toast.js";

const RFB = RFBModule && RFBModule.default ? RFBModule.default : RFBModule;

function setBtnContent(btn, iconOrSpinner, label) {
  btn.replaceChildren();
  if (iconOrSpinner) btn.appendChild(iconOrSpinner);
  if (label) btn.appendChild(document.createTextNode(label));
}

const DEFAULT_VNC_WIDTH = 1920;
const DEFAULT_VNC_HEIGHT = 1080;

export function openVNCViewer(profile, { onRefresh } = {}) {
  let rfb = null;
  let closed = false;
  let restarting = false;
  let connecting = false;
  let fbWidth = DEFAULT_VNC_WIDTH;
  let fbHeight = DEFAULT_VNC_HEIGHT;
  let cleanupListeners = null;

  const disconnect = () => {
    if (rfb) {
      const prev = rfb;
      rfb = null;
      try {
        prev.disconnect();
      } catch {
        // Ignore disconnect race.
      }
    }
  };

  openModal({
    wide: true,
    customHeader: true,
    closeOnEsc: false,
    onClose: () => {
      closed = true;
      if (cleanupListeners) {
        cleanupListeners();
        cleanupListeners = null;
      }
      disconnect();
    },
    renderBody: (container, { close }) => {
      const shell = document.createElement("div");
      shell.className = "vnc-shell";

      // Single sleek topbar combining title, live status, restart, reconnect, clipboard, fullscreen, close.
      const topbar = document.createElement("div");
      topbar.className = "vnc-topbar";

      const left = document.createElement("div");
      left.className = "vnc-topbar-left";

      const titleGroup = document.createElement("div");
      titleGroup.className = "vnc-title-group";
      const titleEl = document.createElement("h3");
      titleEl.className = "vnc-title";
      titleEl.textContent = profile.name || profile.id;
      titleGroup.appendChild(titleEl);

      if (profile.name && profile.name !== profile.id) {
        const idPill = document.createElement("span");
        idPill.className = "vnc-id-pill";
        idPill.textContent = profile.id;
        titleGroup.appendChild(idPill);
      }

      const statusBadge = document.createElement("span");
      statusBadge.className = "badge badge-warn";
      const statusDot = document.createElement("span");
      statusDot.className = "badge-dot";
      const statusText = document.createElement("span");
      statusText.className = "badge-label";
      statusText.textContent = "连接中...";
      statusBadge.append(statusDot, statusText);

      left.append(titleGroup, statusBadge);

      const right = document.createElement("div");
      right.className = "vnc-topbar-right";

      const restartBtn = document.createElement("button");
      restartBtn.type = "button";
      restartBtn.className = "btn btn-sm";
      restartBtn.title = "重启此 Profile 的 Chrome 实例并自动重连";
      setBtnContent(restartBtn, createIcon("refresh", "icon icon-sm"), "重启浏览器");

      const reconnectBtn = document.createElement("button");
      reconnectBtn.type = "button";
      reconnectBtn.className = "btn btn-sm";
      reconnectBtn.title = "仅重新建立 VNC 画面连接";
      setBtnContent(reconnectBtn, createIcon("plug", "icon icon-sm"), "重连");

      const clipGroup = document.createElement("div");
      clipGroup.className = "vnc-clip-group";

      const clipInput = document.createElement("input");
      clipInput.type = "text";
      clipInput.className = "vnc-clip-input mono";
      clipInput.placeholder = "发送文本到远端剪贴板";

      const clipSendBtn = document.createElement("button");
      clipSendBtn.type = "button";
      clipSendBtn.className = "vnc-clip-send";
      setBtnContent(clipSendBtn, createIcon("send", "icon icon-sm"), "发送");

      const sendClipboard = () => {
        if (!rfb || !clipInput.value) return;
        rfb.clipboardPasteFrom(clipInput.value);
        showToast("已写入远端剪贴板（在远端页面按 Ctrl+V 粘贴）", "ok");
      };

      clipSendBtn.addEventListener("click", sendClipboard);
      clipInput.addEventListener("keydown", (ev) => {
        if (ev.key === "Enter") {
          ev.preventDefault();
          sendClipboard();
        }
      });
      clipGroup.append(clipInput, clipSendBtn);

      const fsBtn = document.createElement("button");
      fsBtn.type = "button";
      fsBtn.className = "btn btn-ghost btn-icon";
      fsBtn.title = "全屏";
      fsBtn.setAttribute("aria-label", "全屏");
      fsBtn.appendChild(createIcon("maximize", "icon"));

      const divider = document.createElement("span");
      divider.className = "vnc-divider";
      divider.setAttribute("aria-hidden", "true");

      const closeBtn = document.createElement("button");
      closeBtn.type = "button";
      closeBtn.className = "btn btn-ghost btn-icon";
      closeBtn.title = "关闭 VNC";
      closeBtn.setAttribute("aria-label", "关闭 VNC");
      closeBtn.appendChild(createIcon("x", "icon"));
      closeBtn.addEventListener("click", () => {
        if (document.fullscreenElement === shell && document.exitFullscreen) {
          document.exitFullscreen().catch(() => {});
        }
        close();
      });

      right.append(restartBtn, reconnectBtn, clipGroup, fsBtn, divider, closeBtn);
      topbar.append(left, right);

      const fsHotzone = document.createElement("div");
      fsHotzone.className = "vnc-fs-hotzone";
      fsHotzone.setAttribute("aria-hidden", "true");

      const stageWrap = document.createElement("div");
      stageWrap.className = "vnc-stage-wrap";

      const stage = document.createElement("div");
      stage.className = "vnc-stage";

      const overlay = document.createElement("div");
      overlay.className = "vnc-overlay hidden";

      stageWrap.append(stage, overlay);
      shell.append(fsHotzone, topbar, stageWrap);
      container.appendChild(shell);

      let hideBarTimer = null;
      let pointerInTopbar = false;

      const isFullscreen = () => document.fullscreenElement === shell;
      const shouldPinTopbar = () =>
        pointerInTopbar ||
        topbar.contains(document.activeElement) ||
        connecting ||
        restarting ||
        !rfb;

      const clearHideTimer = () => {
        if (hideBarTimer) {
          window.clearTimeout(hideBarTimer);
          hideBarTimer = null;
        }
      };

      const scheduleHideTopbar = (delayMs = 550) => {
        clearHideTimer();
        if (!isFullscreen() || shouldPinTopbar()) return;
        hideBarTimer = window.setTimeout(() => {
          hideBarTimer = null;
          if (isFullscreen() && !shouldPinTopbar()) {
            shell.classList.remove("is-topbar-visible");
          }
        }, delayMs);
      };

      const revealTopbar = (autoHideDelayMs = 0) => {
        if (!isFullscreen()) return;
        clearHideTimer();
        shell.classList.add("is-topbar-visible");
        if (autoHideDelayMs > 0) {
          scheduleHideTopbar(autoHideDelayMs);
        }
      };

      const syncFullscreenChrome = () => {
        const fs = isFullscreen();
        fsBtn.title = fs ? "退出全屏" : "全屏";
        fsBtn.setAttribute("aria-label", fs ? "退出全屏" : "全屏");
        fsBtn.replaceChildren(createIcon(fs ? "minimize" : "maximize", "icon"));
        clearHideTimer();
        if (fs) {
          revealTopbar(1600);
        } else {
          pointerInTopbar = false;
          shell.classList.remove("is-topbar-visible");
        }
      };

      const onHotzoneEnter = () => revealTopbar();
      const onTopbarEnter = () => {
        pointerInTopbar = true;
        revealTopbar();
      };
      const onTopbarLeave = () => {
        pointerInTopbar = false;
        scheduleHideTopbar(550);
      };
      const onTopbarFocusIn = () => revealTopbar();
      const onTopbarFocusOut = () => scheduleHideTopbar(550);
      const onShellMouseMove = (ev) => {
        if (!isFullscreen()) return;
        if (ev.clientY <= 4) {
          revealTopbar();
        } else if (shell.classList.contains("is-topbar-visible") && ev.clientY > (topbar.offsetHeight || 52) + 24 && !shouldPinTopbar()) {
          scheduleHideTopbar(450);
        }
      };

      fsHotzone.addEventListener("mouseenter", onHotzoneEnter);
      topbar.addEventListener("mouseenter", onTopbarEnter);
      topbar.addEventListener("mouseleave", onTopbarLeave);
      topbar.addEventListener("focusin", onTopbarFocusIn);
      topbar.addEventListener("focusout", onTopbarFocusOut);
      shell.addEventListener("mousemove", onShellMouseMove);

      const syncStageSize = () => {
        if (closed) return;
        if (isFullscreen()) {
          stageWrap.style.width = "";
          stageWrap.style.height = "";
          return;
        }
        const pad = window.innerWidth <= 640 ? 16 : 36;
        const maxPanelW = Math.max(320, window.innerWidth - pad);
        const maxPanelH = Math.max(240, window.innerHeight - pad);

        const compute = (barH) => {
          const availW = Math.max(280, maxPanelW - 2);
          const availH = Math.max(200, maxPanelH - barH - 2);
          const scale = Math.min(1, availW / fbWidth, availH / fbHeight);
          return {
            w: Math.max(280, Math.round(fbWidth * scale)),
            h: Math.max(200, Math.round(fbHeight * scale)),
          };
        };

        const firstBarH = Math.ceil(topbar.getBoundingClientRect().height) || 49;
        let dims = compute(firstBarH);
        stageWrap.style.width = `${dims.w}px`;
        stageWrap.style.height = `${dims.h}px`;

        // If the topbar wrapped to a second row at the fitted width, re-fit height cleanly.
        const secondBarH = Math.ceil(topbar.getBoundingClientRect().height) || firstBarH;
        if (secondBarH !== firstBarH) {
          dims = compute(secondBarH);
          stageWrap.style.width = `${dims.w}px`;
          stageWrap.style.height = `${dims.h}px`;
        }
      };

      const onFullscreenChange = () => {
        syncFullscreenChrome();
        syncStageSize();
      };

      const syncCanvasDimensions = () => {
        const canvas = stage.querySelector("canvas");
        if (!canvas || !canvas.width || !canvas.height) return;
        if (canvas.width !== fbWidth || canvas.height !== fbHeight) {
          fbWidth = canvas.width;
          fbHeight = canvas.height;
          syncStageSize();
        }
      };

      const canvasObserver = new MutationObserver(syncCanvasDimensions);
      canvasObserver.observe(stage, {
        childList: true,
        subtree: true,
        attributes: true,
        attributeFilter: ["width", "height"],
      });

      window.addEventListener("resize", syncStageSize);
      document.addEventListener("fullscreenchange", onFullscreenChange);
      cleanupListeners = () => {
        clearHideTimer();
        canvasObserver.disconnect();
        fsHotzone.removeEventListener("mouseenter", onHotzoneEnter);
        topbar.removeEventListener("mouseenter", onTopbarEnter);
        topbar.removeEventListener("mouseleave", onTopbarLeave);
        topbar.removeEventListener("focusin", onTopbarFocusIn);
        topbar.removeEventListener("focusout", onTopbarFocusOut);
        shell.removeEventListener("mousemove", onShellMouseMove);
        window.removeEventListener("resize", syncStageSize);
        document.removeEventListener("fullscreenchange", onFullscreenChange);
      };

      syncStageSize();
      window.requestAnimationFrame(syncStageSize);

      const setStatus = (text, kind) => {
        statusBadge.className = `badge badge-${kind}`;
        statusText.textContent = text;
      };

      const showOverlay = (title, sub = "", { loading = true, retryAction = false } = {}) => {
        overlay.replaceChildren();
        if (loading) {
          overlay.appendChild(createSpinner(true));
        }
        const t = document.createElement("div");
        t.textContent = title;
        overlay.appendChild(t);
        if (sub) {
          const s = document.createElement("div");
          s.className = "vnc-overlay-sub";
          s.textContent = sub;
          overlay.appendChild(s);
        }
        if (retryAction) {
          const retry = document.createElement("button");
          retry.type = "button";
          retry.className = "btn btn-primary btn-sm";
          setBtnContent(retry, createIcon("plug", "icon icon-sm"), "重新连接");
          retry.addEventListener("click", () => connect());
          overlay.appendChild(retry);
        }
        overlay.classList.remove("hidden");
      };

      const hideOverlay = () => {
        overlay.classList.add("hidden");
      };

      const syncControls = () => {
        const busy = restarting || connecting;
        restartBtn.disabled = busy;
        reconnectBtn.disabled = busy;
        clipSendBtn.disabled = restarting || !rfb;
        if (isFullscreen()) {
          if (shouldPinTopbar()) {
            revealTopbar();
          } else {
            scheduleHideTopbar(900);
          }
        }
      };

      fsBtn.addEventListener("click", () => {
        if (document.fullscreenElement) {
          document.exitFullscreen?.().catch(() => {});
        } else if (shell.requestFullscreen) {
          shell.requestFullscreen().catch(() => {});
        }
      });

      const connect = async ({ retryOnce = false } = {}) => {
        if (closed || restarting) return;
        connecting = true;
        disconnect();
        stage.innerHTML = "";
        setBtnContent(reconnectBtn, createSpinner(), "连接中...");
        setStatus("连接中...", "warn");
        showOverlay("正在建立 VNC 连接...", "获取一次性票据并握手");
        syncControls();

        try {
          const resp = await api.issueVNCTicket(profile.id);
          if (closed || restarting) return;

          const scheme = window.location.protocol === "https:" ? "wss:" : "ws:";
          const wsURL = `${scheme}//${window.location.host}/v1/admin/browsers/${encodeURIComponent(profile.id)}/vnc?ticket=${encodeURIComponent(resp.ticket)}`;

          const client = new RFB(stage, wsURL, { wsProtocols: ["binary"] });
          rfb = client;
          client.scaleViewport = true;
          client.resizeSession = false;
          client.focusOnClick = true;
          client.background = "transparent";

          client.addEventListener("connect", () => {
            if (closed || rfb !== client) return;
            connecting = false;
            setBtnContent(reconnectBtn, createIcon("plug", "icon icon-sm"), "重连");
            setStatus("已连接", "ok");
            hideOverlay();
            syncCanvasDimensions();
            syncStageSize();
            syncControls();
          });

          client.addEventListener("disconnect", (ev) => {
            if (closed || rfb !== client) return;
            rfb = null;
            connecting = false;
            setBtnContent(reconnectBtn, createIcon("plug", "icon icon-sm"), "重连");
            const clean = Boolean(ev && ev.detail && ev.detail.clean);
            if (!restarting) {
              setStatus(clean ? "已断开" : "连接中断", clean ? "muted" : "danger");
              showOverlay(
                clean ? "VNC 会话已断开" : "VNC 连接中断",
                "可点击重连或重启浏览器恢复画面",
                { loading: false, retryAction: true },
              );
            }
            syncControls();
          });

          client.addEventListener("clipboard", (ev) => {
            if (rfb !== client) return;
            if (ev && ev.detail && typeof ev.detail.text === "string") {
              clipInput.value = ev.detail.text;
            }
          });
        } catch (err) {
          if (closed || restarting) return;
          if (retryOnce) {
            await new Promise((r) => window.setTimeout(r, 900));
            if (!closed && !restarting) {
              connecting = false;
              await connect({ retryOnce: false });
              return;
            }
          }
          connecting = false;
          setBtnContent(reconnectBtn, createIcon("plug", "icon icon-sm"), "重连");
          setStatus("连接失败", "danger");
          showOverlay("VNC 连接失败", err.message || "请检查浏览器实例状态", {
            loading: false,
            retryAction: true,
          });
          showToast(`VNC 启动失败: ${err.message}`, "error");
          syncControls();
        }
      };

      const restartBrowser = async () => {
        if (closed || restarting) return;
        restarting = true;
        connecting = false;
        disconnect();
        stage.innerHTML = "";
        setBtnContent(restartBtn, createSpinner(), "重启中...");
        setBtnContent(reconnectBtn, createIcon("plug", "icon icon-sm"), "重连");
        setStatus("重启中...", "warn");
        showOverlay("正在重启 Chrome 实例...", "完成后将自动重新连接 VNC");
        syncControls();

        try {
          const result = await api.restartBrowser(profile.id);
          if (onRefresh) {
            onRefresh({ silent: true }).catch(() => {});
          }
          if (closed) return;
          restarting = false;
          setBtnContent(restartBtn, createIcon("refresh", "icon icon-sm"), "重启浏览器");
          syncControls();
          if (result?.browser?.vncError) {
            setStatus("VNC 不可用", "warn");
            showOverlay("Chrome 已重启，VNC 不可用", result.browser.vncError, { loading: false });
            return;
          }
          showToast(`已重启 ${profile.id}，正在重连 VNC`, "ok");
          await connect({ retryOnce: true });
        } catch (err) {
          if (closed) return;
          restarting = false;
          setBtnContent(restartBtn, createIcon("refresh", "icon icon-sm"), "重启浏览器");
          setStatus("重启失败", "danger");
          showOverlay("重启浏览器失败", err.message || "请稍后重试", {
            loading: false,
            retryAction: true,
          });
          showToast(`重启失败: ${err.message}`, "error");
          syncControls();
        }
      };

      reconnectBtn.addEventListener("click", () => connect());
      restartBtn.addEventListener("click", restartBrowser);
      connect();
    },
  });
}
