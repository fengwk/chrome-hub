# chrome-hub 技术方案

> 一句话：把多个已登录的 Chrome Profile 放到一台服务器上，Agent 和脚本用与 `chrome-use` 完全相同的命令远程操控。服务端只管浏览器、会话和文件，不理解任何站点业务。

状态：设计定稿 · M0–M3 已实现并通过真实 Chrome 全链路 Docker 验收（见 §9 里程碑）

## 1. 目标与非目标

**目标**

1. Agent 把命令前缀从 `chrome-use` 换成 `chrome-hub-cli`，其余写法、输出、退出码不变。
2. 一台服务器维护多个相互独立的 Chrome Profile，支持通过浏览器内 VNC 人工登录。
3. 同一 Profile 内多个 Agent 并行，各自的 tab 互不干扰。
4. 文件上传、下载、截图对调用方透明，路径写本机路径即可。
5. Agent 能查到自己可用的 Profile、它们的用途描述和实时负载，自行选择。
6. 服务端尽量薄：一个 Go 二进制加一个 SQLite 文件。

**非目标（V1 不做）**

插件系统、命令目录（Catalog）、域名白名单、命令级权限、自定义多路复用协议、CDP 代理、Chrome 扩展、多节点调度、写命令的自动重试或故障转移、服务端重启后的会话恢复。

## 2. 核心概念

| 概念 | 是什么 | 寿命 |
|---|---|---|
| **Profile** | 一个独立的 Chrome 用户数据目录及其进程（登录态、Cookie、代理、描述）。对外称 browser，与 chrome-use 的 `--browser` 语义一致 | 长期 |
| **Session** | 某个 Agent 或任务在一个 Profile 里的工作区，用名字标识。包含它打开的 tab、当前 tab、最近快照的元素编号（`@e1`…）、网络拦截和抓包状态，以及服务端工作目录。直接对应 chrome-use 的 `--session` | 临时：显式关闭或空闲超时后回收 |
| **Exec** | 在某个 Session 上执行一次 chrome-use 命令 | 单次 |
| **工作目录** | 每个 Session 在服务端的文件目录，exec 的 cwd，用来中转上传和下载的文件 | 随 Session |
| **API Key** | 调用凭证：Global（全部 Profile）或 Profile 级（指定 Profile 列表） | 长期 |

服务端重启时：Profile、登录态、API Key、配置都保留；所有 Session 失效（tab、元素编号、进行中的命令、未下载的文件）。Agent 下一条命令会落在新 tab 上，需要重新 `open`，但不需要重新登录。

## 3. 总体架构

```text
Agent / 业务脚本
  │  chrome-hub-cli <与 chrome-use 相同的参数>
  │  HTTPS（HTTP/2）+ Bearer API Key
  ▼
chrome-hub-server（Go 单二进制 + SQLite，Docker 单机部署）
  ├─ HTTP API：browsers · sessions · exec · files · admin · vnc
  ├─ 参数守卫：拒绝越权参数（§4.3）
  ├─ 会话管理：容量、空闲回收、工作目录
  └─ Profile 运行时（每个 Profile 一个进程组）
       Xvfb + openbox + x11vnc(127.0.0.1) + Google Chrome
         --user-data-dir=<data>/profiles/<id>/chrome
         --remote-debugging-port=<仅 127.0.0.1 的本地端口>
       exec：在工作目录中运行
         chrome-use --cdp <端口> --session <名字> <调用方参数>
       chrome-use 自己负责：按 session 拉起 daemon、隔离 tab、执行命令
```

**为什么这么薄**（均已对照 chrome-use 源码核实）

- **tab 隔离直接用 chrome-use 的。** chrome-use 以 `--cdp` 连接外部 Chrome 时，只驱动和关闭本 session 创建或接管的 tab，其余 tab 标记为 `foreign` 并拒绝操作；创建记录按 session 持久化（`cli/src/native/browser.rs` 的 `tab_ownership` 等）。所以服务端不需要 CDP 代理。
- **不自定义多路复用。** CLI 每次执行完就退出，自定义 Mux 需要本机常驻进程。HTTP/2 本身支持在一条连接上并行多个请求。每条命令多 1–2 次握手往返，相比 Agent 每轮几秒的模型耗时可以忽略。实测证明是瓶颈时再加。
- **本机不装 chrome-use。** 参数原样转发到服务端执行，CLI 与 daemon 天然同版本。

**仓库划分**

| 仓库 | 内容 |
|---|---|
| `chrome-hub`（本仓库） | `chrome-hub-server`、`chrome-hub-cli`、部署文件、设计文档和[通用 Agent Skill](../skills/chrome-hub/SKILL.md) |
| `fengwk/chrome-use`（fork，`dev` 分支） | WS/SSE 捕获功能（§4.11），提 PR 给上游，合入后切回官方 release |

