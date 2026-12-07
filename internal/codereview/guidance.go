package codereview

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"agentflow/internal/apperr"
	"agentflow/internal/domain"
)

// SynthesisRunner is optionally implemented by BatchDiagnoser engines that
// support returning raw synthesis text without forcing batch verdict schema.
type SynthesisRunner interface {
	Synthesize(ctx context.Context, req BatchRequest) (string, error)
}

var anyFenceRE = regexp.MustCompile("(?s)```(?:json)?\\s*(\\{.*?\\})\\s*```")

// extractJSONCandidates returns candidate JSON objects ordered with the most
// reliable candidates first: fenced JSON blocks from last to first, then
// balanced top-level { ... } objects scanned string-safely from last to first.
func extractJSONCandidates(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		c := strings.TrimSpace(s)
		if c == "" || seen[c] {
			return
		}
		seen[c] = true
		out = append(out, c)
	}

	if json.Valid([]byte(trimmed)) && strings.HasPrefix(trimmed, "{") {
		add(trimmed)
	}

	fences := anyFenceRE.FindAllStringSubmatch(trimmed, -1)
	for i := len(fences) - 1; i >= 0; i-- {
		if len(fences[i]) > 1 {
			add(fences[i][1])
		}
	}

	// Scan balanced top-level JSON objects while respecting strings and escapes.
	var balanced []string
	depth := 0
	start := -1
	inStr := false
	escaped := false
	for i := 0; i < len(trimmed); i++ {
		ch := trimmed[i]
		if inStr {
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inStr = false
			}
			continue
		}
		switch ch {
		case '"':
			if depth > 0 {
				inStr = true
			}
		case '{':
			if depth == 0 {
				start = i
			}
			depth++
		case '}':
			if depth > 0 {
				depth--
				if depth == 0 && start >= 0 {
					balanced = append(balanced, trimmed[start:i+1])
					start = -1
				}
			}
		}
	}
	for i := len(balanced) - 1; i >= 0; i-- {
		add(balanced[i])
	}
	add(trimmed)
	return out
}

// ParseGuidanceJSON parses an LLM synthesis response into CodeReviewGuidance.
func ParseGuidanceJSON(raw string) (*domain.CodeReviewGuidance, error) {
	for _, c := range extractJSONCandidates(raw) {
		var parsed domain.CodeReviewGuidance
		if err := json.Unmarshal([]byte(c), &parsed); err != nil {
			continue
		}
		if strings.TrimSpace(parsed.ExecutiveSummary) == "" &&
			len(parsed.FeatureGroups) == 0 &&
			len(parsed.ReadingOrder) == 0 &&
			len(parsed.KeyRisks) == 0 &&
			len(parsed.VerifiedGuards) == 0 {
			continue
		}
		parsed.ExecutiveSummary = strings.TrimSpace(parsed.ExecutiveSummary)
		parsed.KeyRisks = cleanStrings(parsed.KeyRisks)
		parsed.VerifiedGuards = cleanStrings(parsed.VerifiedGuards)
		for i := range parsed.FeatureGroups {
			rk := strings.ToLower(strings.TrimSpace(parsed.FeatureGroups[i].Risk))
			if rk != "high" && rk != "medium" && rk != "low" {
				rk = "medium"
			}
			parsed.FeatureGroups[i].Risk = rk
			parsed.FeatureGroups[i].Name = strings.TrimSpace(parsed.FeatureGroups[i].Name)
			parsed.FeatureGroups[i].Summary = strings.TrimSpace(parsed.FeatureGroups[i].Summary)
			parsed.FeatureGroups[i].Files = cleanStrings(parsed.FeatureGroups[i].Files)
			parsed.FeatureGroups[i].Entrypoints = cleanStrings(parsed.FeatureGroups[i].Entrypoints)
			parsed.FeatureGroups[i].Tables = cleanStrings(parsed.FeatureGroups[i].Tables)
			parsed.FeatureGroups[i].HumanCheckpoints = cleanStrings(parsed.FeatureGroups[i].HumanCheckpoints)
		}
		for i := range parsed.ReadingOrder {
			if parsed.ReadingOrder[i].Step <= 0 {
				parsed.ReadingOrder[i].Step = i + 1
			}
			parsed.ReadingOrder[i].File = strings.TrimSpace(parsed.ReadingOrder[i].File)
			parsed.ReadingOrder[i].Role = strings.TrimSpace(parsed.ReadingOrder[i].Role)
			parsed.ReadingOrder[i].Reason = strings.TrimSpace(parsed.ReadingOrder[i].Reason)
		}
		return &parsed, nil
	}
	return nil, fmt.Errorf("no valid guidance JSON found")
}

