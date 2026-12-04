<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/hero-zh-dark.svg">
    <img src="docs/assets/readme/hero-zh.svg" alt="Webuddy 2.0 —— 图谱驱动 · 全量审查 · 可控交付。融合多语言代码图谱 (TMH)、AI 全量代码审查与多租户 SOP 流水线的企业级智能研发工作台。" width="100%">
  </picture>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/Webuddy-2.0-4f46e5?style=flat-square" alt="Webuddy 2.0">
  <img src="https://img.shields.io/badge/TMH-多语言代码图谱-0ea5e9?style=flat-square" alt="TMH 代码图谱">
  <img src="https://img.shields.io/badge/AI_Code_Review-14K_分批全量审查-10b981?style=flat-square" alt="AI 全量代码审查">
  <img src="https://img.shields.io/badge/Docker-一键自托管-526ce8?style=flat-square&logo=docker&logoColor=white" alt="Docker 自托管">
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-MIT-7b61ff?style=flat-square" alt="MIT License"></a>
</p>

<p align="center">
  <b>简体中文</b> · <a href="README.en.md">English</a>
</p>

<p align="center">
  <a href="#核心能力全景">核心能力</a> ·
  <a href="#端到端交付闭环">交付闭环</a> ·
  <a href="#三分钟快速部署">快速部署</a> ·
  <a href="#全场景代码源与执行机接入">代码源与 Runner</a> ·
  <a href="#sop-编排与智能评测">SOP 与智能评测</a> ·
  <a href="#文档导航">文档</a>
</p>

---

**Webuddy 2.0** 是一套面向研发团队的**可自托管智能软件工程工作台**——以 **TMH 多语言代码图谱**为底座，串联 **Main Bot 对话协作、可视化 SOP 交付流水线、14K 分批全量 AI 代码审查、6 维 Trace 智能评测与多租户空间治理**。

无论是直接接入 **GitHub / 私有 GitLab HTTP(S) / Git SSH 仓库**，还是零 Git 环境直接上传 **`.zip` / `.tar.gz` 代码压缩包**，Webuddy 都能自动构建业务域、流程链路与状态机图谱，统一调度 **22 种主流编程 Agent CLI**（Codex、Claude Code、CodeBuddy、OpenCode、Cursor CLI、Gemini CLI、Antigravity、Kimi Code、Devin CLI 等），并在人工验收或完结后自动向远端仓库推送分支、创建真实 Pull Request / Merge Request，同时将每次运行的工程经验自动沉淀回团队共享知识中心。

---

## 核心能力全景

