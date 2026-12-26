import RFBModule from "../vendor/novnc-rfb.js";
import { api } from "../api/client.js";
import { openModal } from "../components/modal.js";
import { showToast } from "../components/toast.js";

const RFB = RFBModule && RFBModule.default ? RFBModule.default : RFBModule;

export function openVNCViewer(profile) {
  let rfb = null;
  let closed = false;

  const disconnect = () => {
    if (rfb) {
      try {
        rfb.disconnect();
      } catch {
        // Ignore disconnect race.
      }
      rfb = null;
    }
  };

  openModal({
    title: `VNC 远程登录 · ${profile.name} (${profile.id})`,
    wide: true,
    onClose: () => {
      closed = true;
      disconnect();
    },
    renderBody: (container) => {
      const toolbar = document.createElement("div");
      toolbar.className = "vnc-toolbar";

      const left = document.createElement("div");
      left.className = "vnc-toolbar-group";

      const statusBadge = document.createElement("span");
      statusBadge.className = "badge badge-warn";
      statusBadge.textContent = "连接中...";

      const reconnectBtn = document.createElement("button");
      reconnectBtn.type = "button";
      reconnectBtn.className = "btn btn-sm";
      reconnectBtn.textContent = "重新连接";

      const scaleBtn = document.createElement("button");
      scaleBtn.type = "button";
      scaleBtn.className = "btn btn-sm";
      scaleBtn.textContent = "自适应缩放: 开";
      let scaleViewport = true;

      left.append(statusBadge, reconnectBtn, scaleBtn);

      const right = document.createElement("div");
      right.className = "vnc-toolbar-group";

      const clipInput = document.createElement("input");
      clipInput.type = "text";
      clipInput.className = "vnc-clip-input mono";
      clipInput.placeholder = "粘贴文本发送到远端剪贴板";

      const clipBtn = document.createElement("button");
      clipBtn.type = "button";
      clipBtn.className = "btn btn-sm";
      clipBtn.textContent = "发送到剪贴板";
      clipBtn.addEventListener("click", () => {
        if (!rfb || !clipInput.value) return;
        rfb.clipboardPasteFrom(clipInput.value);
        showToast("已写入远端 Chrome 剪贴板（在页面中 Ctrl+V 粘贴）", "ok");
      });

      const fsBtn = document.createElement("button");
      fsBtn.type = "button";
      fsBtn.className = "btn btn-sm";
      fsBtn.textContent = "全屏";

      right.append(clipInput, clipBtn, fsBtn);
      toolbar.append(left, right);

      const stage = document.createElement("div");
      stage.className = "vnc-stage";

      fsBtn.addEventListener("click", () => {
        if (stage.requestFullscreen) {
          stage.requestFullscreen().catch(() => {});
        }
      });

      scaleBtn.addEventListener("click", () => {
        scaleViewport = !scaleViewport;
        scaleBtn.textContent = `自适应缩放: ${scaleViewport ? "开" : "关"}`;
        if (rfb) {
          rfb.scaleViewport = scaleViewport;
        }
      });

      const setStatus = (text, kind) => {
        statusBadge.textContent = text;
        statusBadge.className = `badge badge-${kind}`;
      };

      const connect = async () => {
        disconnect();
        stage.innerHTML = "";
        setStatus("获取一次性票据...", "warn");

        try {
          const resp = await api.issueVNCTicket(profile.id);
          if (closed) return;

          const scheme = window.location.protocol === "https:" ? "wss:" : "ws:";
          const wsURL = `${scheme}//${window.location.host}/v1/admin/browsers/${encodeURIComponent(profile.id)}/vnc?ticket=${encodeURIComponent(resp.ticket)}`;

          setStatus("建立 RFB 会话...", "warn");
          rfb = new RFB(stage, wsURL, { wsProtocols: ["binary"] });
          rfb.scaleViewport = scaleViewport;
          rfb.resizeSession = false;
          rfb.focusOnClick = true;

          rfb.addEventListener("connect", () => {
            setStatus("已连接", "ok");
          });
          rfb.addEventListener("disconnect", (ev) => {
            if (closed) return;
            const clean = ev && ev.detail && ev.detail.clean;
            setStatus(clean ? "已断开" : "连接中断", clean ? "muted" : "danger");
          });
          rfb.addEventListener("clipboard", (ev) => {
            if (ev && ev.detail && typeof ev.detail.text === "string") {
              clipInput.value = ev.detail.text;
            }
          });
        } catch (err) {
          if (closed) return;
          setStatus("连接失败", "danger");
          showToast(`VNC 启动失败: ${err.message}`, "error");
        }
      };

      reconnectBtn.addEventListener("click", connect);
      container.append(toolbar, stage);
      connect();
    },
  });
}
