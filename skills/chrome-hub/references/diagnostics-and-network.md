# 页面排障、网络抓包与 VNC 人工交接

做前端问题排查、抓取 HTTP 请求与响应体、监听 WebSocket/SSE 实时流、引导用户通过 VNC 完成登录或人机验证，以及排查常见报错时读取本文件。以下示例均沿用统一命令前缀：

```bash
ch=(node "<skill-dir>/scripts/chrome-hub.mjs")
hub=("${ch[@]}" --browser "${browser:?未选择 Profile}" --session "${session:?未指定 Session}" --json)
```

## 目录

1. 远程页面排障 4 步闭环
2. HTTP 请求列表与响应体读取
3. WebSocket 与 SSE 实时流捕获
4. VNC 人工登录与人机验证交接
5. 常见错误码与现象速查

## 1. 远程页面排障 4 步闭环

排查「页面白屏 / 列表无数据 / 点击报错 / 状态未更新」时，按以下 4 步收敛：

1. **清空网络缓冲并复现**：在当前 Session 先执行 `"${hub[@]}" network requests --clear`，再打开目标页或触发待排查交互，并用确定条件等待页面落地（如 `wait --load networkidle` 或 `wait <selector>`）。
2. **先看失败接口与关键接口**：
   ```bash
   "${hub[@]}" network requests --status 400-599
   "${hub[@]}" network requests --filter '/api/'
   ```
   快速区分是请求未发出、后端返回 4xx/5xx，还是接口正常但前端未渲染。
3. **定向拉接口详情与页面 DOM**：对目标请求调用 `"${hub[@]}" network request <requestId>` 查看完整 `responseBody` 与 `postData`；若接口正常，再补一条紧凑 `eval --stdin` 检查当前 URL、加载态、报错提示节点与关键 DOM 状态。
4. **收集前端 JS 异常（隐蔽模式说明）**：
   - `chrome-hub` 为规避 CDP `Runtime.enable` 反爬检测，默认不开启 `console` / `errors` 捕获（直接调用会返回空列表并提示隐蔽模式关闭）。
   - 若确实需要捕获页面未处理 JS 异常或 `console.error`，可在新会话先 `open about:blank` 建立标签页，再调用 `addinitscript` 注入轻量收集器，随后导航到目标页并用 `eval` 读回：
     ```bash
     "${hub[@]}" open "about:blank"
     "${hub[@]}" addinitscript "window.__errs=[];window.addEventListener('error',e=>window.__errs.push({t:'error',m:e.message}));window.addEventListener('unhandledrejection',e=>window.__errs.push({t:'rejection',m:String(e.reason)}));"
     "${hub[@]}" open "https://app.example.com/page"
     "${hub[@]}" eval "window.__errs"
     ```

## 2. HTTP 请求列表与响应体读取

```bash
# 1) 清空旧缓冲并启用捕获（必须在触发操作前执行）
"${hub[@]}" network requests --clear

# 2) 触发页面导航或点击后，按条件筛选列表
"${hub[@]}" network requests --filter '/api/' --method POST --type fetch,xhr

# 3) 按列表中返回的 requestId 获取详情与响应正文（注意是单数 request）
"${hub[@]}" network request "${requestId:?请使用列表中的 requestId}"
```

字段与完整性核对规则：

- 列表命令 `network requests` **不返回响应体**，仅返回元数据（`requestId`、`url`、`method`、`status`、`mimeType`、可选 `postData` 与 `truncated` 字段名数组）；响应正文在 `network request <requestId>` 的 `data.responseBody` 中读取。
- 请求日志最多保留 1000 条并淘汰最旧条目。每次判读前必须检查：
  - 列表顶层 `data.evicted`（大于 0 表示有旧请求被淘汰）；
  - 条目中的 `truncated`（非空数组表示对应字段被截断）；
  - 详情中的 `data.responseBodyError`（非空表示浏览器侧未能读出正文）。
- **缺失请求记录或存在淘汰/截断/读取失败，都不能证明业务请求未发出**；涉及写操作时须回查页面或业务记录，不要据此自动重发。

## 3. WebSocket 与 SSE 实时流捕获

适用于需要持续观察 WebSocket 帧或 `text/event-stream` 流式响应的场景（依赖容器内 `chrome-use` 支持对应子命令）。**必须先 `start`，再触发新的连接或流式请求**（CDP 不会回放开启捕获前已建立连接的历史帧）。

以 SSE 为例（`--url` 支持子串或 `*` 通配符；捕获 WebSocket 时将三条命令中的 `sse` 均换为 `ws`）：

