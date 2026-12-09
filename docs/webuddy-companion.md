# Webuddy Companion 客户端使用指南（`feat/webuddy-companion`）

Webuddy Companion 是面向本地多 Worktree 与本地 AI 工具唤醒的轻量级伴生客户端（参考 Orca 理念，基于现有 Go 栈单二进制构建，无 Electron 膨胀）：

- 连接远端 Webuddy 控制面（默认 `http://192.168.33.94:8090`），同步项目、需求、SOP 运行与代码审查队列
- **桌面 TUI 多分屏指挥台**：基于仓内 `@xterm/xterm` 原生真终端渲染，支持 `1×1 / 1×2 / 2×2` 分屏并自动记录简洁命令轨迹
- **零 MCP 原生知识嵌入**：直接把 Webuddy 共享知识库、项目规范与个人品味压缩挂载为 `.webuddy/context.md`（写入 `.git/info/exclude`，不污染 `git status`），省去跨仓库 MCP 拉取的冗余 Token
- **桌面 Agent 会话采集与自我蒸馏图谱（Taste Graph）**：只读扫描 Claude Code、Codex CLI、Cursor、WorkBuddy 与 Companion 会话记录，按 6 大工程维度拆分「品味规则」，生成覆盖率图谱与盲区诊断，支持一键确认为本地品味或同步发布到 Webuddy 共享知识库
- 自动发现并唤醒本地 TUI CLI（`claude` / `codex` / `gemini` / `opencode` / `shell`）与桌面应用（`Cursor` / `Antigravity` / `VS Code` / `CrommaCode` / `iTerm2` / `Terminal`）
- 按任务维护隔离的 Git Worktree，支持浏览器 `webuddy://eject?...` 一键唤醒、本地零 Token `TMH risk-check` 预检及内嵌 `agentflow-runner` 托管开关

## 1. 原生桌面软件（Wails + React/TS，推荐日常打开）

```bash
# 打包内置 webuddy-companion Sidecar 的 macOS 原生客户端（约 18MB，零 Electron）
./desktop/scripts/build.sh

# 直接打开原生桌面 App（支持深/浅色模式、⌘K 命令面板、多窗格 @xterm/xterm、自我蒸馏图谱）
open "./desktop/build/bin/Webuddy Companion.app"
```

## 2. 编译命令行与环境诊断

```bash
go build -o bin/webuddy-companion ./cmd/webuddy-companion
./bin/webuddy-companion doctor
```

## 2. 配置远端服务器与 API Token

在 Webuddy 网页端「个人设置 -> API Tokens」创建 Token 后写入：

```bash
./bin/webuddy-companion config set --server http://192.168.33.94:8090 --token <你的BearerToken>
./bin/webuddy-companion config map-repo webuddy-loopforge /Users/auntlee/workspace/运维智能体/webuddy-loopforge
```

## 3. 注册系统 `webuddy://` 深链协议

macOS 注册完成后，在 Webuddy 代码审查弹窗点击「⚡ 唤醒 Webuddy Companion」即可自动拉起本地工作区：

```bash
./bin/webuddy-companion install-protocol --binary "$(pwd)/bin/webuddy-companion"
```

## 4. 两种日常使用方式

- **交互式 TUI 面板**（`orcatui` 风格，适合终端重度用户）：
  ```bash
  ./bin/webuddy-companion
  ```
  常用热键：`Tab` 切换本地 Worktrees / 远端队列，`c` Claude Code、`x` Codex、`g` Gemini、`s` Shell、`o` Cursor、`a` Antigravity、`v` VS Code、`p` TMH 预检、`w` 远端 Eject。

- **桌面 Control Deck 控制台**（适合多标签 PTY + Git Diff + 一键唤醒）：
  ```bash
  ./bin/webuddy-companion app
  ```
  默认绑定本地回环地址 `http://127.0.0.1:17390`。

## 5. 命令行直出与 Eject

```bash
# 对指定审查直接 Eject 到本地隔离 Worktree 并唤醒 Cursor
./bin/webuddy-companion eject --review <reviewId> --tool cursor

# 直接在已有 Worktree 中唤醒 Claude Code
./bin/webuddy-companion wake <worktree-id-or-path> --tool claude
```
