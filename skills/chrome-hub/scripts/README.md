# `chrome-hub` 包装脚本与配置说明

本目录的 `scripts/chrome-hub.mjs` 是 `chrome-hub` Skill 的跨平台 CLI 入口（Linux / macOS / Windows 通用，要求 Node.js `>= 18`，零第三方依赖）：

- `scripts/chrome-hub.mjs`：入口分发器，透传所有 `chrome-hub-cli` 命令与参数。
- `scripts/src/runtime.mjs`：解析可执行文件（`CHROME_HUB_BIN` → 缓存目录 → `PATH` → 首次自动下载），并在缺失连接配置失败时输出引导提示。
- `scripts/src/installer.mjs`：从 `fengwk/chrome-hub` GitHub Releases 拉取对应平台的 `.tar.gz`、校验 SHA-256 并原子写入缓存目录（支持并发安装锁与镜像源覆盖）。
- `scripts/src/http.mjs`：零依赖 HTTP(S) 下载客户端，原生支持 `HTTP_PROXY` / `HTTPS_PROXY` / `NO_PROXY` 代理与跨源重定向去凭据。
- `scripts/src/archive.mjs`：纯 Node `.tar.gz` 解压器（不依赖系统外部 `tar` 命令）。

业务命令连接指定的 Chrome Hub，不修改系统 `PATH`。服务端镜像内置官方 `chrome-use`，本机只需要 Hub 客户端，不需要浏览器扩展或 Native Messaging Host。首次执行且本机未找到 `chrome-hub-cli` 时，自动下载到 `~/.chrome-hub/bin/chrome-hub-cli`（Windows 为 `%USERPROFILE%\.chrome-hub\bin\chrome-hub-cli.exe`）后直接执行原命令。

## 连接服务端凭据配置

连接凭据由管理员在 `chrome-hub` Web 管理台签发。不要将 API Key 写入脚本、日志或回复。支持以下两种方式（环境变量优先）：

- **配置文件**（`~/.chrome-hub/config.json`，Linux/macOS 建议设权限 `600`）：
  ```json
  {
    "url": "https://<your-chrome-hub-host>",
    "key": "chk_...",
    "browser": "<optional-default-profile>"
  }
  ```
- **环境变量**：`CHROME_HUB_URL`、`CHROME_HUB_KEY`、可选 `CHROME_HUB_BROWSER`。

配置完成后运行以下两条命令验证连通性：

```bash
node "<skill-dir>/scripts/chrome-hub.mjs" status --json
node "<skill-dir>/scripts/chrome-hub.mjs" browsers --json
```

## 常用维护命令

升级服务端不会更新本机客户端。使用 `upload --expect-origin` 需要客户端与服务端均为 `v0.1.0-alpha.6` 或更新版本。可用 `--wrapper-status` 核对来源，再用 `--version --json` 查看客户端的 `data.version`，用 `status --json` 查看服务端的 `data.server.version`。`--wrapper-update` 更新缓存，不替换显式指定的 `CHROME_HUB_BIN`。

```bash
# 查看当前解析到的二进制路径与缓存元数据（不触发下载）
node "<skill-dir>/scripts/chrome-hub.mjs" --wrapper-status

# 手动更新缓存中的 chrome-hub-cli（可指定 Tag）
node "<skill-dir>/scripts/chrome-hub.mjs" --wrapper-update
node "<skill-dir>/scripts/chrome-hub.mjs" --wrapper-update --version-tag v0.1.0-alpha.6

# 离线安装本地已下载的 .tar.gz 归档或本地编译的二进制
node "<skill-dir>/scripts/chrome-hub.mjs" --wrapper-update --local /path/to/chrome-hub-cli-linux-amd64.tar.gz

# 查看包装器帮助与环境变量
node "<skill-dir>/scripts/chrome-hub.mjs" --wrapper-help
```

## 环境变量与离线回退

| 变量 | 用途 |
|---|---|
| `CHROME_HUB_BIN` | 显式指定本机已有的 `chrome-hub-cli` 路径（优先级最高，不会触发下载） |
| `CHROME_HUB_BIN_DIR` | 自定义二进制缓存目录（默认 `~/.chrome-hub/bin`） |
| `CHROME_HUB_VERSION` | 固定下载的 GitHub Release Tag |
| `CHROME_HUB_GITHUB_MIRROR` | 为 `https://github.com/...` 下载链接增加镜像前缀 |
| `CHROME_HUB_DOWNLOAD_BASE_URL` | 自定义下载镜像基地址（按 `<base>/<tag>/<asset>` 拼接；配合 `CHROME_HUB_VERSION` 可完全绕过 GitHub API） |
| `GITHUB_TOKEN` / `GH_TOKEN` | 可选，用于提高 GitHub Releases API 速率上限 |
| `HTTPS_PROXY` / `HTTP_PROXY` / `NO_PROXY` | 遵循标准代理环境变量（自动支持 HTTP 代理与 HTTPS CONNECT 隧道） |

若目标环境无外网，可在有 Go 工具链的机器上编译 `chrome-hub-cli` 后通过 `CHROME_HUB_BIN` 或 `--wrapper-update --local <路径>` 使用。

## 运行单元测试

```bash
node --test "<skill-dir>/scripts/tests/chrome-hub.test.mjs"
```