通用 Skill 是可选的 CLI 使用指南。站点脚本、业务 Skill 和它们的运行时依赖在平台之外独立维护，只通过公开 CLI 或 HTTP API 调用平台。平台的构建、部署、测试和发版均不依赖这些工作流。

## 4. 设计点

### 4.1 Profile 运行时

- 每个 Profile 独立管理 Xvfb、openbox、x11vnc（只监听 127.0.0.1）和 Google Chrome。启停、重启与崩溃清理在同一 Profile 内互斥。停止时先给 Chrome 发送 SIGTERM，等待最多 5 秒，再按需强制结束并回收辅助进程。未确认停止前不能复用用户目录。
- 启动 Chrome 前（确认该 Profile 无存活进程组后），先清理 `<chrome-profile>/SingletonLock`、`SingletonCookie`、`SingletonSocket` 残留文件，避免容器强杀或宿主机重启后 Chrome 报“profile in use”无法启动。
- Chrome 参数只加必要项：`--user-data-dir`、`--remote-debugging-port`（默认只绑定 127.0.0.1）、`--proxy-server`（按 Profile 配置）、`--no-first-run`、`--no-default-browser-check`、窗口尺寸。**不加** `--no-sandbox`、`--enable-automation`、`--headless`，也**不加** `--enable-unsafe-swiftshader`（M0 实测确认：开启 SwiftShader 会触发 rebrowser `headless` 警告且拖慢软件合成点击）。
- Chrome 启动时保留一个不属于任何 Session 的空白页。Chrome 意外退出时，服务端回收旧进程组、结束其下所有 Session；自动重启前重新读取 Profile，只启动仍存在且已启用的实例，应用最新代理设置。
- Profile 以 CDP 就绪为准。启动和查询状态时不连接 VNC，不等待 RFB 握手。仅在端口分配失败、x11vnc 启动失败或进程退出时，管理 API 通过 `vncError` 记录原因，VNC 接口返回 `503 vnc_unavailable`，不影响 Chrome 和其他浏览器命令。
- **子进程环境变量白名单**：启动 Chrome、Xvfb、x11vnc 和 `chrome-use` 时**禁止继承 `os.Environ()`**，必须仅注入最小白名单变量（`PATH`、`HOME`、`DISPLAY`、`LANG`、`TMPDIR`、`AGENT_BROWSER_SOCKET_DIR`、`CHROME_USE_NO_UPDATE_CHECK=1`、`CHROME_USE_AUTO_UPGRADE=0`、`AGENT_BROWSER_SITES_NO_AUTO_UPDATE=1`），严禁将 `CHROME_HUB_ADMIN_KEY` 等服务端密钥透传进子进程。
- chrome-use 的状态按 Profile 隔离：每个 Profile 的 exec 使用独立的 `HOME=<data>/profiles/<id>/cu-home`，以及较短的 `AGENT_BROWSER_SOCKET_DIR=/run/chrome-hub/<短 id>`（Unix socket 路径上限 103 字节）。
- 通过 Chrome 企业策略 `URLBlocklist: ["file://*"]`（写入镜像的 `/etc/opt/chrome/policies/managed/`）禁止打开本地文件。这条由 Chrome 自身执行，`script` 和 `batch` 也绕不过去。

### 4.2 远程执行

- 接口：`POST /v1/browsers/{browser}/sessions/{session}/exec`，请求体 `{"argv": [...], "stdin": "<base64，可选>"}`。
- 服务端依次执行：参数守卫 → 检查 Session 容量 → 在工作目录中运行 `chrome-use --cdp <port> --session <session> <argv>`（M0 实测确认：新 Session 首次执行普通 `open <url>` 时，`chrome-use` 原生自动以 `navigation: "new-tab"` 创建自有归属 tab，不触碰 VNC/占位页，无需服务端改写 `--new-tab`）。
- 响应为 NDJSON 流：
  - 执行期间每 10 秒发一行 `{"type":"keepalive"}`，防止网关空闲超时，也让 CLI 能区分“还在执行”和“连接已断”；
  - 结束时发一行 `{"type":"result","exitCode":0,"stdout":"...","stderr":"...","truncated":false,"artifacts":[...]}`。
