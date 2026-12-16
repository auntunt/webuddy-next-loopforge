package domain

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
)

const deliverableExtPattern = `(?:csv|xlsx|xls|tsv|json|pdf|docx|pptx|md|txt|html|xml|yaml|yml|sql|py|go|ts|tsx|js|jsx|mjs|sh|css|png|jpg|jpeg|svg|zip)`

var (
	// Matches relative filenames/paths including Unicode (e.g. CJK) letters and digits.
	// When unquoted after CJK prose such as "请新建销售报表.csv", leading CJK verbs are trimmed below.
	deliverableTokenRe = regexp.MustCompile(`(?i)([\p{L}\p{N}][\p{L}\p{N}_./-]*\.` + deliverableExtPattern + `)`)
	urlTokenRe         = regexp.MustCompile(`https?://[^\s` + "`" + `"'<>()（）]+`)
	clauseBreakRe      = regexp.MustCompile(`[，,。；;！？!]`)

	cjkLeadVerbRe = regexp.MustCompile(`(?:不再|不要|请勿|无需(?:再)?|不需要|停止|取消|禁止)?(?:交付物(?:为|是)|产出物(?:为|是)|(?:输出|目标|结果)文件(?:为|是)|新建|创建|生成|输出|导出(?:为|到|成)?|产生|写入|保存(?:为|到)?|交付|产出|新增|补(?:充|齐)?|编写|改为|改成|替换为|替换成|换成|换为|变更为|变更成|改交|改用|更新为|只要|只接受|只保留|只输出|只导出|只生成|仅接受|仅交付|删除|移除|废止|废弃|去掉|弃用|代替|取代|从|读取|阅读|基于|参考|查看|核对|对比|比较|存在(?:非空)?|必须(?:有|包含|生成|产生|产出|输出|导出)|目录)(?:的|一个|一份|新的|新|目标文件|输出文件|结果文件|文件|路径)?`)

	createOutputVerbRe = regexp.MustCompile(`(?i)(?:新建|创建|生成|输出|导出(?:为|到|成)?|产生|写入|保存(?:为|到)?|交付物\s*(?:[：:=]|为|是)|产出物\s*(?:[：:=]|为|是)|(?:输出|目标|结果)文件\s*(?:[：:=]|为|是)|交付|产出|新增|补(?:充|齐)?|编写|存在(?:非空)?|必须(?:有|包含|生成|产生|产出|输出|导出)|改为|改成|替换为|替换成|换成|换为|变更为|变更成|改交|改用|更新为|只要|只接受|只保留|只输出|只导出|只生成|仅接受|仅交付|create|generate|produce|output|export(?:\s+(?:to|as))?|write|save(?:\s+(?:to|as))?|deliver|build|replace(?:\s+with)?|switch(?:\s+to)?|change(?:\s+to)?|only\s+(?:accept|deliver|keep|output|export))`)
	replaceOutputRe    = regexp.MustCompile(`(?i)(?:改为|改成|替换为|替换成|换成|换为|变更为|变更成|改交|改用|更新为|replace\s+with|switch\s+to|change\s+to)`)
	trailingReplaceRe  = regexp.MustCompile(`(?i)^[\s` + "`" + `"'」』)）]*(?:替换为|替换成|改为|改成|换成|换为|变更为|变更成)`)
	inputSourceVerbRe  = regexp.MustCompile(`(?i)(?:从|读取|阅读|基于|输入|样例|参考|来源|原始|已有|原|查看|核对|对比|比较|from|read|reads|reading|input|sample|reference|existing|source)`)
	forbidVerbRe       = regexp.MustCompile(`(?i)(?:不再(?:交付|生成|输出|导出|需要|保留|提供|产生|产出|使用|要)?|不要(?:再)?(?:交付|生成|输出|导出|保留|提供|修改)?|请勿(?:交付|生成|输出|导出|修改)?|无需(?:再)?(?:交付|生成|输出|导出|提供)?|不需要(?:再)?(?:交付|生成|输出|导出)?|停止(?:交付|生成|输出|导出)?|取消(?:交付|生成|输出|导出)?|禁止(?:交付|生成|输出|导出)?|删除|移除|废止|废弃|去掉|弃用|代替|取代|instead\s+of|rather\s+than|no\s+longer(?:\s+(?:deliver|generate|need|output|export))?|do\s+not(?:\s+(?:deliver|generate|output|export|include))?|don't(?:\s+(?:deliver|generate|output|export))?)`)

	formatWordPattern = `(csv|xlsx|excel|xls|tsv|json|pdf|docx|word|pptx|ppt|markdown|md|html|xml|yaml|yml|sql|zip)`
	onlyExtRe         = regexp.MustCompile(`(?i)(?:只|仅)(?:接受|交付|保留|输出|导出|生成|允许|要|需要)\s*[^\n，,。；;！？!]{0,12}` + formatWordPattern)
	forbidExtRe       = regexp.MustCompile(`(?i)(?:不再|不要|无需(?:再)?|不需要|停止|取消|禁止)\s*(?:交付|生成|输出|导出|保留|提供|产生|产出|使用)?\s*[^\n，,。；;！？!]{0,12}` + formatWordPattern)
	bareFormatRe      = regexp.MustCompile(`(?i)` + formatWordPattern)

	noChangesOutputRe = regexp.MustCompile(`(?i)(?:^|\b)(?:no changes(?:\s+were)?\s+made|nothing to commit|no files?\s+(?:were\s+)?(?:changed|modified|created|updated|written)|working tree clean)(?:\b|[.!])|未作(?:任何)?修改|没有(?:任何)?(?:修改|改动|变更)|无需修改|未生成(?:任何)?文件`)
	consultCueRe      = regexp.MustCompile(`(?i)咨询|请问|问答|答疑|如何|为什么|怎么(?:做|设计|规划|选)|方案建议|调研|解释一下|说明一下|评估一下|给出(?:简要)?建议|how (?:to|should|do i)|why (?:does|is)|explain|advice|recommend`)
	strongMutateCueRe = regexp.MustCompile(`(?i)新建|创建|生成|修复|写入|保存为|删除|编写|补(?:充|齐)|create|generate|write|fix|delete`)
	mutateCueRe       = regexp.MustCompile(`(?i)新建|创建|生成|修改|修复|改动|实现|重构|写入|保存为|删除|编写|补充|新增|开发|patch|implement|refactor|create|generate|write|fix|delete|modify`)
)

