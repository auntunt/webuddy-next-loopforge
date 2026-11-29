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
