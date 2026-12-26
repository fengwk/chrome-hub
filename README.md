# chrome-hub

`chrome-hub` 是单机部署的多 Profile 远程 Chrome 管理平台。服务端管理多套隔离的 Chrome Profile 与 noVNC 人工登录，对外暴露 HTTP API；客户端 `chrome-hub-cli` 与 `chrome-use` 命令语义一致，参数透传至服务端执行，并透明处理文件上传与下载。

> 当前状态：设计方案已落盘，已完成基础骨架与核心契约包（M0 之前）。完整架构、边界与里程碑见 [docs/design.md](docs/design.md)。

## 仓库结构

```text
cmd/
  chrome-hub-server/    服务端入口（配置加载、slog JSON 日志、优雅关闭）
  chrome-hub-cli/       客户端入口（与 chrome-use 用法一致）
internal/
  buildinfo/            构建版本元信息（-ldflags 注入）
  wire/                 服务端与 CLI 共享的 HTTP / NDJSON / ErrorEnvelope 协议类型
  guard/                服务端参数守卫（全局 flag、命令、file://、工作目录路径校验）
  hubcli/               CLI 参数提取、配置解析与内置命令分发
  serverconfig/         服务端环境变量配置与校验
  server/               HTTP 路由、中间件与处理器
deploy/                 Chrome 企业策略与 artifact lock 模版
docs/                   技术方案文档
```

## 快速构建与验证

要求 Go 1.27+（零第三方依赖），可选 `staticcheck` 做静态分析：

```bash
make build      # 构建 bin/chrome-hub-server 与 bin/chrome-hub-cli
make check      # gofmt 检查 + go vet + staticcheck + go test -race + go build
```

快速试跑骨架二进制：

```bash
./bin/chrome-hub-cli --version
./bin/chrome-hub-server --version

# 启动本地服务端（默认监听 127.0.0.1:8080）
CHROME_HUB_ADMIN_KEY=dev-admin ./bin/chrome-hub-server
curl -fsS http://127.0.0.1:8080/healthz
```