// DeliverableDirective captures structured target-file changes expressed in a
// topic document, title, or follow-up revision instruction.
type DeliverableDirective struct {
	Replace        bool     `json:"replace,omitempty"`
	ExpectedFiles  []string `json:"expectedFiles,omitempty"`
	ForbiddenFiles []string `json:"forbiddenFiles,omitempty"`
	ForbiddenExts  []string `json:"forbiddenExts,omitempty"`
	OnlyExts       []string `json:"onlyExts,omitempty"`
	Conflict       string   `json:"conflict,omitempty"`
}

// HasConstraints reports whether the directive expresses any deliverable rule.
func (d DeliverableDirective) HasConstraints() bool {
	return d.Replace || len(d.ExpectedFiles) > 0 || len(d.ForbiddenFiles) > 0 || len(d.ForbiddenExts) > 0 || len(d.OnlyExts) > 0
}

// NormalizeDeliverablePath converts a relative deliverable path into clean POSIX
// form, preserving Unicode characters and rejecting absolute or escaping paths.
func NormalizeDeliverablePath(p string) string {
	s := strings.TrimSpace(p)
	s = strings.ReplaceAll(s, "\\", "/")
	for strings.HasPrefix(s, "./") {
		s = strings.TrimPrefix(s, "./")
	}
	if s == "" || strings.HasPrefix(s, "/") {
		return ""
	}
	s = path.Clean(s)
	if s == "." || s == "/" || s == ".." || strings.HasPrefix(s, "../") {
		return ""
	}
	return s
}

