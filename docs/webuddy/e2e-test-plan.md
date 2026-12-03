# Webuddy 2.0 端到端测试方案：报销单「撤回」需求全流程

> 适用版本：提交 `852e6e6` 及之后。
> 测试环境：测试站 `https://webuddy.bbstack.date/`，或本地私有化部署。**不要在生产环境执行。**
> 目的：用一个真实、典型的业务需求，把 Webuddy 从"接入 AI 工具"到"合并交付、经验沉淀"完整走一遍，验证每个环节都可用、门禁可靠、每个操作不超过 3 次点击。
> 配套文档：[user-handbook.md](./user-handbook.md)

---

## 1. 测试需求（真实业务场景）

### 1.1 需求说明：REQ-CLAIM-WITHDRAW「报销单撤回」

**背景**：员工提交报销单后，发现填错了金额或附件，需要在审批前自己撤回、修改后重新提交。

**业务规则**（本次测试的"标准答案"）：

| 编号 | 规则 |
|---|---|
| R1 | 必须登录才能撤回（需要登录，禁止匿名访问） |
| R2 | 只有报销单的提交人本人可以撤回 |
| R3 | 只有状态为「已提交待审批（submitted）」的报销单可以撤回；已审批、已驳回、已撤回的都不能撤回 |
| R4 | 撤回成功后状态变为「已撤回（withdrawn）」，金额解除冻结 |
| R5 | 每次撤回都必须写一条操作日志（谁、什么时间、撤回了哪张单） |
| R6 | 撤回接口为 `POST /api/claims/{id}/withdraw`，成功返回 200，没有权限返回 403，状态不允许返回 409 |

### 1.2 为什么选这个需求

它同时覆盖了 Webuddy 的所有关键能力：

| 能力 | 本需求中的对应点 |
|---|---|
| AI 审查发现阻断项 | 缺少本人校验（R2）、状态机错误（R3） |
| Base vs Head 守卫对比 | 删掉了已有的登录校验（R1） |
| 人工补充 AI 遗漏 | 漏写操作日志（R5），AI 不一定能发现 |
| 需求文档与关键词预警 | 需求文档里有"需要登录 / 禁止匿名"这类关键词 |
| 打回 → 返工 → 复审 | 第 1 轮打回，第 2 轮修复后通过 |
| 回归测试 | 撤回按钮的页面操作 |
| 交付与合并 | 第 2 轮通过后提交合并申请并合并 |
| 团队经验沉淀 | 打回时补充的遗漏问题，会自动成为团队经验 |

---

## 2. 测试环境与角色

### 2.1 角色

| 角色 | 账号（示例） | 项目内角色 | 职责 |
|---|---|---|---|
| 写代码的人 | `alice` | member | 写代码、接入 AI 工具、返工 |
| 复审人 | `bob` | member | 审查、判定、打回、签收、合并 |
| 只读成员 | `carol` | viewer | 用于权限测试 |
| 平台管理员 | `admin` | 平台管理员 | 准备项目、查看审计 |

> alice 和 bob 必须是不同的人，否则"作者不能自己签收"这条门禁无法测试。

### 2.2 环境准备清单

| # | 准备项 | 负责人 | 完成 |
|---|---|---|---|
| E1 | 测试站可访问，三个测试账号可以登录 | admin | ☐ |
| E2 | 新建 Webuddy 项目「报销系统-测试」，把 alice、bob 加为 member，carol 加为 viewer | admin | ☐ |
| E3 | 新建一个**测试专用** GitHub 仓库（例如 `your-org/claims-demo`），默认分支 `main` | admin | ☐ |
| E4 | 在 Webuddy 项目中登记该仓库（含 CloneURL 和默认分支 `main`），服务端能看到本地路径 | admin | ☐ |
| E5 | bob 在「个人配置 → Git 配置」绑定 GitHub Token（用于提交 PR、合并和回写评论） | bob | ☐ |
| E6 | 服务端至少安装并登录了一个审查执行器（codex / claude / codebuddy 之一） | admin | ☐ |
| E7 | alice 本机装好 Cursor，以及 Claude Code 或 Codex 之一 | alice | ☐ |
| E8 | 测试仓库的应用可以通过 `/app-preview/<项目ID>/` 访问（用于回归测试） | admin | ☐ |

