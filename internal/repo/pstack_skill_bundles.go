package repo

import (
	"embed"
	"strings"
	"time"

	"agentflow/internal/domain"
)

//go:embed pstack_assets/scripts/* pstack_assets/references/* pstack_assets/playbooks/*
var pstackAssetsFS embed.FS

func mustReadPstackAsset(rel string) string {
	data, err := pstackAssetsFS.ReadFile("pstack_assets/" + rel)
	if err != nil {
		return ""
	}
	return string(data)
}

func buildAssetFiles(rels ...string) map[string]string {
	out := make(map[string]string, len(rels))
	for _, rel := range rels {
		if body := mustReadPstackAsset(rel); body != "" {
			out[rel] = body
		}
	}
	return out
}

// PstackSkillBundleForWorkflow returns the real multi-file SkillDefinition(s)
// (SKILL.md + executable scripts + pstack references & playbooks) for each of
// the 5 core Pstack scenario workflows.
func PstackSkillBundleForWorkflow(workflowID string, now time.Time) []domain.SkillDefinition {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	switch strings.TrimSpace(workflowID) {
	case PstackRecallIntakeWorkflowID:
		return []domain.SkillDefinition{{
			ID:          "pstack-skill-recall-intake",
			Name:        "需求澄清定型 Skill（pstack Recall + Subtract + Units）",
			Description: "内化自 pstack：先执行 scripts/recall-snapshot.sh 核对现状与影响面，按 multi-phase-plan / session-pickup 拆解最小可验证单元，并用 scripts/log.sh 记录关键决策依据。",
			UpdatedAt:   now,
			Content: `---
name: pstack-skill-recall-intake
description: 需求澄清定型（现状核对 → 减法方案 → 小步可验证单元拆解），附可执行现状采集与决策留痕脚本。
---

# 需求澄清定型（pstack Recall + Subtract + Verifiable Units）

## 必跑工具脚本（scripts/）
1. 先运行 ` + "`scripts/recall-snapshot.sh`" + ` 获取当前仓库分支、脏状态、最近提交与高频改动文件热点，避免盲目通读整个仓库。
2. 关键范围取舍与边界决策必须通过 ` + "`scripts/log.sh <logfile.tsv> recall <decision> <why> <evidence> <result>`" + ` 追加到 TSV 决策日志（格式见 ` + "`references/decision-log-template.tsv`" + `）。

## 内化参考手册（playbooks/ & references/）
- ` + "`playbooks/session-pickup.md`" + `：接续任务时如何快速恢复现场上下文。
- ` + "`playbooks/multi-phase-plan.md`" + `：如何把复杂需求拆成相互独立、逐一可验证的小步交付单元。
- ` + "`references/decision-log-template.tsv`" + `：决策留痕表头模板。
`,
			Files: buildAssetFiles(
				"scripts/recall-snapshot.sh",
				"scripts/log.sh",
				"references/decision-log-template.tsv",
				"playbooks/session-pickup.md",
				"playbooks/multi-phase-plan.md",
			),
		}}

	case PstackVerifiableDeliveryWorkflowID:
		return []domain.SkillDefinition{{
			ID:          "pstack-skill-verifiable-delivery",
			Name:        "存量功能开发交付 Skill（pstack Feature + Prove Gate + Worktree）",
			Description: "内化自 pstack：按 feature / opening-a-pr 规范小步开发，必须通过 scripts/prove-gate.sh 执行真实测试并记录 exit code 与 commit SHA，严禁口头宣称通过。",
			UpdatedAt:   now,
			Content: `---
name: pstack-skill-verifiable-delivery
description: 存量功能开发交付（小步实现 → 实证验收门禁 → 经验固化），附实证门禁与工作树审计脚本。
---

# 存量功能开发交付（pstack Feature + Prove-It-Works）

## 必跑工具脚本（scripts/）
1. 每次宣称测试/构建通过前，必须运行 ` + "`scripts/prove-gate.sh <logfile.tsv> prove <验证项> -- <真实测试命令>`" + `：自动采集退出码、尾部输出与当前 git SHA 并写入决策日志；命令失败时脚本非零退出，杜绝「失败却判成功」。
2. 涉及多分支/worktree 交付时，运行只读脚本 ` + "`scripts/worktree-audit.sh`" + ` 检查工作树合并状态与未提交改动。
3. 决策记录使用 ` + "`scripts/log.sh`" + `（防表格公式注入）。

## 内化参考手册（playbooks/ & references/）
- ` + "`playbooks/feature.md`" + `：存量功能端到端交付剧本。
- ` + "`playbooks/opening-a-pr.md`" + `：PR 发起前自检与证据清单。
- ` + "`references/feature-map-example.md`" + `：面向用户行为的端到端验收地图规范。
- ` + "`references/decision-log-template.tsv`" + `：决策留痕模板。
`,
			Files: buildAssetFiles(
				"scripts/prove-gate.sh",
				"scripts/log.sh",
				"scripts/worktree-audit.sh",
				"references/feature-map-example.md",
				"references/decision-log-template.tsv",
				"playbooks/feature.md",
				"playbooks/opening-a-pr.md",
			),
		}}

	case SkillSystematicDebugWorkflowID:
		return []domain.SkillDefinition{{
			ID:          "pstack-skill-systematic-debugging",
			Name:        "线上缺陷定位与速修 Skill（pstack Bug-Fix + Runtime Forensics）",
			Description: "内化自 pstack：严禁盲改试错，先用 scripts/forensics-collect.sh 采集现场证据，参照 bug-fix / runtime-forensics / bugbot-triage 定位唯一根因，补齐回归测试后最小修复。",
			UpdatedAt:   now,
			Content: `---
name: pstack-skill-systematic-debugging
description: 线上缺陷定位与速修（现场取证 → 根因定位 → 回归测试与最小补丁），附取证与留痕脚本。
---

# 线上缺陷定位与速修（pstack Bug-Fix + Forensics）

## 必跑工具脚本（scripts/）
1. 第一时间运行 ` + "`scripts/forensics-collect.sh [repo] [报错关键字]`" + ` 采集近期提交、未提交 diff 与相关代码引用，禁止在拿到证据前盲猜改代码。
2. 用 ` + "`scripts/prove-gate.sh`" + ` 先记录失败复现（红灯）再记录修复通过（绿灯），证据链自动写入 ` + "`scripts/log.sh`" + `。

## 内化参考手册（playbooks/ & references/）
- ` + "`playbooks/bug-fix.md`" + `：缺陷复现、最小补丁与防回归剧本。
- ` + "`playbooks/runtime-forensics.md`" + `：运行时现场取证与排查顺序。
- ` + "`references/bugbot-triage.md`" + `：区分真实阻断缺陷与低风险噪音的分级准绳。
- ` + "`references/decision-log-template.tsv`" + `：排障决策留痕模板。
`,
			Files: buildAssetFiles(
				"scripts/forensics-collect.sh",
				"scripts/prove-gate.sh",
				"scripts/log.sh",
				"references/bugbot-triage.md",
				"references/decision-log-template.tsv",
				"playbooks/bug-fix.md",
				"playbooks/runtime-forensics.md",
			),
		}}

	case PstackSubtractRefactorWorkflowID:
		return []domain.SkillDefinition{{
			ID:          "pstack-skill-subtract-refactor",
			Name:        "架构减法与安全重构 Skill（pstack Subtract + Refactoring）",
			Description: "内化自 pstack：先运行 scripts/subtract-scan.sh 盘点大文件、TODO/死代码与净删减行数，结合 refactoring 剧本与 comment-sicko 审查清理历史包袱。",
			UpdatedAt:   now,
			Content: `---
name: pstack-skill-subtract-refactor
description: 架构减法与安全重构（冗余盘点 → 分步瘦身 → 行为等价回归），附减法扫描与工作树审计脚本。
---

# 架构减法与安全重构（pstack Subtract-Before-You-Add）

## 必跑工具脚本（scripts/）
1. 重构前先运行 ` + "`scripts/subtract-scan.sh [repo] [base-ref]`" + ` 盘点超大文件、TODO/FIXME/DEPRECATED 热点和净删减行数统计。
2. 清理工作树或遗留分支前，运行只读脚本 ` + "`scripts/worktree-audit.sh`" + `。
3. 每一步删减后用 ` + "`scripts/log.sh`" + ` 记录删除依据与回归验证结果。

## 内化参考手册（playbooks/ & references/）
- ` + "`playbooks/refactoring.md`" + `：分步安全重构与旧接口迁后即删剧本。
- ` + "`references/comment-sicko.md`" + `：辨别无效冗余注释与真正必要的契约说明。
- ` + "`references/decision-log-template.tsv`" + `：重构决策留痕模板。
`,
			Files: buildAssetFiles(
				"scripts/subtract-scan.sh",
				"scripts/worktree-audit.sh",
				"scripts/log.sh",
				"references/comment-sicko.md",
				"references/decision-log-template.tsv",
				"playbooks/refactoring.md",
			),
		}}

	case PstackProveAuditWorkflowID:
		return []domain.SkillDefinition{{
			ID:          "pstack-skill-prove-audit",
			Name:        "发版前独立体检 Skill（只读，pstack Shipping + Release Audit）",
			Description: "内化自 pstack：只读不改代码，运行 scripts/release-audit.sh 与 scripts/worktree-audit.sh 检查工作树、diff 影响面与敏感信息残留，对照 bugbot-triage / shipping 输出发版结论。",
			UpdatedAt:   now,
			Content: `---
name: pstack-skill-prove-audit
description: 发版前独立体检（只读：工作树与 diff 审计、敏感信息扫描、风险分级与证据沉淀）。
---

# 发版前独立体检（只读，pstack Prove + Shipping Audit）

## 必跑工具脚本（scripts/，全部只读）
1. 运行 ` + "`scripts/release-audit.sh [repo] [base-ref]`" + ` 检查未提交改动、diff 范围统计、以及新增代码中的潜在密钥/调试残留。
2. 运行 ` + "`scripts/worktree-audit.sh`" + ` 检查残留 worktree 与合并状态。
3. 使用 ` + "`scripts/log.sh`" + ` 记录每项风险分级结论（阻断 / 建议 / 放行）。

## 内化参考手册（playbooks/ & references/）
- ` + "`playbooks/shipping.md`" + `：发版前核验清单与收口标准。
- ` + "`references/bugbot-triage.md`" + `：fix / dismiss / ask 风险分级准绳。
- ` + "`references/feature-map-example.md`" + `：关键用户路径实证验收模板。
- ` + "`references/decision-log-template.tsv`" + `：独立体检留痕模板。
`,
			Files: buildAssetFiles(
				"scripts/release-audit.sh",
				"scripts/worktree-audit.sh",
				"scripts/log.sh",
				"references/bugbot-triage.md",
				"references/feature-map-example.md",
				"references/decision-log-template.tsv",
				"playbooks/shipping.md",
			),
		}}
	}
	return nil
}
