# Webuddy 2.0 开放接口、MCP 工具与快捷指令速查手册

---

## 1. 聊天框零 Token 快捷指令（Instant Slash Commands）

直接在工作台聊天输入框发送，服务端直接执行并即时返回 Markdown 报告，**消耗 0 Token**：

| 指令 | 说明 |
| :--- | :--- |
| `/runner` | 查看所有测试机在线状态、默认执行机与 CLI 认证方式 |
| `/runner add` | 生成 10 分钟有效的双端一键接入命令（同时输出 `macOS / Linux / WSL2` Bash 命令与 `Windows 原生 PowerShell` 命令） |
| `/runner use <名称\|cloud>` | 切换默认执行机或切回平台云端执行池 |
| `/runner sync [名称\|all] [codex\|claude]` | 同步主控网关配置并隔离冲突 OAuth 文件 |
| `/runner config <名称> [codex\|claude] [model=...] [mode=official]` | 远程查询或修改测试机 CLI 配置 / 切回官方登录 |
| `/runner upgrade [名称\|all]` | 远程触发在线测试机 Runner 热升级 |
| `/test`（或 `/autotest`） | 查看当前项目固化自动化用例、版本与通过率 |
| `/test run [all\|关键词]` | 真机 Headless Chrome 极速回归，定位失效自动触发五步自愈 |

---

## 2. 云端大脑 + 本地执行 `/mcp/v2` 端点（17 个原子工具）

为支持研发团队在不改变原有工具习惯的前提下，将 Webuddy 的**项目导航、技能资产、工作台同款上下文简报、需求建单与分发、业务图谱、深度可信 Review 与本地测试实证回传**挂载进 **Cursor、WorkBuddy、Claude Code、Codex** 等任意支持 MCP 的外部 Agent（构建与测试留在个人机器本地，大脑与门禁留在云端 Server），平台提供统一的 `POST /mcp/v2`（JSON-RPC 2.0）端点：

```json
{
  "mcpServers": {
    "webuddy": {
      "url": "https://webuddy.bbstack.date/mcp/v2",
      "headers": {
        "Authorization": "Bearer <YOUR_WEBUDDY_API_TOKEN>"
      }
    }
  }
}
```

### 17 个原子工具清单（支持按 `repoRemote` 自动定位项目，无需强制先建工单）

| 能力域 | 工具名 | 说明 |
| :--- | :--- | :--- |
| **工作台同款简报** | `workbench_brief` | 一键打包下发项目概况、目标/活跃需求、TMH 代码图谱、团队共享经验与推荐 SOP，引导在个人机器本地开发测试 |
| **项目与技能发现** | `project_list` | 列出当前凭据可见的项目、仓库远端地址与默认分支 |
| **项目与技能发现** | `skill_list` / `skill_get` | 浏览并拉取平台内置与团队共享的 Pstack 工程技能规范 |
| **环境与需求分发** | `env_self_heal` | 自动探测并静默修复项目默认 SOP 绑定、远端默认分支漂移与环境状态 |
| **环境与需求分发** | `issue_get` / `issue_create` | 查询/筛选项目需求列表与详情，或直接从终端创建规范化需求单（与工作台 Chatbox 同源） |
| **本地测试回传** | `verify_report_local` | 开发者/Agent 在个人本机跑完测试后，将命令、通过状态与日志摘要回传至云端三合一交付证据卡（无需在服务端启动应用） |
| **跨 Agent 上下文** | `context_save` | 保存版本化需求/设计上下文，支持 `expected_revision` 乐观锁防并发覆盖 |
| **跨 Agent 上下文** | `context_get` | 拉取最新或指定版本的上下文摘要与来源（例如从 WorkBuddy 无缝带入 Cursor） |
| **TMH 业务图谱** | `kb_search` | 检索业务域、流程、数据表、接口与知识页 |
| **TMH 业务图谱** | `kb_impact` | 改前评估目标文件或接口影响的业务域、状态机与上下游链路 |
| **TMH 业务图谱** | `kb_chain` | 追溯“业务域 → 流程 → 数据表 → 源码行号”完整证据链 |
| **深度可信审查** | `review_run` | 支持 `mode=preflight`（本地未提交 Diff 极速预审，不解锁交付门禁）与 `mode=commit`（服务端正式审查） |
| **深度可信审查** | `review_get` | 查询审查详情、风险分层与多轮复审差量（已修复 / 仍存在 / 新增） |
| **真机自动化验证** | `verify_run` | 触发关联项目的 0-Token Headless Chrome 真机回归测试 |
| **真机自动化验证** | `verify_get` | 查询回归测试结果、五步自愈明细与真机截图证据 |

> **安全边界说明**：Webuddy 不接管外部 Agent/IDE 的模型选型与数据处理政策（由企业客户与 Agent 厂商自行约定）；Webuddy 自托管在客户环境内，默认不向供应商回传任何业务数据，并严格守住自身边界——**租户/项目级强鉴权、敏感文件（`.env*` / `*.pem` / `*.key` 等）硬拦截、绝不向外部 Agent 暴露 `approve / gate.pass` 放行工具，且所有工具调用均记录审计日志**。

---

## 3. Main Bot 内置 MCP 工具清单

