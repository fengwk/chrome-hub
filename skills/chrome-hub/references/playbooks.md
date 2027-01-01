# 远程浏览器高效操控实战手册

处理网页采集、多步页面交互、复杂前端控件、批量表单或透明文件上传下载时读取本文件。以下示例均沿用统一命令前缀：

```bash
hub=(node "<skill-dir>/scripts/chrome-hub.mjs" --browser "${browser:?未选择 Profile}" --session "${session:?未指定 Session}" --json)
```

## 目录

1. 减少远程往返：先探再批
2. 按成本选读取方式
3. 多步交互：`--observe`、`batch --bail`、`form fill` 与 `script -`
4. 复杂控件、iframe 与文件传输避坑
5. 批量脚本的四条防呆原则

## 1. 减少远程往返：先探再批

远程调用每次都会经过本机 CLI 到 `chrome-hub-server` 的 HTTP 往返。常见低效做法是每点一步就拉整页 `snapshot` 或截图、逐条 `get text` 再手动翻页。高效节奏分为两轮：

1. **探测轮**：打开目标页并等关键节点或接口就绪，用 `read`、一次紧凑 `eval` 或 `network requests` 摸清页面结构、就绪信号和是否存在现成只读接口。
2. **执行轮**：
   - 纯读数据优先走 `read`、`extract`、单次 `eval` 汇总 JSON 或同源只读 `fetch`。
   - 连续 2–10 步纯页面交互用 `batch --bail` 或 `script -` 合并为单次远端调用。
   - 带条件分支或批量循环处理多条对象时，先用 1 条验证流程，再通过短脚本驱动 `chrome-hub-cli`。

## 2. 按成本选读取方式

| 需求 | 首选命令 | 说明 |
|---|---|---|
| 读取文章、文档或已登录页面正文 | `"${hub[@]}" read` / `read <url> --links` | 自动等页面稳定并转成干净文本与 Markdown 表格；检查返回的 `finalUrl` 与 `truncated` |
| 提取列表、表格或重复卡片结构化字段 | `"${hub[@]}" extract --schema '<json>'` | 单次页面求值直接返回 JSON 数组，替代多次 `find`/`get` |
| 读取多个自定义 DOM 状态或弹窗信息 | `"${hub[@]}" eval --stdin` | 一次打包返回紧凑 JSON |
| 页面已有同源只读查询接口 | `"${hub[@]}" eval --stdin` 调 `fetch` | 复用当前 Profile 登录 Cookie 一步取分页或详情 |
| 寻找交互控件准备点击或输入 | `"${hub[@]}" snapshot -i` | 获取最新 `@eN` 引用；导航或切 Tab 后旧引用失效，需重新快照 |
| 核查视觉布局、图片或 Canvas 渲染 | `"${hub[@]}" screenshot ./check.png` | 仅用于视觉核验，不用于找按钮或读文字 |

同源只读 `fetch` 示例（仅用于确认无副作用的查询接口；写入接口先核对参数契约与影响）：

```bash
"${hub[@]}" eval --stdin <<'JS'
(async () => {
  const res = await fetch('/api/items?page=1&size=50', { credentials: 'include' });
  return { status: res.status, data: await res.json() };
})()
JS
```

结构化提取示例：

```bash
"${hub[@]}" extract --stdin <<'JSON'
{
  "rows": "tbody tr",
  "fields": {
    "title": "td:nth-child(1)",
    "status": "td:nth-child(2)",
    "link": { "sel": "a", "get": "@href" }
  }
}
JSON
```

## 3. 多步交互：`--observe`、`batch --bail`、`form fill` 与 `script -`

### 单步动作配合 `--observe`

对 `click`、`fill`、`select`、`pick`、`press`、`hover`、`check` 附加 `--observe`，单次调用即可返回动作后的页面变化（`observed.status`、`observed.changes`、`observed.text`），不必每次点击后再补一轮 `snapshot -i`。注意 `observed.status == "complete"` 仅表示本次采集完成，不代表业务任务已完成，需结合页面关键文本或回执确认；不要重复 `open` 当前已打开的同一 URL，遇到 `navigation_incomplete` 时先调 `get url` 核对落点。需要快速断言或对比变更时，可用 `expect <条件>`、`diff snapshot` 或 `diff screenshot --baseline <基线图>`。

### 连续纯页面步骤：`batch --bail`

适用于无文件操作的连续导航、等待、输入与点击；`--bail` 保证任一步失败立即停止，避免后续步骤在错误页面继续执行：

```bash
"${hub[@]}" batch --bail \
  'open https://console.example.com/items' \
  'wait "tbody tr" --timeout 15000' \
  'fill input[name="q"] demo' \
  'click button[type="submit"] --observe' \
  'get count "tbody tr"'
```

**边界**：`batch` 仅用于纯页面命令，不要在 `batch` 内混入 `upload`、`download`、`screenshot`、`pdf` 等本地文件操作；文件操作一律单独调用。