| 核心模块 | 解决什么痛点 | Webuddy 2.0 工程实现 |
| :--- | :--- | :--- |
| **📊 TMH 多语言代码图谱 (`webuddy_core`)** | Agent 不懂存量业务边界、幻觉改坏状态流转、必须整仓才能建库太死板 | 零外部第三方依赖内置引擎；覆盖 Go / Python / TS / JS / Node HTTP / NestJS / Next.js / Rust / Java / C# / PHP / SQL；自动抽取**业务域 · 核心流程 · 数据表 · 确定性业务状态机 (Statecharts)**；支持**整仓镜像、多仓聚合检索及 `📂 局部/子目录扫描`**（Monorepo 子包或局部目录无需强绑完整项目即可独立建库），支持 `file:line` 源码行级溯源核验。 |
| **🔍 Review 2.0 深度可信审查与人工减负导读** | 大改动 Diff 漏审、人工复审找文件与行号心智负担重 | 14K 智能分批 + Hunk `[L行号]` 精准标注 + 过滤推断边的 TMH 业务上下文注入 + 多轮复审差量清单；前端内置**「人工审查减负导读」**（`🔴 必看 / 🟡 业务 / 折叠非核心`），支持**站内高亮展开源码、`Cursor / VS Code` 精确行号深链**与一键跳 TMH 图谱/真机回归/实时预览；严格交付门禁拦截未签收或覆盖不全的审查。 |
| **🔌 云端大脑 + 本地执行 `/mcp/v2`（17 个原子工具）** | 研发想留在 Cursor / Claude Code / Codex 本地开发测试，同时共享云端知识、需求与门禁 | 提供 `POST /mcp/v2` 标准 JSON-RPC 端点，暴露 `project_list`、`skill_list/get`、`env_self_heal`、`issue_get/create`、`workbench_brief`（工作台同款一站式上下文简报）、`context_save/get`、`kb_search/impact/chain`、`review_run/get`、`verify_run/get`、`verify_report_local`（本机测试实证回传，无需服务端起应用）共 **17 个原子工具**；严格租户隔离、敏感文件拦截，绝不向外部 Agent 暴露 `approve/merge` 放行权。 |
| **🧭 可视化 SOP 流水线 & `pstack` 纪律** | 纯对话交付不可复现、多人团队缺乏统一工程标准 | 可视化画布编排 **Agent · 脚本 · 人工关口 · 子 SOP · 预览构建** 节点；内置 4 条通用交付 SOP 与 4 条 `pstack` 工程纪律 SOP（现状核对、小步迭代、实证审查、减法重构），支持一键克隆定制为租户共享模板。 |
| **🏅 6 维 Trace 智能评测 & 经验自动沉淀** | 跑完不知道 SOP 哪里低效、踩坑经验随运行流失 | 完结运行支持一键触发大模型全链路 Trace 评测（控制流健康、耗时、工具效率、Token、错误恢复、交付完整 6 维打分），生成**一键可回写 SOP 治理补丁**；产出 `knowledge.md` / `lessons-encoded.md` 自动去重入库至**租户共享知识中心**。 |
| **🚀 全场景代码接入 & PR 合并/可选自动发版闭环** | 内网私有 GitLab / Gitee 难接入、沙箱无外网无法提 PR、合入与发版来回切页面 | 原生支持 **GitHub、Gitee、自建私有 GitLab/Gitea HTTP(S)（含局域网 IPv4 端口，严格拦截回环/云元数据 SSRF）、Git SSH、本地目录及 `.zip/.tar.gz` 压缩包上传**；控制面支持基于 `repository-patch` **一键推送创建 PR、`✅ 一键合入 PR` 及可选 `🚀 合入并自动发版`（自动创建 GitHub Release 与版本说明）**，非 GitHub 补丁亦支持一键确认线下合入闭环并自动沉淀知识库。 |
| **🏢 企业多租户隔离 & 细粒度 RBAC** | 多团队共用一套平台导致项目、知识库与指标串租 | 独立团队空间无刷秒切、邀请码准入、成员角色权限管控；项目、代码知识库、共享知识中心、会话记录、SOP 指标与环境概览均严格按租户隔离，非管理员自动脱敏并收敛特权入口。 |
| **🖥️ 实时应用预览 & 内置 Web IDE** | 后端/前端改动无法在浏览器当场验收 | 支持一键拉起项目服务并通过 `/app-preview/<projectId>/` HTTPS 安全代理内嵌交互预览；运行详情内置 **VS Code Web 工作区**，随时检视与接管沙箱文件。 |
| **🧪 AI 自动化测试与五步自愈工作台** | 自动化脚本写得慢、UI 微调易碎、纯 AI 每次现跑贵且慢 | 内置 Headless Chrome CDP 真机引擎，支持**前置登录态直接注入 + 自然语言真机固化（日常 0-Token 秒级回归 + 全步骤截图）**；定位失败自动触发**五步诊断（服务探活 → 驱动存活 → 弹窗消解 → 跨页语义防火墙 → 三维控件身份证 ≥ 0.80 门禁）**、快照一键回滚、上下文判例库沉淀及异常一键转缺陷单。 |
| **⚡ 三端原生执行机与静默自愈 (`/runner` / `/test`)** | 多台 macOS / Linux / Windows 机器需反复配环境、断链或默认分支漂移导致任务失败 | 原生支持 **macOS、Linux（含 WSL2）与 Windows 原生 `.exe`（无需 WSL2，PowerShell 一键装机+开机计划任务）**；聊天框发 `/runner` / `/test` 零 Token 管控；内置 **Silent Auto-Healer 静默自愈中心**（自动修复失效 SOP 绑定与远端默认分支对齐）及**全托管自主模式（FullAutonomy，仅平台管理员可启用）**。 |

---

## 端到端交付闭环