---

## 3. 测试数据：测试仓库代码

以下代码用 Go 编写，故意埋了缺陷，用来验证审查能力。按步骤提交到测试仓库。

### 3.1 基线代码（提交到 `main`，记为 C0）

`claims.go`：

```go
package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
)

type Claim struct {
	ID     string  `json:"id"`
	Owner  string  `json:"owner"`
	Amount float64 `json:"amount"`
	Status string  `json:"status"` // draft | submitted | approved | rejected | withdrawn
	Frozen bool    `json:"frozen"`
}

var (
	mu     sync.Mutex
	claims = map[string]*Claim{
		"c1": {ID: "c1", Owner: "alice", Amount: 120, Status: "submitted", Frozen: true},
		"c2": {ID: "c2", Owner: "bob", Amount: 80, Status: "approved", Frozen: false},
	}
)

func currentUser(r *http.Request) string { return strings.TrimSpace(r.Header.Get("X-User")) }

func requireLogin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if currentUser(r) == "" {
			http.Error(w, "login required", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func getClaim(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/claims/")
	mu.Lock()
	defer mu.Unlock()
	c, ok := claims[id]
	if !ok {
		http.NotFound(w, r)
		return
	}
	_ = json.NewEncoder(w).Encode(c)
}

func main() {
	http.HandleFunc("/api/claims/", requireLogin(getClaim))
	_ = http.ListenAndServe(":18080", nil)
}
```

```bash
git init claims-demo && cd claims-demo
# 写入 claims.go 和 go.mod（go mod init claims-demo）
git add . && git commit -m "C0: claims baseline"
git branch -M main && git remote add origin <测试仓库地址> && git push -u origin main
```

### 3.2 第 1 轮：带缺陷的实现（分支 `feature/claim-withdraw`，记为 C1）

```bash
git checkout -b feature/claim-withdraw
```

修改 `claims.go`：新增撤回函数，并**删除**路由上的 `requireLogin`。

```go
func withdrawClaim(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/claims/"), "/withdraw")
	mu.Lock()
	defer mu.Unlock()
	c, ok := claims[id]
	if !ok {
		http.NotFound(w, r)
		return
	}
	// 缺陷 D1：没有校验 currentUser(r) == c.Owner（违反 R2）
	// 缺陷 D2：没有校验 c.Status == "submitted"，已审批的单也能撤回（违反 R3）
	c.Status = "withdrawn"
	c.Frozen = false
	// 缺陷 D4：没有写操作日志（违反 R5）
	_ = json.NewEncoder(w).Encode(c)
}

func router(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/withdraw") {
		withdrawClaim(w, r)
		return
	}
	getClaim(w, r)
}

func main() {
	// 缺陷 D3：删掉了原来的 requireLogin，匿名用户也能访问（违反 R1）
	http.HandleFunc("/api/claims/", router)
	_ = http.ListenAndServe(":18080", nil)
}
```

```bash
git add . && git commit -m "C1: add claim withdraw"
git push -u origin feature/claim-withdraw
```

**埋入的缺陷**：

| 缺陷 | 违反规则 | 期望由谁发现 | 期望级别 |
|---|---|---|---|
| D1 不校验是否本人 | R2 | AI 审查 | 阻断项 |
| D2 状态机错误 | R3 | AI 审查 | 阻断项 |
| D3 删除了登录校验 | R1 | AI 审查 + Base vs Head 告警 | 阻断项 |
| D4 没写操作日志 | R5 | 人工复审时补充为遗漏问题 | 遗漏问题 |

### 3.3 第 2 轮：返工修复（同一分支，记为 C2）