- stdout 和 stderr 各设上限（默认 8 MiB），超出部分截断并置 `truncated`。
- 客户端断开**不会**终止已开始的命令。CLI 不跟随执行请求的重定向；只有确认请求尚未发送或服务端明确拒绝时才能按错误类型判断是否可重试。首个响应头前断连、网关无法确认结果、响应流中断或结果帧缺少 `exitCode` / `truncated` 均按 `action_outcome_unknown` 处理，`retryable: false`，先核对实际状态。
- 同一 Session 从文件快照到执行、产物比对串行处理，不同 Session 并行执行；**同一 Profile 内的下载类命令（`download` / `download-url` / `wait --download`）通过 Profile 级下载互斥锁串行**，避免并发调用 Chrome 全局 `Browser.setDownloadBehavior` 互相覆盖下载目录。

### 4.3 参数守卫与安全模型

**安全模型：API Key 持有者可信。** 守卫的作用是防误用和防越界，而不是防恶意用户。以下边界由守卫保证：

| 规则 | 内容 | 原因 |
|---|---|---|
| 拒绝的全局 flag | `--session --browser --cdp --executable-path --extension --init-script --profile --state --session-name --proxy --proxy-bypass --args -p --provider --engine --config --download-path --screenshot-dir --user-data-dir --launch --new --auto-connect --allow-file-access --force --no-choosebrowser --remember` | 会改变浏览器连接、进程、本地持久化配置或 Profile 绑定，或者读写宿主路径。`--session` 和 `--browser` 由服务端注入 |
| 拒绝的命令与子命令 | `install upgrade extension connect reconnect daemon mcp stream mobile dashboard doctor profiles browsers session sessions adopt status auth jev`；子命令 `tab adopt`、`close --all`、`skills install/update/refresh`、`site add/update/remove`；环境变量读取 flag `--arg-env`、`--from-env`；`batch` 中的每条子命令递归应用同一套守卫 | 管理本机安装、跨 session 接管或关闭别人的 tab、在服务端拉取代码、探测容器环境变量或经 `batch` 绕过守卫。`browsers` 和 `session` 由 hub 自己实现 |
| `file://` | 参数中含 `file://`（不区分大小写）即拒绝；Chrome 策略再兜一层 | 防止读取服务器本地文件 |
| 路径参数 | 带路径的参数（见 §4.5 的表）必须是工作目录内的相对路径：不能是绝对路径，不能含 `..`，解析后不能经由符号链接逃出工作目录 | 防止上传或写出工作目录以外的文件 |

- 被拒绝时返回 chrome-use 格式的错误：`{"success":false,"error":"...","code":"flag_not_allowed|command_not_allowed|path_not_allowed","retryable":false}`。
- **已知剩余风险**：`script`（JS 或 JSON 程序）内部发起的 `upload` 可以引用工作目录以外的路径，服务端看不到。在“Key 可信”的模型下接受。
- **升级门禁**：chrome-use 的全局 flag 表（`cli/src/flags.rs` 中的 `GLOBAL_BOOL_FLAGS`、`GLOBAL_FLAGS_WITH_VALUE`）、命令表和带路径参数的用法，在本仓库的守卫表中逐项归类（放行 / 拒绝 / 带路径）。升级 chrome-use 版本时 CI 比对，出现未归类项即失败，避免新命令绕过守卫。

### 4.4 会话生命周期

- **自动创建**：首次对某个名字执行 exec 时创建。名字格式 `^[a-z0-9][a-z0-9-]{0,31}$`。
- **容量**：每个 Profile 的 `maxSessions` 默认 4，设为 1 即独占。超限时立即返回 `profile_busy` 和当前负载；不排队，不驱逐其他 Session。
- **释放**有三种情况，均幂等：

| 触发 | 动作 |
|---|---|
| 显式：chrome-use 原生 `close` / `done`，或 `chrome-hub-cli session stop <name>` | 关闭本 Session 的 tab，停止其 daemon，释放并发名额 |
| 空闲超时：默认 30 分钟，执行中的命令持续续期 | 在服务端执行 `chrome-use --session <name> close`，然后同上 |
| Profile 停止、重启或 Chrome 崩溃 | 结束其下全部 Session |

- 会话状态只保存在内存中。无论任务成功或失败，工作目录默认从 Session 移出活跃列表时起保留 12 小时，不占用并发名额。截止时间写入会话根目录的标记文件，下载不会续期。停止有执行或上传进行中的 Session，或在旧 Session 仍在关闭时复用名称，返回可重试的 `409 profile_busy`。保留期内可以继续下载，直到同名 Session 重建；已打开的下载可读完。
- 到期或同名重建时，先将旧目录原子改名，再异步清理隔离目录，避免旧清理任务删除新文件。服务启动时只恢复待清理目录，不恢复 Session，不延长已记录的期限。异常中断时仍为活跃的目录从首次恢复起计算保留期。升级前无标记的目录只在 Profile 已登记、标识合法且会话根仅有一个真实 `work/` 子目录时按旧布局接管；不符合条件的目录保留原状。