```mermaid
flowchart LR
    A["口语许愿 / 团队群聊 @AI"] --> B["需求自定义卡片<br/>+ TMH 业务图谱定位"]
    B --> C["SOP 沙箱构建与测试<br/>(22 种 Agent CLI + 脚本门禁)"]
    C --> D["14K 分批 AI 代码审查<br/>+ 实时应用预览"]
    D --> E["控制面一键创建 PR<br/>+ 一键合入 / 可选自动发版"]
    E --> F["6 维 Trace 智能评测<br/>+ 知识库增量同步沉淀"]
    F -. "反哺下一轮需求" .-> B
```

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/sop-flow-zh-dark.svg">
    <img src="docs/assets/readme/sop-flow-zh.svg" alt="SOP 标准交付流转：需求 → 澄清、设计、实现、独立评审 → 脚本测试 → 人工关口 → PR 交付" width="100%">
  </picture>
</p>

---

## 真实线上实测界面

> 以下截图均来自 `https://webuddy.bbstack.date/` 在真实业务项目（`we-earn` 薪酬与报销系统）上的端到端实测：

| Review 2.0 人工审查减负导读与精准跳代码/功能 | AI 自动化测试五步自愈与 4 张真机截图 |
| :---: | :---: |
| ![Review 2.0 人工审查减负导读与精准跳码](docs/assets/screenshots/review-v2-human-guide.png) | ![AI 自动化测试五步自愈与真机截图](docs/assets/screenshots/autotest-5step-healing.png) |
| **按风险分层 + 站内行号展开源码 + `Cursor / VS Code` 深链** | **三维控件身份证 + 置信度 1.00 自愈 + `Rev 3` 可回滚快照** |

---

## 三分钟快速部署

### 1. 平台服务端部署（Linux / macOS / Windows 原生 PowerShell）

**Linux / macOS（或 Windows WSL2）**：准备一台装有 **Git** 的机器（安装脚本会自动检测并按需引导补装 Docker、Docker Compose、Python 3 与 curl；支持 `WEBUDDY_YES=1` 全自动非交互安装）：

```bash
git clone https://github.com/auntunt/webuddy-next-loopforge.git
cd webuddy-next-loopforge
./start.sh
```

**Windows 原生（PowerShell + Docker Desktop，无需 WSL2）**：打开普通 **PowerShell** 执行：

```powershell
git clone https://github.com/auntunt/webuddy-next-loopforge.git
cd webuddy-next-loopforge
powershell -ExecutionPolicy Bypass -File .\start.ps1
```

> `start.ps1` 自动加载 [compose.windows.yaml](compose.windows.yaml) 将容器数据持久化到本地 `./.webuddy-data` 目录，并支持完整子命令：`.\start.ps1 status | logs | pull | restart | stop | down | dev | release | uninstall`（国内环境同样自动测速选择 `ghcr.io` 或 `ghcr.nju.edu.cn`，也可手动指定 `$env:MIRROR='ghcr.nju.edu.cn'`）。

`./start.sh` 默认直接拉取预构建多架构发布镜像（`linux/amd64` + `linux/arm64`），无需在本机耗时编译：

1. 自动生成 `.env`（唯一随机数据库密码、会话密钥及 `${WEBUDDY_DATA_DIR}` 持久化目录）；
2. 启动 `mysql`（库名 `webuddy`）与 `platform`（默认监听 `0.0.0.0:8090`）；
3. 健康检查通过后自动执行增量 Schema 迁移（含 `webuddy_code_reviews`、观测指标列与多租户存储初始化）；
4. 自动输出公网、局域网与本机可访问的工作台地址。

> **轻量服务器部署提示**：如果服务器配置较低（如 2C4G），可在 `.env` 中设置 `AGENTFLOW_EXECUTE_RUNS=false`（或 `AGENTFLOW_LOCAL_EXECUTION=false`），让服务端仅承担轻量控制面（知识库、需求、门禁与 MCP 网关），把编译与代码执行全部卸载到开发者的三端个人执行机或本地 IDE。

### 国内镜像测速与源码构建模式

针对国内网络环境，`./start.sh` 与 `./start.sh pull` 会并行探测官方 `ghcr.io` 与南京大学镜像源 `ghcr.nju.edu.cn`，严格校验 SHA-256 Manifest 摘要一致后高速拉取：