// BuildFallbackGuidance constructs deterministic functional grouping, prioritized
// reading path, and risk/guard takeaways from TMH CodeMap + Diff + Batch verdicts
// when an LLM synthesis pass is unavailable or fails.
func BuildFallbackGuidance(rec domain.CodeReviewRecord, cm *domain.CodeReviewCodeMap, baselineSignals []string) *domain.CodeReviewGuidance {
	changed := ExtractChangedFilesFromDiff(rec.DiffPreview)
	if len(changed) == 0 && cm != nil {
		for _, f := range cm.Files {
			changed = append(changed, f.File)
		}
	}

	impactByFile := map[string]domain.CodeReviewFileImpact{}
	if cm != nil {
		for _, fi := range cm.Files {
			impactByFile[fi.File] = fi
		}
	}

	blockingJoined := strings.ToLower(strings.Join(rec.Blocking, "\n"))
	type groupBucket struct {
		name        string
		files       []string
		entrypoints []string
		tables      []string
		highCount   int
		medCount    int
	}
	buckets := map[string]*groupBucket{}
	var bucketOrder []string

	fileScore := func(fp string) (int, string, string) {
		imp := impactByFile[fp]
		low := strings.ToLower(fp)
		hasBlock := strings.Contains(blockingJoined, low) || (len(filepath.Base(low)) > 3 && strings.Contains(blockingJoined, strings.ToLower(filepath.Base(low))))
		switch {
		case hasBlock:
			return 100, "high", "AI 阻断发现关联文件，优先核对"
		case len(imp.Entrypoints) > 0 || len(imp.ReferencedBy) >= 2:
			return 80 + len(imp.ReferencedBy) + len(imp.Entrypoints), "high", fmt.Sprintf("波及 %d 个上游调用方 / %d 个入口", len(imp.ReferencedBy), len(imp.Entrypoints))
		case !isLowPriorityReviewFile(fp):
			return 40 + len(imp.ReferencedBy), "medium", "核心业务/实现改动"
		default:
			return 10, "low", "测试、样式或辅助文件"
		}
	}

	type scoredFile struct {
		fp     string
		score  int
		tier   string
		reason string
		domain string
	}
	var scored []scoredFile

	for _, fp := range changed {
		imp := impactByFile[fp]
		dom := strings.TrimSpace(imp.Domain)
		if dom == "" {
			if dir := filepath.ToSlash(filepath.Dir(fp)); dir != "." && dir != "" {
				segs := strings.Split(dir, "/")
				if len(segs) >= 2 {
					dom = segs[0] + "/" + segs[1]
				} else {
					dom = segs[0]
				}
			} else {
				dom = "根目录改动"
			}
		}
		sc, tier, reason := fileScore(fp)
		scored = append(scored, scoredFile{fp: fp, score: sc, tier: tier, reason: reason, domain: dom})

		bk, ok := buckets[dom]
		if !ok {
			bk = &groupBucket{name: dom}
			buckets[dom] = bk
			bucketOrder = append(bucketOrder, dom)
		}
		bk.files = append(bk.files, fp)
		if tier == "high" {
			bk.highCount++
		} else if tier == "medium" {
			bk.medCount++
		}
		for _, ep := range imp.Entrypoints {
			bk.entrypoints = append(bk.entrypoints, ep.Name)
		}
		bk.tables = append(bk.tables, imp.Tables...)
	}

	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].fp < scored[j].fp
	})

	readingOrder := make([]domain.CodeReviewReadingStep, 0, minInt(len(scored), 8))
	for i, sf := range scored {
		if i >= 8 {
			break
		}
		readingOrder = append(readingOrder, domain.CodeReviewReadingStep{
			Step:   i + 1,
			File:   sf.fp,
			Line:   1,
			Role:   sf.domain,
			Reason: sf.reason,
		})
	}

	groups := make([]domain.CodeReviewFeatureGroup, 0, minInt(len(bucketOrder), 6))
	for _, dom := range bucketOrder {
		if len(groups) >= 6 {
			break
		}
		bk := buckets[dom]
		risk := "low"
		if bk.highCount > 0 {
			risk = "high"
		} else if bk.medCount > 0 {
			risk = "medium"
		}
		eps := cleanStrings(bk.entrypoints)
		if len(eps) > 5 {
			eps = eps[:5]
		}
		tbls := cleanStrings(bk.tables)
		if len(tbls) > 5 {
			tbls = tbls[:5]
		}
		summary := fmt.Sprintf("涉及 %d 个改动文件", len(bk.files))
		if len(eps) > 0 {
			summary += fmt.Sprintf("，关联 %d 个外部入口", len(eps))
		}
		if len(tbls) > 0 {
			summary += fmt.Sprintf("，触及数据表 %s", strings.Join(tbls, ", "))
		}
		var checkpoints []string
		if bk.highCount > 0 {
			checkpoints = append(checkpoints, "重点核查该模块改动对上游调用方和入口行为的兼容性")
		} else {
			checkpoints = append(checkpoints, "快速确认改动范围与预期一致")
		}
		groups = append(groups, domain.CodeReviewFeatureGroup{
			Name:             dom,
			Summary:          summary,
			Risk:             risk,
			Files:            bk.files,
			Entrypoints:      eps,
			Tables:           tbls,
			HumanCheckpoints: checkpoints,
		})
	}

	var keyRisks []string
	keyRisks = append(keyRisks, cleanStrings(rec.Blocking)...)
	keyRisks = append(keyRisks, cleanStrings(baselineSignals)...)
	keyRisks = cleanStrings(keyRisks)
	if len(keyRisks) > 6 {
		keyRisks = keyRisks[:6]
	}

	var guards []string
	guards = append(guards, cleanStrings(rec.Scope.Invariants)...)
	if cm != nil {
		for _, sc := range cm.Statecharts {
			if sc.Status == "已确认" {
				guards = append(guards, fmt.Sprintf("[%s] %s (%s)", sc.Domain, sc.Rule, sc.Where))
			}
		}
	}
	guards = cleanStrings(guards)
	if len(guards) > 6 {
		guards = guards[:6]
	}

	src := "diff_only"
	if cm != nil && cm.Available {
		src = "tmh_only"
	}

	execSummary := fmt.Sprintf("本次共改动 %d 个文件，归为 %d 个功能域。", len(changed), len(groups))
	if cm != nil && cm.Available {
		execSummary = fmt.Sprintf("TMH 代码关系图谱扫描显示：本次改动 %d 个文件，向上波及 %d 个调用方文件、%d 个入口、%d 张数据表与 %d 条业务链。",
			len(changed), cm.Stats.UpstreamFiles, cm.Stats.AffectedEntrypoints, cm.Stats.TouchedTables, cm.Stats.AffectedFlows)
	}
	if len(rec.Blocking) > 0 {
		execSummary += fmt.Sprintf(" 发现 %d 项阻断风险，建议按下方阅读顺序优先核对。", len(rec.Blocking))
	} else if rec.Verdict == "pass" {
		execSummary += " 分批检查均已通过，按建议阅读顺序快速过目核心文件即可。"
	}

	return &domain.CodeReviewGuidance{
		Source:           src,
		Reviewer:         rec.Reviewer,
		Model:            rec.Model,
		ExecutiveSummary: execSummary,
		FeatureGroups:    groups,
		ReadingOrder:     readingOrder,
		KeyRisks:         keyRisks,
		VerifiedGuards:   guards,
		GeneratedAt:      time.Now().UTC(),
	}
}