### 4.5 文件透明传输

**规则**：exec 的 cwd 就是 Session 的工作目录 `<data>/sessions/<browser>/<session>/work/`。CLI 只改写已知的带路径参数，其他参数原样转发。

| 方向 | 涉及的参数（来自 chrome-use 用法，升级门禁会核对） | CLI 怎么做 |
|---|---|---|
| 输入 | `upload <sel> <files...>`、`eval/fill/keyboard inserttext --file`、`script <file>`、`teach replay <file>`、`state load <path>`、`cookies set --curl <file>`、`diff screenshot/snapshot --baseline <file>` | 计算 sha256，`PUT .../files/in/{sha256}` 上传（幂等，同一文件只传一次）；把参数改写成 `in/<sha256>/<文件名>` |
| 标准输入 | `--stdin`、`script -` | 读取本机 stdin，放进请求的 `stdin` 字段 |
| 输出 | `download <sel> <path>`、`download-url <url> [path]`、`wait --download [path]`、`screenshot [sel] [path]`、`pdf <path>`、`state save <path>`、`network har stop [path]`、`record start/stop/restart [path]`、`trace start/stop [path]`、`canvas capture [sel] [path]`、`diff screenshot --output <file>`、`--with-screenshot <path>` | 把参数改写成 `out/exec-<请求标识>/<序号>/<文件名>`，记下“服务端路径 → 本机路径”的映射。`record` 跨命令比较路径，保留稳定的 `out/<序号>/<文件名>` |

- **回传**：exec 执行前服务端先快照工作目录（不含 `in/`）的 `(path, size, mtime_ns)`；仅当命令退出码为 0，服务端才将新增或变化的文件纳入 `artifacts`（相对路径、大小、sha256）。`out/exec-` 下只回传本次请求显式指定的文件，排除其他请求晚到的产物。CLI 遇到命令失败不回传，截图、PDF、下载等同步命令缺少指定产物时报告交付失败。CLI 逐个调用 `GET .../files/{path}`（支持 Range 续传）：先写 `<目标>.part`，校验大小和 SHA-256 后原子改名，缺少有效摘要时拒绝交付。有映射的写回原本机路径；没有映射的（如 `script` 里 `cu.screenshot('a.png')` 生成的）默认写到本机 cwd 下的相对路径（若目标已存在则不静默覆盖，自动加唯一后缀或由显式映射控制）。
- **下载超时与 `wait --download` 对齐（压测发现）**：上游 `chrome-use` 当前 `handle_download` 硬编码 30 秒超时、`handle_waitfordownload` 未设下载目录也未搬运文件、`client_overall_ceiling` 默认 180 秒。服务端先通过 Profile 级下载锁避免目录竞争，并在 `fengwk/chrome-use` fork 中一并修复上述 3 项（支持 `--timeout`、`wait --download` 落盘到目标路径、放宽大下载整体超时上限）并提上游 PR。
- `screenshot` 和 `canvas capture` 的位置参数既可能是选择器也可能是路径。CLI 按 chrome-use 自己的判定规则区分（`cli/src/commands.rs` 的 `screenshot_arg_is_image_path` 及单参数判定），并在单元测试中固定这些用例。
- 每个 Session 的工作目录默认配额 2 GiB，超出时 exec 返回 `quota_exceeded`。

### 4.6 Profile 发现与负载

- Profile 元数据：`id`、`name`、`description`（例如“已登录 ChatGPT Plus 与 Slack 绘图 Bot，日本代理”）、`tags`、`maxSessions`、`proxy`、`enabled`。
- `GET /v1/browsers` 只返回当前 Key 有权访问的 Profile，每项包括元数据、`status`（`running|starting|stopped|error`），以及 `load`（`sessions`、`maxSessions`、`tabs`、`memoryMb`）。
- `GET /v1/sessions?browser=` 返回 Session 名、所属 Profile、最后活动时间、剩余空闲时间。
- 通用 skill 中写明选择规则：先 `chrome-hub-cli browsers --json`，按 `description` 和 `tags` 找已登录目标站点的 Profile；有多个时选 `load.sessions / load.maxSessions` 最低的。

### 4.7 chrome-hub-cli

