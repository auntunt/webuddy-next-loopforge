<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/hero-en-dark.svg">
    <img src="docs/assets/readme/hero-en.svg" alt="Webuddy 2.0 — Graph-grounded. Reviewed. Shipped. Self-hosted AI engineering workbench uniting polyglot code graphs, batched code reviews, multi-tenant SOPs, and 1-click GitHub PRs." width="100%">
  </picture>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/Webuddy-2.0-4f46e5?style=flat-square" alt="Webuddy 2.0">
  <img src="https://img.shields.io/badge/TMH-Polyglot_Code_Graph-0ea5e9?style=flat-square" alt="TMH Code Graph">
  <img src="https://img.shields.io/badge/AI_Code_Review-14K_Batched-10b981?style=flat-square" alt="AI Code Review">
  <img src="https://img.shields.io/badge/Self--Hosted-Docker-526ce8?style=flat-square&logo=docker&logoColor=white" alt="Docker Self-Hosted">
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-MIT-7b61ff?style=flat-square" alt="MIT License"></a>
</p>

<p align="center">
  <a href="README.md">简体中文</a> · <b>English</b>
</p>

<p align="center">
  <a href="#core-capabilities">Core Capabilities</a> ·
  <a href="#delivery-loop">Delivery Loop</a> ·
  <a href="#quick-start">Quick Start</a> ·
  <a href="#repositories--runners">Repos &amp; Runners</a> ·
  <a href="#sops--smart-eval">SOPs &amp; Smart Eval</a> ·
  <a href="#documentation">Docs</a>
</p>

---

**Webuddy 2.0** is an enterprise-ready, **self-hosted AI software engineering workbench** anchored on a zero-dependency **TMH Polyglot Code Graph**, uniting **Main Bot chat workspaces, visual SOP delivery pipelines, 14K batched full-repo AI code reviews, 6-dimension Trace Smart Evaluation, and strict multi-tenant governance**.

Connect **GitHub, self-hosted HTTP(S) GitLab/Gitea (including private LAN/IPv4 endpoints), Git SSH repositories**, or upload **`.zip` / `.tar.gz` code archives** directly without Git. Webuddy automatically maps business domains, execution flows, database schemas, and deterministic statecharts, orchestrates **22 coding-agent CLIs** (Codex, Claude Code, CodeBuddy, OpenCode, Cursor CLI, Gemini CLI, Antigravity, Kimi Code, Devin CLI, and more), opens real Pull Requests from the control plane even when execution runners are air-gapped, and harvests run lessons into a Tenant Shared Knowledge Hub.

---

## Core Capabilities

