package codereview

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"agentflow/internal/domain"
)

// TMHGraphProvider exposes deterministic TMH code-graph & living-KB queries
// (implemented by *webuddykb.Service).
type TMHGraphProvider interface {
	Scan(ctx context.Context, repoPath string) (json.RawMessage, error)
	Impact(ctx context.Context, repoPath, target string, depth int) (json.RawMessage, error)
	Chain(ctx context.Context, repoPath, query string, flows int) (json.RawMessage, error)
	Statecharts(ctx context.Context, repoPath string) (json.RawMessage, error)
}

type rawTMHImpactPayload struct {
	CodeImpact struct {
		TablesUsed   []string `json:"tables_used"`
		TableUsers   []string `json:"table_users"`
		ReferencedBy []struct {
			File  string   `json:"file"`
			Level int      `json:"level"`
			Via   []string `json:"via"`
			Lines []int    `json:"lines"`
		} `json:"referenced_by"`
		EntrypointsInReferrers []rawTMHEntry `json:"entrypoints_in_referrers"`
		JobsInReferrers        []rawTMHEntry `json:"jobs_in_referrers"`
		ListenersInReferrers   []rawTMHEntry `json:"listeners_in_referrers"`
	} `json:"codeImpact"`
	AffectedDomains []struct {
		Domain    string `json:"domain"`
		FlowCount int    `json:"flowCount"`
	} `json:"affectedDomains"`
	AffectedFlows []struct {
		Name    string   `json:"name"`
		Domain  string   `json:"domain"`
		Trigger string   `json:"trigger"`
		File    string   `json:"file"`
		Line    int      `json:"line"`
		Tables  []string `json:"tables"`
	} `json:"affectedFlows"`
	AffectedTables []struct {
		Name string `json:"name"`
	} `json:"affectedTables"`
}

type rawTMHEntry struct {
	Kind   string `json:"kind"`
	Method string `json:"method"`
	Path   string `json:"path"`
	Name   string `json:"name"`
	File   string `json:"file"`
	Line   int    `json:"line"`
}

type rawTMHChainPayload struct {
	Chain struct {
		Flows []struct {
			Name    string   `json:"name"`
			Domain  string   `json:"domain"`
			Trigger string   `json:"trigger"`
			File    string   `json:"file"`
			Line    int      `json:"line"`
			Tables  []string `json:"tables"`
		} `json:"flows"`
	} `json:"chain"`
}

var codeSourceExts = map[string]bool{
	".go": true, ".ts": true, ".tsx": true, ".js": true, ".jsx": true, ".mjs": true, ".cjs": true,
	".py": true, ".java": true, ".kt": true, ".rs": true, ".rb": true, ".php": true, ".cs": true,
	".cpp": true, ".cc": true, ".c": true, ".h": true, ".hpp": true, ".swift": true, ".vue": true,
	".svelte": true, ".sql": true,
}

func isCodeSourceFile(fp string) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(fp)))
	return codeSourceExts[ext]
}