```bash
# 1) 启动捕获
"${hub[@]}" network sse start --url '/api/events'

# 2) 触发请求后分页读取；后续轮询把上一页的 data.nextCursor 传入 --cursor
"${hub[@]}" network sse read --limit 50
"${hub[@]}" network sse read --cursor "${nextCursor:?请使用上一页 data.nextCursor}" --limit 50

# 3) 停止捕获并取回剩余分片
"${hub[@]}" network sse stop --cursor "${nextCursor:?请使用上次读取的 data.nextCursor}"
```

结果判读要点：

- WS 事件包含 `created`、`handshake`、`sent`、`received`（含 `opcode` 与 `payload`）、`closed`、`error`；SSE 事件包含 `chunk`（含 `payload` 与 `dataBase64`）与 `error`。
- 每次读取均检查 `data.missed`、`data.dropped`、错误事件以及单条事件的 `truncated` 标记；发现任何丢失或截断时，不要把捕获结果当作完整响应。

## 4. VNC 人工登录与人机验证交接

当目标站点需要人工输入账密、扫码、手机验证码或通过滑块/图形 CAPTCHA 时，通过 `chrome-hub` 内嵌的 VNC 完成人工操作（Profile 浏览器常驻运行，登录态持久化在 Profile 目录中，不会因单个 Session 退出而丢失）：

1. **停在待操作页面**：确保目标页已停在登录页或验证页，必要时用 `tab select <tabId> --activate` 将该标签页置前，方便用户在 VNC 中直接看到。
2. **向用户清晰交接**：告知用户：
   - 目标 Profile ID（例如 `work`）；
   - `chrome-hub` Web 管理台地址（同 `CHROME_HUB_URL` 根路径）；
   - 需要在 VNC 中完成的具体操作（例如「登录某工作区」或「完成人机验证」）。
3. **等待用户确认并复核**：用户回复完成后，在同一 Profile 重新检查 `get url` 与登录标识（如用户头像、接口 200），确认登录态生效后再继续后续步骤。
4. **避免过早销毁现场**：若需保留当前页面状态供用户接着操作，等待期间不要对该 Session 调用 `session stop`（默认空闲 TTL 为 30 分钟）。

## 5. 常见错误码与现象速查

| 报错或现象 | 原因与处理方式 |
|---|---|
| `profile_busy`（HTTP 429） | 该 Profile 活跃 Session 已达 `maxSessions` 上限；执行 `"${ch[@]}" session list --browser <id> --json` 清理已完成但未关闭的自建 Session，稍后重试，或在授权范围内换同一账号的空闲 Profile |
| `action_outcome_unknown` / 超时 / 流中断 | 服务端命令可能仍在执行或已完成；**先只读回查页面或业务记录**，确认未生效再决定是否重试，绝不盲目重发写操作 |
| `hub_unreachable` | 无法连接服务端或本地配置缺失；运行 `"${ch[@]}" status --json` 核查服务地址、连通性与 API Key 配置 |
| `unauthorized` / `forbidden` | API Key 无效或未授权访问目标 Profile；运行 `"${ch[@]}" browsers --json` 核对当前 Key 可见 Profile 列表 |
| `command_not_allowed` / `flag_not_allowed` / `path_not_allowed` | 触发服务端安全守卫（如传入 `--cdp`、`file://`、`tab adopt`、`close --all` 或越出工作目录的路径）；移除越权参数并改用相对本机工作目录的文件路径 |
| `element_occluded` | 目标元素被遮挡且未派发点击；先关闭弹窗或滚动到可见区域，不要原地重复点击 |
| `stale_ref` / 元素未找到 | 页面跳转或重渲染使旧 `@eN` 失效；重新执行 `snapshot -i` 获取新引用 |
| `page_not_rendered` | 客户端渲染页尚未输出正文；等待具体业务选择器或接口完成后再 `read` |
| `download-url` 报需要扩展 `ab-connect` | 纯 CDP 模式下 `download-url` 仅支持 `blob:`；普通 HTTP(S) 文件请改用 `download <selector> <本地路径> --timeout <ms>` |
| `upload_origin_mismatch` / `upload_origin_unverified` | 先核对 `--expect-origin` 与文件控件来源、跳转和 iframe。无法确认授权来源时停止，不要降级为无检查上传 |
| `wait --download` 超时未抓到文件 | 指定路径只接收随后开始的新下载；不带路径可跟踪当前页仍在进行的下载，不能找回已完成文件。结果不明时先查记录，不重复点击；新任务优先 `download <selector> <本地路径> --timeout <ms>` |
| `console` / `errors` 返回空数组 | `chrome-hub` 默认关闭 `Runtime.enable` 以维持隐蔽性；按本文件第 1 节改用 `network requests` 结合 `addinitscript` + `eval` 采集异常 |
