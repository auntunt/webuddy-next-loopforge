# Webuddy 2.0 多 Agent 团队协作解决方案与 `/mcp/v2` 完整实测报告

> **一句话定位**：不改变研发团队原有的工具习惯（Cursor / WorkBuddy / Claude Code / Codex），通过松耦合、零宿主绑定的 **9 工具 `/mcp/v2` 协议层**，让不同角色、不同 IDE 的多个 Agent 共享同一套**业务代码图谱（TMH）、版本化需求上下文、深度可信代码审查与 0-Token 真机回归验证**，实现从需求对齐到可信交付的团队级闭环。

---

## 一、企业痛点与松耦合设计原则

传统研发团队在引入多种 AI 编程工具后，普遍面临四个断层：
1. **上下文孤岛**：产品/架构在 WorkBuddy 里聊完的需求结论，研发切到 Cursor 写代码时只能手工复制粘贴，多人并发修改容易相互覆盖；
2. **存量业务盲区**：外部 Agent 只能靠零散 `grep` 猜代码，容易改坏隐藏状态机或遗漏上下游影响面；
3. **代码审查心智负担重**：大 Diff 漏审、人工复审翻找行号困难、缺少跨轮次差量清单与统一交付门禁；
4. **测试与交付脱节**：本地跑通单测不代表页面真机可用，PR 评审人看不到「审查结论 + 同行签收 + 真机截图」的统一证据。

**Webuddy `/mcp/v2` 的三条架构原则**：
- **零宿主绑定**：同一套 `POST /mcp/v2` JSON-RPC 2.0 端点，Cursor / WorkBuddy / Claude Code / Codex / CodeBuddy 开箱即用，不要求研发先进入 Webuddy 专有工作流；
- **数据库级最小权限治理**：Token 的 `projectIds` 与 `scopes` 随 `APIToken` 持久化在 MySQL `api_tokens` 表中（`project_ids_json` / `scopes_json`），受限密钥仅允许调用授权项目与工具，**绝不向外部 Agent 暴露 `approve / gate.pass` 放行权**；
- **内部高可用优先**：支持按 `repoRemote`（HTTPS/SSH 自动归一化）定位项目，免手动查项目 ID；`preflight` 预审无需服务端先克隆仓库即可秒级运行。

---

## 二、多 Agent 团队协作架构与 9 个正交工具

```mermaid
flowchart LR
    subgraph Agents["研发团队既有 Agent（零工具习惯改变）"]
        A["Agent A · 产品/架构<br/>(WorkBuddy)"]
        B["Agent B · 业务开发<br/>(Cursor / Claude Code)"]
        C["Agent C · 审查/QA<br/>(Codex / CI)"]
    end

    subgraph MCP["Webuddy 松耦合 /mcp/v2（9 个正交工具 · DB 级 Scope 管控）"]
        T1["context_save / context_get<br/>版本化上下文 + 乐观锁"]
        T2["kb_search / kb_impact / kb_chain<br/>TMH 业务图谱与源码行号证据链"]
        T3["review_run / review_get<br/>preflight 预审 / commit 正式审查"]
        T4["verify_run / verify_get<br/>0-Token Chrome 真机回归绑定审查"]
    end

    subgraph Platform["Webuddy 2.0 平台底座（客户侧自托管）"]
        P1["双栏减负「代码审查」工作台<br/>红绿 Diff + 行内批注 + 1 秒签收"]
        P2["三合一交付证据卡<br/>审查 + 同行签收 + 真机截图 → PR 回写"]
        P3["多租户隔离 & 审计日志<br/>/api/mcp/v2/audits"]
    end

    A --> T1
    B --> T1 & T2 & T3
    C --> T3 & T4
    T1 & T2 & T3 & T4 --> P1 & P2 & P3
```

### 9 个正交工具完整契约