var genericTMHNoiseSymbols = map[string]bool{
	"main":     true,
	"init":     true,
	"index":    true,
	"app":      true,
	"message":  true,
	"messages": true,
	"error":    true,
	"errors":   true,
	"err":      true,
	"data":     true,
	"config":   true,
	"status":   true,
	"state":    true,
	"run":      true,
	"new":      true,
	"get":      true,
	"set":      true,
	"list":     true,
	"test":     true,
	"default":  true,
	"value":    true,
	"values":   true,
	"result":   true,
	"results":  true,
	"item":     true,
	"items":    true,
	"type":     true,
	"name":     true,
	"id":       true,
	"ids":      true,
	"key":      true,
	"keys":     true,
	"file":     true,
	"files":    true,
	"path":     true,
	"url":      true,
	"ctx":      true,
	"req":      true,
	"res":      true,
	"resp":     true,
	"body":     true,
	"args":     true,
	"opts":     true,
	"info":     true,
	"log":      true,
	"render":   true,
	"update":   true,
	"create":   true,
	"delete":   true,
	"save":     true,
	"load":     true,
	"open":     true,
	"close":    true,
	"start":    true,
	"stop":     true,
	"handle":   true,
	"handler":  true,
	"check":    true,
	"parse":    true,
	"format":   true,
	"read":     true,
	"write":    true,
	"send":     true,
	"build":    true,
	"make":     true,
	"copy":     true,
	"len":      true,
	"size":     true,
	"count":    true,
	"time":     true,
	"now":      true,
	"server":   true,
	"client":   true,
	"helper":   true,
	"utils":    true,
	"common":   true,
	"base":     true,
	"core":     true,
	"route":    true,
	"router":   true,
	"routes":   true,
	"model":    true,
	"models":   true,
	"schema":   true,
	"query":    true,
	"response": true,
	"request":  true,
	"payload":  true,
	"output":   true,
	"input":    true,
	"options":  true,
	"context":  true,
	"service":  true,
	"store":    true,
	"cache":    true,
	"user":     true,
	"users":    true,
	"token":    true,
	"event":    true,
	"events":   true,
	"action":   true,
	"actions":  true,
	"dispatch": true,
	"execute":  true,
	"process":  true,
	"verify":   true,
	"validate": true,
	"string":   true,
	"strings":  true,
	"bytes":    true,
	"setup":    true,
	"next":     true,
	"prev":     true,
	"done":     true,
	"true":     true,
	"false":    true,
	"null":     true,
	"none":     true,
	"nil":      true,
	"self":     true,
	"this":     true,
	"super":    true,
	"props":    true,
	"children": true,
}

func filterMeaningfulViaSymbols(via []string) (kept []string, hadInput bool) {
	hadInput = len(via) > 0
	for _, s := range via {
		sym := strings.TrimSpace(s)
		if len(sym) < 3 {
			continue
		}
		if genericTMHNoiseSymbols[strings.ToLower(sym)] {
			continue
		}
		kept = append(kept, sym)
	}
	return kept, hadInput
}

func isLowPriorityReviewFile(fp string) bool {
	low := filepath.ToSlash(strings.ToLower(strings.TrimSpace(fp)))
	base := filepath.Base(low)
	return strings.HasSuffix(low, "_test.go") ||
		strings.Contains(low, ".test.") ||
		strings.Contains(low, ".spec.") ||
		strings.HasPrefix(base, "test_") ||
		strings.Contains(low, "/testdata/") ||
		strings.HasPrefix(low, "testdata/") ||
		strings.Contains(low, "/fixtures/") ||
		strings.Contains(low, "/mocks/") ||
		strings.Contains(low, "/__mocks__/") ||
		strings.Contains(low, "/__tests__/") ||
		strings.HasSuffix(low, ".md") ||
		strings.HasSuffix(low, ".css") ||
		strings.HasSuffix(low, ".svg") ||
		strings.HasSuffix(low, ".txt") ||
		strings.HasSuffix(low, ".lock")
}

func prioritizeImpactFiles(files []string, maxCount int) []string {
	var primary, secondary []string
	for _, f := range files {
		if !isCodeSourceFile(f) {
			continue
		}
		if isLowPriorityReviewFile(f) {
			secondary = append(secondary, f)
		} else {
			primary = append(primary, f)
		}
	}
	ordered := append(primary, secondary...)
	if maxCount > 0 && len(ordered) > maxCount {
		return ordered[:maxCount]
	}
	return ordered
}

func formatTMHEntryName(e rawTMHEntry) string {
	method := strings.TrimSpace(e.Method)
	path := strings.TrimSpace(e.Path)
	name := strings.TrimSpace(e.Name)
	if strings.EqualFold(e.Kind, "cli") && method == "" {
		method = "CLI"
		if path == "" {
			path = name
		}
	}
	if method != "" && path != "" {
		return strings.ToUpper(method) + " " + path
	}
	if path != "" {
		return path
	}
	if name != "" {
		return name
	}
	if e.File != "" {
		return filepath.Base(e.File)
	}
	return ""
}

