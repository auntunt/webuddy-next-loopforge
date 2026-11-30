package codereview

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"agentflow/internal/domain"
)

var hunkHeaderRE = regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

// AnnotateDiffWithHeadLines parses unified diff hunk headers and prefixes each
// added line with its exact head line number ([L123]) so the AI reviewer cites
// accurate line numbers rather than guessing.
func AnnotateDiffWithHeadLines(diffText string) string {
	lines := strings.Split(diffText, "\n")
	out := make([]string, 0, len(lines))
	headLine := 0
	inHunk := false
	for _, ln := range lines {
		if strings.HasPrefix(ln, "diff --git ") || strings.HasPrefix(ln, "+++ ") || strings.HasPrefix(ln, "--- ") {
			inHunk = false
			out = append(out, ln)
			continue
		}
		if m := hunkHeaderRE.FindStringSubmatch(ln); len(m) == 2 {
			headLine, _ = strconv.Atoi(m[1])
			inHunk = true
			out = append(out, ln)
			continue
		}
		if !inHunk {
			out = append(out, ln)
			continue
		}
		if strings.HasPrefix(ln, "+") {
			out = append(out, fmt.Sprintf("[L%d] %s", headLine, ln))
			headLine++
		} else if strings.HasPrefix(ln, "-") {
			out = append(out, ln)
		} else if strings.HasPrefix(ln, `\`) {
			out = append(out, ln)
		} else {
			out = append(out, ln)
			headLine++
		}
	}
	return strings.Join(out, "\n")
}

// ExtractChangedFilesFromDiff extracts normalized b/ paths from a unified diff.
func ExtractChangedFilesFromDiff(diffText string) []string {
	seen := map[string]bool{}
	var files []string
	for _, ln := range strings.Split(diffText, "\n") {
		if !strings.HasPrefix(ln, "diff --git ") {
			continue
		}
		if idx := strings.Index(ln, " b/"); idx >= 0 {
			p := strings.TrimSpace(ln[idx+3:])
			if p != "" && !seen[p] {
				seen[p] = true
				files = append(files, p)
			}
		}
	}
	return files
}

// LoadTMHReviewContext reads non-synthesized statechart rules and relevant
// .tmh/knowledge domain summaries matching the changed files, strictly
// filtering out synthesized placeholder edges so AI never hallucinates fake invariants.
func LoadTMHReviewContext(repoPath, diffText string) (string, bool) {
	repoPath = strings.TrimSpace(repoPath)
	if repoPath == "" {
		return "", false
	}
	tmhDir := filepath.Join(repoPath, ".tmh")
	if st, err := os.Stat(tmhDir); err != nil || !st.IsDir() {
		return "", false
	}

	changed := ExtractChangedFilesFromDiff(diffText)
	fileStems := make([]string, 0, len(changed))
	for _, f := range changed {
		base := strings.ToLower(strings.TrimSuffix(filepath.Base(f), filepath.Ext(f)))
		if len(base) >= 2 {
			fileStems = append(fileStems, base)
		}
	}

	var sections []string

	// 1. Read non-synthesized statecharts (.tmh/statecharts/*.json)
	scMatches, _ := filepath.Glob(filepath.Join(tmhDir, "statecharts", "*.json"))
	var scLines []string
	for _, scPath := range scMatches {
		raw, err := os.ReadFile(scPath)
		if err != nil {
			continue
		}
		var doc struct {
			Title     string `json:"title"`
			Domain    string `json:"domain"`
			Status    string `json:"status"`
			FactLevel string `json:"fact_level"`
			Rules     []struct {
				Text  string `json:"text"`
				Where string `json:"where"`
			} `json:"rules"`
		}
		if json.Unmarshal(raw, &doc) != nil {
			continue
		}
		// Never inject synthesized placeholder edges as business invariants!
		if strings.EqualFold(doc.FactLevel, "synthesized") {
			continue
		}
		relevant := len(fileStems) == 0 || doc.Status == "已确认"
		if !relevant {
			hay := strings.ToLower(doc.Domain + " " + doc.Title)
			for _, st := range fileStems {
				if strings.Contains(hay, st) {
					relevant = true
					break
				}
			}
		}
		if !relevant {
			continue
		}
		label := "推断候选"
		if doc.Status == "已确认" {
			label = "已确认业务红线"
		}
		for _, rl := range doc.Rules {
			if strings.TrimSpace(rl.Text) == "" {
				continue
			}
			scLines = append(scLines, fmt.Sprintf("- [%s · %s] %s (%s)", label, doc.Domain, rl.Text, rl.Where))
			if len(scLines) >= 8 {
				break
			}
		}
		if len(scLines) >= 8 {
			break
		}
	}
	if len(scLines) > 0 {
		sections = append(sections, "【TMH 业务状态机与规则约束（已过滤伪造边）】\n"+strings.Join(scLines, "\n"))
	}

	// 2. Read matching .tmh/knowledge/ glossary or domain notes
	kbDir := filepath.Join(tmhDir, "knowledge")
	if entries, err := os.ReadDir(kbDir); err == nil {
		var kbSnippets []string
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".md") {
				continue
			}
			nameLow := strings.ToLower(ent.Name())
			hit := strings.Contains(nameLow, "glossary") || strings.Contains(nameLow, "pitfall")
			for _, st := range fileStems {
				if strings.Contains(nameLow, st) {
					hit = true
					break
				}
			}
			if !hit {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(kbDir, ent.Name()))
			if err != nil {
				continue
			}
			body := strings.TrimSpace(string(raw))
			if len(body) > 420 {
				body = string([]rune(body)[:220]) + "…"
			}
			if body != "" {
				kbSnippets = append(kbSnippets, fmt.Sprintf("- %s: %s", ent.Name(), strings.ReplaceAll(body, "\n", " ")))
			}
			if len(kbSnippets) >= 4 {
				break
			}
		}
		if len(kbSnippets) > 0 {
			sections = append(sections, "【TMH 关联业务知识与避坑摘要】\n"+strings.Join(kbSnippets, "\n"))
		}
	}

	if len(sections) == 0 {
		return "", false
	}
	out := strings.Join(sections, "\n\n")
	if len([]rune(out)) > 1800 {
		out = string([]rune(out)[:1800]) + "\n…"
	}
	return out, true
}

func normalizeFindingKey(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if m := regexp.MustCompile(`([a-z0-9_./-]+\.[a-z0-9]{1,8})`).FindString(s); m != "" {
		// Anchor on file + key tokens (ignoring exact line number drift)
		tokens := strings.Fields(s)
		if len(tokens) > 8 {
			tokens = tokens[:8]
		}
		return m + "|" + strings.Join(tokens, " ")
	}
	if len([]rune(s)) > 48 {
		return string([]rune(s)[:48])
	}
	return s
}

// ComputeMultiRoundDelta compares previous round's blocking findings with the new round's
// blocking findings and classifies items into fixed, persisted, and new.
func ComputeMultiRoundDelta(prevBlocking, curBlocking []string) *domain.CodeReviewDelta {
	if len(prevBlocking) == 0 && len(curBlocking) == 0 {
		return nil
	}
	prevMap := make(map[string]string, len(prevBlocking))
	for _, p := range prevBlocking {
		prevMap[normalizeFindingKey(p)] = p
	}
	curMap := make(map[string]string, len(curBlocking))
	for _, c := range curBlocking {
		curMap[normalizeFindingKey(c)] = c
	}

	delta := &domain.CodeReviewDelta{}
	for k, pText := range prevMap {
		if _, still := curMap[k]; still {
			delta.PersistedItems = append(delta.PersistedItems, pText)
		} else {
			delta.FixedItems = append(delta.FixedItems, pText)
		}
	}
	for k, cText := range curMap {
		if _, existed := prevMap[k]; !existed {
			delta.NewItems = append(delta.NewItems, cText)
		}
	}
	return delta
}

// guardPattern defines a security/reliability guard category compared across Base (-) vs Head (+).
type guardPattern struct {
	name string
	re   *regexp.Regexp
}

var baseHeadGuardPatterns = []guardPattern{
	{name: "鉴权/租户校验", re: regexp.MustCompile(`(?i)\b(authRequired|requireProject\w*|requireLogin\w*|requireSession\w*|requireUser\w*|requireAdmin\w*|requireRole\w*|ensureAuth\w*|mustLogin\w*|checkAuth\w*|isPlatformAdmin|hasPermission\w*|verifyToken\w*|tenantId|authorize\w*|requireAuth\w*|rbac|login_required|permission_classes)\b`)},
	{name: "事务/并发锁保护", re: regexp.MustCompile(`(?i)(\.Lock\(\)|\.RLock\(\)|tx\.Rollback|BeginTx|WithTransaction|SELECT\s+.*\s+FOR\s+UPDATE)`)},
	{name: "错误返回/边界拦截", re: regexp.MustCompile(`(?i)\b(if\s+err\s*!=\s*nil|http\.StatusUnauthorized|http\.StatusForbidden|StatusBadRequest|AbortWithStatus\w*)\b`)},
}

var hunkDualHeaderRE = regexp.MustCompile(`^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

// AnalyzeBaseHeadGuardDelta compares removed (-) vs added (+) security/reliability
// guards per hunk in a unified diff (so adding a guard in one function cannot mask
// deleting a guard in another function) and also flags writer->reader privilege downgrades.
func AnalyzeBaseHeadGuardDelta(diffText string) []string {
	type counts struct {
		removed    int
		added      int
		firstBaseL int
		sample     string
	}
	var alerts []string
	curFile := ""
	baseLine := 0
	inHunk := false
	var hunkStats map[string]*counts
	var hunkRemovedWriter, hunkAddedReader bool
	var writerBaseLine int

	flushHunk := func() {
		if curFile == "" || hunkStats == nil {
			return
		}
		if hunkRemovedWriter && hunkAddedReader {
			alerts = append(alerts, fmt.Sprintf("%s:base:L%d [Base vs Head 权限降级告警] 疑似将写权限校验降级为读权限校验，请重点核查是否越权", curFile, writerBaseLine))
		}
		for _, gp := range baseHeadGuardPatterns {
			c := hunkStats[gp.name]
			if c != nil && c.removed > c.added {
				sample := c.sample
				if len(sample) > 72 {
					sample = sample[:72] + "…"
				}
				alerts = append(alerts, fmt.Sprintf("%s:base:L%d [Base vs Head 基线告警] 本段改动删除了 %d 处「%s」保护（仅新增 %d 处），请核查未改动下游代码是否暴露风险（示例：%s）", curFile, c.firstBaseL, c.removed, gp.name, c.added, sample))
			}
		}
		hunkStats = nil
		hunkRemovedWriter, hunkAddedReader = false, false
		writerBaseLine = 0
	}

	for _, ln := range strings.Split(diffText, "\n") {
		if strings.HasPrefix(ln, "diff --git ") {
			flushHunk()
			inHunk = false
			if idx := strings.Index(ln, " b/"); idx >= 0 {
				curFile = strings.TrimSpace(ln[idx+3:])
			}
			continue
		}
		if !inHunk && (strings.HasPrefix(ln, "+++ ") || strings.HasPrefix(ln, "--- ")) {
			continue
		}
		if m := hunkDualHeaderRE.FindStringSubmatch(ln); len(m) == 3 {
			flushHunk()
			baseLine, _ = strconv.Atoi(m[1])
			inHunk = true
			hunkStats = map[string]*counts{}
			continue
		}
		if !inHunk || curFile == "" {
			continue
		}
		if strings.HasPrefix(ln, "-") {
			body := strings.TrimSpace(ln[1:])
			if strings.Contains(body, "requireProjectWriter") || strings.Contains(body, "isPlatformAdmin") {
				hunkRemovedWriter = true
				if writerBaseLine == 0 {
					writerBaseLine = baseLine
				}
			}
			for _, gp := range baseHeadGuardPatterns {
				if gp.re.MatchString(body) {
					c := hunkStats[gp.name]
					if c == nil {
						c = &counts{firstBaseL: baseLine, sample: body}
						hunkStats[gp.name] = c
					}
					c.removed++
				}
			}
			baseLine++
		} else if strings.HasPrefix(ln, "+") {
			body := strings.TrimSpace(ln[1:])
			if strings.Contains(body, "requireProjectReader") {
				hunkAddedReader = true
			}
			for _, gp := range baseHeadGuardPatterns {
				if gp.re.MatchString(body) {
					c := hunkStats[gp.name]
					if c == nil {
						c = &counts{firstBaseL: baseLine}
						hunkStats[gp.name] = c
					}
					c.added++
				}
			}
		} else if !strings.HasPrefix(ln, `\`) {
			baseLine++
		}
	}
	flushHunk()
	return alerts
}

// BuildCrossBatchSynthesisPrompt builds a focused cross-batch review prompt for
// large multi-batch diffs so cross-file transactions, auth chains, and state
// transitions are audited with bounded on-demand source context.
func BuildCrossBatchSynthesisPrompt(title, repoPath string, changedFiles, batchBlocking, batchAdvisory, baselineSignals []string) string {
	var b strings.Builder
	b.WriteString("你是 Webuddy 跨批次归并复核专家（Cross-Batch Synthesis Reviewer）。\n")
	b.WriteString("前面已经对大体积 Diff 进行了分批审查。现在请你专门检查【单批视角容易漏掉的跨文件问题】：\n")
	b.WriteString("1. 跨文件鉴权/租户权限链是否出现缺口（例如前端/路由/Handler 权限不一致，或删除前置校验导致下游旧代码暴露）；\n")
	b.WriteString("2. 跨文件事务、并发锁与状态机流转是否一致；\n")
	b.WriteString("3. 对各批已发现的重复问题去重，仅输出【新增的跨文件阻断项】或【跨文件建议项】。\n\n")
	fmt.Fprintf(&b, "审查标题：%s\n", strings.TrimSpace(title))
	fmt.Fprintf(&b, "涉及变更文件（共 %d 个）：%s\n\n", len(changedFiles), strings.Join(changedFiles, ", "))

	if len(baselineSignals) > 0 {
		b.WriteString("【Base vs Head 基线守卫变更信号（重点核查未改动下游行）】\n")
		for _, sig := range baselineSignals {
			b.WriteString("- " + sig + "\n")
		}
		b.WriteString("\n")
	}

	if len(batchBlocking) > 0 {
		b.WriteString("【各批已检出阻断项（请勿重复输出相同项）】\n")
		for i, item := range batchBlocking {
			if i >= 12 {
				fmt.Fprintf(&b, "... 共 %d 项\n", len(batchBlocking))
				break
			}
			b.WriteString("- " + item + "\n")
		}
		b.WriteString("\n")
	}

	// Bounded on-demand source signatures from repoPath (<= 4500 chars budget)
	if repoPath = strings.TrimSpace(repoPath); repoPath != "" && len(changedFiles) > 0 {
		var sigBuf strings.Builder
		budget := 4500
		covered := 0
		funcSigRE := regexp.MustCompile(`^\s*(func\s+|export\s+(async\s+)?function\s+|async\s+def\s+|def\s+|class\s+|type\s+\w+\s+struct)`)
		for _, rel := range changedFiles {
			clean := filepath.Clean(rel)
			if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(repoPath, clean))
			if err != nil {
				continue
			}
			var hits []string
			for idx, ln := range strings.Split(string(raw), "\n") {
				if funcSigRE.MatchString(ln) {
					hits = append(hits, fmt.Sprintf("L%d: %s", idx+1, strings.TrimSpace(ln)))
					if len(hits) >= 12 {
						break
					}
				}
			}
			if len(hits) == 0 {
				continue
			}
			chunk := fmt.Sprintf("### %s\n%s\n", rel, strings.Join(hits, "\n"))
			if sigBuf.Len()+len(chunk) > budget {
				break
			}
			sigBuf.WriteString(chunk)
			covered++
		}
		if sigBuf.Len() > 0 {
			fmt.Fprintf(&b, "【变更文件关键符号索引（按需采样 %d/%d 个文件）】\n%s\n", covered, len(changedFiles), sigBuf.String())
		}
	}

	b.WriteString("请严格按以下 JSON 格式回复（若无新增跨文件问题则 verdict 为 pass 且 blocking 为空数组）：\n")
	b.WriteString(`{"verdict":"pass|fail","blocking":["file:line 跨文件阻断问题描述"],"advisory":["file:line 跨文件建议"],"evidence":"跨批归并覆盖范围与结论摘要","guide":"跨文件修复指引"}`)
	return b.String()
}