```bash
./start.sh                                                                 # 自动测速选择最快镜像源启动
MIRROR=ghcr.nju.edu.cn ./start.sh pull                                     # 强制经南京大学镜像拉取升级
GOPROXY=https://goproxy.cn,direct NPM_REGISTRY=https://registry.npmmirror.com ./start.sh dev
                                                                           # 使用国内 Go/npm 源从本地源码构建启动
```

常用生命周期命令：

```bash
./start.sh status     # 查看服务容器与健康状态
./start.sh logs       # 实时查看平台日志
./start.sh pull       # 拉取最新镜像并执行无损增量迁移
./start.sh restart    # 平滑重启平台容器
./start.sh stop       # 停止服务（完整保留数据库与持久化卷）
./start.sh dev        # 切换至本地源码构建模式
./start.sh release    # 切回预编译发布镜像模式
```

### 2. 三端个人执行机（Runner）一键安装与使用（macOS / Linux / Windows 原生）

登录 Webuddy 后进入 **「执行机 / 接入新机器」**，界面会自动识别当前系统并生成带 10 分钟有效绑定码的一键接入命令（也可手动切换 `macOS / Linux / WSL2` 与 `Windows (PowerShell)` 标签）。执行机**仅主动出站连接平台，不开放任何本机端口**，Agent CLI 凭据与代码算力完全留在个人电脑上：

| 终端平台 | 支持架构 | 一键安装并后台常驻命令 | 运行目录 / 自启与卸载 |
| :--- | :--- | :--- | :--- |
| **macOS** | Apple Silicon (`arm64`) / Intel (`amd64`) | `curl -fsSL https://<平台域名>/runners/install.sh \| bash -s -- --server https://<平台域名> --token <绑定码> --service` | 自动注册 `launchd` 后台常驻；页面提供一键卸载命令 |
| **Linux / WSL2** | `amd64` / `arm64` | `curl -fsSL https://<平台域名>/runners/install.sh \| bash -s -- --server https://<平台域名> --token <绑定码> --service` | 自动注册 `systemd` 用户服务（无 systemd 时后台守护）；自动复用本机已登录 CLI |
| **Windows 原生（无需 WSL2）** | `amd64` / `arm64`（原生 `.exe`） | `powershell -NoProfile -ExecutionPolicy Bypass -Command "[Net.ServicePointManager]::SecurityProtocol=[Net.SecurityProtocolType]::Tls12; & ([scriptblock]::Create((irm 'https://<平台域名>/runners/install.ps1'))) -Server 'https://<平台域名>' -Token '<绑定码>' -Service"` | 安装至 `%LOCALAPPDATA%\Webuddy\bin` 并加入 `PATH`、自动继承系统代理并解除 SmartScreen 限制、注册开机计划任务 `WebuddyRunner`（引导令牌不落盘至启动脚本，且自适应内网 `http://` 与公网 `https://`）；一键卸载：`powershell -NoProfile -ExecutionPolicy Bypass -Command "& ([scriptblock]::Create((irm 'https://<平台域名>/runners/install.ps1'))) -Uninstall"` |

> **三端纯本地 IDE + `/mcp/v2` 免装执行机模式**：macOS / Linux / Windows 上使用 Cursor、Claude Code、Codex、WorkBuddy、Windsurf 的开发者，也可不装执行机——直接在 IDE 中配置 MCP 端点 `https://<平台域名>/mcp/v2`（携带个人 API Token），即可在本地写代码、本地启动调试、本地 `review_run(mode=preflight)` 毫秒级自检并直接提交 PR。

---

## 全场景代码源与执行机接入

