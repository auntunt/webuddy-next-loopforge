package codereview

import (
	"context"
	"fmt"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/preview"
)

// TMHADERiskReport combines deterministic TMH code-graph impact with
// .webuddy/ade.yaml high_risk_paths blast-radius evaluation.
type TMHADERiskReport struct {
	CodeMap            *domain.CodeReviewCodeMap `json:"codeMap,omitempty"`
	RiskTier           string                    `json:"riskTier"`           // high | normal
	CodeReviewRiskTier string                    `json:"codeReviewRiskTier"` // RED_LINE | FAST_TRACK
	HighRiskHits       []string                  `json:"highRiskHits,omitempty"`
	MatchedRules       map[string]string         `json:"matchedRules,omitempty"`
	BlindSpots         []domain.BlindSpotItem    `json:"blindSpots,omitempty"`
	ContractFound      bool                      `json:"contractFound"`
	ContractError      string                    `json:"contractError,omitempty"`
}

// DetectADEHighRiskHits loads .webuddy/ade.yaml from repoPath (if present) and
// matches high_risk_paths deterministically against changedFiles.
func DetectADEHighRiskHits(repoPath string, changedFiles []string) (hits []string, matched map[string]string, contractFound bool, err error) {
	rp := strings.TrimSpace(repoPath)
	if rp == "" {
		return nil, nil, false, nil
	}
	contract, found, loadErr := preview.LoadADEContract(rp)
	if loadErr != nil {
		return nil, nil, found, loadErr
	}
	if !found || len(contract.HighRiskPaths) == 0 || len(changedFiles) == 0 {
		return nil, nil, found, nil
	}
	hits, matched = preview.MatchHighRiskPaths(contract.HighRiskPaths, changedFiles)
	return hits, matched, true, nil
}

// BuildTMHCodeMapWithADE runs BuildTMHCodeMap and deterministically intersects changed files
// with .webuddy/ade.yaml high_risk_paths, escalating RiskTier to "high" (and CodeReviewRiskTier
// to "RED_LINE") and emitting mandatory BlindSpotItems on high-risk path hits.
func BuildTMHCodeMapWithADE(ctx context.Context, provider TMHGraphProvider, repoPath, diffText string, changedFiles []string) TMHADERiskReport {
	files := append([]string(nil), changedFiles...)
	if len(files) == 0 {
		files = ExtractChangedFilesFromDiff(diffText)
	}
	if strings.TrimSpace(diffText) == "" && len(files) > 0 {
		var b strings.Builder
		for _, cf := range files {
			b.WriteString("diff --git a/" + cf + " b/" + cf + "\n+++ b/" + cf + "\n")
		}
		diffText = b.String()
	}

	cm := BuildTMHCodeMap(ctx, provider, repoPath, diffText)
	if cm == nil && len(files) > 0 {
		cm = &domain.CodeReviewCodeMap{
			Stats: domain.CodeReviewImpactStats{ChangedFiles: len(files)},
		}
	}

	hits, matched, found, loadErr := DetectADEHighRiskHits(repoPath, files)
	report := TMHADERiskReport{
		CodeMap:            cm,
		RiskTier:           "normal",
		CodeReviewRiskTier: "FAST_TRACK",
		HighRiskHits:       hits,
		MatchedRules:       matched,
		ContractFound:      found,
	}

	crTier := ClassifyRiskTier(domain.CodeReviewRecord{RepoPath: repoPath}, diffText)
	if crTier == "RED_LINE" {
		report.RiskTier = "high"
		report.CodeReviewRiskTier = "RED_LINE"
	}

	if loadErr != nil {
		report.ContractError = loadErr.Error()
		report.RiskTier = "high"
		report.CodeReviewRiskTier = "RED_LINE"
		report.BlindSpots = append(report.BlindSpots, domain.BlindSpotItem{
			ID:          "bs-ade-" + sha256Hex("ade_contract_error|"+loadErr.Error())[:12],
			Kind:        "high_risk_path",
			Title:       "契约文件 .webuddy/ade.yaml 校验失败",
			File:        preview.ADEContractRelPath,
			Anchor:      preview.ADEContractRelPath,
			Description: fmt.Sprintf("检测到无效或不安全的 .webuddy/ade.yaml（%s），已升级为高风险并阻断自动放行", loadErr.Error()),
			Status:      "unacknowledged",
		})
	}

	for _, cf := range hits {
		rule := matched[cf]
		report.RiskTier = "high"
		report.CodeReviewRiskTier = "RED_LINE"
		report.BlindSpots = append(report.BlindSpots, domain.BlindSpotItem{
			ID:          "bs-hr-" + sha256Hex(cf+"|"+rule)[:12],
			Kind:        "high_risk_path",
			Title:       "命中高风险路径：" + cf,
			File:        cf,
			Anchor:      cf,
			Description: fmt.Sprintf("文件 %s 命中 .webuddy/ade.yaml high_risk_paths 规则 %q，需人工确认后再签收", cf, rule),
			Status:      "unacknowledged",
		})
	}

	return report
}

func collectADEHighRiskBlindSpots(repoPath string, files []string, addItem func(kind, title, file string, line int, desc string)) {
	hits, matched, _, loadErr := DetectADEHighRiskHits(repoPath, files)
	if loadErr != nil {
		addItem(
			"high_risk_path",
			"契约文件 .webuddy/ade.yaml 校验失败",
			preview.ADEContractRelPath,
			0,
			fmt.Sprintf("检测到无效或不安全的 .webuddy/ade.yaml（%s），需人工核查后再签收", loadErr.Error()),
		)
	}
	for _, cf := range hits {
		rule := matched[cf]
		addItem(
			"high_risk_path",
			"命中高风险路径："+cf,
			cf,
			0,
			fmt.Sprintf("文件 %s 命中 .webuddy/ade.yaml high_risk_paths 规则 %q，需人工确认后再签收", cf, rule),
		)
	}
}