| Capability | Engineering Problem Solved | What Webuddy 2.0 Ships |
| :--- | :--- | :--- |
| **📊 TMH Polyglot Code Graph (`webuddy_core`)** | Coding agents hallucinate boundaries and break state transitions in legacy repos | Bundled Python-stdlib engine supporting Go, Python, TS/JS, Node HTTP, NestJS, Next.js, Rust, Java, C#, PHP, and SQL; extracts **Domains, Flows, Tables, and deterministic Statecharts**, bootstraps 4 core engineering KB pages (`glossary`, `decisions`, `pitfalls`, `open-questions`) with `file:line` evidence verification, and shallow-mirrors remote GitHub/GitLab repos automatically. |
| **🔍 14K Batched AI Code Review** | Large diffs overflow context windows or ship unverified blockers | Splits large diffs into structured review batches with blocker/advisory severity, human validity scoring, and approval-gate enforcement. |
| **🧭 Visual SOP Pipelines & `pstack` Suite** | Ad-hoc chat sessions aren't repeatable across engineering teams | Visual canvas combining **Agent, Script, Human Gate, Sub-SOP, and Preview** nodes; ships 4 generic delivery SOPs + 4 `pstack` discipline SOPs, with 1-click cloning into tenant-shared templates. |
| **🏅 6-Dim Smart Eval & Shared KB Harvesting** | Hard to diagnose slow/flaky SOPs; lessons get lost in run logs | Evaluates finished runs across 6 trace dimensions with **1-click applyable SOP governance patches**, and automatically harvests `knowledge.md` / `lessons-encoded.md` into the **Tenant Shared KB Hub**. |
| **🚀 Universal Repo Onboarding, PR Merge & Optional Auto-Release** | Private LAN GitLab URLs and air-gapped runners block PR automation | Supports **GitHub, Gitee, self-hosted HTTP(S) GitLab (including IPv4:port), Git SSH, and `.zip/.tar.gz` uploads**; materializes `repository-patch` artifacts on the control plane to push branches, open real GitHub PRs, **merge PRs in 1 click, and optionally publish GitHub Releases with auto-generated notes**, triggering incremental KB harvesting automatically. |
| **🏢 Multi-Tenant Isolation & Fine-Grained RBAC** | Multiple teams sharing one deployment leak projects, KBs, or metrics | Zero-reload SPA tenant switching, invite codes, member RBAC roles, and strict tenant isolation across projects, KB repos, shared KB, sessions, metrics, and environment views. |
| **🖥️ Live App Preview & Embedded VS Code Web** | Reviewers need live UI verification and direct workspace inspection | Launches project servers behind `/app-preview/<projectId>/` HTTPS proxying and embeds **VS Code Web** inside run details for instant file inspection and takeover. |

---

## Delivery Loop

```mermaid
flowchart LR
    A["Requirement / Clarify"] --> B["TMH Code Graph<br/>(Domains · Statecharts · Impact)"]
    B --> C["SOP Sandbox Execution<br/>(22 Agent CLIs + Scripts)"]
    C --> D["14K Batched AI Review<br/>+ Human Approval Gate"]
    D --> E["Control-Plane GitHub PR<br/>+ Live App Preview"]
    E --> F["6-Dim Trace Smart Eval<br/>+ Shared KB Harvesting"]
    F -. "Compounds knowledge" .-> B
```

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/sop-flow-en-dark.svg">
    <img src="docs/assets/readme/sop-flow-en.svg" alt="SOP flow: Requirement -> Clarify, Design, Implement, Review -> Script Test -> Human Gate -> PR Delivery" width="100%">
  </picture>
</p>

---

## Quick Start

Clone the repository on any Linux or macOS host with **Git** (the installer checks Docker, Compose, Python 3, and curl, and offers to install missing dependencies; set `WEBUDDY_YES=1` for non-interactive setup):

```bash
git clone https://github.com/auntunt/webuddy-next-loopforge.git
cd webuddy-next-loopforge
./start.sh
```

`./start.sh` pulls the pre-built multi-arch image (`linux/amd64` + `linux/arm64`), generates `.env` secrets, starts MySQL (`webuddy`) and `platform` (`0.0.0.0:8090`), applies schema extensions, and prints reachable URLs.

```bash
./start.sh status     # inspect container & health status
./start.sh logs       # follow platform logs
./start.sh pull       # pull latest release image & apply migrations
./start.sh dev        # build and run from local source
./start.sh stop       # stop containers while preserving data volumes
```

---

## Repositories & Cross-Platform Runners (macOS / Linux / Windows)