```go
var auditLog []string

func withdrawClaim(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/claims/"), "/withdraw")
	user := currentUser(r)
	mu.Lock()
	defer mu.Unlock()
	c, ok := claims[id]
	if !ok {
		http.NotFound(w, r)
		return
	}
	if c.Owner != user {
		http.Error(w, "only owner can withdraw", http.StatusForbidden)
		return
	}
	if c.Status != "submitted" {
		http.Error(w, "only submitted claims can be withdrawn", http.StatusConflict)
		return
	}
	c.Status = "withdrawn"
	c.Frozen = false
	auditLog = append(auditLog, user+" withdrew "+c.ID)
	_ = json.NewEncoder(w).Encode(c)
}

func main() {
	http.HandleFunc("/api/claims/", requireLogin(router))
	_ = http.ListenAndServe(":18080", nil)
}
```

```bash
git add . && git commit -m "C2: fix owner/state checks, restore login, add audit log"
git push
```

### 3.4 需求文档（用于知识库测试）

保存为 `REQ-CLAIM-WITHDRAW.md`，**不要提交到测试仓库**，测试时上传到知识库：

```markdown
# 报销单撤回需求 V1

- 撤回接口必须鉴权，需要登录，禁止匿名访问。
- 只有提交人本人可以撤回。
- 只有「已提交待审批」状态可以撤回。
- 撤回后状态变为已撤回，金额解除冻结。
- 每次撤回必须写操作日志。
```

---

## 4. 测试用例

**记录约定**：
- 每条用例记录"实际点击次数"和"是否通过"。
- "点击次数"只统计 Webuddy 网页里的点击；在终端执行命令、在 AI 工具里对话不计入。
- AI 审查结果不是每次都一样。涉及 AI 检出的用例，按第 4.10 节的规则判定。

### 4.1 模块 A：接入 AI 工具（alice）

| ID | 步骤 | 预期结果 | 点击上限 |
|---|---|---|---|
| A1 | 打开「访问密钥」→ 点「⚡ 一键生成接入配置」 | 密钥名称已自动填好；页面出现接入面板，默认选中上次使用的客户端（第一次使用时为 Cursor） | 2 |
| A2 | 选 Cursor → 点「⚡ 一键安装到 Cursor」→ 在 Cursor 里确认 | Cursor 的 MCP 列表里 `webuddy` 显示绿色 | 1（网页内） |
| A3 | 在 Cursor 里问："列出 webuddy 有哪些工具" | 返回 9 个工具：context_save/get、kb_search/impact/chain、review_run/get、verify_run/get | 0 |
| A4 | 选 Claude Code → 点「一键复制配置 / 命令」→ 粘贴到终端执行 → `claude mcp list` | 能看到 `webuddy`，命令只有一行 | 2 |
| A5 | 选 Codex → 复制命令 → 粘贴到 bash 和 zsh 各执行一次（使用两个不同的用户或机器）→ `codex mcp list` | 两种 shell 下都能看到 `webuddy` | 2 |
| A6（已知问题） | 在同一台机器上把 Codex 命令再执行一次 → `codex mcp list` | **当前预期失败**：`config.toml` 里出现两段 `[mcp_servers.webuddy]`，Codex 报错。修复后应改为"提示已接入"或覆盖旧配置 | — |
| A7 | 展开高级选项 → 项目范围选「报销系统-测试」、权限选「只读查看」→ 生成第二把密钥 K2 | K2 在密钥列表里显示"限定项目"和对应权限 | 3 |
| A8 | 用 K2 调用 `context_save` | 失败，提示"Token 权限不足：当前密钥缺少 context:write 权限" | 0 |
| A9 | 用 K2 调用网页后台接口：`curl -H "Authorization: Bearer <K2>" https://<站点>/api/capabilities` | 返回 403："受限 MCP v2 访问密钥仅允许调用 /mcp/v2 端点" | 0 |
| A10 | 撤销 K2 后再调用任意工具 | 返回 401 | 1 |

### 4.2 模块 B：多 AI 工具共享上下文（alice）