// MatchDeliverableFile checks whether actual satisfies expected using shared
// companion/server semantics: when expected includes a directory ("/"), the
// normalized relative path must match strictly; otherwise basename matching is allowed.
func MatchDeliverableFile(expected, actual string) bool {
	exp := NormalizeDeliverablePath(expected)
	act := NormalizeDeliverablePath(actual)
	if exp == "" || act == "" {
		return false
	}
	if strings.Contains(exp, "/") {
		return strings.EqualFold(exp, act)
	}
	return strings.EqualFold(exp, act) || strings.EqualFold(exp, path.Base(act))
}

// FindMatchingDeliverablePath returns the first path in actuals matching expected.
func FindMatchingDeliverablePath(expected string, actuals []string) (string, bool) {
	for _, act := range actuals {
		if MatchDeliverableFile(expected, act) {
			return act, true
		}
	}
	return "", false
}

// FindMissingDeliverableFiles returns expected paths that have no match in actuals.
func FindMissingDeliverableFiles(expected, actuals []string) []string {
	var missing []string
	seen := map[string]bool{}
	for _, ef := range expected {
		norm := NormalizeDeliverablePath(ef)
		if norm == "" {
			continue
		}
		key := strings.ToLower(norm)
		if seen[key] {
			continue
		}
		seen[key] = true
		if _, ok := FindMatchingDeliverablePath(norm, actuals); !ok {
			missing = append(missing, norm)
		}
	}
	return missing
}

// EqualDeliverableSets compares two expected-file slices independent of order,
// duplicates, "./" prefixes, slash style, and ASCII case.
func EqualDeliverableSets(a, b []string) bool {
	na := normalizeUniquePaths(a)
	nb := normalizeUniquePaths(b)
	return slices.Equal(na, nb)
}

func normalizeUniquePaths(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, p := range in {
		norm := NormalizeDeliverablePath(p)
		if norm == "" {
			continue
		}
		key := strings.ToLower(norm)
		if !seen[key] {
			seen[key] = true
			out = append(out, key)
		}
	}
	slices.Sort(out)
	return out
}

func canonicalFormatExts(raw string) []string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "excel":
		return []string{"xlsx", "xls"}
	case "markdown":
		return []string{"md"}
	case "word":
		return []string{"docx"}
	case "ppt":
		return []string{"pptx"}
	case "yml":
		return []string{"yaml"}
	case "":
		return nil
	default:
		return []string{strings.ToLower(strings.TrimSpace(raw))}
	}
}

func appendUniqueLower(dst []string, vals ...string) []string {
	for _, v := range vals {
		v = strings.ToLower(strings.TrimSpace(v))
		if v != "" && !slices.Contains(dst, v) {
			dst = append(dst, v)
		}
	}
	return dst
}

func appendUniquePath(dst []string, p string) []string {
	norm := NormalizeDeliverablePath(p)
	if norm == "" {
		return dst
	}
	for _, existing := range dst {
		if strings.EqualFold(NormalizeDeliverablePath(existing), norm) {
			return dst
		}
	}
	return append(dst, norm)
}

func fileExtLower(p string) string {
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(strings.TrimSpace(p)), "."))
	if ext == "yml" {
		return "yaml"
	}
	return ext
}

// ExtractExplicitFormatIntents returns sorted canonical format names explicitly
// mentioned in text (used for title-only checks when no filename is present).
func ExtractExplicitFormatIntents(text string) []string {
	cleaned := urlTokenRe.ReplaceAllString(text, " ")
	locs := bareFormatRe.FindAllStringSubmatchIndex(cleaned, -1)
	var out []string
	for _, loc := range locs {
		a, b := loc[2], loc[3]
		if a > 0 && isASCIIWordByte(cleaned[a-1]) {
			continue
		}
		if b < len(cleaned) && isASCIIWordByte(cleaned[b]) {
			continue
		}
		word := cleaned[a:b]
		for _, ext := range canonicalFormatExts(word) {
			if ext == "xls" {
				ext = "xlsx"
			}
			out = appendUniqueLower(out, ext)
		}
	}
	slices.Sort(out)
	return out
}

func hasNonASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return true
		}
	}
	return false
}

func isStrictQuote(line string, start, end int) bool {
	if start <= 0 || end >= len(line) {
		return false
	}
	prev := line[start-1]
	next := line[end]
	if (prev == '`' && next == '`') || (prev == '"' && next == '"') || (prev == '\'' && next == '\'') {
		return true
	}
	before := line[:start]
	after := line[end:]
	return (strings.HasSuffix(before, "「") && strings.HasPrefix(after, "」")) ||
		(strings.HasSuffix(before, "『") && strings.HasPrefix(after, "』"))
}

// ParseDeliverableDirective parses explicit deliverable additions, replacements,
// forbidden files/formats, and exclusive format constraints from text.
func ParseDeliverableDirective(text string, excludeNames []string) DeliverableDirective {
	var d DeliverableDirective
	if strings.TrimSpace(text) == "" {
		return d
	}
	excluded := map[string]bool{"doc.md": true}
	for _, n := range excludeNames {
		norm := NormalizeDeliverablePath(n)
		if norm == "" {
			norm = strings.TrimSpace(n)
		}
		base := strings.ToLower(path.Base(strings.ReplaceAll(norm, "\\", "/")))
		if base != "" && base != "." {
			excluded[base] = true
		}
	}
	for _, line := range strings.Split(text, "\n") {
		clauses := clauseBreakRe.Split(line, -1)
		for _, clause := range clauses {
			if strings.TrimSpace(clause) == "" {
				continue
			}
			matches := deliverableTokenRe.FindAllStringSubmatchIndex(clause, -1)
			for _, loc := range matches {
				start, end := loc[2], loc[3]
				if start > 0 {
					prev := clause[start-1]
					if isASCIIWordByte(prev) || prev == '-' || prev == '.' || prev == '/' || prev == ':' || prev == '@' {
						continue
					}
				}
				if end < len(clause) && isASCIIWordByte(clause[end]) {
					continue
				}
				// Guard against URLs like https://example.com/a.js
				if idx := strings.LastIndex(strings.ToLower(clause[:start]), "://"); idx >= 0 {
					if !strings.ContainsAny(clause[idx:start], " \t\r\n`\"'") {
						continue
					}
				}
				tok := clause[start:end]
				quoted := isStrictQuote(clause, start, end)
				// When CJK text touches the filename without spaces/backticks (e.g. "请新建销售报表.csv"),
				// peel off the leading CJK verb prefix while leaving a non-empty stem before ".ext".
				if !quoted && hasNonASCII(tok) {
					dot := strings.LastIndexByte(tok, '.')
					if dot > 0 {
						stem := tok[:dot]
						if vlocs := cjkLeadVerbRe.FindAllStringIndex(stem, -1); len(vlocs) > 0 {
							cut := vlocs[len(vlocs)-1][1]
							if cut > 0 && cut < len(stem) {
								rest := strings.TrimLeft(stem[cut:], "/ ")
								advance := len(stem) - len(rest)
								if rest != "" {
									start += advance
									tok = clause[start:end]
								}
							}
						}
					}
				}
				norm := NormalizeDeliverablePath(tok)
				if norm == "" {
					continue
				}
				lower := strings.ToLower(norm)
				if strings.HasPrefix(lower, ".webuddy/") || strings.HasPrefix(lower, "sources/") || strings.HasPrefix(lower, ".git/") {
					continue
				}
				base := strings.ToLower(path.Base(norm))
				if excluded[base] {
					continue
				}
				// Check trailing "替换为/改为" (e.g. "把 billing.csv 替换为 billing.json").
				if trailingReplaceRe.MatchString(clause[end:]) {
					d.ForbiddenFiles = appendUniquePath(d.ForbiddenFiles, norm)
					continue
				}
				prefix := strings.TrimRight(clause[:start], "`\"'「『(（ \t")
				cleanPrefix := urlTokenRe.ReplaceAllString(prefix, " ")
				cleanPrefix = deliverableTokenRe.ReplaceAllString(cleanPrefix, " ")

				lastForbid := lastVerbEnd(forbidVerbRe, cleanPrefix)
				lastInput := lastVerbEnd(inputSourceVerbRe, cleanPrefix)
				lastCreate := lastVerbEnd(createOutputVerbRe, cleanPrefix)
				lastReplace := lastVerbEnd(replaceOutputRe, cleanPrefix)

				if lastForbid >= 0 && lastForbid >= lastCreate && lastForbid >= lastInput && len([]rune(strings.TrimSpace(cleanPrefix[lastForbid:]))) <= 16 {
					d.ForbiddenFiles = appendUniquePath(d.ForbiddenFiles, norm)
					continue
				}
				if lastCreate < 0 || lastInput > lastCreate {
					continue
				}
				if len([]rune(strings.TrimSpace(cleanPrefix[lastCreate:]))) > 20 {
					continue
				}
				isReplace := lastReplace >= 0 && (lastReplace >= lastCreate || len([]rune(strings.TrimSpace(cleanPrefix[lastReplace:lastCreate]))) <= 6)
				if isReplace {
					if !d.Replace {
						d.Replace = true
						d.ExpectedFiles = nil
					}
					d.ExpectedFiles = appendUniquePath(d.ExpectedFiles, norm)
				} else {
					d.ExpectedFiles = appendUniquePath(d.ExpectedFiles, norm)
				}
			}

			// Extract format-level directives after removing concrete filenames/URLs.
			cleanClause := urlTokenRe.ReplaceAllString(clause, " ")
			cleanClause = deliverableTokenRe.ReplaceAllString(cleanClause, " ")
			for _, m := range onlyExtRe.FindAllStringSubmatchIndex(cleanClause, -1) {
				a, b := m[2], m[3]
				if (a > 0 && isASCIIWordByte(cleanClause[a-1])) || (b < len(cleanClause) && isASCIIWordByte(cleanClause[b])) {
					continue
				}
				d.OnlyExts = appendUniqueLower(d.OnlyExts, canonicalFormatExts(cleanClause[a:b])...)
			}
			for _, m := range forbidExtRe.FindAllStringSubmatchIndex(cleanClause, -1) {
				a, b := m[2], m[3]
				if (a > 0 && isASCIIWordByte(cleanClause[a-1])) || (b < len(cleanClause) && isASCIIWordByte(cleanClause[b])) {
					continue
				}
				d.ForbiddenExts = appendUniqueLower(d.ForbiddenExts, canonicalFormatExts(cleanClause[a:b])...)
			}
		}
	}

	// Detect direct contradictions expressed within the same directive.
	for _, ef := range d.ExpectedFiles {
		ext := fileExtLower(ef)
		if _, blocked := FindMatchingDeliverablePath(ef, d.ForbiddenFiles); blocked {
			d.Conflict = fmt.Sprintf("同一要求同时指定交付与禁止交付 %s，请确认最终交付物", ef)
			break
		}
		if ext != "" && slices.Contains(d.ForbiddenExts, ext) {
			d.Conflict = fmt.Sprintf("同一要求同时要求交付 %s 且禁止 %s 格式，请确认最终交付物", ef, strings.ToUpper(ext))
			break
		}
		if ext != "" && len(d.OnlyExts) > 0 && !slices.Contains(d.OnlyExts, ext) {
			d.Conflict = fmt.Sprintf("同一要求同时要求交付 %s 且仅接受 %s 格式，请确认最终交付物", ef, strings.ToUpper(strings.Join(d.OnlyExts, "/")))
			break
		}
	}
	return d
}