func loadNonSynthesizedStatechartRules(repoPath string, changedFiles []string) []domain.CodeReviewStatechartRule {
	if strings.TrimSpace(repoPath) == "" {
		return nil
	}
	tmhDir := filepath.Join(repoPath, ".tmh")
	if st, err := os.Stat(tmhDir); err != nil || !st.IsDir() {
		return nil
	}
	fileStems := make([]string, 0, len(changedFiles))
	for _, f := range changedFiles {
		base := strings.ToLower(strings.TrimSuffix(filepath.Base(f), filepath.Ext(f)))
		if len(base) >= 2 {
			fileStems = append(fileStems, base)
		}
	}
	matches, _ := filepath.Glob(filepath.Join(tmhDir, "statecharts", "*.json"))
	sort.Strings(matches)
	var out []domain.CodeReviewStatechartRule
	for _, scPath := range matches {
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
		for _, rl := range doc.Rules {
			txt := strings.TrimSpace(rl.Text)
			if txt == "" {
				continue
			}
			out = append(out, domain.CodeReviewStatechartRule{
				Title:  strings.TrimSpace(doc.Title),
				Domain: strings.TrimSpace(doc.Domain),
				Status: strings.TrimSpace(doc.Status),
				Rule:   txt,
				Where:  strings.TrimSpace(rl.Where),
			})
			if len(out) >= 12 {
				return out
			}
		}
	}
	return out
}