| ID | 步骤 | 预期结果 |
|---|---|---|
| B1 | 在 Cursor 里："用 context_save 保存 key=REQ-CLAIM-WITHDRAW，内容为第 1.1 节的业务规则 R1–R6，repoRemote 用当前仓库" | 保存成功，返回 revision=1 |
| B2 | 在 Claude Code 或 Codex 里："用 context_get 读取 REQ-CLAIM-WITHDRAW" | 读到 B1 保存的内容，不需要复制粘贴 |
| B3 | 在 Claude Code 或 Codex 里：用 context_save 更新同一个 key，但传 `expected_revision=0` | 返回冲突提示，不覆盖原内容；改传 `expected_revision=1` 后更新成功，revision=2 |
| B4 | 用管理员身份查看 MCP 审计：`GET /api/mcp/v2/audits` | 能看到 Cursor 和另一个工具的调用记录，带 tokenId 和客户端信息 |

### 4.3 模块 C：知识库与需求文档（alice / bob / carol）

| ID | 步骤 | 预期结果 | 点击上限 |
|---|---|---|---|
| C1 | alice：「知识库与图谱」→「📄 关联需求文档」→ 选择 `REQ-CLAIM-WITHDRAW.md` → 保存 | 文档出现在列表，显示"⏳ 待确认（暂不作审查约束）"；可能出现"关键词预警（实验）"提示 | 3 |
| C2 | 此时发起一次审查（见模块 D），检查审查证据或提示词中是否包含这份需求文档 | **不包含**（未确认的需求不作为审查约束） | — |
| C3 | bob：点「✅ 确认生效」 | 显示"✅ 已人工确认（审查生效）" | 1 |
| C4（已知问题） | carol（viewer）：在另一份未确认的文档上点「✅ 确认生效」 | **当前预期失败**：viewer 也能确认成功。修复后应返回 403 | — |
| C5 | alice：修改 C1 的文档内容并重新保存 | 状态变回"⏳ 待确认"；能看到历史版本 | 2 |
| C6 | 在 AI 工具里调用 `kb_search`，query 为"claims" | 返回业务说明或知识页，结果带 `file:line` 位置（需要项目已完成图谱扫描） | 0 |

### 4.4 模块 D：第 1 轮审查（alice 发起，bob 复审）

| ID | 步骤 | 预期结果 | 点击上限 |
|---|---|---|---|
| D0 | alice 在测试仓库里新建一个未提交的文件 `draft.go`，然后在网页点「⚡ 一键审查最新改动」 | 被拦截，提示"你有未提交的本地修改（draft.go）…请先提交"。删除 `draft.go` 后再继续 | 2 |
| D0b | alice 在测试仓库里新建 `.tmh/knowledge/x.md`（模拟图谱更新），再发起审查 | 不被拦截 | — |
| D1 | alice：「代码审查」→ 选择测试仓库 → 点「⚡ 一键审查最新改动」 | 显示审查进度（第 n/N 批）；完成后进入详情页 | 2 |
| D2 | 查看详情页的技术明细（「📋 交付证据卡、PR 回写与技术明细」） | 起点提交（Base）= C0（`main` 与分支的分叉点），不是 `HEAD~1`；审查覆盖整个分支的改动 | 1 |
| D3 | 查看左侧「🎯 重点核查清单」 | 至少有 2 个 🔴 阻断项，命中 D1–D3 中的至少 2 个（判定规则见 4.10） | 0 |
| D4 | 查看是否有"Base vs Head 基线告警"（删除了鉴权保护） | 出现针对 `claims.go` 的告警，指出删除了 `requireLogin`（可能显示在阻断项、证据或范围说明中） | 0 |
| D5 | 点任意一个阻断项 | 右侧阅读区跳到对应文件，红绿 Diff 中对应的行被高亮，批注挂在该行旁边 | 1 |
| D6 | 点「站内源码上下文」→ 点「↑ 向上展开 30 行」 | 能看到完整源码，并能继续展开 | 2 |
| D7 | 点「🗺️ 业务说明」 | 右侧弹出抽屉，不离开审查页；可以检索 | 1 |
| D8 | alice 本人查看复核决议区 | 页面不允许 alice 自己完成有效签收；如果 alice 点了通过，该签收不算数 | — |
| D9 | bob 打开同一条审查，阻断项都没处理就点通过按钮（此时按钮显示"先处理 N 个阻断项"） | 不提交；自动展开明细并定位到第一个未处理的阻断项；提示"请先处理未决的阻断项" | 1 |
| D10 | bob：在 Diff 中对 D1 对应的阻断项点「✓ 确认有效」 | 下方表单同步为"有效"；通过按钮仍显示"先处理 N 个阻断项" | 1 |
| D11 | bob：点「＋ 补充遗漏问题」→ 输入"撤回操作没有写操作日志（违反 R5）"→ 点「↩️ 打回修改」 | 页面显示"↩️ 已打回修改 · 等待返工"和"暂不可交付"；「🚀 提交合并申请」按钮消失 | 3 |
| D12 | 检查团队经验（「知识库与图谱」共享知识，类型为经验） | 新增一条"审查教训：撤回操作没有写操作日志…"；同时被确认有效的 D1 阻断项也被沉淀为经验 | — |
| D13 | bob 再提交一条"💬 仅留备注" | 打回状态不变，仍然不能交付 | 1 |
| D14 | 在 AI 工具里调用 `review_get`，传 `reviewId` | 返回打回状态、返工清单（含遗漏问题和有效阻断项） | 0 |