### 1. 四种代码接入方式（新建项目向导第 2 步直达）
- **GitHub / Gitee 仓库**：在「设置 → Git 配置」粘贴个人访问令牌（或启用 GitHub OAuth），粘贴 `https://github.com/owner/repo`、`https://gitee.com/owner/repo`、`git clone ...` 甚至浏览器子页面链接（`/blob/...`、`/tree/...`、`/pull/...`）均可自动归一化绑定、镜像扫描知识库，并支持控制面自动/一键创建 PR。
- **自建私有 GitLab / Gitea HTTP(S)**：原生支持企业局域网域名或内网 IPv4 端口地址（如 `http://192.168.10.20:8929/group/repo.git`、`https://gitlab.corp.local/team/app.git`）配合主机级 HTTP 访问令牌（安全策略默认拦截本机回环与云元数据 SSRF）。
- **Git SSH 仓库**：支持 `git@host:group/repo.git` 与自定义端口 `ssh://git@host:port/group/repo.git`，平台内置 SSH 主机指纹信任管理与非交互超时保护。
- **零 Git 代码压缩包直传**：在建项向导或项目设置直接拖拽上传 `.zip` / `.tar.gz` / `.tgz` 源码包（内置项目级并发上传锁、Zip-Slip/Tar-Slip 整包拒收、解压炸弹与文件数上限防护、自动过滤 `__MACOSX`/`.DS_Store`），自动持久化解压至 `${WEBUDDY_DATA_DIR}/uploaded-repos` 并触发全量 TMH 图谱构建。

### 2. 22 种编程 Agent CLI 与三端执行算力
平台支持三类执行算力，按项目与会话自由组合：
- **内置 Docker 沙箱**：服务端开箱即用，每次对话工作区或 SOP 运行分配独立隔离容器；
- **三端独立 Runner 执行机（macOS / Linux / Windows 原生 `.exe`）**：一行命令将个人电脑或测试机接入控制面，直接复用本机已登录的 **Codex、Claude Code、CodeBuddy、OpenCode、Cursor CLI、Gemini CLI** 等 22 种 CLI 算力与内网测试环境；
- **全托管自主模式（FullAutonomy）**：由**平台管理员**在项目设置中按需开启，支持 AI 自主补齐依赖、启停本地测试服务、自动自愈接管与上游返工（受硬停机安全红线保护，绝不绕过错仓、缺密或高危删库操作）。

---

## SOP 编排与智能评测

1. **开箱即用模板**：
   - **免 Key 快速体验**：注册首个账号（自动成为平台管理员）后即可运行体验项目中的「平台验收 · 脚本与审批」SOP；
   - **`pstack` 工程纪律套件**：内置 `pstack · 现状核对`、`pstack · 小步迭代与实证交付`、`pstack · 实证代码审查`、`pstack · 减法重构`，团队管理员可一键克隆至当前租户空间共享。
2. **智能评测闭环**：
   - 任意已完结 SOP 运行打开「智能评测」标签页即可启动 6 维量化诊断，针对薄弱节点直接点击 **「应用此修改」** 将门禁或提示词补丁回写至流程定义。

---

## 文档导航与配套官网

- **产品官网与交互式文档门户（零构建静态站）**：[site/index.html](site/index.html) · [site/docs.html](site/docs.html)

| 主题 | 文档入口 |
| :--- | :--- |
| 3 分钟快速部署与首次上手（含 4 种代码源接入） | [快速部署与上手指南](docs/webuddy/quickstart.md) · [生产运维指南](docs/deployment.md) |
| AI 自动化测试、真机固化、五步自愈与判例库 | [AI 自动化测试与五步自愈指南](docs/webuddy/autotest-self-healing.md) |
| 测试机（Runner）接入、官方登录与网关零耦合管控 | [测试机与网关管控指南](docs/webuddy/runners-and-gateways.md) |
| TMH 代码图谱、14K 全量代码审查与多租户团队协作 | [代码图谱与全量审查指南](docs/webuddy/code-graph-and-review.md) |
| 开放 HTTP API、MCP 工具与零 Token 快捷指令速查 | [API 与快捷指令速查手册](docs/webuddy/api-and-slash-commands.md) · [OpenAPI 参考](docs/api/README.md) |
| 对话工作区机制、AI 定时任务与 Token 成本核算 | [对话工作区](docs/conversation-workspaces.md) · [AI 定时任务](docs/ai-scheduled-task-capabilities.md) · [Token 成本统计](docs/token-pricing.md) |
| 平台架构与前端视觉规范 | [系统架构](docs/architecture.md) · [前端设计约定](design.md) |
| 英文版主页 | [English README](README.en.md) |

---

## 开源许可

本项目采用 [MIT License](LICENSE) 开源（基于 LoopForge 架构深度演进构建 Webuddy 2.0 代码图谱、全量审查、多租户治理与全链路交付体系）。第三方依赖组件保留各自原始许可证与声明，详见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。