// BuildTMHCodeMap constructs a deterministic relationship & blast-radius map
// for changed files in a review diff using TMH (Scan + Impact + Chain + non-synthesized statecharts).
func BuildTMHCodeMap(ctx context.Context, provider TMHGraphProvider, repoPath, diffText string) *domain.CodeReviewCodeMap {
	repoPath = strings.TrimSpace(repoPath)
	changed := ExtractChangedFilesFromDiff(diffText)
	if len(changed) == 0 && repoPath == "" {
		return nil
	}
	cm := &domain.CodeReviewCodeMap{
		Statecharts: loadNonSynthesizedStatechartRules(repoPath, changed),
		Stats: domain.CodeReviewImpactStats{
			ChangedFiles: len(changed),
		},
	}

	repoExists := false
	if repoPath != "" {
		if st, err := os.Stat(repoPath); err == nil && st.IsDir() {
			repoExists = true
		}
	}

	if provider != nil && repoExists && len(changed) > 0 {
		budgetCtx, cancelBudget := context.WithTimeout(ctx, 25*time.Second)
		defer cancelBudget()

		graphDB := filepath.Join(repoPath, ".tmh", "cache", "graph.db")
		if _, err := os.Stat(graphDB); os.IsNotExist(err) {
			scanCtx, cancelScan := context.WithTimeout(budgetCtx, 15*time.Second)
			if _, serr := provider.Scan(scanCtx, repoPath); serr == nil {
				cm.Scanned = true
			}
			cancelScan()
		}

		flowSeen := map[string]bool{}
		upstreamSeen := map[string]bool{}
		entrySeen := map[string]bool{}
		tableSeen := map[string]bool{}
		targets := prioritizeImpactFiles(changed, 10)

		for _, fp := range targets {
			if budgetCtx.Err() != nil {
				break
			}
			impCtx, cancelImp := context.WithTimeout(budgetCtx, 5*time.Second)
			raw, err := provider.Impact(impCtx, repoPath, fp, 2)
			cancelImp()
			if err != nil || len(raw) == 0 {
				continue
			}
			var parsed rawTMHImpactPayload
			if json.Unmarshal(raw, &parsed) != nil {
				continue
			}

			fi := domain.CodeReviewFileImpact{File: fp}
			if len(parsed.AffectedDomains) > 0 {
				dom := strings.TrimSpace(parsed.AffectedDomains[0].Domain)
				if dom != "" && dom != "（未划分）" && dom != "未划分" {
					fi.Domain = dom
				}
			}

			fileTablesSeen := map[string]bool{}
			addTable := func(name string) {
				t := strings.TrimSpace(name)
				if t == "" {
					return
				}
				tl := strings.ToLower(t)
				if !fileTablesSeen[tl] {
					fileTablesSeen[tl] = true
					fi.Tables = append(fi.Tables, t)
				}
				tableSeen[tl] = true
			}
			for _, t := range parsed.CodeImpact.TablesUsed {
				addTable(t)
			}
			for _, t := range parsed.AffectedTables {
				addTable(t.Name)
			}

			for _, ref := range parsed.CodeImpact.ReferencedBy {
				rf := strings.TrimSpace(ref.File)
				if rf == "" || rf == fp || !isCodeSourceFile(rf) {
					continue
				}
				meaningfulVia, hadVia := filterMeaningfulViaSymbols(ref.Via)
				if hadVia && len(meaningfulVia) == 0 {
					continue
				}
				upstreamSeen[rf] = true
				fi.ReferencedBy = append(fi.ReferencedBy, domain.CodeReviewCaller{
					File:  rf,
					Level: ref.Level,
					Via:   meaningfulVia,
					Lines: ref.Lines,
				})
				if len(fi.ReferencedBy) >= 12 {
					break
				}
			}

			fileEntrySeen := map[string]bool{}
			addEntry := func(kind string, e rawTMHEntry) {
				name := formatTMHEntryName(e)
				if name == "" {
					return
				}
				ek := kind + "|" + name + "|" + e.File
				if !fileEntrySeen[ek] && len(fi.Entrypoints) < 10 {
					fileEntrySeen[ek] = true
					fi.Entrypoints = append(fi.Entrypoints, domain.CodeReviewEntrypoint{
						Kind: kind,
						Name: name,
						File: strings.TrimSpace(e.File),
						Line: e.Line,
					})
				}
				entrySeen[ek] = true
			}
			for _, e := range parsed.CodeImpact.EntrypointsInReferrers {
				k := strings.TrimSpace(e.Kind)
				if k == "" {
					k = "endpoint"
				}
				addEntry(k, e)
			}
			for _, e := range parsed.CodeImpact.JobsInReferrers {
				addEntry("job", e)
			}
			for _, e := range parsed.CodeImpact.ListenersInReferrers {
				addEntry("listener", e)
			}

			for _, fl := range parsed.AffectedFlows {
				fk := strings.ToLower(strings.TrimSpace(fl.Name) + "|" + strings.TrimSpace(fl.File))
				if fk == "|" || flowSeen[fk] {
					continue
				}
				flowSeen[fk] = true
				if len(cm.Flows) < 12 {
					cm.Flows = append(cm.Flows, domain.CodeReviewBusinessFlow{
						Name:    strings.TrimSpace(fl.Name),
						Domain:  strings.TrimSpace(fl.Domain),
						Trigger: strings.TrimSpace(fl.Trigger),
						File:    strings.TrimSpace(fl.File),
						Line:    fl.Line,
						Tables:  fl.Tables,
					})
				}
				for _, t := range fl.Tables {
					tableSeen[strings.ToLower(strings.TrimSpace(t))] = true
				}
			}

			if fi.Domain != "" || len(fi.Tables) > 0 || len(fi.ReferencedBy) > 0 || len(fi.Entrypoints) > 0 {
				cm.Files = append(cm.Files, fi)
			}
		}

		if len(cm.Flows) == 0 && budgetCtx.Err() == nil && len(targets) > 0 {
			var stems []string
			for _, fp := range targets {
				base := strings.TrimSuffix(filepath.Base(fp), filepath.Ext(fp))
				if len(base) >= 3 && base != "index" && base != "main" {
					stems = append(stems, base)
				}
				if len(stems) >= 5 {
					break
				}
			}
			if len(stems) > 0 {
				chainCtx, cancelChain := context.WithTimeout(budgetCtx, 5*time.Second)
				raw, err := provider.Chain(chainCtx, repoPath, strings.Join(stems, " "), 6)
				cancelChain()
				if err == nil && len(raw) > 0 {
					var cp rawTMHChainPayload
					if json.Unmarshal(raw, &cp) == nil {
						for _, fl := range cp.Chain.Flows {
							fk := strings.ToLower(strings.TrimSpace(fl.Name) + "|" + strings.TrimSpace(fl.File))
							if fk == "|" || flowSeen[fk] {
								continue
							}
							flowSeen[fk] = true
							cm.Flows = append(cm.Flows, domain.CodeReviewBusinessFlow{
								Name:    strings.TrimSpace(fl.Name),
								Domain:  strings.TrimSpace(fl.Domain),
								Trigger: strings.TrimSpace(fl.Trigger),
								File:    strings.TrimSpace(fl.File),
								Line:    fl.Line,
								Tables:  fl.Tables,
							})
							if len(cm.Flows) >= 12 {
								break
							}
						}
					}
				}
			}
		}

		cm.Stats.UpstreamFiles = len(upstreamSeen)
		cm.Stats.AffectedEntrypoints = len(entrySeen)
		cm.Stats.TouchedTables = len(tableSeen)
		cm.Stats.AffectedFlows = len(cm.Flows)
	}

	cm.Available = len(cm.Files) > 0 || len(cm.Flows) > 0 || len(cm.Statecharts) > 0
	return cm
}