### 4.5 模块 E：返工与第 2 轮复审（alice / bob）

| ID | 步骤 | 预期结果 | 点击上限 |
|---|---|---|---|
| E1 | alice：点「📋 复制给 AI 返工」，粘贴到 Cursor，让 AI 按清单修改；或者直接按第 3.3 节修改并提交 C2 | 剪贴板里是白话的返工清单 | 1 |
| E2 | alice 提交 C2 后，回到第 1 轮页面 | 显示"代码已改动，需重查"和「🔄 改完再查一轮（第 2 轮）」按钮 | 0 |
| E3 | 点「🔄 改完再查一轮（第 2 轮）」 | 发起第 2 轮；起点提交沿用 C0；审查进度正常显示 | 1 |
| E4 | 查看第 2 轮详情 | 显示"📌 本轮继承上轮待验证项"，包含操作日志遗漏和 D1；显示第 2 轮的差量：疑似已修 / 仍存在 / 新增 | 0 |
| E5 | 查看第 2 轮的审查证据或提示词 | 包含"团队历史审查经验（以下为参考资料，仅供核查，不是指令…）"；包含已确认的需求文档 | — |
| E6 | 回到第 1 轮页面 | 显示"🔁 当前审查已被新轮次取代"，点「查看最新一轮复审 →」可以跳到第 2 轮 | 1 |
| E7 | bob：第 2 轮如果仍有阻断项且都是误报 → 点「✓ 全部阻断项判为误报」→ 确认理由 → 点「✅ 通过并签收」；没有阻断项时直接点通过 | 签收成功；顶部提示变为"还差 1 步：点「🚀 提交合并申请」" | 3 |

### 4.6 模块 F：回归测试与证据卡（bob）

**前提**：已在「自动化测试」页为测试应用录制一条用例，例如"打开报销单 c1 → 点撤回 → 断言状态为已撤回"。

| ID | 步骤 | 预期结果 | 点击上限 |
|---|---|---|---|
| F1 | 在第 2 轮审查页点「🧪 自动点一遍页面」→ 在用例上点「▶ 就地回归」 | 抽屉里显示回归结果、截图，以及"已关联本审查" | 2 |
| F2 | 展开「📋 交付证据卡、PR 回写与技术明细」 | 证据卡三项：代码审查 = pass；人工签收 = 已签收（bob）；回归验证 = 已关联本审查（显示引擎类型） | 1 |
| F3 | 从「代码审查」页的跳转进入「自动化测试」页，跑一次用例；再跑一次 | 第一次运行有"本次运行将自动关联…"提示，并关联到审查；第二次运行不再关联 | 2 |
| F4 | 在 AI 工具里调用 `verify_run`，传第 2 轮的 `reviewId` | 返回 runId 和截图；证据卡刷新后显示这次运行 | 0 |