- 用法：`chrome-hub-cli [--browser <id>] [--session <name>] <chrome-use 参数...>`。远端输出完整且文件回传无误时，stdout、stderr 和退出码原样转发。`--browser` 和 `--session` 可以出现在参数任意位置（与 chrome-use 的全局 flag 一致），遇到 `--` 后停止识别。
- 解析优先级：
  - Profile：`--browser` > `CHROME_HUB_BROWSER` > 配置文件 > 唯一授权的 Profile。有多个授权 Profile 且未指定时，报错并列出可选项。
  - Session：`--session` > `CHROME_HUB_SESSION` > `AGENT_BROWSER_SESSION` > `default`。多个 Agent 共用一个 Profile 时，必须各自指定 Session。
- 连接配置：`CHROME_HUB_URL`、`CHROME_HUB_KEY`，或 `~/.chrome-hub/config.json`（`url`、`key`、`browser`）。命令行参数优先于环境变量，环境变量优先于文件。
- hub 自己实现的命令：`browsers`（别名 `list`）、`session list`、`session stop <name>`、`status`（连通性、服务端版本、Key 摘要）、`--version`。
- CLI 自身产生的错误沿用 chrome-use 格式：带 `--json` 时向 stdout 输出一个包含 `success: false`、`error`、`code`、`retryable` 的对象，否则向 stderr 输出一行文字。用法错误退出 2，其他本地错误退出 1。
- 远端已执行但输出截断（`output_truncated`）或产物回传失败（`artifact_download_failed` 等）时，CLI 非零退出，保留远端非零退出码。`--json` 仅返回一个错误对象，附 `remoteExitCode` 和 `truncated`，不拼接远端 stdout，不建议自动重跑命令。
- 跨平台单二进制，自身不保存状态，不运行后台进程。

### 4.8 鉴权

- 两级 API Key，数据库只存 sha256：Global（全部 Profile）与 Profile 级（绑定 Profile 列表）。
- Admin Key 单独管理：Profile 增删改、启停、Key 管理、VNC。
- 审计日志记录 key id、Profile、Session、命令名、退出码和耗时。**不记录完整参数**，因为其中可能有密码或 token。

### 4.9 管理端与 VNC

- 极简 Web 页面：Profile 列表（描述、负载）、启动 / 停止 / 重启、代理配置、API Key 管理、嵌入 noVNC（扫码、2FA、验证码）。
- **统一主题样式 Token 体系（Light 陶土 + Dark 终端，色板取自 `html-view`）**：
  - 支持 `Light` / `Dark` / `System` 切换（`localStorage` 持久化，默认跟随系统，通过根节点 `data-theme="light" | "dark"` 无闪烁切换）。
  - **严格 Token 约束**：所有页面与组件只消费下方同一套语义化 CSS 变量，**禁止在组件内硬编码色值、圆角或写主题条件分支**；主题层只维护一组纯变量映射，后续新增主题或微调视觉只改单文件 `tokens.css`。

| 语义 Token | 用途 | Light（`claude` 陶土） | Dark（`terminal` 终端） |
|---|---|---|---|
| `--bg` | 页面画布底 | `#faf9f5` | `#0a0e0b` |
| `--surface` | 卡片 / 面板底 | `#f5f4ed` | `#0e1410` |
| `--surface-2` | 次级表面 / 悬浮底 / 表头 | `#efede6` | `#142018` |
| `--line` | 主分隔线 / 细边框 | `#e8e6dc` | `#1c2b21` |
| `--line-2` | 强边框 / 输入框描边 | `#dad9d4` | `#2a4233` |
| `--fg-1` | 主标题 / 首要正文 | `#141413` | `#e2f5e7` |
| `--fg-2` | 次级正文 | `#3d3d3a` | `#bdd7c4` |
| `--fg-3` | 辅助说明 / 标签 | `#5f5e58` | `#93b39d` |
| `--fg-4` | 占位符 / 弱提示 | `#6b6961` | `#7c9c86` |
| `--accent` | 主强调 / 主按钮 / 焦点环 | `#a84624` | `#5af78e` |
| `--accent-2` | 图表 / 徽章次强调 | `#bb5a35` | `#6de18b` |
| `--accent-soft` | 强调淡底（选中态） | `color-mix(in srgb, var(--accent) 10%, transparent)` | `color-mix(in srgb, var(--accent) 12%, transparent)` |
| `--ok` | 运行中 / 健康 | `#576b3c` | `#0bdac9` |
| `--warn` | 启动中 / 高负载告警 | `#815b26` | `#e7b643` |
| `--danger` | 异常 / 停止 / 危险操作 | `#96382f` | `#ff8a82` |
| `--info` | 信息态 | `#3b6692` | `#80c5ff` |
| `--radius` | 面板 / 卡片圆角 | `10px` | `0px` |
| `--radius-sm` | 按钮 / 输入 / 徽章圆角 | `6px` | `0px` |
| `--font-display` | 标题字体 | `"Noto Serif SC", "Source Han Serif SC", serif` | `ui-monospace, "JetBrains Mono", monospace` |
| `--font-sans` | 正文字体 | `system-ui, -apple-system, sans-serif` | `system-ui, -apple-system, sans-serif` |
| `--font-mono` | ID / 负载 / 代理 / 日志 | `ui-monospace, "JetBrains Mono", monospace` | `ui-monospace, "JetBrains Mono", monospace` |

