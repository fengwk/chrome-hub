# chrome-hub

`chrome-hub` 是单机部署的多 Profile 远程 Chrome 管理平台。服务端管理多套隔离的 Chrome Profile 与嵌入式 noVNC 人工登录，对外暴露 HTTP API；客户端 `chrome-hub-cli` 与 `chrome-use` 命令语义一致，参数透传至服务端执行，并透明处理文件上传、下载、截图与 stdin 脚本。

> 当前状态：**M0–M3 核心交付已完成并通过真实 Docker + Chrome 全链路端到端验收**。完整架构、安全边界与后续演进见 [docs/design.md](docs/design.md)。

## 仓库结构

```text
cmd/
  chrome-hub-server/    服务端入口（SQLite、runtime、session、VNC、Web 管理端与优雅退出）
  chrome-hub-cli/       客户端入口（与 chrome-use 命令语义一致）
internal/
  argspec/              带路径参数与 stdin 识别/改写（CLI 与守卫共享的唯一来源）
  auth/                 Admin Key 与 SHA-256 哈希 API Key 鉴权
  buildinfo/            构建版本元信息（-ldflags 注入）
  guard/                服务端参数守卫（全局 flag、命令、file://、符号链接逃逸校验）
  hubcli/               CLI 参数提取、配置解析、透明文件上传/Range 续传下载
  runtime/              Profile 进程组管理（Xvfb + openbox + x11vnc + Google Chrome）
  server/               HTTP 路由、中间件、Data-plane / Control-plane / Metrics 处理器
  serverconfig/         服务端环境变量配置与校验
  session/              Session 生命周期、并发容量、Profile 下载锁、工作目录与空闲回收
  store/                纯 Go SQLite（WAL 单连接，profiles / api_keys / settings）
  vnc/                  30s 单次消费 VNC 票据与 WebSocket-to-RFB 代理
  webui/                go:embed 内嵌管理端（统一 Light 陶土 / Dark 终端 Token + 自托管 noVNC）
  wire/                 服务端与 CLI 共享的 HTTP / NDJSON / ErrorEnvelope 协议类型
deploy/                 Dockerfile、docker-compose.yml、artifacts.lock.env、Chrome 企业策略
skills/chrome-hub/      官方 Agent Skill：远程浏览器使用指南与命令参考
scripts/                可选 Skill 安装与测试、M0/M1/M2/M3 Docker 端到端验收
docs/                   技术方案文档
```

## 快速构建与部署

### 1. 本地构建与静态检查

要求 Go 1.27+（零 cgo），推荐安装 `staticcheck@v0.8.2`：

```bash
make check      # gofmt 检查 + go vet + staticcheck + go test -race + Skill 安装测试 + go build
make build      # 构建 bin/chrome-hub-server 与 bin/chrome-hub-cli
```

### 2. Docker Compose 一键部署服务端

```bash
export CHROME_HUB_ADMIN_KEY="$(openssl rand -hex 24)"
docker compose -f deploy/docker-compose.yml up -d --build
```

镜像使用 [官方 chrome-use CLI](https://github.com/leeguooooo/chrome-use/releases) 直连 CDP，版本和 SHA-256 由 [运行时锁文件](deploy/artifacts.lock.env) 固定。服务端和远程调用方都无需安装 Chrome 扩展或 Native Messaging Host。升级已有容器前，先结束活跃任务并保留原 `/data` 挂载及凭据。

打开浏览器访问 `http://127.0.0.1:8080/`（生产建议经反向代理暴露 HTTPS 并配置 `CHROME_HUB_ALLOWED_ORIGINS`）：

1. 使用 `CHROME_HUB_ADMIN_KEY` 登录管理端（支持 Light 陶土 / Dark 终端 / 跟随系统切换）；
2. 创建并启动 Chrome Profile，点击 **VNC 登录** 完成目标站点人工登录；
3. 在 **API Keys** 页签签发 Global 或 Profile 级 API Key。

### 3. 客户端 `chrome-hub-cli` 用法

```bash
export CHROME_HUB_URL="http://127.0.0.1:8080"
export CHROME_HUB_KEY="chk_..."

./bin/chrome-hub-cli status
./bin/chrome-hub-cli browsers
./bin/chrome-hub-cli --browser work --session task1 open https://example.com
./bin/chrome-hub-cli --browser work --session task1 screenshot ./shot.png
# 在已获授权且包含该控件的上传页执行；来源需与实际站点一致
./bin/chrome-hub-cli --browser work --session task1 upload '#file' ./brief.pdf --expect-origin https://example.com
./bin/chrome-hub-cli --browser work --session task1 session stop task1
```

### 4. 给 Agent 安装通用 Skill（可选）

直接使用 CLI 或 HTTP API 不需要 Skill 或 Node.js。[chrome-hub Skill](skills/chrome-hub/SKILL.md) 的包装器使用 Node.js 18+，可复用已安装的 `chrome-hub-cli` 或下载校验发行包。安装技能时在本仓库根目录执行：

```bash
bash scripts/install-skill.sh
```

脚本将 `skills/chrome-hub` 软链到 `~/.agents/skills/chrome-hub` 和 `~/.claude/skills/chrome-hub`。默认保留已有同名项；仓库移动后可用 `--force` 更新软链，不会覆盖普通文件或目录。使用其他 Agent 时，可复制整个 `skills/chrome-hub` 目录到其技能目录。

更新服务端不会更新客户端。使用 `upload --expect-origin` 前请将服务端及 `chrome-hub-cli` 一起升级到 `v0.1.0-alpha.6` 或更新版本。使用包装器的用户按[配置说明](skills/chrome-hub/scripts/README.md)更新并核对实际命中的客户端。

运行 `make test-skill` 可在临时 HOME 下验证安装，不连接浏览器。

## 端到端验收脚本

构建 `chrome-hub:latest` 镜像与本地 `bin/chrome-hub-cli` 后，可一键复现全部验收门禁：

```bash
CHROME_HUB_IMAGE=chrome-hub:latest ./scripts/m1-verify.sh   # 服务端多 Profile/Session、鉴权、上传下载与 SIGTERM
CHROME_HUB_IMAGE=chrome-hub:latest ./scripts/m2-verify.sh   # CLI 透明上传/下载/截图、stdin 与 script -
CHROME_HUB_IMAGE=chrome-hub:latest ./scripts/m3-verify.sh   # Web 管理端双主题 Token、API Keys 与实时 noVNC
```