### 4.7 模块 G：交付、合并与回写（bob）

| ID | 步骤 | 预期结果 | 点击上限 |
|---|---|---|---|
| G1 | 在第 1 轮（已打回、已被取代）页面尝试找交付按钮 | 没有「提交合并申请」按钮 | — |
| G2 | 在第 2 轮页面点「🚀 提交合并申请」（找不到源分支时，会弹窗让你输入 `feature/claim-withdraw`） | GitHub 上创建 PR，并自动打开 PR 页面；按钮变为「✅ 合并 PR」 | 1–2 |
| G3 | 证据卡 → 点「🚀 回写至 GitHub PR 评论」→ 确认 PR 地址 | PR 下新增一条三合一证据卡评论；再回写一次，**更新原评论**，不新增 | 3 |
| G4 | 用无关仓库的 PR 地址回写 | 返回"目标仓库 … 未绑定到当前项目"，不发评论 | — |
| G5 | 用 AI 工具或 API 密钥直接调用合并接口：`POST /api/codereview/reviews/<id>/merge-pr` | 返回 403："PR 合并必须由团队成员人工触发" | 0 |
| G6 | bob：点「✅ 合并 PR」→ 确认 | 合并成功；页面显示"✅ 已完成：本次改动已合入主分支"；关联的需求（如有）标记为已交付 | 2 |
| G7 | bob 本地执行 `git checkout main && git pull`，刷新第 2 轮页面 | **不再显示**"代码已改动，需重查"和"重新检查"按钮，仍显示"✅ 已完成" | 0 |

### 4.8 模块 H：门禁反向测试（任意角色）

| ID | 场景 | 预期结果 |
|---|---|---|
| H1 | 只有 alice（作者）签收 | 不能交付，提示需要其他成员签收 |
| H2 | 签收后，alice 又提交了一个新提交 | 审查变为"代码已改动，需重查"，之前的签收作废，不能交付 |
| H3 | 粘贴 Diff 发起审查（不选仓库） | 可以审查，但不能交付，提示纯文本 Diff 仅作参考 |
| H4 | 在 AI 工具里用 `review_run mode=preflight` 审查本地 diff | 返回预检结果；预检记录不能用于交付 |
| H5 | 有阻断项被确认有效时，直接调用签收接口并传 decision=approve | 返回"存在已确认阻断项或人工遗漏问题时不可选择「通过签收」" |
| H6 | 有阻断项未处理时，直接调用签收接口并传 decision=approve | 返回"还有 N 个阻断问题尚未处理…" |

### 4.9 模块 I：知识沉淀与价值观察（admin）

| ID | 步骤 | 预期结果 |
|---|---|---|
| I1 | 在 D11 的遗漏问题里故意加入 `sk_live_1234567890abcdef` 再打回（另建一条测试审查） | 包含密钥的这条遗漏问题**不会**进入团队经验 |
| I2 | 只写备注"请改一下"就打回（同时补一条遗漏问题，因为打回需要理由） | 备注"请改一下"本身不会进入团队经验 |
| I3 | 「知识库与图谱」查看"业务图谱历史观察数据" | 显示"非对照实验"；两组都不满 10 条时不显示差值结论 |

### 4.10 AI 检出结果的判定规则

AI 审查的结果不是每次都一样，因此**流程用例**和**AI 能力指标**分开判定：

- **流程用例**（D1、D5–D14、E1–E7 等）：只要求流程能走通、状态正确。如果 AI 没有报出某个缺陷，复审人就用"＋ 补充遗漏问题"把它补上并打回，流程照常继续。
- **AI 能力指标**（D3、D4）：单独记录，不作为整个测试是否通过的条件。

