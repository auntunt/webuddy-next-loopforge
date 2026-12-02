package repo

import (
	"time"

	"agentflow/internal/domain"
)

const (
	SkillSystematicDebugWorkflowID  = "skill-systematic-debugging"
	SkillTDDDeliveryWorkflowID      = "skill-tdd-red-green-refactor"
	SkillDualExpertReviewWorkflowID = "skill-dual-expert-cross-review"
	SkillGrillMeSpecWorkflowID      = "skill-grill-me-spec-freeze"
	SkillWorktreeClosureWorkflowID  = "skill-worktree-autotest-closure"
	SkillDesignTasteUIWorkflowID    = "skill-design-taste-frontend"
)

// skillBuiltinTemplates solidifies proven engineering practices and high-star
// open-source Agent skills (Superpowers Systematic Debugging & TDD, Grill-Me
// Spec Interview, Dual-Model Cross-Review, Git Worktree + AutoTest Closure,
// and Design-Taste Frontend Delivery) into ready-to-use built-in SOPs.
func skillBuiltinTemplates() []GenericTemplate {
	now := time.Now().UTC()

	sharedRule := domain.RuleDefinition{
		ID:      "webuddy-engineering-craft",
		Name:    "Webuddy 工程实战与清晰交付纪律",
		Content: "1) 可用性与主流程畅通第一：先保证端到端交互和核心业务闭环顺畅，不做脱离场景的过度设计；2) 证据优先（clear-visual-briefs）：严格区分「已验证」「未验证」「推断」，重要结论附真实命令、文件:行号或截图依据；3) 最小改动原则：严禁在修 Bug 或做需求时夹带无关大重构；4) 经验自动回流：每次运行结束输出精炼知识记录供团队复用。",
	}

	makeNode := func(id, name, agentID string, x float64, artifact string) domain.WorkflowNode {
		return domain.WorkflowNode{
			ID:          id,
			Name:        name,
			Type:        "agent",
			AgentID:     agentID,
			MaxAttempts: 2,
			ArtifactOutputs: []domain.ArtifactContract{{
				Name:      id + "-report",
				Path:      artifact,
				MediaType: "text/markdown",
				Required:  true,
			}},
			Position: domain.Position{X: x, Y: 200},
		}
	}

	makeGate := func(id, name string, x float64) domain.WorkflowNode {
		return domain.WorkflowNode{
			ID:       id,
			Name:     name,
			Type:     "approval",
			Position: domain.Position{X: x, Y: 200},
		}
	}

	makeAgent := func(id, name, executor, desc, prompt string) domain.AgentDefinition {
		if executor == "" {
			executor = "codex"
		}
		return domain.AgentDefinition{
			ID:            id,
			Name:          name,
			Description:   desc,
			Version:       1,
			ExecutorID:    executor,
			KnowledgeBase: true,
			PlatformMCP:   true,
			Rules:         []string{sharedRule.ID},
			Prompt:        prompt + "\n\n要求：用简洁清晰的中文输出，明确标注「已验证 / 未验证」项，并在末尾附「知识记录」。\n\n任务输入：{{input}}",
		}
	}

	// 1. Superpowers · 系统化根因排障 SOP (Systematic Debugging)
	s1 := GenericTemplate{
		Workflow: domain.WorkflowDefinition{
			ID:          SkillSystematicDebugWorkflowID,
			Name:        "Superpowers · 系统化根因排障 SOP",
			Description: "固化开源高星 Superpowers「Systematic Debugging」铁律：严禁盲猜试错改代码！必须先稳定复现与查证现场 → 定位唯一根因 → 先写失败回归测试 → 最小修复与全量实证。",
			Version:     1,
			Revision:    1,
			Status:      "published",
			Owner:       "平台",
			Generic:     true,
			UpdatedAt:   now,
			Nodes: []domain.WorkflowNode{
				makeNode("reproduce", "1. 现场复现与证据采集", "skill-dbg-reproduce", 100, "repro-evidence.md"),
				makeNode("rootcause", "2. 根因定位（禁止盲改）", "skill-dbg-rootcause", 340, "root-cause.md"),
				makeNode("fixverify", "3. 失败测试 + 最小修复验收", "skill-dbg-fixverify", 580, "fix-verification.md"),
			},
			Edges: []domain.WorkflowEdge{
				{ID: "e1", Source: "reproduce", Target: "rootcause", When: "success"},
				{ID: "e2", Source: "rootcause", Target: "fixverify", When: "success"},
			},
		},
		Agents: []domain.AgentDefinition{
			makeAgent("skill-dbg-reproduce", "排障复现工程师", "codex", "收集错误日志、最小复现命令与 TMH 影响链路，不急于改代码",
				"执行 Systematic Debugging 第 1 步（只查不改）：1) 读取报错堆栈、日志或复现步骤；2) 结合 TMH 知识库检索受影响的接口/流程/数据表；3) 构造最小可重复触发的复现命令或测试用例，输出复现证据报告。"),
			makeAgent("skill-dbg-rootcause", "根因诊断专家", "codex", "沿数据流与调用链定位唯一根因，列出假设与排除依据",
				"执行 Systematic Debugging 第 2 步：沿调用链反向追踪错误源头，对比正常路径与异常路径的差异；严禁在未证实根因前提出“试着加个 if/sleep”式补丁；输出带 `文件:行号` 的根因分析与最小修复方案。"),
			makeAgent("skill-dbg-fixverify", "最小修复与回归工程师", "codex", "先写必然失败的复现单测，再做最小修复并跑绿全量回归",
				"执行 Systematic Debugging 第 3–4 步：1) 先补充一条能稳定复现原 Bug 的自动化测试并确认修复前必败；2) 实施最小改动修复根因；3) 重新运行该测试与关联模块测试，贴出真实通过输出。"),
		},
		Rules:  []domain.RuleDefinition{sharedRule},
		Skills: PstackSkillBundleForWorkflow(SkillSystematicDebugWorkflowID, now),
	}
	if len(s1.Skills) > 0 {
		for i := range s1.Agents {
			s1.Agents[i].Skills = []string{s1.Skills[0].ID}
		}
	}

	// 2. Superpowers · TDD 红绿重构交付 SOP (Test-Driven Development)
	s2 := GenericTemplate{
		Workflow: domain.WorkflowDefinition{
			ID:          SkillTDDDeliveryWorkflowID,
			Name:        "Superpowers · TDD 红绿重构交付 SOP",
			Description: "固化开源高星「Test-Driven Development」工程流：先写清晰验收契约与失败测试（Red）→ 最小实现让测试变绿（Green）→ 保持全绿下清理重构（Refactor）。",
			Version:     1,
			Revision:    1,
			Status:      "published",
			Owner:       "平台",
			Generic:     true,
			UpdatedAt:   now,
			Nodes: []domain.WorkflowNode{
				makeNode("red", "1. Red：编写失败单测契约", "skill-tdd-red", 100, "tdd-red.md"),
				makeNode("green", "2. Green：最小实现跑绿", "skill-tdd-green", 340, "tdd-green.md"),
				func() domain.WorkflowNode {
					n := makeNode("refactor", "3. Refactor：清理与回归验收", "skill-tdd-refactor", 580, "tdd-refactor.md")
					n.RejectTo = "green"
					n.MaxReworks = 2
					return n
				}(),
			},
			Edges: []domain.WorkflowEdge{
				{ID: "e1", Source: "red", Target: "green", When: "success"},
				{ID: "e2", Source: "green", Target: "refactor", When: "success"},
			},
		},
		Agents: []domain.AgentDefinition{
			makeAgent("skill-tdd-red", "TDD 契约测试师", "codex", "先将需求与边界条件写成可执行的失败单测",
				"执行 TDD Red 阶段：1) 梳理核心正常路径与 2–3 个关键边界/异常场景；2) 在对应 `*_test` 文件中编写清晰可读的测试用例；3) 运行测试并确认因目标功能尚未实现而按预期失败（记录失败输出）。"),
			makeAgent("skill-tdd-green", "TDD 最小实现工程师", "codex", "仅写刚好让失败测试变绿的最简业务代码",
				"执行 TDD Green 阶段：只实现让 Red 阶段全部测试通过所需的最小业务代码，不提前引入无关抽象；运行测试确认全绿并记录命令输出。"),
			makeAgent("skill-tdd-refactor", "TDD 重构与回归工程师", "codex", "在测试全绿保护下消除重复、补齐注释并跑完关联回归",
				"执行 TDD Refactor 阶段：检查命名、重复逻辑与错误处理，做小步安全清理，确保所有新增与既有测试 100% 通过。"),
		},
		Rules: []domain.RuleDefinition{sharedRule},
	}

	// 3. 双专家交叉深审与修复 SOP (Codex 后端深审 + Claude 全栈综合深审)
	s3 := GenericTemplate{
		Workflow: domain.WorkflowDefinition{
			ID:          SkillDualExpertReviewWorkflowID,
			Name:        "双专家交叉深审与修复 SOP（Codex + Claude）",
			Description: "固化实战验证的双模型交叉审查范式：Codex 专注后端架构/并发/门禁/数据一致性深审，Claude 专注全栈契约/前端交互/可用性与体验综合评审，合并阻断项一键修复复测。",
			Version:     1,
			Revision:    1,
			Status:      "published",
			Owner:       "平台",
			Generic:     true,
			UpdatedAt:   now,
			Nodes: []domain.WorkflowNode{
				makeNode("backend-audit", "1. 后端架构与状态流深审 (Codex)", "skill-review-backend", 100, "backend-audit.md"),
				makeNode("fullstack-audit", "2. 全栈交互与契约综合深审 (Claude)", "skill-review-fullstack", 340, "fullstack-audit.md"),
				makeNode("remediate", "3. 合并阻断项修复与回归实证", "skill-review-remediate", 580, "remediation-proof.md"),
			},
			Edges: []domain.WorkflowEdge{
				{ID: "e1", Source: "backend-audit", Target: "fullstack-audit", When: "success"},
				{ID: "e2", Source: "fullstack-audit", Target: "remediate", When: "success"},
			},
		},
		Agents: []domain.AgentDefinition{
			makeAgent("skill-review-backend", "后端深审专家 (Codex)", "codex", "深挖 Go/后端状态机、并发锁、持久化可靠性与门禁一致性",
				"作为后端架构深审专家（只读审查，不改代码）：沿实际调用链核查本次改动或指定模块的鉴权/租户边界、并发竞争、持久化原子性、错误处理与门禁单一真源；按【阻断级 P0】【建议优化 P1】给出精确 `文件:行号` 与最小修复方案。"),
			makeAgent("skill-review-fullstack", "全栈体验深审专家 (Claude)", "claude", "全面核查前后端字段契约、UI 点击流转、边界体验与过度设计",
				"作为全栈架构与产品体验深审专家（只读审查，不改代码）：核查前后端字段与状态是否一致、UI 点击交互有没有假成功/死胡同/行号错位、以及是否存在拖慢内部使用顺畅度的过度设计；输出去重后的【阻断级 P0】【高 ROI 体验优化】清单。"),
			makeAgent("skill-review-remediate", "闭环修复与回归工程师", "codex", "综合两位专家的 P0 阻断项逐一落地修复并补充回归单测",
				"合并前两步双专家评审报告：1) 逐项修复所有真实存在的 P0 阻断项与高价值 P1；2) 为每项修复补充针对性回归测试；3) 运行完整单测与语法校验，输出逐条对照的修复实证清单。"),
		},
		Rules: []domain.RuleDefinition{sharedRule},
	}

	// 4. Grill-Me 需求拷问与规格冻结 SOP (Spec-Driven Development)
	s4 := GenericTemplate{
		Workflow: domain.WorkflowDefinition{
			ID:          SkillGrillMeSpecWorkflowID,
			Name:        "Grill-Me 需求拷问与规格冻结 SOP",
			Description: "固化「grill-me」+ Spec-Driven Development 范式：先查 TMH 代码图谱摸清存量现状 → 逐项拷问隐含假设与边界决策 → 人工关口冻结 Spec → 按规格精准落地。",
			Version:     1,
			Revision:    1,
			Status:      "published",
			Owner:       "平台",
			Generic:     true,
			UpdatedAt:   now,
			Nodes: []domain.WorkflowNode{
				makeNode("grill", "1. 图谱摸底与决策树拷问", "skill-grill-interviewer", 100, "grill-spec-draft.md"),
				func() domain.WorkflowNode {
					n := makeGate("freeze", "2. 人工关口：规格冻结确认", 340)
					n.RejectTo = "grill"
					n.MaxReworks = 2
					return n
				}(),
				makeNode("deliver", "3. 按冻结规格落地与验收", "skill-grill-builder", 580, "spec-delivery.md"),
			},
			Edges: []domain.WorkflowEdge{
				{ID: "e1", Source: "grill", Target: "freeze", When: "success"},
				{ID: "e2", Source: "freeze", Target: "deliver", When: "success"},
			},
		},
		Agents: []domain.AgentDefinition{
			makeAgent("skill-grill-interviewer", "Grill-Me 需求架构师", "codex", "查清存量代码边界，把模糊需求拆成明确的决策点与验收标准",
				"执行 Grill-Me 需求拷问阶段（不改业务代码）：1) 先查 TMH 知识图谱和相关源码，凡是代码能回答的问题不要问人；2) 梳理所有尚未敲定的设计决策、状态流转、异常处理与兼容边界，给出推荐方案；3) 输出结构化规格说明书（含明确验收标准 AC）等待人工关口确认。"),
			makeAgent("skill-grill-builder", "规格驱动交付工程师", "codex", "严格按冻结 Spec 编码并逐条回填 AC 验证证据",
				"按人工确认冻结后的规格说明书实施开发：严格遵守范围边界不私自加戏，完成后逐条对照 AC 给出真实测试命令与结果证据。"),
		},
		Rules: []domain.RuleDefinition{sharedRule},
	}

	// 5. Git Worktree 隔离开发 + 0-Token 真机回归闭环 SOP
	s5 := GenericTemplate{
		Workflow: domain.WorkflowDefinition{
			ID:          SkillWorktreeClosureWorkflowID,
			Name:        "Git Worktree 隔离开发 + 真机回归闭环 SOP",
			Description: "固化「git-worktree-flow」+ Webuddy AutoTest 闭环：在独立分支/Worktree 隔离开发（主分支零污染）→ 自动审查与 0-Token 真机回归 → 生成三合一交付证据卡提 PR。",
			Version:     1,
			Revision:    1,
			Status:      "published",
			Owner:       "平台",
			Generic:     true,
			UpdatedAt:   now,
			Nodes: []domain.WorkflowNode{
				makeNode("worktree-dev", "1. 隔离分支小步开发与单测", "skill-wt-dev", 100, "worktree-dev.md"),
				func() domain.WorkflowNode {
					n := makeNode("autotest-gate", "2. 真机回归与三合一证据验收", "skill-wt-verify", 380, "autotest-evidence.md")
					n.RejectTo = "worktree-dev"
					n.MaxReworks = 2
					return n
				}(),
			},
			Edges: []domain.WorkflowEdge{
				{ID: "e1", Source: "worktree-dev", Target: "autotest-gate", When: "success"},
			},
		},
		Agents: []domain.AgentDefinition{
			makeAgent("skill-wt-dev", "Worktree 隔离开发工程师", "codex", "在独立功能分支安全开发，保持主分支干净且提交原子化",
				"执行 Git Worktree / 独立分支开发流：1) 先核对当前分支状态与影响面；2) 在隔离分支完成最小化开发与单测验证；3) 自查 git diff 确保无调试残留、无敏感凭据、提交说明清晰。"),
			makeAgent("skill-wt-verify", "真机回归与交付验收师", "codex", "触发 0-Token 真机回归验证核心页面并整理三合一交付摘要",
				"执行交付前真机回归验收：1) 核验服务健康与核心测试全绿；2) 调用自动化测试回归关键业务页面（若遇 UI 漂移确认五步自愈置信度与快照）；3) 输出可直接贴入 PR 评论的清晰交付摘要（改动点、测试结果、风险与回滚方式）。"),
		},
		Rules: []domain.RuleDefinition{sharedRule},
	}

	// 6. Design-Taste 前端体验打磨与高可用交付 SOP
	s6 := GenericTemplate{
		Workflow: domain.WorkflowDefinition{
			ID:          SkillDesignTasteUIWorkflowID,
			Name:        "Design-Taste 前端体验打磨与高可用 SOP",
			Description: "固化「design-taste-frontend」+「clear-visual-briefs」前端工程范式：先做信息架构减法（删掉多余盒子与冗余按钮）→ 高质感响应式实现 → 全点击路径零报错真机验收。",
			Version:     1,
			Revision:    1,
			Status:      "published",
			Owner:       "平台",
			Generic:     true,
			UpdatedAt:   now,
			Nodes: []domain.WorkflowNode{
				makeNode("ux-audit", "1. 交互减法与信息层级设计", "skill-ui-architect", 100, "ux-audit.md"),
				makeNode("ui-build", "2. 高质感前端实现与流转验收", "skill-ui-builder", 380, "ui-delivery.md"),
			},
			Edges: []domain.WorkflowEdge{
				{ID: "e1", Source: "ux-audit", Target: "ui-build", When: "success"},
			},
		},
		Agents: []domain.AgentDefinition{
			makeAgent("skill-ui-architect", "前端体验与信息架构师", "codex", "识别视觉噪音、重复区块与繁琐点击路径，设计一屏直达的减负布局",
				"执行 Design-Taste 前端诊断：1) 审视目标页面的核心用户任务与高频点击流；2) 列出可合并/折叠的噪音模块与多余外链；3) 输出清晰的一屏信息层级与交互改动清单。"),
			makeAgent("skill-ui-builder", "高质感前端实现工程师", "codex", "完成克制高质感的前端改造，确保全点击流转零报错",
				"按交互减法方案实现前端改动：1) 保持视觉克制、间距一致、状态反馈明确；2) 校验 JS 语法与前后端字段契约一致；3) 逐条核对点击跳转、表单同步、空态与错误态，保证 0 控制台报错与 0 死按钮。"),
		},
		Rules: []domain.RuleDefinition{sharedRule},
	}

	return []GenericTemplate{s1, s2, s3, s4, s5, s6}
}