- **4 Repository Onboarding Modes**: GitHub & Gitee (`https://github.com/owner/repo`, `https://gitee.com/owner/repo`, with automatic browser `/tree`/`/blob`/`/pull` URL normalization), self-hosted LAN HTTP(S) GitLab/Gitea (`http://192.168.10.20:8929/group/repo.git`, with loopback & cloud-metadata SSRF protection), Git SSH (`git@host:group/repo.git`), and direct `.zip` / `.tar.gz` archive uploads (with concurrency lock, strict Zip-Slip rejection, and archive bomb guards).
- **Server Deployment**: Run `./start.sh` on Linux, macOS, or WSL2 — or run native Windows PowerShell with Docker Desktop (no WSL2 required):
  ```powershell
  git clone https://github.com/auntunt/webuddy-next-loopforge.git
  cd webuddy-next-loopforge
  powershell -ExecutionPolicy Bypass -File .\start.ps1
  ```
  (`start.ps1` layers `compose.windows.yaml` for Windows Docker Desktop, supports `status | logs | pull | restart | stop | down | dev | release | uninstall`, and benchmarks `ghcr.io` vs `ghcr.nju.edu.cn` automatically.) For lightweight servers (e.g. 2C4G), set `AGENTFLOW_EXECUTE_RUNS=false` to keep the server as a low-overhead control plane + `/mcp/v2` gateway (17 atomic tools) while offloading execution to local IDEs or personal Runners.
- **Native 3-Platform Runner Onboarding (Outbound HTTPS Only, Zero Open Ports)**:
  - **macOS (`arm64` / `amd64`) & Linux / WSL2 (`amd64` / `arm64`)**:
    ```bash
    curl -fsSL https://<your-host>/runners/install.sh | bash -s -- --server https://<your-host> --token <bind-code> --service
    ```
  - **Native Windows (`.exe` via PowerShell — No WSL2 Required)**:
    ```powershell
    powershell -NoProfile -ExecutionPolicy Bypass -Command "[Net.ServicePointManager]::SecurityProtocol=[Net.SecurityProtocolType]::Tls12; & ([scriptblock]::Create((irm 'https://<your-host>/runners/install.ps1'))) -Server 'https://<your-host>' -Token '<bind-code>' -Service"
    ```
    Installs native `agentflow-runner.exe` + `agentflow-gate-mcp.exe` into `%LOCALAPPDATA%\Webuddy\bin`, inherits enterprise system proxy settings, updates user `PATH`, registers logon Scheduled Task `WebuddyRunner` (without persisting bootstrap tokens in plaintext), and writes logs to `%LOCALAPPDATA%\Webuddy\logs\`. One-line uninstall: `powershell -NoProfile -ExecutionPolicy Bypass -Command "& ([scriptblock]::Create((irm 'https://<your-host>/runners/install.ps1'))) -Uninstall"`.
  - **Local IDE + `/mcp/v2` (macOS / Linux / Windows)**: Connect Cursor, Claude Code, Codex, WorkBuddy, or Windsurf directly to `POST https://<your-host>/mcp/v2` with a personal API token to query KB/context, run zero-cost `review_run(mode=preflight)` checks, and open PRs locally.

---

## SOPs & Smart Eval

- **Zero-Key Demo SOP**: The first registered account becomes platform admin and can immediately run the built-in script + human approval demo SOP without any LLM API key.
- **`pstack` Engineering SOPs & Trace Evaluation**: Clone preset SOPs into your tenant workspace, run deliveries end-to-end, score trace quality on `#/runs/:id` (**Smart Eval**), and apply recommended prompt/gate patches in one click.

---

## Documentation

| Topic | Entry Point |
| :--- | :--- |
| Production deployment, HTTPS reverse proxy, env vars, backups & releases | [Deployment Guide](docs/deployment.md) |
| Conversation workspaces, AI scheduled tasks & token pricing | [Conversation Workspaces](docs/conversation-workspaces.md) · [AI Scheduled Tasks](docs/ai-scheduled-task-capabilities.md) · [Token Pricing](docs/token-pricing.md) |
| Platform architecture & HTTP / MCP APIs | [Architecture](docs/architecture.md) · [API Reference](docs/api/README.md) · [Shared Schedules API](docs/api/shared-schedules.md) |
| Frontend UI & design conventions | [Design Conventions](design.md) |
| Chinese homepage | [简体中文主页](README.md) |

---

## License

[MIT License](LICENSE) (evolved from LoopForge with Webuddy 2.0's polyglot code graph, batched code review, multi-tenant governance, and end-to-end PR delivery suite). Third-party components retain their original licenses; see [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