- **VNC 连接**：打开运行中 Profile 的 VNC 窗口时才尝试连接。一次建连（取票、WebSocket 和 RFB 握手）最多等待 60 秒，成功后不再受建连时限约束。失败或超时只在窗口内提示，可手动重连；不自动重试或重启 Chrome。关闭窗口取消本次连接。
- **VNC 鉴权与安全**：浏览器 `WebSocket` 握手不支持自定义 `Authorization` 请求头，且不得将长期 Admin Key 放进 URL。管理页先调用 `POST /v1/admin/browsers/{browser}/vnc/ticket`（Admin Key 鉴权）换取 30 秒有效、单次消费、绑定该 Profile 的一次性 `ticket`，再通过同源 WebSocket `/v1/admin/browsers/{browser}/vnc?ticket=<once>` 连接；服务端校验并立即作废 ticket，同时通过 `CHROME_HUB_ALLOWED_ORIGINS` 校验反向代理来源，绝不暴露 5900 TCP 端口。
- TLS 和对外访问控制由反向代理或网关负责。

### 4.10 存储、构建与可观测性

- SQLite（WAL 模式、单连接）。三张表：`profiles`、`api_keys`、`settings`。使用纯 Go 驱动，不依赖 cgo。
- `deploy/artifacts.lock.env` 统一固定 Google Chrome 版本、chrome-use release 的 URL 和 sha256。PR 合入前指向 `fengwk/chrome-use` 的 release。
- 日志用标准库 `log/slog` 输出 JSON，统一带 `request_id`、`browser`、`session`、`exec_id` 字段。
- `/healthz` 返回存活状态和版本。`/metrics` 提供各 Profile 状态、Chrome 内存、Session 和 tab 数、工作目录占用。

### 4.11 chrome-use fork：WS/SSE 捕获与下载修复

- **WS/SSE 捕获（先在上游开 issue 对齐接口，再写代码）**：草案 `network ws start|read|stop [--url <pattern>]` 和 `network sse start|read|stop [--url <pattern>]`，风格与现有的 `network har start|stop` 一致；`read` 支持游标续读。
- 实现方式与 chrome-use 现有功能一致：放在 `cli/src/native/` 的 network 领域，复用 `DaemonState` 已有的 `Network.enable`、iframe 会话和事件分发。WS 订阅 `Network.webSocketFrameSent/Received`；SSE 先用 `Network.streamResourceContent` 取已缓冲的部分，再接收 `Network.dataReceived` 的增量。
- **直连 CDP 下载与长任务超时修复（独立 PR 提给上游）**：
  - `handle_download` 支持 `--timeout` 覆盖默认 30 秒硬编码；
  - `handle_waitfordownload` 补齐 `Browser.setDownloadBehavior` 并将下载完成的 GUID 文件搬运到目标 `path`（避免静默返回不存在的路径）；
  - `client_overall_ceiling` 对 `download` / `waitfordownload` / `script` 按显式超时放宽（不再被 180 秒截断）。
- 遵守上游 `AGENTS.md` 的硬性要求：
  - 不调用 `Runtime.enable`，不向页面注入任何东西；
  - 缓冲区有上限，淘汰时报 `dropped`，单块过大时标记 `truncated`；
  - `Network.loadingFailed` 和启动失败都显式报错，不能静默返回空结果。
- 扩展 relay 同样支持：`extensions/ab-connect/cdp-event-filter.js` 改为只在 SSE 捕获开启时转发 `Network.dataReceived`。
- 同一个 PR 内补齐 `--help`（`cli/src/output.rs`）、README 中英文版、`skill-data/core/references`、`docs/` 与 `docs/en/`，以及本地回环测试。