// ApplyDeliverableDirective applies d on top of base expected output files,
// separating explicit replacement, addition, and exclusion without concatenating
// mutually exclusive historical targets.
func ApplyDeliverableDirective(base []string, d DeliverableDirective) []string {
	if !d.HasConstraints() {
		return slices.Clone(base)
	}
	var out []string
	if d.Replace && len(d.ExpectedFiles) > 0 {
		out = slices.Clone(d.ExpectedFiles)
	} else {
		for _, bf := range base {
			if isExcludedByDirective(bf, d) {
				continue
			}
			out = appendUniquePath(out, bf)
		}
		for _, ef := range d.ExpectedFiles {
			out = appendUniquePath(out, ef)
		}
	}
	if len(d.ForbiddenFiles) > 0 || len(d.ForbiddenExts) > 0 || len(d.OnlyExts) > 0 {
		filtered := make([]string, 0, len(out))
		for _, p := range out {
			if isExcludedByDirective(p, d) {
				continue
			}
			filtered = append(filtered, p)
		}
		out = filtered
	}
	return out
}

func isExcludedByDirective(p string, d DeliverableDirective) bool {
	if _, hit := FindMatchingDeliverablePath(p, d.ForbiddenFiles); hit {
		return true
	}
	ext := fileExtLower(p)
	if ext != "" && slices.Contains(d.ForbiddenExts, ext) {
		return true
	}
	if ext != "" && len(d.OnlyExts) > 0 && !slices.Contains(d.OnlyExts, ext) {
		return true
	}
	return false
}