### 整表填充：`form fill`

标准表单控件（`input`/`select`/`textarea`/`checkbox`/`radio`/`contenteditable`）可一次填完，键名支持 `<label>`、`aria-label`、`placeholder`、`name` 或 CSS 选择器：

```bash
"${hub[@]}" form fill --stdin <<'JSON'
{
  "标题": "周报汇总",
  "优先级": "高",
  "发送通知": true
}
JSON
```

### 复杂单回合脚本：`script -`

当多步操作需要中间变量绑定或简单条件逻辑时，通过 stdin 传入 JSON 步骤列表或 JS 脚本，在单次远端调用内完成（`script -` 中产生的相对路径产物会自动回传到本机当前目录）：

```bash
"${hub[@]}" script - <<'JSON'
[
  { "do": "evaluate", "script": "document.title", "bind": "t" },
  { "do": "screenshot", "path": "step-result.png" },
  { "return": "{{t.result}}" }
]
JSON
```

JS 脚本示例（长脚本显式传 `--timeout <ms>`）：

```bash
"${hub[@]}" script --timeout 60000 <<'JS'
const title = cu.eval("document.title");
return { title, url: cu.eval("location.href") };
JS
```

## 4. 复杂控件、iframe 与文件传输避坑

| 场景或控件 | 常见问题 | 推荐做法 |
|---|---|---|
| **自定义下拉 / 自动补全（AntD、Element、react-select）** | 调 `select` 报非原生 `<select>` 或点外框打不开 | 直接用 `"${hub[@]}" pick <目标> --option '<可见文案>'`；它自动处理打开浮层、输入筛选、等待候选与校验回显；原生 `<select>` 用 `select` |
| **富文本与大段多行文本（ProseMirror、Monaco、CodeMirror、Lexical）** | shell 引号转义出错或换行变提交 | 标准编辑区用 `"${hub[@]}" fill <selector> --stdin`；已聚焦的富文本编辑器用 `"${hub[@]}" keyboard inserttext --stdin` 或 `paste` 一次写入 |
| **跨域 iframe 读取或求值** | 先跑 `frame <索引>` 再跑 `eval` 实际仍会读到主文档 | 先跑 `"${hub[@]}" frames` 获取子帧索引或 URL，再在单条命令中显式传 `--frame`：`"${hub[@]}" eval --frame 1 --stdin`（`extract` 同样支持 `--frame`） |
| **文件上传** | 点击页面上传按钮会弹出阻塞性的系统文件框 | 确认允许文件经 Hub 中转并交给目标站点后，直接用 `"${hub[@]}" upload 'input[type="file"]' ./local.png --expect-origin https://console.example.com`。按授权填协议、主机和非默认端口，不带路径。来源校验发生在交给页面前，不能阻止文件传到 Hub。核对页面附件回显；来源不符或不可验证时停止，不要去掉限制重试 |
| **文件下载** | 触发点击和监听拆开易漏事件；大文件触发 30 秒默认超时 | 首选用单条命令监听、点击、等待和回传：`"${hub[@]}" download '#export' ./report.csv --timeout 120000`；`wait --download <本机路径> --timeout <ms>` 只监听调用之后新开始的下载，不能取回之前已完成的文件；下载后核对本机文件存在且大小非零 |
| **页面遮挡 / 视口外元素** | `click` 报 `element_occluded` 且未真正点击 | 先关闭遮挡弹窗或滚动目标入视口（`scrollintoview <sel>`），不要原地盲目重复点击或改用硬编码坐标点击 |
| **原生弹窗（`alert`/`confirm`/`prompt`）** | `alert` 和 `beforeunload` 默认自动确认；`confirm`/`prompt` 需显式处理 | 遇到阻塞弹窗用 `"${hub[@]}" dialog accept [文本]` 或 `dialog dismiss`；需人工控制 `alert` 时可加 `--no-auto-dialog` |
| **多标签页管理** | 误切或误关其他标签页 | 用 `"${hub[@]}" tab list` 查看本会话拥有的稳定 ID（`t1`、`t2`），用 `open --new-tab <url>` 新建、`tab select t2` 切换（仅需前台可见性渲染时加 `--activate`）、`tab close t2` 关闭；不要按位置下标猜 Tab |

## 5. 批量脚本的四条防呆原则

1. **动手前验页面**：在关键写入前校验 `get url` 与页面核心标识，防止异步跳转未完成导致误点。
2. **先查后改（幂等）**：写入前检查目标状态是否已达成，已达成直接跳过。
3. **动态节点先标后操作**：缺少稳定选择器时，在单次 `eval` 中精确定位唯一元素并写入临时属性（如 `data-hub-target="1"`），再用语义命令操作该选择器。
4. **遇阻熔断不重发**：每次写操作后用 `wait --text` / `wait --fn` 校验明确结果；一旦收到 `action_outcome_unknown` 或网络中断，立刻停止并只读回查现状，不自动重跑写命令。