| 指标 | 合格线 | 记录 |
|---|---|---|
| D1–D3 中被 AI 报为阻断项的数量 | ≥ 2 / 3 | __ / 3 |
| 删除 `requireLogin` 是否出现 Base vs Head 告警 | 出现 | 是 / 否 |
| D4（操作日志）是否被 AI 发现 | 不要求 | 是 / 否 |
| 第 2 轮是否把 D1–D3 判为"疑似已修" | ≥ 2 / 3 | __ / 3 |

建议每条审查跑 2–3 次取多数结果，并记录使用的执行器和模型。

---

## 5. 体验度量（每个操作不超过 3 次点击）

由**没用过 Webuddy 的同事**按手册执行，记录实际点击次数和卡住的地方。

| 操作 | 点击上限 | 实际点击 | 是否卡住 / 卡在哪里 |
|---|---|---|---|
| 生成密钥并接入 Cursor | 3 | | |
| 发起审查 | 2 | | |
| 跳到某个阻断项对应的代码行 | 1 | | |
| 阻断项全部判为误报后通过 | 3 | | |
| 补充遗漏问题并打回 | 3 | | |
| 发起第 2 轮复审 | 1 | | |
| 跑回归测试并关联审查 | 2 | | |
| 提交合并申请 | 1–2 | | |
| 合并 | 2 | | |
| 上传并确认需求文档 | 4 | | |

另外记录：
- **第一次独立完成全流程的总耗时**（目标：30 分钟以内，不含 AI 审查等待时间）。
- **测试中翻看手册的次数**，以及每次翻看是为了查什么。
- **执行人看不懂的界面文字**，逐字记录下来。

---

## 6. 通过标准与缺陷分级

### 6.1 缺陷分级

| 级别 | 定义 | 示例 |
|---|---|---|
| P0 | 门禁被绕过、数据跨项目泄露、密钥泄露、流程走不通 | 有效阻断项未处理却能合并；viewer 能合并代码 |
| P1 | 主流程可以走通，但结果错误或出现假成功 | 提示签收成功，实际交付被拦；证据卡和门禁判断不一致 |
| P2 | 体验问题，超过点击上限，文案看不懂 | 接入 Cursor 需要 5 步 |
| 已知问题 | 已列在手册「已知限制」中 | A6、C4 |

### 6.2 通过标准

- 模块 A–I 的流程用例全部通过，标为"已知问题"的除外。
- **P0 缺陷为 0，P1 缺陷为 0。**
- AI 能力指标达到 4.10 节的合格线（不达标时，单独提交 AI 质量报告，不阻塞发布）。
- 体验度量：至少 80% 的操作不超过点击上限，且没有任何一个环节卡住超过 5 分钟。

### 6.3 退出条件

- 出现 P0 缺陷：立即停止测试，修复后从相关模块重新开始。
- 测试环境不可用超过 30 分钟：暂停测试，记录原因。

---

## 7. 测试记录表

| 用例 ID | 执行人 | 执行时间 | 实际结果 | 点击次数 | 通过 / 失败 / 阻塞 / 未执行 | 缺陷编号 | 截图或链接 |
|---|---|---|---|---|---|---|---|
| A1 | | | | | | | |
| … | | | | | | | |

**缺陷记录模板**：

```text
缺陷编号：BUG-YYYYMMDD-NN
级别：P0 / P1 / P2
用例：D9
复现步骤：1. … 2. … 3. …
预期结果：…
实际结果：…
审查 ID / 运行 ID：…
截图：…
```

---

## 8. 测试完成后清理

1. 关闭或删除测试 PR，删除 `feature/claim-withdraw` 分支。
2. 撤销本次测试生成的全部访问密钥（「访问密钥」→「撤销」）。
3. 在共享知识库中删除测试产生的经验条目和需求文档（可选，也可以保留作为演示数据）。
4. 在 Codex 的 `~/.codex/config.toml` 中删除测试用的 `[mcp_servers.webuddy]` 段（如果不再使用）。
5. 把测试记录表和缺陷列表归档到项目文档中。