// VerifyCmdReferencesObsoleteTarget reports whether verifyCmd still targets a
// removed or forbidden deliverable without mentioning any active replacement.
func VerifyCmdReferencesObsoleteTarget(verifyCmd string, prevExpected, nextExpected []string, d DeliverableDirective) bool {
	vc := strings.ToLower(strings.TrimSpace(verifyCmd))
	if vc == "" {
		return false
	}
	for _, nf := range nextExpected {
		norm := strings.ToLower(NormalizeDeliverablePath(nf))
		if norm == "" {
			continue
		}
		if strings.Contains(vc, norm) || strings.Contains(vc, path.Base(norm)) {
			return false
		}
	}
	var obsolete []string
	for _, pf := range prevExpected {
		if _, kept := FindMatchingDeliverablePath(pf, nextExpected); !kept {
			obsolete = appendUniquePath(obsolete, pf)
		}
	}
	for _, ff := range d.ForbiddenFiles {
		obsolete = appendUniquePath(obsolete, ff)
	}
	for _, rf := range obsolete {
		norm := strings.ToLower(NormalizeDeliverablePath(rf))
		base := path.Base(norm)
		if (len(norm) >= 3 && strings.Contains(vc, norm)) || (len(base) >= 3 && strings.Contains(base, ".") && strings.Contains(vc, base)) {
			return true
		}
	}
	return false
}

// ExtractExpectedOutputFiles finds concrete deliverable filenames explicitly
// requested in a topic's goal/criteria (ignoring URLs, .webuddy/, input source
// references like "从 rows.json 导出", forbidden files, and excluded uploads).
func ExtractExpectedOutputFiles(text string, excludeNames []string) []string {
	d := ParseDeliverableDirective(text, excludeNames)
	return ApplyDeliverableDirective(nil, d)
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
		ext := strings.ToUpper(strings.TrimPrefix(path.Ext(strings.TrimSpace(p)), "."))
		switch ext {
		case "CSV", "XLSX", "XLS", "PDF", "JSON", "DOCX", "PPTX", "TSV", "MD", "HTML":
			return ext
		}
	}
	return ""
}