| 能力域 | 工具名 | 所需 Scope | 核心职责 |
| :--- | :--- | :--- | :--- |
| **跨 Agent 上下文** | `context_save` | `context:write` | 保存需求/架构/避坑上下文，支持 `expected_revision` 乐观锁防并发覆盖 |
| **跨 Agent 上下文** | `context_get` | `context:read` | 按 `key` 或 `query` 拉取共享上下文，零复制粘贴跨 Agent 接力 |
| **TMH 代码图谱** | `kb_search` | `kb:read` | 检索业务域、流程、数据表、接口与团队共享知识 |
| **TMH 代码图谱** | `kb_impact` | `kb:read` | 改前评估修改目标文件/模块影响的上下游调用链与业务域 |
| **TMH 代码图谱** | `kb_chain` | `kb:read` | 追溯“业务入口 → 核心流程 → 数据表 → `file:line`”完整证据链 |
| **深度可信审查** | `review_run` | `review:run` | `mode=preflight` 秒级预审本地 Diff（不可解锁门禁）；`mode=commit` 服务端正式审查 |
| **深度可信审查** | `review_get` | `review:read` | 读取审查结论、新鲜度状态与结构化 Findings |
| **真机回归验证** | `verify_run` | `verify:run` | 启动 0-Token Headless Chrome 真机回归，支持传 `reviewId` 自动绑定证据卡 |
| **真机回归验证** | `verify_get` | `verify:read` | 查询回归测试步骤、五步自愈明细与真机截图 |

---

## 三、30 秒零门槛接入配置

在 Webuddy 平台左侧 **「访问密钥」**（`#/guide`）勾选项目范围与权限预设，一键复制即可挂入任意客户端：

- **Cursor / WorkBuddy / CodeBuddy**（`mcp.json`）：
  ```json
  {
    "mcpServers": {
      "webuddy": {
        "url": "https://webuddy.bbstack.date/mcp/v2",
        "headers": { "Authorization": "Bearer <YOUR_API_TOKEN>" }
      }
    }
  }
  ```
- **Codex**（`~/.codex/config.toml`）：
  ```toml
  [mcp_servers.webuddy]
  url = "https://webuddy.bbstack.date/mcp/v2"
  http_headers = { Authorization = "Bearer <YOUR_API_TOKEN>" }
  ```
- **Claude Code**：
  ```bash
  claude mcp add --transport http --scope user webuddy https://webuddy.bbstack.date/mcp/v2 \
    --header "Authorization: Bearer <YOUR_API_TOKEN>"
  ```

---

## 四、完整多 Agent 团队协作模拟测试报告（实测证据）

### 场景 1：三角色多 Agent（WorkBuddy → Cursor → Codex）全链路协作实测
- **测试入口**：`go test -v ./internal/httpapi/... -run "TestWebuddyMCPv2Full9ToolTeamCollaboration"`（[webuddy_mcp_v2_test.go](../../internal/httpapi/webuddy_mcp_v2_test.go)）
- **实测总耗时**：`3.30s`（含真实 Headless Chrome 真机执行 + 真实 Git 仓 SHA256 新鲜度校验）
- **实测结论**：**全部 PASS（12/12）**

