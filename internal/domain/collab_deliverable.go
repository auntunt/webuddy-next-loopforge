package domain

import (
	"path/filepath"
	"regexp"
	"strings"
)

var (
	// Matches relative filenames/paths with common deliverable extensions; boundary checked in code so
	// adjacent CJK characters like "生成result.csv" also match while URLs and identifiers are skipped.
	deliverableTokenRe = regexp.MustCompile(`(?i)([A-Za-z0-9][A-Za-z0-9_./-]*\.(?:csv|xlsx|xls|tsv|json|pdf|docx|pptx|md|txt|html|xml|yaml|yml|sql|py|go|ts|tsx|js|jsx|mjs|sh|css|png|jpg|jpeg|svg|zip))`)
	urlTokenRe         = regexp.MustCompile(`https?://[^\s` + "`" + `"'<>()（）]+`)
	createOutputVerbRe = regexp.MustCompile(`(?i)(?:新建|创建|生成|输出|导出(?:为|到|成)?|产生|写入|保存(?:为|到)?|交付|产出|新增|补(?:充|齐)?|编写|存在(?:非空)?|必须(?:有|包含|生成|产生|产出|输出|导出)|create|generate|produce|output|export(?:\s+(?:to|as))?|write|save(?:\s+(?:to|as))?|deliver|build)`)
	inputSourceVerbRe  = regexp.MustCompile(`(?i)(?:从|读取|阅读|基于|输入|样例|参考|来源|原始|已有|原|查看|核对|对比|比较|from|read|reads|reading|input|sample|reference|existing|source)`)
	sentenceBreakRe    = regexp.MustCompile(`[。；;！？!]`)
	noChangesOutputRe  = regexp.MustCompile(`(?i)(?:^|\b)(?:no changes(?:\s+were)?\s+made|nothing to commit|no files?\s+(?:were\s+)?(?:changed|modified|created|updated|written)|working tree clean)(?:\b|[.!])|未作(?:任何)?修改|没有(?:任何)?(?:修改|改动|变更)|无需修改|未生成(?:任何)?文件`)
	consultCueRe       = regexp.MustCompile(`(?i)咨询|请问|问答|答疑|如何|为什么|怎么(?:做|设计|规划|选)|方案建议|调研|解释一下|说明一下|评估一下|给出(?:简要)?建议|how (?:to|should|do i)|why (?:does|is)|explain|advice|recommend`)
	strongMutateCueRe  = regexp.MustCompile(`(?i)新建|创建|生成|修复|写入|保存为|删除|编写|补(?:充|齐)|create|generate|write|fix|delete`)
	mutateCueRe        = regexp.MustCompile(`(?i)新建|创建|生成|修改|修复|改动|实现|重构|写入|保存为|删除|编写|补充|新增|开发|patch|implement|refactor|create|generate|write|fix|delete|modify`)
)