| 工具名 | 能力说明 |
| :--- | :--- |
| `webuddy_kb_overview` | 免沙箱秒查项目代码图谱总览（业务域、流程、数据表与知识页） |
| `webuddy_kb_search` | 秒搜代码图谱、外部平台接入、接口、数据表与知识页 |
| `webuddy_kb_chain` | 追溯“业务域 → 流程 → 数据表 → 源码行号”完整证据链 |
| `webuddy_kb_update` | 批量增量分析并更新过期知识库页面（强制源码行号溯源） |
| `webuddy_kb_shared_search` | 检索当前租户跨项目团队共享知识中心 |
| `webuddy_ensure_project_env` | 一键自动配置并核验项目沙箱、知识库与在线执行机 |
| `webuddy_preview_start` | 一键启动项目 Web 服务并打穿 `/app-preview/<projectId>/` HTTPS 预览 |
| `webuddy_list_sops` | 查询当前项目与租户可见的已发布 SOP 流水线 |
| `webuddy_runners_manage` | 自然语言管控测试机接入、网关同步、模型切换与 OTA 升级 |
| `webuddy_autotest_manage` | 自然语言生成并真机固化回归用例、执行 0-Token 回归与自愈 |

---

## 4. 核心 HTTP REST API 速查

### 自动化测试与五步自愈（AutoTest）
- `GET  /api/webuddy/autotest/overview?projectId=...` — 获取飞轮指标、用例集、近期运行记录与判例库
- `POST /api/webuddy/autotest/cases/generate` — 自然语言探索真机 DOM 并固化确定性用例（`Rev 1`）
- `POST /api/webuddy/autotest/cases/:id/run` — 0-Token 确定性回归（失败自动触发五步诊断与 `≥ 0.80` 自愈）
- `POST /api/webuddy/autotest/suites/run` — 一键批量执行项目全量回归
- `POST /api/webuddy/autotest/cases/:id/inject-drift` — 注入 UI 改版定位漂移，用于自愈演练
- `POST /api/webuddy/autotest/cases/:id/rollback` — 一键回滚至指定快照版本并写入防误修判例
- `POST /api/webuddy/autotest/runs/:id/create-issue` — 将异常待裁定运行记录一键升级为项目缺陷单
- `GET  /api/webuddy/autotest/precedents` — 查询项目上下文判例库

### 测试机、脚本分发与 PR 交付闭环（Runner & PR Delivery）
- `GET  /runners/install.sh` / `GET /runners/install.ps1` — 分发 macOS/Linux Bash 安装脚本与 Windows 原生 PowerShell 安装/卸载脚本
- `GET  /runners/agentflow-runner?os=<darwin|linux|windows>&arch=<amd64|arm64>` — 分发三端原生 Runner 二进制（含 Windows `.exe`）
- `GET  /api/runners/:id/cli-config?provider=codex` — 远程读取测试机 CLI 配置与可用模型列表
- `PUT  /api/runners/:id/cli-config` — 远程更新网关、默认模型、同步主控或切回官方 OAuth 登录
- `POST /api/runners/bind-codes` — 签发一次性测试机安全绑定码
- `POST /api/runs/:id/create-pr` — 控制面基于运行补丁安全推送分支并创建 GitHub PR
- `POST /api/runs/:id/merge-pr` — 站内一键合入 GitHub PR（支持可选 `{"autoRelease":true,"releaseTag":"v1.0.0"}` 自动创建 GitHub Release 并同步刷新知识库）
- `POST /api/runs/:id/revert-pr` — 已合入 PR 一键生成 Revert 分支并创建 GitHub 回滚 PR（后悔药）
- `POST /api/runs/:id/mark-delivered` — 非 GitHub / 内网补丁确认线下合入后一键完成需求交付闭环并同步知识库

### 代码图谱与实时预览（KB & Preview）
- `GET  /api/webuddy/kb/overview` / `POST /api/webuddy/kb/scan` / `POST /api/webuddy/kb/chain`
- `GET  /api/webuddy/kb/shared` / `POST /api/webuddy/kb/shared`
- `POST /api/webuddy/preview/start` / `POST /api/webuddy/preview/stop`

### 类 AWS 分级权限治理、跨租户 RAM 分享与 SOP/Skill 版本发布（Governance）
- `POST /api/webuddy/governance/delegate` — 按 Permission Boundary 向下级委派角色（严禁越权授予高于自身或同级/上级成员权限）
- `GET  /api/webuddy/governance/shares` / `POST /api/webuddy/governance/shares` / `DELETE /api/webuddy/governance/shares/:id` — 类 AWS RAM 跨租户只读分享（支持 `kb_item` / `kb_project` / `sop` / `skill`）
- `GET  /api/webuddy/governance/sop-releases` / `POST /api/webuddy/governance/sop-releases` / `POST /api/webuddy/governance/sop-releases/:id/approve` — SOP / Skill 版本提审与管理员审批发布（不可变 `v1/v2`）
- `PUT  /api/webuddy/governance/sop-pins` — 项目级绑定 `pinned`（锁定版本）或 `latest`（跟随最新）引用模式
- `GET  /api/webuddy/governance/audit` — 权限委派、跨租户分享与发布审批治理审计台账