// FormatTMHCodeMapForPrompt renders the deterministic TMH code-graph impact map
// as a bounded Markdown context block for batch reviewers and synthesis LLMs.
func FormatTMHCodeMapForPrompt(cm *domain.CodeReviewCodeMap) string {
	if cm == nil || !cm.Available {
		return ""
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("【TMH 确定性代码关系图谱与影响面（改动 %d 文件 · 上游调用方 %d · 波及入口 %d · 数据表 %d · 业务链 %d）】\n",
		cm.Stats.ChangedFiles, cm.Stats.UpstreamFiles, cm.Stats.AffectedEntrypoints, cm.Stats.TouchedTables, cm.Stats.AffectedFlows))
	for _, f := range cm.Files {
		var meta []string
		if f.Domain != "" {
			meta = append(meta, "域:"+f.Domain)
		}
		if len(f.Tables) > 0 {
			tbl := f.Tables
			if len(tbl) > 5 {
				tbl = tbl[:5]
			}
			meta = append(meta, "表:"+strings.Join(tbl, ","))
		}
		line := "- `" + f.File + "`"
		if len(meta) > 0 {
			line += " (" + strings.Join(meta, " | ") + ")"
		}
		b.WriteString(line + "\n")
		if len(f.ReferencedBy) > 0 {
			var refs []string
			for i, c := range f.ReferencedBy {
				if i >= 5 {
					break
				}
				loc := c.File
				if len(c.Lines) > 0 {
					loc = fmt.Sprintf("%s:L%d", c.File, c.Lines[0])
				}
				if len(c.Via) > 0 {
					loc += " via " + strings.Join(c.Via, ",")
				}
				refs = append(refs, loc)
			}
			b.WriteString("  上游调用方: " + strings.Join(refs, "; ") + "\n")
		}
		if len(f.Entrypoints) > 0 {
			var eps []string
			for i, e := range f.Entrypoints {
				if i >= 5 {
					break
				}
				eps = append(eps, e.Name+"("+e.File+")")
			}
			b.WriteString("  波及入口: " + strings.Join(eps, "; ") + "\n")
		}
	}
	if len(cm.Flows) > 0 {
		b.WriteString("受影响业务链:\n")
		for i, fl := range cm.Flows {
			if i >= 6 {
				break
			}
			trig := ""
			if fl.Trigger != "" {
				trig = " [" + fl.Trigger + "]"
			}
			b.WriteString(fmt.Sprintf("- %s (%s)%s %s:%d\n", fl.Name, fl.Domain, trig, fl.File, fl.Line))
		}
	}
	out := strings.TrimSpace(b.String())
	if runes := []rune(out); len(runes) > 2200 {
		out = string(runes[:2200]) + "\n…"
	}
	return out
}