// ExtractExpectedOutputFiles finds concrete deliverable filenames explicitly
// requested in a topic's goal/criteria (ignoring URLs, .webuddy/, input source
// references like "从 rows.json 导出", and excluded uploaded source names).
func ExtractExpectedOutputFiles(text string, excludeNames []string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	excluded := map[string]bool{"doc.md": true}
	for _, n := range excludeNames {
		n = strings.ToLower(strings.TrimSpace(filepath.Base(n)))
		if n != "" {
			excluded[n] = true
		}
	}
	seen := map[string]bool{}
	var out []string
	for _, line := range strings.Split(text, "\n") {
		matches := deliverableTokenRe.FindAllStringSubmatchIndex(line, -1)
		for _, loc := range matches {
			start, end := loc[2], loc[3]
			if start > 0 {
				prev := line[start-1]
				if (prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') || (prev >= '0' && prev <= '9') || prev == '_' || prev == '-' || prev == '.' || prev == '/' || prev == ':' || prev == '@' {
					continue
				}
			}
			if end < len(line) {
				next := line[end]
				if (next >= 'a' && next <= 'z') || (next >= 'A' && next <= 'Z') || (next >= '0' && next <= '9') || next == '_' {
					continue
				}
			}
			tok := strings.TrimSpace(line[start:end])
			tok = strings.TrimPrefix(tok, "./")
			if tok == "" || !filepath.IsLocal(tok) {
				continue
			}
			lower := strings.ToLower(tok)
			if strings.HasPrefix(lower, ".webuddy/") || strings.HasPrefix(lower, "sources/") || strings.HasPrefix(lower, ".git/") {
				continue
			}
			if excluded[strings.ToLower(filepath.Base(tok))] {
				continue
			}
			// Guard against URLs like https://example.com/a.js
			if strings.Contains(strings.ToLower(line[:start]), "://") && !strings.ContainsAny(line[strings.LastIndex(line[:start], "://"):start], " \t\r\n`\"'") {
				continue
			}
			prefix := strings.TrimRight(line[:start], "`\"'「『(（ \t")
			// Keep only the current sentence segment and strip URLs/earlier filenames
			// so names like "input.csv" do not masquerade as the verb "input".
			if brk := sentenceBreakRe.FindAllStringIndex(prefix, -1); len(brk) > 0 {
				prefix = prefix[brk[len(brk)-1][1]:]
			}
			cleanPrefix := urlTokenRe.ReplaceAllString(prefix, " ")
			cleanPrefix = deliverableTokenRe.ReplaceAllString(cleanPrefix, " ")
			lastCreate := lastVerbEnd(createOutputVerbRe, cleanPrefix)
			if lastCreate < 0 {
				continue
			}
			lastInput := lastVerbEnd(inputSourceVerbRe, cleanPrefix)
			if lastInput > lastCreate {
				continue
			}
			if len([]rune(strings.TrimSpace(cleanPrefix[lastCreate:]))) > 20 {
				continue
			}
			if !seen[lower] {
				seen[lower] = true
				out = append(out, tok)
			}
		}
	}
	return out
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func lastVerbEnd(re *regexp.Regexp, s string) int {
	locs := re.FindAllStringIndex(s, -1)
	for i := len(locs) - 1; i >= 0; i-- {
		a, b := locs[i][0], locs[i][1]
		if a < b && isASCIIWordByte(s[a]) && a > 0 && isASCIIWordByte(s[a-1]) {
			continue
		}
		if a < b && isASCIIWordByte(s[b-1]) && b < len(s) && isASCIIWordByte(s[b]) {
			continue
		}
		return b
	}
	return -1
}

// LooksLikeNoChangesOutput reports whether an agent explicitly claimed it made
// no changes to the workspace.
func LooksLikeNoChangesOutput(text string) bool {
	return noChangesOutputRe.MatchString(strings.TrimSpace(text))
}

// IsConsultationGoal reports whether a topic reads like a pure advisory/Q&A
// request that does not require workspace file edits.
func IsConsultationGoal(text string, expectedFiles []string) bool {
	if len(expectedFiles) > 0 {
		return false
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || !consultCueRe.MatchString(trimmed) {
		return false
	}
	if strings.Contains(trimmed, "咨询：") || strings.Contains(trimmed, "咨询:") || strings.HasPrefix(trimmed, "请问") {
		return !strongMutateCueRe.MatchString(trimmed)
	}
	return !mutateCueRe.MatchString(trimmed)
}

// ArtifactFormatLabel extracts a concise uppercase extension label (e.g. "CSV",
// "XLSX") from candidate artifacts or expected file list for user-facing banners.
func ArtifactFormatLabel(paths []string) string {
	for _, p := range paths {
		ext := strings.ToUpper(strings.TrimPrefix(filepath.Ext(strings.TrimSpace(p)), "."))
		switch ext {
		case "CSV", "XLSX", "XLS", "PDF", "JSON", "DOCX", "PPTX", "TSV", "MD", "HTML":
			return ext
		}
	}
	return ""
}