func buildGuidanceSynthesisPrompt(rec domain.CodeReviewRecord, cm *domain.CodeReviewCodeMap, reqCtx string, baselineSignals []string) string {
	var b strings.Builder
	b.WriteString("你是一位帮助人类研发大幅降低代码审查认知负担的架构与审查专家（独立于代码编写者）。\n")
	b.WriteString("请结合「TMH 确定性代码关系图谱」「分批审查结果」和「改动文件列表」，生成一份**可信、按业务功能归类、有代码上下游联动说明、能让人类一眼抓重点拍板**的导读 JSON。\n\n")
	b.WriteString("约束：所有文件名、行号、调用方、入口与风险必须严格来自下方给定事实，严禁编造不存在的文件或结论。\n\n")

	if strings.TrimSpace(reqCtx) != "" {
		rc := strings.TrimSpace(reqCtx)
		if runes := []rune(rc); len(runes) > 800 {
			rc = string(runes[:800]) + "…"
		}
		b.WriteString("【原需求背景】\n" + rc + "\n\n")
	}
	if tmhBlock := FormatTMHCodeMapForPrompt(cm); tmhBlock != "" {
		b.WriteString(tmhBlock + "\n\n")
	}
	if len(baselineSignals) > 0 {
		b.WriteString("【Base vs Head 守卫变更信号】\n- " + strings.Join(baselineSignals, "\n- ") + "\n\n")
	}
	files := ExtractChangedFilesFromDiff(rec.DiffPreview)
	if len(files) > 0 {
		b.WriteString("【改动文件列表】\n- " + strings.Join(files, "\n- ") + "\n\n")
	}
	b.WriteString(fmt.Sprintf("【分批诊断汇总】\nverdict=%s, complete=%v, totalParts=%d\n", rec.Verdict, rec.Complete, rec.TotalParts))
	if len(rec.Blocking) > 0 {
		b.WriteString("blocking:\n- " + strings.Join(rec.Blocking, "\n- ") + "\n")
	}
	if len(rec.Advisory) > 0 {
		b.WriteString("advisory:\n- " + strings.Join(rec.Advisory, "\n- ") + "\n")
	}
	if len(rec.Scope.Invariants) > 0 {
		b.WriteString("invariants:\n- " + strings.Join(rec.Scope.Invariants, "\n- ") + "\n")
	}
	if strings.TrimSpace(rec.Evidence) != "" {
		ev := strings.TrimSpace(rec.Evidence)
		if runes := []rune(ev); len(runes) > 1400 {
			ev = string(runes[:1400]) + "…"
		}
		b.WriteString("evidence:\n" + ev + "\n")
	}

	b.WriteString("\n请严格只输出一个 JSON 对象（可用 ```json 包裹），字段如下：\n")
	b.WriteString(`{
  "executiveSummary": "2-3句说清楚这次改了什么功能、联动影响了哪些上下游模块、人类审查应先看哪里、能否放心放行",
  "featureGroups": [
    {
      "name": "按当前代码功能/业务域命名（如：用户鉴权与会话守卫）",
      "summary": "说明该功能本次具体改动了什么，以及与上游调用方/下游模块的联动关系",
      "risk": "high | medium | low",
      "files": ["相关改动文件路径"],
      "entrypoints": ["波及的入口/定时任务/路由，没有可留空"],
      "tables": ["涉及数据表，没有可留空"],
      "humanCheckpoints": ["人类肉眼只需确认哪 1-2 个关键点（具体到行为或边界）"]
    }
  ],
  "readingOrder": [
    {
      "step": 1,
      "file": "最先看的核心文件",
      "line": 1,
      "role": "所属功能模块",
      "reason": "为什么先看它（如：核心状态流转 + 被 4 处上游调用）"
    }
  ],
  "keyRisks": ["需要人类拍板或重点核查的阻断/回归风险，没有则为空数组"],
  "verifiedGuards": ["已通过源码证据确认守住的红线或不变式"]
}`)
	return b.String()
}