| 步骤 | 模拟角色 / Agent | 调用接口 / 工具 | 实测结果与耗时 |
| :---: | :--- | :--- | :--- |
| 1 | 系统鉴权 | `POST /api/auth/tokens`（带项目级 `projectIds` 落库 MySQL） | `HTTP 201`（`0ms`），策略写入 `api_tokens` 表 |
| 2 | Agent A (`WorkBuddy`) | `tools/list` | `HTTP 200`（`0ms`），返回完整 9 工具，无 `approve/gate.pass` |
| 3 | Agent A (`WorkBuddy`) | `context_save`（按 HTTPS `repoRemote` 写入 `WEEARN-9`） | `HTTP 200`（`0ms`），成功落盘 `revision: 1` |
| 4 | Agent B (`Cursor`) | `context_get`（按 SSH `git@github.com:...` 自动匹配同项目） | `HTTP 200`（`1ms`），零复制粘贴拉取到 WorkBuddy 需求正文 |
| 5 | Agent B (`Cursor`) | `context_save`（传过期 `expected_revision: 99`） | 返回 `CONTEXT_CONFLICT` 拦截并发覆盖（`0ms`） |
| 6 | Agent B (`Cursor`) | `context_save`（传正确 `expected_revision: 1`） | `HTTP 200`（`1ms`），安全递增至 `revision: 2` |
| 7 | Agent C (`Codex`) | `review_run(mode=preflight)`（含硬编码密钥 Diff） | `HTTP 200`（`0ms`），检出硬编码密钥且 `canUnlockDeliver: false` |
| 8 | Agent C (`Codex`) | `review_get(reviewId="rev-collab-1")` | `HTTP 200`（`9ms`），返回结构化 Findings 与新鲜度状态 |
| 9 | Agent C (`Codex`) | `verify_run(reviewId="rev-collab-1")` | `HTTP 200`（`2.014s`），真实执行回归并自动绑定 `reviewId` |
| 10 | Agent C (`Codex`) | `verify_get(runId)` | `HTTP 200`（`1ms`），返回完整步骤与真机截图 |
| 11 | 团队交付门禁 | `GET /api/codereview/reviews/rev-collab-1/evidence-card` | `HTTP 200`（`9ms`），`autoTest.bindingKind == "review_linked"` |
| 12 | 审计与门禁兜底 | `GET /api/mcp/v2/audits` + 空阻断 `fail` 同行签收 | 审计留存 `WorkBuddy/Cursor/Codex` 三方记录；空阻断 `fail` 同行签收后 `gatePassed: true` |

---

### 场景 2：全新私有化部署（独立 MySQL 8.4）14 项从零验收实测
- **测试入口**：`bash scripts/verify-private-deploy.sh http://127.0.0.1:18991`（在全新 `mysql:8.4` 容器 + 全新数据目录从零启动）
- **实测结论**：**14 / 14 全部 PASS**
  - `[PASS]` `/api/health`（`kb=True`）
  - `[PASS]` 首次注册登录 + **内置 10 条企业级 SOP 自动就绪**（4 条 `pstack` + 6 条高星 Skill SOP）
  - `[PASS]` `/mcp/v2` `initialize`（`v2.2.0`）+ 9 工具校验 + WorkBuddy / Cursor / Codex 协作 + 乐观锁拦截 + `preflight` 密钥拦截
  - `[PASS]` 受限 Token 调 `/api/capabilities` 默认拒绝返回 `HTTP 403` + `/api/mcp/v2/audits` 审计留存 + 临时密钥撤销清理

---

### 场景 3：生产环境网页端「代码审查 → 真机回归 → 三合一证据卡」闭环实测
- **目标环境**：`https://webuddy.bbstack.date/`（真实项目 `WEEARN · we-earn报销系统`）
- **实测结论**：**0 JS 控制台报错、0 HTTP 4xx/5xx 异常**
  - 双栏减负「代码审查」工作台默认自动展开首文件红绿 Diff 与行内批注（支持 `file:base:L40` 与 >256KB 按文件按需拉取 Diff、已阅进度 `sessionStorage` 持久化）；
  - 点击 **`🧪 真机回归`** 跳转自动化测试页（顶部显示关联横幅与「取消关联」按钮，单次运行后自动清空 `window.__wbPendingReviewId`），真实 Headless Chrome 0-Token 跑通（`3154 ms`），返回「代码审查」页证据卡实时亮起 **`3. 回归验证: passed · 真机 Chrome · 3154ms · 已关联本审查`** + 4 张真实 Chrome 截图。

---

## 五、一键复现与持续回归命令

```bash
# 1. 运行后端全量多 Agent /mcp/v2 协作 + 门禁 + 数据库 Token Scope 测试
go test -v ./internal/httpapi/... -run "TestPersonalToken|TestWebuddyMCPv2|TestDeliveryGate"

# 2. 运行前端「代码审查」与「自动化测试」核心契约单测（零外部依赖）
node --test webtest/tests/codereview-v2.test.mjs

# 3. 对任意私有化部署实例执行 14 项一键验收（含 3 Agent /mcp/v2 实测）
./start.sh verify http://127.0.0.1:8090
```
