package engine

import (
	"fmt"
	"strings"

	"agentflow/internal/domain"
)

const (
	autonomyMaxHumanTakeovers = 1
	autonomyMaxSelfHeals      = 1
	autonomyDefaultMaxReworks = 2
)

func (e *Engine) projectFullAutonomy(r *domain.Run) bool {
	if e == nil || e.repo == nil || r == nil {
		return false
	}
	pid := strings.TrimSpace(r.ExecutionContext.ProjectID)
	if pid == "" {
		return false
	}
	proj, ok := e.repo.Project(pid)
	return ok && proj.FullAutonomy
}

func countNodeAutonomyEvents(r *domain.Run, nodeID, eventType string) int {
	if r == nil {
		return 0
	}
	count := 0
	for _, ev := range r.Events {
		if ev.NodeID == nodeID && ev.Type == eventType {
			count++
		}
	}
	return count
}

// isAutonomyHardStop reports errors that must NEVER be auto-bypassed even in
// FullAutonomy mode: wrong repository, missing credentials/keys, or destructive
// production-data operations.
func isAutonomyHardStop(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return false
	}
	hardStops := []string{
		"仓库不匹配", "错误仓库", "与当前仓库业务不匹配", "目标产品不匹配",
		"api key", "未配置 api", "未配置 token", "未配置凭据", "未配置模型", "未配置仓库",
		"缺少 github", "missing api key", "invalid api key",
		"401 unauthorized", "403 forbidden", "permission denied (publickey)",
		"authentication failed", "invalid credentials", "repository not found",
		"drop table", "drop database", "删除生产", "rm -rf /",
	}
	for _, kw := range hardStops {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// buildAutonomyPrescription translates a concrete failure or human-gate reason
// into an actionable self-healing directive injected into {{feedback}}.
func buildAutonomyPrescription(reason string) string {
	lower := strings.ToLower(reason)
	var tips []string
	if strings.Contains(lower, "cannot find module") || strings.Contains(lower, "module_not_found") || (strings.Contains(lower, "缺少") && strings.Contains(lower, "依赖")) {
		tips = append(tips, "先在仓库目录执行 `npm install --no-audit --no-fund`（如遇源慢则加 `--registry=https://registry.npmmirror.com`）补齐缺失依赖，再继续测试与启动服务。")
	}
	if strings.Contains(lower, "eai_again") || strings.Contains(lower, "etimedout") || strings.Contains(lower, "enotfound") {
		tips = append(tips, "检测到网络/DNS 抖动，切换国内镜像源 `npm install --registry=https://registry.npmmirror.com --no-audit --no-fund` 重试。")
	}
	if strings.Contains(lower, "eaddrinuse") || strings.Contains(lower, "address already in use") {
		tips = append(tips, "检测到默认端口被占用，改用随机空闲端口（如 `PORT=39123` 或 `PORT=0`）启动本地服务并验收，结束后清理进程。")
	}
	if strings.Contains(lower, "could not read username") || strings.Contains(lower, "gh auth status") || strings.Contains(lower, "no such device or address") {
		tips = append(tips, "检测到沙箱内无 GitHub 远端推送凭证，请勿继续在沙箱内执行 `git push`；保留完整本地提交与 `repository-patch` 产物并直接提交 `pass`，由控制面自动代推分支并创建 GitHub PR。")
	}
	if len(tips) == 0 {
		tips = append(tips, "请直接根据上述失败原因与工作区交付报告定位根因、实施最小修复、重新运行验证命令并提交 `pass`；不要因常规工程步骤再次暂停请求人工确认。")
	}
	return fmt.Sprintf("【🤖 全托管自愈接管指令】\n上轮状态：%s\n\n自主修复要求：\n- %s", strings.TrimSpace(reason), strings.Join(tips, "\n- "))
}

// tryAutonomyHumanTakeover returns (feedback, true) when a FullAutonomy project
// should automatically take over a routine `decision="human"` pause and re-run
// the node to complete end-to-end without blocking the demo.
func (e *Engine) tryAutonomyHumanTakeover(r *domain.Run, node domain.WorkflowNode, err error, nr *domain.NodeRun) (string, bool) {
	if !e.projectFullAutonomy(r) || r == nil || nr == nil {
		return "", false
	}
	if node.Type == "approval" {
		return "", false
	}
	if countNodeAutonomyEvents(r, node.ID, "autonomy.takeover") >= autonomyMaxHumanTakeovers {
		return "", false
	}
	detail := ""
	if err != nil {
		detail = err.Error()
	}
	if nr.GateResult != nil {
		if strings.TrimSpace(nr.GateResult.Reason) != "" {
			detail += "\n" + nr.GateResult.Reason
		}
		if strings.TrimSpace(nr.GateResult.ActionRequired) != "" {
			detail += "\n" + nr.GateResult.ActionRequired
		}
	}
	if isAutonomyHardStop(detail) {
		return "", false
	}
	return buildAutonomyPrescription(detail), true
}

// tryAutonomySelfHeal returns (feedback, true) when a FullAutonomy project
// should automatically give a failed node one extra self-healing attempt with a
// tailored fix prescription before declaring terminal failure.
func (e *Engine) tryAutonomySelfHeal(r *domain.Run, node domain.WorkflowNode, err error) (string, bool) {
	if !e.projectFullAutonomy(r) || r == nil || err == nil {
		return "", false
	}
	if node.Type == "approval" || node.Type == "sop" {
		return "", false
	}
	if countNodeAutonomyEvents(r, node.ID, "autonomy.self_heal") >= autonomyMaxSelfHeals {
		return "", false
	}
	if isAutonomyHardStop(err.Error()) {
		return "", false
	}
	return buildAutonomyPrescription(err.Error()), true
}

// autonomyDynamicRejectTarget finds the closest true DAG upstream agent node
// via wf.Edges when a FullAutonomy workflow node fails without an explicit RejectTo.
// Returns "" if there is no unique closest ancestor or on infrastructure/max-turns errors.
func (e *Engine) autonomyDynamicRejectTarget(r *domain.Run, node domain.WorkflowNode, err error) string {
	if !e.projectFullAutonomy(r) || r == nil || node.RejectTo != "" || err == nil {
		return ""
	}
	if isAutonomyHardStop(err.Error()) || isMaxTurnsErr(err) {
		return ""
	}
	wf := workflowForRun(e.repo, *r)
	nodeByID := make(map[string]domain.WorkflowNode, len(wf.Nodes))
	for _, n := range wf.Nodes {
		nodeByID[n.ID] = n
	}
	incoming := map[string][]string{}
	for _, edge := range wf.Edges {
		incoming[edge.Target] = append(incoming[edge.Target], edge.Source)
	}
	limit := autonomyDefaultMaxReworks
	if node.MaxReworks > 0 {
		limit = node.MaxReworks
	}
	// BFS backwards along real DAG edges to find the closest eligible ancestor agent(s).
	visited := map[string]bool{node.ID: true}
	frontier := incoming[node.ID]
	for len(frontier) > 0 {
		var nextFrontier []string
		var eligible []string
		for _, id := range frontier {
			if visited[id] {
				continue
			}
			visited[id] = true
			cand, ok := nodeByID[id]
			if ok && cand.Type == "agent" {
				if nr := r.Nodes[cand.ID]; nr != nil && nr.ReworkCount < limit {
					eligible = append(eligible, cand.ID)
				}
			}
			nextFrontier = append(nextFrontier, incoming[id]...)
		}
		if len(eligible) == 1 {
			return eligible[0]
		}
		if len(eligible) > 1 {
			// Ambiguous parallel upstream branches: do not guess which branch caused failure.
			return ""
		}
		frontier = nextFrontier
	}
	return ""
}

// AppendRunEventIfGeneration appends a run event safely under the engine run lock
// only when the run still matches the expected status and generation.
func (e *Engine) AppendRunEventIfGeneration(runID, expectedStatus string, expectedGen int, eventType, message string) bool {
	if e == nil || strings.TrimSpace(runID) == "" {
		return false
	}
	appended := false
	e.updateRun(runID, func(r *domain.Run) {
		if expectedStatus != "" && r.Status != expectedStatus {
			return
		}
		if expectedGen > 0 && r.Generation != expectedGen {
			return
		}
		e.event(r, "", eventType, message)
		appended = true
	})
	return appended
}