func summarizeGuidanceFailure(err error, emptyRaw bool) string {
	if err != nil {
		msg := strings.TrimSpace(err.Error())
		low := strings.ToLower(msg)
		if strings.Contains(low, "context deadline exceeded") || strings.Contains(low, "timeout") {
			return "独立 LLM 调用超时，请检查执行器网关/WebSocket 或切换可用执行机器后重试"
		}
		if r := []rune(msg); len(r) > 160 {
			msg = string(r[:160]) + "…"
		}
		return "独立 LLM 调用失败：" + msg
	}
	if emptyRaw {
		return "独立 LLM 返回空内容，已回退规则导读"
	}
	return "独立 LLM 返回内容未包含合法导读 JSON，已回退规则导读"
}

// SynthesizeReviewGuidance uses an independent LLM (via SynthesisRunner)
// grounded on TMH CodeMap + batch findings to produce human-friendly functional guidance,
// falling back deterministically if the LLM runner does not support synthesis or fails.
func SynthesizeReviewGuidance(ctx context.Context, diagnoser BatchDiagnoser, rec domain.CodeReviewRecord, cm *domain.CodeReviewCodeMap, reqCtx string, baselineSignals []string, model string) *domain.CodeReviewGuidance {
	fallback := BuildFallbackGuidance(rec, cm, baselineSignals)
	sr, ok := diagnoser.(SynthesisRunner)
	if !ok || sr == nil {
		fallback.FallbackReason = "当前未配置支持独立 LLM 导读的执行器，已使用规则导读"
		return fallback
	}

	synthCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()

	prompt := buildGuidanceSynthesisPrompt(rec, cm, reqCtx, baselineSignals)
	req := BatchRequest{
		Index:    1,
		Total:    1,
		Header:   "review-guidance-synthesis",
		Prompt:   prompt,
		RepoPath: rec.RepoPath,
		Executor: rec.Reviewer,
		Model:    strings.TrimSpace(model),
	}

	raw, err := sr.Synthesize(synthCtx, req)
	if err != nil || strings.TrimSpace(raw) == "" {
		log.Printf("codereview guidance LLM synthesis failed (review=%s executor=%s): err=%v rawEmpty=%v", rec.ID, rec.Reviewer, err, strings.TrimSpace(raw) == "")
		fallback.FallbackReason = summarizeGuidanceFailure(err, strings.TrimSpace(raw) == "")
		return fallback
	}

	parsed, perr := ParseGuidanceJSON(raw)
	if (perr != nil || parsed == nil) && synthCtx.Err() == nil {
		retryReq := req
		retryReq.Prompt = prompt + "\n\n【格式纠偏重试】上一轮输出未包含可解析的 JSON 对象，请严格只输出一个合法 JSON 对象，不要包含多余前后缀。"
		if retryRaw, rerr := sr.Synthesize(synthCtx, retryReq); rerr == nil && strings.TrimSpace(retryRaw) != "" {
			if retryParsed, rperr := ParseGuidanceJSON(retryRaw); rperr == nil && retryParsed != nil {
				parsed, perr = retryParsed, nil
			}
		} else if rerr != nil {
			err = rerr
		}
	}
	if perr != nil || parsed == nil {
		log.Printf("codereview guidance LLM JSON parse failed (review=%s executor=%s): err=%v", rec.ID, rec.Reviewer, perr)
		fallback.FallbackReason = summarizeGuidanceFailure(err, false)
		return fallback
	}

	if parsed.ExecutiveSummary == "" {
		parsed.ExecutiveSummary = fallback.ExecutiveSummary
	}
	if len(parsed.FeatureGroups) == 0 {
		parsed.FeatureGroups = fallback.FeatureGroups
	}
	if len(parsed.ReadingOrder) == 0 {
		parsed.ReadingOrder = fallback.ReadingOrder
	}
	if len(parsed.KeyRisks) == 0 {
		parsed.KeyRisks = fallback.KeyRisks
	}
	if len(parsed.VerifiedGuards) == 0 {
		parsed.VerifiedGuards = fallback.VerifiedGuards
	}
	if cm != nil && cm.Available {
		parsed.Source = "tmh+llm"
	} else {
		parsed.Source = "llm"
	}
	parsed.Reviewer = rec.Reviewer
	if strings.TrimSpace(model) != "" {
		parsed.Model = strings.TrimSpace(model)
	} else {
		parsed.Model = rec.Model
	}
	parsed.GeneratedAt = time.Now().UTC()
	return parsed
}

