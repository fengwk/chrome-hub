# AGENTS.md

## 项目定位

`chrome-hub` 是极简的多 Profile 远程浏览器基础设施（Go 单二进制服务端 + `chrome-hub-cli`），完整设计与不变量见 [docs/design.md](docs/design.md)。

## 工程约束

- **零额外依赖优先**：能用 Go 标准库实现的功能不引入第三方库；引入新依赖必须有明确理由。
- **不静默成功**：未实现的 HTTP 接口返回 `501 Not Implemented` 和 `chrome-use` 标准错误 envelope（`{"success":false,"error","code":"not_implemented","retryable":false}`），不返回假成功。
- **单一事实来源**：`internal/wire` 定义全部跨端协议类型；`internal/guard` 维护 `chrome-use` 全局 flag 与命令归类表，升级 `chrome-use` 版本时同步核对。
- **日志脱敏**：严禁在日志中打印 API Key 明文或完整命令 `argv`（可能含密码或 token）。
- **高内聚低耦合**：严格按领域分包，消费方定义最小接口进行依赖注入；单文件保持短小聚焦，拒绝万能大文件与跨层循环依赖。
- **统一前端样式 Token**：前端组件只消费 `tokens.css` 定义的语义 CSS 变量（Light 陶土 / Dark 终端见 `docs/design.md` §4.9），严禁组件内硬编码色值或主题分支。
- **子进程环境白名单**：拉起 Chrome / Xvfb / x11vnc / `chrome-use` 子进程时禁止继承 `os.Environ()`，只注入显式白名单变量，严禁泄漏 `CHROME_HUB_ADMIN_KEY`。
- **测试先行与静态检查**：每次提交前必须通过 `make check`（`gofmt`、`go vet`、`staticcheck`、`go test -race`、`go build`）。

## 常用命令

```bash
make check          # 完整本地校验（格式、vet、staticcheck、race 单测、构建）
make test           # go test -race -count=1 ./...
make build          # 构建 bin/chrome-hub-server 与 bin/chrome-hub-cli
```