## 5. HTTP API

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/healthz` | 存活与版本，无需鉴权 |
| GET | `/v1/browsers` | 当前 Key 可访问的 Profile、描述和负载 |
| GET | `/v1/sessions` | Session 列表，可用 `?browser=` 过滤 |
| POST | `/v1/browsers/{browser}/sessions/{session}/exec` | 执行 chrome-use，返回 NDJSON 流 |
| PUT | `/v1/browsers/{browser}/sessions/{session}/files/in/{sha256}` | 幂等上传输入文件 |
| GET | `/v1/browsers/{browser}/sessions/{session}/files/{path...}` | 下载产物，支持 Range 和 ETag |
| DELETE | `/v1/browsers/{browser}/sessions/{session}` | 关闭 Session |
| * | `/v1/admin/...` | Profile、Key、启停、VNC（需 Admin Key） |

所有错误响应体都使用 chrome-use 的错误格式 `{"success":false,"error","code","retryable"}`。

## 6. 代码结构

```text
cmd/chrome-hub-server/    服务端入口：读取配置、启动、优雅退出
cmd/chrome-hub-cli/       客户端入口
internal/buildinfo/       版本信息（构建时通过 -ldflags 注入）
internal/wire/            服务端与 CLI 共享的协议类型：错误格式、exec 请求与事件、browser 与 session 视图
internal/guard/           参数守卫（§4.3），服务端使用
internal/argspec/         带路径参数的识别与改写（§4.5），CLI 与守卫共用的唯一来源（M1）
internal/hubcli/          CLI：参数拆分、配置解析、命令分发
internal/serverconfig/    服务端配置（环境变量）与校验
internal/server/          HTTP 路由、中间件、处理器
internal/runtime/         Profile 进程组管理（M1）
internal/session/         Session 状态、容量、空闲回收、工作目录（M1）
internal/store/           SQLite（M1）
deploy/                   Dockerfile、artifacts.lock.env、Chrome 策略（M0）
skills/chrome-hub/        通用 Agent Skill 和命令参考（纯 Markdown）
```

依赖与模块原则：
- **单向依赖、面向接口解耦**：`server` 仅依赖 `store` / `runtime` / `session` / `auth` 暴露的窄接口（在消费方定义最小接口），严禁跨层互相持有具体实现或循环引用；所有子模块可通过 fake 独立单测，无需启动真实 Chrome 或 SQLite。
- **高内聚单一职责**：每个 `internal/*` 包只管一个清晰领域，单文件保持短小聚焦；禁止出现万能 `util` / `manager` 大文件。
- **前端模块化**：`web/` 按 `styles/tokens.css`（唯一主题源）→ `api/`（类型化请求客户端）→ `components/`（纯展示/通用控件）→ `features/`（profiles、keys、vnc）单向分层。
- **优先标准库**：新增第三方依赖（如纯 Go SQLite 驱动、WebSocket 库）必须在 PR 中说明理由并锁定版本。

## 7. 质量保障

- **静态检查**：`gofmt`、`go vet`、`staticcheck`（版本固定），作为 CI 必过项。
- **单元测试**（`go test -race`）：参数守卫、带路径参数的改写、产物映射、配置解析、鉴权、空闲回收状态机。
- **集成测试**（Docker 内真实 Chrome 和本地测试页）：
  - 两个 Session 互不驱动对方的 tab，VNC 中手动打开的 tab 不受影响；
  - 上传、下载、截图与断点续传；
  - 空闲回收；
  - 超出容量时返回 `profile_busy`；
  - 客户端断开后命令仍执行完毕；
  - `file://` 被 Chrome 策略拦截。
- **升级门禁**：见 §4.3。
- **风控回归**：升级 Chrome 或 chrome-use 后，运行 CreepJS、BrowserScan 和目标站点冒烟测试。
- **不允许静默成功**：未实现的接口一律返回 `501` 和 `not_implemented`，不返回假成功。

## 8. 安全边界汇总

| 边界 | 由谁保证 |
|---|---|
| 跨 Profile 访问 | API Key 授权；守卫阻止通过参数改变连接或 Profile |
| 跨 Session 操作 tab | chrome-use 的 tab 归属机制；守卫拒绝 `adopt`、`--force`、`close --all` 等接管类命令 |
| 读取服务器本地文件 | Chrome 策略拦截 `file://`；守卫限制路径参数只能在工作目录内（`script` 内部的引用不在保证范围内） |
| 对外暴露面 | 只开放 HTTP API。VNC、CDP 端口只监听 127.0.0.1；TLS 由网关负责 |
| 凭证泄露 | Key 只存哈希；日志不记录完整参数 |

## 9. 里程碑

| 阶段 | 内容 | 完成标准 |
|---|---|---|
| M0 实测（**已完成**） | Docker + Xvfb + 正式 Chrome `159.0.8154.112-1`，原版 `chrome-use v1.7.6` 以 `--cdp` 直连（脚本 [scripts/m0-verify.sh](../scripts/m0-verify.sh)） | **5/5 通过**：① `bot-detector.rebrowser.net` 16 项全绿 / 0 红（`runtimeEnableLeak`、`navigatorWebdriver`、`nativeTampering`、`workerConsistency` 全绿），`bot.sannysoft.com` 自动化标记全绿，CreepJS `0% headless / 0% stealth`，`chatgpt.com` 与 `jimeng.jianying.com` 直开完整首页；② 双 Session Tab 隔离与 VNC 人工页保护通过（跨 Session `tab select` / `tab close` 均被拒）；③ `target="_blank"` 弹窗准确归属 `s1`（`created`）、对 `s2` 为 `foreign`，`s1 close` 精准清理自身 2 个 Tab 且 `verifiedAbsent: true`；④ 后台 Tab `visibilityState=visible`、`rAF` 持续递增、表单填充与点击正常；⑤ Chrome 企业策略以 `ERR_BLOCKED_BY_ADMINISTRATOR` 拦截 `file:///etc/passwd` |
| M1 服务端（**已完成**） | `store`、`auth`、`argspec`、`guard`、`runtime`、`session`、`server`、多阶段 `Dockerfile`（[scripts/m1-verify.sh](../scripts/m1-verify.sh)） | **6/6 通过**：双真实 Chrome Profile 运行、Profile 级 Key 过滤与 403 隔离、多 Session 隔离与 429 `profile_busy`、透明上传/截图/206 Range 校验、`/metrics` 与密钥零泄露日志、`SIGTERM` 退出码 0 |
| M2 CLI（**已完成**） | `hubcli` 透明文件上传去重、输出改写与 Range 续传下载、`--stdin` / `script -` / heredoc 透传（[scripts/m2-verify.sh](../scripts/m2-verify.sh)） | **5/5 通过**：真实 `bin/chrome-hub-cli` 驱动容器完成 `status` / `browsers` / `open` / 本地 `upload` / `screenshot` / `download` / `eval --stdin` / `script -`（含未映射产物回传） / JS heredoc / `session stop` |
| M3 交付（**已完成**） | `vnc`（30s 单次消费票据 + Origin 校验 + WebSocket-to-RFB 代理）、`webui`（`go:embed` 统一 Light 陶土 / Dark 终端 Token + 自托管 noVNC）、`deploy/docker-compose.yml`（[scripts/m3-verify.sh](../scripts/m3-verify.sh)） | **4/4 通过**：真实 Chrome 驱动管理页登录、Light/Dark 计算 Token 与零硬编码测试全过、实时 noVNC 连接真实 `x11vnc`（`1280x900` canvas `已连接`）、403 跨源/401 伪造票据拦截与日志零泄露 |
| 并行 | chrome-use fork 的 WS/SSE PR | 上游 issue 确认接口后提交 |
| 通用 Skill | 远程浏览器操作指南、独立安装脚本 | `make test-skill` 验证入口和安装行为 |

## 10. 风险与待定项

| 项 | 影响 | 处理 |
|---|---|---|
| 直连 CDP 的风控表现不如扩展 relay | 部分站点可能识别为自动化 | M0 实测。若有站点不过，再评估为该 Profile 改用扩展 relay |
| `script` 内部可引用工作目录外的路径 | Key 持有者能读到 Chrome 用户可读的文件 | 已按“Key 可信”接受 |
| chrome-use 迭代很快（90 天约 1700 个提交） | 升级可能改变行为 | 固定版本；升级走门禁和风控回归 |
| WS/SSE PR 未被上游合入 | 需要长期维护 fork | 实现方式与上游一致，定期 rebase |
| 服务端重启后会话丢失 | 进行中的任务中断 | 有意取舍；调用方需能安全重做 |
| **待定**：项目许可证 | — | 由维护者决定后补 `LICENSE` |
| **待定**：chrome-use 站点适配器包（`site` 命令）在服务端的同步策略 | 自动同步会在服务端拉取代码 | V1 关闭自动同步，只允许运行镜像内固定版本的适配器；M1 前确认 |

## 11. 后续增强计划

- **全局默认代理与 Profile 代理模式**：复用 SQLite `settings` 表提供全局默认代理配置（如 `default_proxy`），为 Profile 的代理增加三种模式——`inherit`（继承全局代理）、`direct`（显式直连，用于国内站点如即梦）和 `custom`（单 Profile 自定义出口）；修改全局代理时支持一键批量重启受影响的 `inherit` Profile。
- **单 Profile 内存指标修正**：`SampleMetrics` 当前按进程树统计 RSS 时容易重复计入容器内共享页/多进程内存，后续改为仅按目标 Chrome 进程组（`pgid`）聚合真实私有/PSS 内存。