// EnrichReview computes TMH code-graph relations and independent LLM functional
// guidance for an existing review record without mutating its tamper-evident Binding.
func (s *Service) EnrichReview(ctx context.Context, id string, diagnoser BatchDiagnoser, model string) (domain.CodeReviewRecord, error) {
	if s.store == nil {
		return domain.CodeReviewRecord{}, apperr.New(apperr.Unavailable, "审查存储未初始化")
	}
	rec, ok := s.store.CodeReview(strings.TrimSpace(id))
	if !ok {
		return domain.CodeReviewRecord{}, apperr.New(apperr.NotFound, "审查记录不存在")
	}

	s.InvalidateFreshness(id, rec.RepoPath)
	defer s.InvalidateFreshness(id, rec.RepoPath)
	diff := rec.DiffPreview
	repoPath := strings.TrimSpace(rec.RepoPath)
	if repoPath != "" && strings.TrimSpace(rec.BaseCommit) != "" && strings.TrimSpace(rec.BaseCommit) != "manual-diff" {
		if st, err := os.Stat(repoPath); err == nil && st.IsDir() {
			headRef := strings.TrimSpace(rec.HeadCommit)
			if headRef == "" {
				headRef = "HEAD"
			}
			args := gitDiffRangeArgs(rec.BaseCommit, headRef, excludeNoisyDiffFiles...)
			if fullDiff, derr := gitOutputRaw(ctx, repoPath, args...); derr == nil && strings.TrimSpace(fullDiff) != "" {
				diff = fullDiff
			}
		}
	}

	baselineSignals := AnalyzeBaseHeadGuardDelta(diff)
	codeMap := BuildTMHCodeMap(ctx, s.graph, repoPath, diff)
	usedModel := strings.TrimSpace(model)
	if usedModel == "" {
		usedModel = rec.Model
	}
	guidance := SynthesizeReviewGuidance(ctx, diagnoser, rec, codeMap, "", baselineSignals, usedModel)

	rec.CodeMap = codeMap
	rec.Guidance = guidance
	if codeMap != nil && codeMap.Available {
		rec.TMHContextUsed = true
	}
	if err := s.store.PutCodeReview(rec); err != nil {
		return domain.CodeReviewRecord{}, err
	}
	return rec, nil
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
