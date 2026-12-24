package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
)

const (
	deliverableExtPattern = `(?:csv|xlsx|xls|tsv|json|pdf|docx|pptx|md|txt|html|xml|yaml|yml|sql|py|go|ts|tsx|js|jsx|mjs|sh|css|png|jpg|jpeg|svg|zip)`
	cjkLeadVerbCore       = `(?:不再(?:交付|生成|输出|导出|需要|保留|提供|产生|产出|使用)?|不要(?:再)?(?:交付|生成|输出|导出|保留|提供|修改)?|请勿(?:交付|生成|输出|导出|修改)?|无需(?:再)?(?:交付|生成|输出|导出|提供)?|不需要(?:再)?(?:交付|生成|输出|导出)?|停止(?:交付|生成|输出|导出)?|取消(?:交付|生成|输出|导出)?|禁止(?:交付|生成|输出|导出)?|交付物(?:为|是)|产出物(?:为|是)|(?:输出|目标|结果)文件(?:为|是)|重命名(?:为|成)|改名(?:为|成)|更名(?:为|成)|命名(?:为|成)|新建|创建|生成|输出|导出(?:为|到|成)?|产生|写入|保存(?:为|到)?|交付|产出|新增|补(?:充|齐)?|编写|改为|改成|改回|替换为|替换成|换成|换为|换回|恢复(?:为|成)?|变更为|变更成|改交|改用|更新为|只要|只接受|只接收|只收|只保留|只输出|只导出|只生成|仅接受|仅接收|仅收|仅交付|明确保留|继续保留|保留|维持|删除|移除|废止|废弃|去掉|弃用|代替|取代|从|读取|阅读|基于|参考|查看|核对|对比|比较|存在(?:非空)?|必须(?:有|包含|生成|产生|产出|输出|导出)|目录)(?:的|一个|一份|新的|目标文件|输出文件|结果文件|文件|路径)?`
)

var (
	// Matches relative filenames/paths including Unicode (e.g. CJK) letters and digits.
	// When unquoted after CJK prose such as "请新建销售报表.csv", leading CJK verbs are trimmed below.
	deliverableTokenRe  = regexp.MustCompile(`(?i)([\p{L}\p{N}][\p{L}\p{N}_./-]*\.` + deliverableExtPattern + `)`)
	inlineExtBoundaryRe = regexp.MustCompile(`(?i)\.` + deliverableExtPattern)
	quotedDeliverableRe = regexp.MustCompile(`(?i)^[\p{L}\p{N}][\p{L}\p{N}_./ -]*\.` + deliverableExtPattern + `$`)
	urlTokenRe          = regexp.MustCompile(`https?://[^\s` + "`" + `"'<>()（）]+`)

	// Anchored at the start of an unquoted CJK token so verbs embedded after digits or a path
	// segment (e.g. "2026年新增客户.csv") are never stripped.
	cjkAnchoredLeadVerbRe = regexp.MustCompile(`^(?:请先|请|需|需要|要求|务必|同时|并且|并|还|再|另|另外|先|后|只|仅|现|目前|原本|原计划|计划|最后|最终|应|应该|可以|直接|顺便|帮忙|帮我|把|将){0,4}` + cjkLeadVerbCore)
	cjkLeadObjMarkerRe    = regexp.MustCompile(`^(?:请先|请|先|只|仅|同时|再|务必|并)*(?:把|将)`)
	cjkLeadConjRe         = regexp.MustCompile(`^(?:以及|还有|并且|或者|和|与|及|并|或)`)
	trailingVerbModRe     = regexp.MustCompile(`(?:的|一个|一份|新的|目标文件|输出文件|结果文件|文件|路径|报表|文档)+$`)
	listBulletPrefixRe    = regexp.MustCompile(`^(?:[-*•]\s+|\d+[.)、]\s*)`)
	bareBulletPrefixRe    = regexp.MustCompile(`^(?:[-*•]|\d+[.)、])(?:\s+|$)`)
	bareListPrefixRe      = regexp.MustCompile(`(?i)^[\s、/]*(?:(?:和|与|及|以及|还有|并|以及|或|或者|and|&|以及)[\s、/]*)*$`)
	trailingRefSuffixRe   = regexp.MustCompile(`(?i)^[\s` + "`" + `"'」』》”’)）]*(?:仅供参考|仅参考|不用管|不用改|不要改|无需修改|无需改动|保持原样|是旧|是原|是输入|是样例|已废弃|已作废|作废|for\s+reference)`)

	createOutputVerbRe = regexp.MustCompile(`(?i)(?:新建|创建|生成|输出|导出(?:为|到|成)?|产生|写入|保存(?:为|到)?|交付物\s*(?:[：:=]|为|是)|产出物\s*(?:[：:=]|为|是)|(?:输出|目标|结果)文件\s*(?:[：:=]|为|是)|交付|产出|新增|补(?:充|齐)?|编写|存在(?:非空)?|必须(?:有|包含|生成|产生|产出|输出|导出)|改为|改成|改回|替换为|替换成|换成|换为|换回|恢复(?:为|成)?|变更为|变更成|改交|改用|更新为|重命名(?:为|成)|改名(?:为|成)|更名(?:为|成)|只要|只接受|只接收|只收|只保留|只输出|只导出|只生成|仅接受|仅接收|仅收|仅交付|create|generate|produce|output|export(?:\s+(?:to|as))?|write|save(?:\s+(?:to|as))?|deliver|build|replace(?:\s+with)?|rename|switch(?:\s+to)?|change(?:\s+to)?|only\s+(?:accept|deliver|keep|output|export))`)
	replaceOutputRe    = regexp.MustCompile(`(?i)(?:改为|改成|改回|替换为|替换成|换成|换为|换回|恢复(?:为|成)?|变更为|变更成|改交|改用|更新为|重命名(?:为|成)|改名(?:为|成)|更名(?:为|成)|replace\s+with|rename|switch\s+to|change\s+to)`)
	onlyRetainRe       = regexp.MustCompile(`(?:只|仅)保留`)
	retainVerbRe       = regexp.MustCompile(`(?i)(?:明确|继续|仍然|仍|依然|同时|需要|请|务必)?(?:保留|维持|留存|keep|retain)`)
	trailingRetainRe   = regexp.MustCompile(`(?i)^[\s` + "`" + `"'」』》”’)）]*(?:保持不变|不变更|不变|保留|继续保留)`)
	trailingReplaceRe  = regexp.MustCompile(`(?i)^[\s` + "`" + `"'」』》”’)）]*(?:替换为|替换成|重命名(?:为|成)|改名(?:为|成)|更名(?:为|成)|改为|改成|换成|换为|变更为|变更成)`)
	trailingWithRe     = regexp.MustCompile(`(?i)^[\s` + "`" + `"'」』》”’)）]*with\b`)
	trailingToRe       = regexp.MustCompile(`(?i)^[\s` + "`" + `"'」』》”’)）]*to\b`)
	enReplacePrefixRe  = regexp.MustCompile(`(?i)\breplace\b`)
	enRenamePrefixRe   = regexp.MustCompile(`(?i)\brename\b`)
	inputSourceVerbRe  = regexp.MustCompile(`(?i)(?:从|读取|阅读|基于|输入|样例|参考|来源|原始|已有|原|查看|核对|对比|比较|from|read|reads|reading|input|sample|reference|existing|source)`)
	forbidVerbRe       = regexp.MustCompile(`(?i)(?:不再(?:交付|生成|输出|导出|需要|保留|提供|产生|产出|使用|要)?|不要(?:再)?(?:交付|生成|输出|导出|保留|提供|修改)?|请勿(?:交付|生成|输出|导出|修改)?|无需(?:再)?(?:交付|生成|输出|导出|提供)?|不需要(?:再)?(?:交付|生成|输出|导出)?|停止(?:交付|生成|输出|导出)?|取消(?:交付|生成|输出|导出)?|禁止(?:交付|生成|输出|导出)?|删除|移除|废止|废弃|去掉|弃用|代替|取代|instead\s+of|rather\s+than|no\s+longer(?:\s+(?:deliver|generate|need|output|export))?|do\s+not(?:\s+(?:deliver|generate|output|export|include))?|don't(?:\s+(?:deliver|generate|output|export))?)`)

	formatWordPattern = `(csv|xlsx|excel|xls|tsv|json|pdf|docx|word|pptx|ppt|markdown|md|html|xml|yaml|yml|sql|zip)`
	onlyExtRe         = regexp.MustCompile(`(?i)(?:只|仅)(?:接受|接收|收|交付|保留|输出|导出|生成|允许|要|需要)\s*[^\n，,。；;！？!]{0,12}` + formatWordPattern)
	forbidExtRe       = regexp.MustCompile(`(?i)(?:不再|不要|无需(?:再)?|不需要|停止|取消|禁止)\s*(?:交付|生成|输出|导出|保留|提供|产生|产出|使用)?\s*[^\n，,。；;！？!]{0,12}` + formatWordPattern)
	bareFormatRe      = regexp.MustCompile(`(?i)` + formatWordPattern)

	noChangesOutputRe     = regexp.MustCompile(`(?i)(?:^|\b)(?:no changes(?:\s+were)?\s+made|nothing to commit|no files?\s+(?:were\s+)?(?:changed|modified|created|updated|written)|working tree (?:is )?clean)(?:\b|[.!])|未作(?:任何)?修改|没有(?:任何)?(?:修改|改动|变更)|无需修改|未生成(?:任何)?文件`)
	consultCueRe          = regexp.MustCompile(`(?i)咨询|请问|问答|答疑|如何|为什么|怎么(?:做|设计|规划|选)|方案建议|调研|解释一下|说明一下|评估一下|给出(?:简要)?建议|how (?:to|should|do i)|why (?:does|is)|explain|advice|recommend`)
	strongMutateCueRe     = regexp.MustCompile(`(?i)新建|创建|生成|修复|写入|保存为|删除|编写|补(?:充|齐)|create|generate|write|fix|delete`)
	mutateCueRe           = regexp.MustCompile(`(?i)新建|创建|生成|修改|修复|改动|实现|重构|写入|保存为|删除|编写|补充|新增|开发|patch|implement|refactor|create|generate|write|fix|delete|modify`)
	negatedMutateClauseRe = regexp.MustCompile(`(?i)(?:不要(?:再)?|请勿|切勿|严禁|禁止|不得|不能|无需(?:再)?|不需要(?:再)?|勿|不(?:做|进行)?|do\s+not|don't|never|without)\s*(?:任何)?(?:(?:修改|改动|更改|变更|编辑|新建|创建|生成|修复|实现|重构|写入|保存|删除|编写|补充|新增|开发|运行(?:服务)?|启动(?:服务)?|提交|推送|部署|modify(?:ing)?|edit(?:ing)?|chang(?:e|ing)|creat(?:e|ing)|generat(?:e|ing)|writ(?:e|ing)|fix(?:ing)?|delet(?:e|ing)|implement(?:ing)?|refactor(?:ing)?|patch(?:ing)?|run(?:ning)?|start(?:ing)?|commit(?:ting)?|push(?:ing)?)(?:\s*(?:任何)?(?:文件|代码|仓库|目录|内容|数据|配置|服务|any\s+files?|files?|code))?\s*(?:[、/]|以及|和|或|或者|or|and)?\s*)+`)
	readOnlyExplicitRe    = regexp.MustCompile(`(?i)只读|read[- ]?only|readonly|只看不改|仅检查不修改`)
	noFileMutationCueRe   = regexp.MustCompile(`(?i)(?:不要(?:再)?|请勿|切勿|严禁|禁止|不得|无需(?:再)?|不需要(?:再)?|勿|不)\s*(?:任何)?(?:修改|改动|更改|写入|新建|创建|生成|编辑|变更)\s*(?:任何)?(?:文件|代码|仓库|目录|内容)|无需(?:产出|生成|输出)文件|do\s+not\s+(?:modify|edit|change|write)|don't\s+(?:modify|edit|change|write)|no\s+file\s+changes?|without\s+(?:modifying|editing|changing)`)
	readOnlyReportCueRe   = regexp.MustCompile(`(?i)报告|列出|清单|摘要|总结|汇总|检查|核验|验证|巡检|排查|查看|确认|盘点|统计|分析|说明|输出|返回结果|report|list|summar(?:y|ize)|inspect|check|verify|audit|overview`)
	textAnswerTrimRe      = regexp.MustCompile(`[\s\p{P}\p{S}]+`)
)

// DeliverableContract captures the effective deliverable rules for a single
// topic round (shared by server, companion, and delivery validation).
type DeliverableContract struct {
	ExpectedFiles  []string `json:"expectedFiles,omitempty"`
	OnlyExts       []string `json:"onlyExts,omitempty"`
	ForbiddenFiles []string `json:"forbiddenFiles,omitempty"`
	ForbiddenExts  []string `json:"forbiddenExts,omitempty"`
	Source         string   `json:"source,omitempty"`
	ContextVersion int      `json:"contextVersion,omitempty"`
}

// DeliverableFile describes one observed file change in a delivery round.
type DeliverableFile struct {
	Path   string `json:"path"`
	Change string `json:"change,omitempty"`
}

// HasConstraints reports whether the contract imposes any file or format rule.
func (c DeliverableContract) HasConstraints() bool {
	return len(c.ExpectedFiles) > 0 || len(c.OnlyExts) > 0 || len(c.ForbiddenFiles) > 0 || len(c.ForbiddenExts) > 0
}

// RequiresArtifactFiles reports whether the contract requires concrete file outputs.
func (c DeliverableContract) RequiresArtifactFiles() bool {
	return len(c.ExpectedFiles) > 0 || len(c.OnlyExts) > 0
}

// Normalize returns a canonical copy of c with deduplicated paths and lowercase extensions.
func (c DeliverableContract) Normalize() DeliverableContract {
	return DeliverableContract{
		ExpectedFiles:  dedupeKeepCasePaths(c.ExpectedFiles),
		OnlyExts:       normalizeUniqueExts(c.OnlyExts),
		ForbiddenFiles: dedupeKeepCasePaths(c.ForbiddenFiles),
		ForbiddenExts:  normalizeUniqueExts(c.ForbiddenExts),
		Source:         strings.TrimSpace(c.Source),
		ContextVersion: c.ContextVersion,
	}
}

// ContractKey returns a stable digest of the contract's semantic rules
// (independent of order, ASCII case, "./" prefixes, Source, and ContextVersion).
func (c DeliverableContract) ContractKey() string {
	canon := fmt.Sprintf("e=%s|o=%s|ff=%s|fe=%s",
		strings.Join(normalizeUniquePaths(c.ExpectedFiles), "\x1f"),
		strings.Join(normalizeUniqueExts(c.OnlyExts), "\x1f"),
		strings.Join(normalizeUniquePaths(c.ForbiddenFiles), "\x1f"),
		strings.Join(normalizeUniqueExts(c.ForbiddenExts), "\x1f"),
	)
	sum := sha256.Sum256([]byte(canon))
	return hex.EncodeToString(sum[:16])
}

// EqualDeliverableContracts compares two deliverable contracts semantically.
func EqualDeliverableContracts(a, b DeliverableContract) bool {
	return a.ContractKey() == b.ContractKey()
}

// DeliverableDirective captures structured target-file changes expressed in a
// topic document, title, or follow-up revision instruction.
type DeliverableDirective struct {
	Replace        bool     `json:"replace,omitempty"`
	ReplaceAll     bool     `json:"replaceAll,omitempty"`
	ExpectedFiles  []string `json:"expectedFiles,omitempty"`
	ReplacedFiles  []string `json:"replacedFiles,omitempty"`
	RetainedFiles  []string `json:"retainedFiles,omitempty"`
	ForbiddenFiles []string `json:"forbiddenFiles,omitempty"`
	ForbiddenExts  []string `json:"forbiddenExts,omitempty"`
	OnlyExts       []string `json:"onlyExts,omitempty"`
	Conflict       string   `json:"conflict,omitempty"`
}

// HasConstraints reports whether the directive expresses any deliverable rule.
func (d DeliverableDirective) HasConstraints() bool {
	return d.Replace || d.ReplaceAll || len(d.ExpectedFiles) > 0 || len(d.ReplacedFiles) > 0 || len(d.RetainedFiles) > 0 || len(d.ForbiddenFiles) > 0 || len(d.ForbiddenExts) > 0 || len(d.OnlyExts) > 0
}

// NormalizeDeliverablePath converts a relative deliverable path into clean POSIX
// form, preserving Unicode characters and spaces while rejecting absolute or escaping paths.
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

func dedupeKeepCasePaths(in []string) []string {
	var out []string
	for _, p := range in {
		out = appendUniquePath(out, p)
	}
	return out
}

func normalizeUniqueExts(in []string) []string {
	var out []string
	for _, raw := range in {
		for _, ext := range canonicalFormatExts(strings.TrimPrefix(raw, ".")) {
			out = appendUniqueLower(out, ext)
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

type quotePair struct {
	open  string
	close string
}

var quotePairs = []quotePair{
	{"`", "`"},
	{`"`, `"`},
	{"'", "'"},
	{"「", "」"},
	{"『", "』"},
	{"《", "》"},
	{"“", "”"},
	{"‘", "’"},
}

type textSpan struct {
	outerStart    int
	outerEnd      int
	innerStart    int
	innerEnd      int
	tok           string
	quoted        bool
	afterFilename bool
}

func findQuoteClose(s string, pos int) (quotePair, int, int, bool) {
	rest := s[pos:]
	for _, qp := range quotePairs {
		if !strings.HasPrefix(rest, qp.open) {
			continue
		}
		// Avoid treating ASCII apostrophes inside contractions (e.g. don't) as opening quotes.
		if qp.open == "'" && pos > 0 && isASCIIWordByte(s[pos-1]) {
			continue
		}
		innerStart := pos + len(qp.open)
		rel := strings.Index(s[innerStart:], qp.close)
		if rel < 0 {
			continue
		}
		innerEnd := innerStart + rel
		outerEnd := innerEnd + len(qp.close)
		return qp, innerStart, outerEnd, true
	}
	return quotePair{}, 0, 0, false
}

func splitOutsideQuotes(s string, isBreak func(r rune) bool) []string {
	var parts []string
	segStart := 0
	for i := 0; i < len(s); {
		if qp, _, outerEnd, ok := findQuoteClose(s, i); ok {
			inner := s[i+len(qp.open) : outerEnd-len(qp.close)]
			if looksLikeQuotedFilename(inner) {
				i = outerEnd
				continue
			}
		}
		var r rune
		var size int
		for _, rr := range s[i:] {
			r = rr
			size = len(string(rr))
			break
		}
		if isBreak(r) {
			parts = append(parts, s[segStart:i])
			i += size
			segStart = i
			continue
		}
		i += size
	}
	parts = append(parts, s[segStart:])
	return parts
}

func looksLikeQuotedFilename(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len([]rune(trimmed)) > 80 || strings.Contains(trimmed, "://") || strings.Contains(trimmed, "  ") {
		return false
	}
	if strings.Count(trimmed, " ") > 3 {
		return false
	}
	if strings.ContainsAny(trimmed, "\t\r\n:*?<>|，。；！？;=") {
		return false
	}
	if !quotedDeliverableRe.MatchString(trimmed) {
		return false
	}
	dot := strings.LastIndexByte(trimmed, '.')
	if dot <= 0 {
		return false
	}
	// Reject quoted multi-token sentences such as "从 rows.json 导出到 result.csv".
	if deliverableTokenRe.MatchString(trimmed[:dot]) {
		return false
	}
	return true
}

func scanClauseTokens(clause string) ([]textSpan, []textSpan) {
	var quotedSpans []textSpan
	var tokens []textSpan
	for i := 0; i < len(clause); {
		qp, innerStart, outerEnd, ok := findQuoteClose(clause, i)
		if ok {
			innerEnd := outerEnd - len(qp.close)
			rawInner := clause[innerStart:innerEnd]
			if looksLikeQuotedFilename(rawInner) {
				sp := textSpan{
					outerStart: i,
					outerEnd:   outerEnd,
					innerStart: innerStart,
					innerEnd:   innerEnd,
					tok:        strings.TrimSpace(rawInner),
					quoted:     true,
				}
				quotedSpans = append(quotedSpans, sp)
				tokens = append(tokens, sp)
				i = outerEnd
				continue
			}
		}
		i++
	}
	for _, loc := range deliverableTokenRe.FindAllStringSubmatchIndex(clause, -1) {
		start, end := loc[2], loc[3]
		overlaps := false
		for _, qs := range quotedSpans {
			if start < qs.outerEnd && end > qs.outerStart {
				overlaps = true
				break
			}
		}
		if overlaps {
			continue
		}
		touchesQuotedEnd := false
		for _, qs := range quotedSpans {
			if qs.outerEnd == start {
				touchesQuotedEnd = true
				break
			}
		}
		// Split chained tokens glued without whitespace after an extension, e.g. "从月报2025.csv生成月报2026.csv".
		curStart := start
		raw := clause[start:end]
		for _, eloc := range inlineExtBoundaryRe.FindAllStringIndex(raw, -1) {
			segEnd := start + eloc[1]
			if segEnd <= curStart || segEnd >= end {
				continue
			}
			if clause[segEnd] >= 0x80 {
				tokens = append(tokens, textSpan{
					outerStart: curStart, outerEnd: segEnd,
					innerStart: curStart, innerEnd: segEnd,
					tok: clause[curStart:segEnd], quoted: false,
					afterFilename: curStart > start || touchesQuotedEnd,
				})
				curStart = segEnd
			}
		}
		if curStart < end {
			tokens = append(tokens, textSpan{
				outerStart:    curStart,
				outerEnd:      end,
				innerStart:    curStart,
				innerEnd:      end,
				tok:           clause[curStart:end],
				quoted:        false,
				afterFilename: curStart > start || touchesQuotedEnd,
			})
		}
	}
	slices.SortFunc(tokens, func(a, b textSpan) int {
		if a.outerStart != b.outerStart {
			return a.outerStart - b.outerStart
		}
		return a.outerEnd - b.outerEnd
	})
	return tokens, quotedSpans
}

func stripQuotedSpans(s string, spans []textSpan) string {
	if len(spans) == 0 {
		return s
	}
	var b strings.Builder
	cur := 0
	for _, sp := range spans {
		if sp.outerStart >= len(s) {
			break
		}
		end := min(sp.outerEnd, len(s))
		if sp.outerStart > cur {
			b.WriteString(s[cur:sp.outerStart])
		}
		b.WriteByte(' ')
		cur = end
	}
	if cur < len(s) {
		b.WriteString(s[cur:])
	}
	return b.String()
}

func prefixHasAdjacentVerb(prefix string) bool {
	if prefix == "" {
		return false
	}
	hasSpaceSep := strings.HasSuffix(prefix, " ") || strings.HasSuffix(prefix, "\t")
	p := strings.TrimRight(prefix, "`\"'「『《“‘(（:： \t")
	if p == "" {
		return false
	}
	p = trailingVerbModRe.ReplaceAllString(p, "")
	if p == "" {
		return false
	}
	best := -1
	for _, re := range []*regexp.Regexp{createOutputVerbRe, replaceOutputRe, forbidVerbRe, inputSourceVerbRe, retainVerbRe} {
		if end := lastVerbEnd(re, p); end > best {
			best = end
		}
	}
	if best < 0 {
		return false
	}
	if best == len(p) {
		return true
	}
	return hasSpaceSep && len([]rune(strings.TrimSpace(p[best:]))) <= 6
}

func isTrailingReplace(prefix, suffix string) bool {
	if trailingReplaceRe.MatchString(suffix) {
		return true
	}
	if trailingWithRe.MatchString(suffix) && enReplacePrefixRe.MatchString(prefix) {
		return true
	}
	if trailingToRe.MatchString(suffix) && enRenamePrefixRe.MatchString(prefix) {
		return true
	}
	return false
}

func lineTrailingAction(line string) string {
	trimmed := strings.TrimSpace(line)
	if !strings.HasSuffix(trimmed, ":") && !strings.HasSuffix(trimmed, "：") {
		return ""
	}
	clean := urlTokenRe.ReplaceAllString(trimmed, " ")
	clean = deliverableTokenRe.ReplaceAllString(clean, " ")
	lastForbid := lastVerbEnd(forbidVerbRe, clean)
	lastInput := lastVerbEnd(inputSourceVerbRe, clean)
	lastCreate := lastVerbEnd(createOutputVerbRe, clean)
	lastReplace := lastVerbEnd(replaceOutputRe, clean)
	lastRetain := lastVerbEnd(retainVerbRe, clean)
	if lastOnly := lastVerbEnd(onlyRetainRe, clean); lastOnly >= 0 && lastOnly == lastRetain {
		lastRetain = -1
	}
	best := -1
	act := ""
	pick := func(pos int, name string) {
		if pos >= 0 && pos >= best {
			best = pos
			act = name
		}
	}
	pick(lastInput, "input")
	pick(lastCreate, "create")
	pick(lastRetain, "retain")
	pick(lastReplace, "replace")
	pick(lastForbid, "forbid")
	if best < 0 || len([]rune(strings.TrimSpace(strings.TrimRight(clean[best:], ":：")))) > 12 {
		return ""
	}
	return act
}

// ParseDeliverableDirective parses explicit deliverable additions, targeted or
// full replacements, renames, retained files, forbidden files/formats, and
// exclusive format constraints from text.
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

	isSentenceBreak := func(r rune) bool {
		return r == '。' || r == '；' || r == ';' || r == '！' || r == '？' || r == '!'
	}
	isCommaBreak := func(r rune) bool {
		return r == '，' || r == ','
	}

	listAction := ""
	for _, line := range strings.Split(text, "\n") {
		trimmedLine := strings.TrimSpace(line)
		isBullet := listBulletPrefixRe.MatchString(trimmedLine)
		if trimmedLine == "" {
			listAction = ""
			continue
		}
		sentences := splitOutsideQuotes(line, isSentenceBreak)
		for sIdx, sentence := range sentences {
			lastClauseAction := ""
			if sIdx == 0 && isBullet && listAction != "" {
				lastClauseAction = listAction
			}
			clauses := splitOutsideQuotes(sentence, isCommaBreak)
			for cIdx, clause := range clauses {
				if strings.TrimSpace(clause) == "" {
					continue
				}
				tokens, quotedSpans := scanClauseTokens(clause)
				clauseHasReplaced := false
				for _, sp := range tokens {
					start, end := sp.innerStart, sp.innerEnd
					outerStart, outerEnd := sp.outerStart, sp.outerEnd
					tok := sp.tok
					if !sp.quoted {
						if start > 0 && tok != "" && tok[0] < 0x80 {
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
						// Strip a single leading CJK conjunction ONLY when immediately glued after a
						// preceding filename (e.g. "销售报表.csv和汇总表.csv" -> "汇总表.csv"),
						// preserving standalone filenames such as "和解记录.csv" or "a.csv和和解记录.csv".
						if sp.afterFilename && hasNonASCII(tok) {
							dot := strings.LastIndexByte(tok, '.')
							if dot > 0 {
								stem := tok[:dot]
								if loc := cjkLeadConjRe.FindStringIndex(stem); loc != nil && loc[1] > 0 && loc[1] < len(stem) {
									start += loc[1]
									outerStart = start
									tok = clause[start:end]
								}
							}
						}
						// Peel off an anchored leading CJK verb when prose touches the filename
						// without whitespace/quotes (e.g. "请新建销售报表.csv"), never trimming
						// verbs embedded after digits or a path (e.g. "2026年新增客户.csv").
						if hasNonASCII(tok) && !prefixHasAdjacentVerb(clause[:start]) {
							dot := strings.LastIndexByte(tok, '.')
							if dot > 0 {
								stem := tok[:dot]
								if trailingReplaceRe.MatchString(clause[end:]) {
									if loc := cjkLeadObjMarkerRe.FindStringIndex(stem); loc != nil && loc[1] > 0 && loc[1] < len(stem) {
										start += loc[1]
										outerStart = start
										tok = clause[start:end]
										stem = stem[loc[1]:]
									}
								}
								if loc := cjkAnchoredLeadVerbRe.FindStringIndex(stem); loc != nil && loc[1] > 0 && loc[1] < len(stem) {
									if rest := strings.TrimLeft(stem[loc[1]:], "/ "); rest != "" {
										advance := len(stem) - len(rest)
										start += advance
										outerStart = start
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
					rawPrefix := clause[:outerStart]
					suffix := clause[outerEnd:]

					// Check trailing "替换为/重命名为/改为" (e.g. "把 billing.csv 替换为 billing.json").
					if isTrailingReplace(rawPrefix, suffix) {
						d.ReplacedFiles = appendUniquePath(d.ReplacedFiles, norm)
						d.ForbiddenFiles = appendUniquePath(d.ForbiddenFiles, norm)
						clauseHasReplaced = true
						lastClauseAction = "replace"
						continue
					}
					if trailingRefSuffixRe.MatchString(suffix) {
						lastClauseAction = "input"
						continue
					}

					prefix := strings.TrimRight(rawPrefix, "`\"'「『《“‘(（ \t")
					cleanPrefix := stripQuotedSpans(prefix, quotedSpans)
					cleanPrefix = urlTokenRe.ReplaceAllString(cleanPrefix, " ")
					cleanPrefix = deliverableTokenRe.ReplaceAllString(cleanPrefix, " ")

					lastForbid := lastVerbEnd(forbidVerbRe, cleanPrefix)
					lastInput := lastVerbEnd(inputSourceVerbRe, cleanPrefix)
					lastCreate := lastVerbEnd(createOutputVerbRe, cleanPrefix)
					lastReplace := lastVerbEnd(replaceOutputRe, cleanPrefix)
					lastRetain := lastVerbEnd(retainVerbRe, cleanPrefix)
					if lastOnly := lastVerbEnd(onlyRetainRe, cleanPrefix); lastOnly >= 0 && lastOnly == lastRetain {
						lastRetain = -1
					}

					action := ""
					switch {
					case lastForbid >= 0 && lastForbid >= lastCreate && lastForbid >= lastInput && lastForbid >= lastRetain && len([]rune(strings.TrimSpace(cleanPrefix[lastForbid:]))) <= 16:
						action = "forbid"
					case lastRetain >= 0 && lastRetain >= lastCreate && lastRetain >= lastInput && len([]rune(strings.TrimSpace(cleanPrefix[lastRetain:]))) <= 16:
						action = "retain"
					case lastCreate >= 0 && lastCreate >= lastInput && len([]rune(strings.TrimSpace(cleanPrefix[lastCreate:]))) <= 20:
						if lastReplace >= 0 && (lastReplace >= lastCreate || len([]rune(strings.TrimSpace(cleanPrefix[lastReplace:lastCreate]))) <= 6) {
							action = "replace"
						} else {
							action = "create"
						}
					case lastInput >= 0 && len([]rune(strings.TrimSpace(cleanPrefix[lastInput:]))) <= 20:
						action = "input"
					case trailingRetainRe.MatchString(suffix):
						action = "retain"
					default:
						bare := strings.TrimSpace(cleanPrefix)
						if sIdx == 0 && cIdx == 0 && isBullet {
							bare = strings.TrimSpace(bareBulletPrefixRe.ReplaceAllString(bare, ""))
						}
						if lastClauseAction != "" && bareListPrefixRe.MatchString(bare) {
							action = lastClauseAction
						}
					}

					switch action {
					case "forbid":
						d.ForbiddenFiles = appendUniquePath(d.ForbiddenFiles, norm)
						lastClauseAction = "forbid"
					case "retain":
						d.RetainedFiles = appendUniquePath(d.RetainedFiles, norm)
						lastClauseAction = "retain"
					case "input":
						lastClauseAction = "input"
					case "replace":
						d.Replace = true
						if !clauseHasReplaced && lastClauseAction != "replace" {
							if !d.ReplaceAll {
								d.ReplaceAll = true
								d.ExpectedFiles = nil
							}
						}
						d.ExpectedFiles = appendUniquePath(d.ExpectedFiles, norm)
						lastClauseAction = "replace"
					case "create":
						d.ExpectedFiles = appendUniquePath(d.ExpectedFiles, norm)
						lastClauseAction = "create"
					}
				}

				// Extract format-level directives after removing concrete filenames/URLs.
				cleanClause := stripQuotedSpans(clause, quotedSpans)
				cleanClause = urlTokenRe.ReplaceAllString(cleanClause, " ")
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
		if act := lineTrailingAction(trimmedLine); act != "" {
			listAction = act
		} else if !isBullet {
			listAction = ""
		}
	}

	// Detect direct contradictions expressed within the same directive.
	checkFiles := slices.Concat(d.ExpectedFiles, d.RetainedFiles)
	for _, ef := range checkFiles {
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
	if d.Conflict == "" {
		for _, ext := range d.OnlyExts {
			if slices.Contains(d.ForbiddenExts, ext) {
				d.Conflict = fmt.Sprintf("同一要求同时仅接受且禁止 %s 格式，请确认最终交付物", strings.ToUpper(ext))
				break
			}
		}
	}
	return d
}

// ApplyDeliverableDirective applies d on top of base expected output files,
// distinguishing whole-list replacement (ReplaceAll) from targeted single-file
// replacement/rename (ReplacedFiles) and explicit retention (RetainedFiles).
func ApplyDeliverableDirective(base []string, d DeliverableDirective) []string {
	if !d.HasConstraints() {
		return slices.Clone(base)
	}
	var out []string
	if d.ReplaceAll && len(d.ExpectedFiles) > 0 {
		out = slices.Clone(d.ExpectedFiles)
	} else {
		for _, bf := range base {
			if _, replaced := FindMatchingDeliverablePath(bf, d.ReplacedFiles); replaced {
				continue
			}
			if isExcludedByDirective(bf, d) {
				continue
			}
			out = appendUniquePath(out, bf)
		}
		for _, ef := range d.ExpectedFiles {
			out = appendUniquePath(out, ef)
		}
	}
	for _, rf := range d.RetainedFiles {
		out = appendUniquePath(out, rf)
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

// ApplyDeliverableContract applies d on top of base contract and returns the
// normalized effective contract for the round.
func ApplyDeliverableContract(base DeliverableContract, d DeliverableDirective, source string, cv int) DeliverableContract {
	out := base.Normalize()
	if !d.HasConstraints() {
		return out
	}
	out.ExpectedFiles = ApplyDeliverableDirective(out.ExpectedFiles, d)

	// Start with existing forbidden sets, removing anything newly requested/retained.
	forbiddenFiles := slices.Clone(out.ForbiddenFiles)
	forbiddenExts := slices.Clone(out.ForbiddenExts)
	onlyExts := slices.Clone(out.OnlyExts)

	requested := slices.Concat(d.ExpectedFiles, d.RetainedFiles)
	if len(requested) > 0 {
		forbiddenFiles = slices.DeleteFunc(forbiddenFiles, func(ff string) bool {
			_, hit := FindMatchingDeliverablePath(ff, requested)
			return hit
		})
		for _, rf := range requested {
			ext := fileExtLower(rf)
			if ext == "" {
				continue
			}
			forbiddenExts = slices.DeleteFunc(forbiddenExts, func(fe string) bool { return fe == ext })
			if len(onlyExts) > 0 && !slices.Contains(onlyExts, ext) {
				if d.ReplaceAll {
					onlyExts = nil
				} else {
					onlyExts = appendUniqueLower(onlyExts, ext)
				}
			}
		}
	}
	for _, ff := range d.ForbiddenFiles {
		forbiddenFiles = appendUniquePath(forbiddenFiles, ff)
	}
	for _, rf := range d.ReplacedFiles {
		forbiddenFiles = appendUniquePath(forbiddenFiles, rf)
	}
	if len(d.OnlyExts) > 0 {
		onlyExts = normalizeUniqueExts(d.OnlyExts)
		forbiddenExts = slices.DeleteFunc(forbiddenExts, func(fe string) bool { return slices.Contains(onlyExts, fe) })
	}
	for _, fe := range normalizeUniqueExts(d.ForbiddenExts) {
		forbiddenExts = appendUniqueLower(forbiddenExts, fe)
		onlyExts = slices.DeleteFunc(onlyExts, func(oe string) bool { return oe == fe })
	}

	out.ForbiddenFiles = dedupeKeepCasePaths(forbiddenFiles)
	out.ForbiddenExts = normalizeUniqueExts(forbiddenExts)
	out.OnlyExts = normalizeUniqueExts(onlyExts)
	out.Source = strings.TrimSpace(source)
	out.ContextVersion = cv
	return out.Normalize()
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

var (
	businessDeliverableExts = map[string]bool{
		"csv": true, "xlsx": true, "xls": true, "tsv": true, "json": true,
		"pdf": true, "docx": true, "pptx": true, "xml": true, "html": true,
		"txt": true, "zip": true,
	}
	exemptRepoMetaFiles = map[string]bool{
		"package.json": true, "package-lock.json": true, "pnpm-lock.yaml": true, "yarn.lock": true,
		"tsconfig.json": true, "jsconfig.json": true, "composer.json": true, "manifest.json": true,
		".eslintrc.json": true, "go.mod": true, "go.sum": true, "cargo.toml": true, "cargo.lock": true,
		"pyproject.toml": true, "requirements.txt": true, "readme.md": true, "changelog.md": true,
		"license": true, "license.md": true, "claude.md": true, "agents.md": true, "doc.md": true,
		"contributing.md": true, ".gitignore": true,
	}
)

func isInternalOrInputPath(norm string, excludedPaths, excludedBases map[string]bool) bool {
	lower := strings.ToLower(norm)
	for _, prefix := range []string{".webuddy/", ".git/", "sources/", "node_modules/", "vendor/", "__pycache__/", ".venv/"} {
		if strings.HasPrefix(lower, prefix) || strings.Contains(lower, "/"+prefix) {
			return true
		}
	}
	if excludedPaths[lower] {
		return true
	}
	return excludedBases[path.Base(lower)]
}

func isBusinessDeliverablePath(norm string, forbiddenExts, onlyExts []string) bool {
	lower := strings.ToLower(norm)
	for _, prefix := range []string{"test/", "tests/", "__tests__/", "testdata/", "fixtures/"} {
		if strings.HasPrefix(lower, prefix) || strings.Contains(lower, "/"+prefix) {
			return false
		}
	}
	base := path.Base(lower)
	if exemptRepoMetaFiles[base] {
		return false
	}
	if strings.HasPrefix(base, "test_") || strings.Contains(base, "_test.") || strings.Contains(base, ".test.") || strings.Contains(base, ".spec.") {
		return false
	}
	ext := fileExtLower(norm)
	if ext == "" {
		return false
	}
	if businessDeliverableExts[ext] {
		return true
	}
	if ext == "md" {
		return slices.Contains(forbiddenExts, "md") || slices.Contains(onlyExts, "md")
	}
	return slices.Contains(forbiddenExts, ext) || slices.Contains(onlyExts, ext)
}

func formatExtList(exts []string) string {
	upper := make([]string, 0, len(exts))
	for _, e := range exts {
		if s := strings.ToUpper(strings.TrimSpace(e)); s != "" && !slices.Contains(upper, s) {
			upper = append(upper, s)
		}
	}
	return strings.Join(upper, "/")
}

// ValidateDeliverables checks a round's changed files against contract c,
// ignoring deleted files, internal paths, uploaded inputs, and unrelated
// source/test/config files (unless explicitly named in ForbiddenFiles).
func ValidateDeliverables(c DeliverableContract, files []DeliverableFile, excludeInputs []string) (missingFiles, violatingFiles, issues []string) {
	c = c.Normalize()
	if !c.HasConstraints() {
		return nil, nil, nil
	}
	excludedPaths := map[string]bool{}
	excludedBases := map[string]bool{"doc.md": true}
	for _, n := range excludeInputs {
		norm := NormalizeDeliverablePath(n)
		if norm == "" {
			norm = strings.TrimSpace(n)
		}
		lower := strings.ToLower(strings.ReplaceAll(norm, "\\", "/"))
		if lower != "" {
			excludedPaths[lower] = true
		}
		if base := path.Base(lower); base != "" && base != "." {
			excludedBases[base] = true
		}
	}

	var activeAll []string
	var activeDeliverables []string
	hasOnlyExtMatch := false
	for _, f := range files {
		if strings.EqualFold(strings.TrimSpace(f.Change), "deleted") {
			continue
		}
		norm := NormalizeDeliverablePath(f.Path)
		if norm == "" {
			continue
		}
		lower := strings.ToLower(norm)
		if strings.HasPrefix(lower, ".webuddy/") || strings.HasPrefix(lower, ".git/") || strings.HasPrefix(lower, "sources/") {
			continue
		}
		activeAll = appendUniquePath(activeAll, norm)
		if isInternalOrInputPath(norm, excludedPaths, excludedBases) {
			continue
		}
		if _, forbidden := FindMatchingDeliverablePath(norm, c.ForbiddenFiles); forbidden {
			if _, expected := FindMatchingDeliverablePath(norm, c.ExpectedFiles); !expected {
				violatingFiles = appendUniquePath(violatingFiles, norm)
				continue
			}
		}
		if !isBusinessDeliverablePath(norm, c.ForbiddenExts, c.OnlyExts) {
			continue
		}
		activeDeliverables = appendUniquePath(activeDeliverables, norm)
		ext := fileExtLower(norm)
		if slices.Contains(c.ForbiddenExts, ext) {
			violatingFiles = appendUniquePath(violatingFiles, norm)
			continue
		}
		if len(c.OnlyExts) > 0 {
			if slices.Contains(c.OnlyExts, ext) {
				hasOnlyExtMatch = true
			} else {
				violatingFiles = appendUniquePath(violatingFiles, norm)
			}
		}
	}
	_ = activeDeliverables

	if len(c.ExpectedFiles) > 0 {
		missingFiles = FindMissingDeliverableFiles(c.ExpectedFiles, activeAll)
	}
	if len(missingFiles) > 0 {
		issues = append(issues, "缺少要求的文件（"+strings.Join(missingFiles, "、")+"）")
	}
	if len(c.ExpectedFiles) == 0 && len(c.OnlyExts) > 0 && !hasOnlyExtMatch {
		lbl := formatExtList(c.OnlyExts)
		issues = append(issues, fmt.Sprintf("缺少 %s 格式交付文件（当前仅允许 %s）", lbl, lbl))
	}
	if len(violatingFiles) > 0 {
		issues = append(issues, "包含违规或已禁止的交付文件（"+strings.Join(violatingFiles, "、")+"）")
	}
	return missingFiles, violatingFiles, issues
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

func isASCIIIdentOrRefByte(b byte) bool {
	return isASCIIWordByte(b) || b == '-' || b == '/'
}

func lastVerbEnd(re *regexp.Regexp, s string) int {
	locs := re.FindAllStringIndex(s, -1)
	for i := len(locs) - 1; i >= 0; i-- {
		a, b := locs[i][0], locs[i][1]
		if a < b && isASCIIWordByte(s[a]) && a > 0 && isASCIIIdentOrRefByte(s[a-1]) {
			continue
		}
		if a < b && isASCIIWordByte(s[b-1]) && b < len(s) && isASCIIIdentOrRefByte(s[b]) {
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

const (
	legacyCollabDeliveryFooterArtifact = "完成后请将实际改动文件、测试/验证证据及未决问题回写到同一议题。"
	legacyCollabDeliveryFooterReadOnly = "完成后请将文字报告/核验结论及未决问题直接输出返回（只读/咨询任务无需修改文件）。"
	legacyCollabDropFooterLine         = "4. 保留原始附件不压缩删减；完成针对性测试并记录验证证据后，回传修复回执。"

	// CollabDeliveryFooterReadOnly instructs headless executors to return text results directly
	// and let Webuddy Companion handle verification and topic write-back without interactive API calls.
	CollabDeliveryFooterReadOnly = "完成后请直接输出文字报告、核验结论以及任何失败或未决问题（只读/咨询任务无需修改文件）；由 Webuddy Companion 自动接收、核验并回写到同一议题，无需自行调用 Webuddy 接口或等待交互审批。"
	// CollabDeliveryFooterArtifact instructs headless executors to output changed files, verification
	// evidence, and any failures/unresolved items directly while letting Companion handle review and write-back.
	CollabDeliveryFooterArtifact = "完成后请直接输出实际改动文件、测试/验证证据以及任何失败或未决问题；由 Webuddy Companion 自动接收、审核并回写到同一议题，无需自行调用 Webuddy 接口或等待交互审批。"
	// CollabDropFooterLine is the drop-bundle counterpart for headless/local execution.
	CollabDropFooterLine = "4. 保留原始附件不压缩删减；完成针对性测试并记录验证证据，如实报告任何失败或未决问题并直接输出结果，由 Webuddy Companion 自动接收、审核并回写议题，无需自行调用 Webuddy 接口或等待交互审批。"
)

// NormalizeHeadlessDeliveryPrompt upgrades legacy system-appended "回写到同一议题" delivery
// boilerplate (e.g. when a newer Companion connects to an older server) so headless executors
// return results directly instead of attempting interactive Webuddy API/MCP write-backs.
// User-authored prompt text without those exact system boilerplate lines is returned unchanged.
func NormalizeHeadlessDeliveryPrompt(prompt string) string {
	out := prompt
	if strings.Contains(out, legacyCollabDeliveryFooterArtifact) {
		out = strings.ReplaceAll(out, legacyCollabDeliveryFooterArtifact, CollabDeliveryFooterArtifact)
	}
	if strings.Contains(out, legacyCollabDeliveryFooterReadOnly) {
		out = strings.ReplaceAll(out, legacyCollabDeliveryFooterReadOnly, CollabDeliveryFooterReadOnly)
	}
	if strings.Contains(out, legacyCollabDropFooterLine) {
		out = strings.ReplaceAll(out, legacyCollabDropFooterLine, CollabDropFooterLine)
	}
	return out
}

// StripCollabPromptBoilerplate removes system-generated wrapper headings and
// boilerplate sections added by buildFrozenContext / BuildCollabDropBundle so
// goal classification only inspects user-authored requirements and decisions.
func StripCollabPromptBoilerplate(text string) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return ""
	}
	if !strings.Contains(trimmed, "# 协作议题：") &&
		!strings.Contains(trimmed, "## 冻结上下文快照") &&
		!strings.Contains(trimmed, "## 文档正文") &&
		!strings.Contains(trimmed, "## 交付要求") &&
		!strings.Contains(trimmed, "## 系统性排查与防漂移要求") {
		return trimmed
	}

	const (
		secKeep = iota
		secDrop
		secDeliveryBoilerplate
		secAuditBoilerplate
	)
	mode := secKeep
	var out []string
	for _, rawLine := range strings.Split(trimmed, "\n") {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, "# 协作议题：") {
			if title := strings.TrimSpace(strings.TrimPrefix(line, "# 协作议题：")); title != "" {
				out = append(out, title)
			}
			mode = secKeep
			continue
		}
		if strings.HasPrefix(line, "## ") {
			switch {
			case strings.HasPrefix(line, "## 冻结上下文快照"),
				strings.HasPrefix(line, "## 本次生效的已批准规则"),
				strings.HasPrefix(line, "## 规则冲突提醒"),
				strings.HasPrefix(line, "## 记忆与规则优先级"),
				strings.HasPrefix(line, "## 议题元数据"),
				strings.HasPrefix(line, "## 源头素材"),
				strings.HasPrefix(line, "## 系统性排查与防漂移要求"):
				mode = secDrop
				continue
			case line == "## 交付要求":
				mode = secDeliveryBoilerplate
				continue
			case strings.HasPrefix(line, "## 待处理审计项与人工批注"):
				mode = secAuditBoilerplate
				continue
			case strings.HasPrefix(line, "## 文档正文"),
				strings.HasPrefix(line, "## 验收条件"),
				strings.HasPrefix(line, "## 最新正式决议"),
				strings.HasPrefix(line, "## 未解决意见与修改要求"),
				strings.HasPrefix(line, "## 本次任务已确认的业务答复"),
				strings.HasPrefix(line, "## 交办补充任务要求"),
				strings.HasPrefix(line, "## 本次追加指示"),
				strings.HasPrefix(line, "## 本轮生效交付目标"):
				mode = secKeep
				continue
			default:
				mode = secKeep
				out = append(out, rawLine)
				continue
			}
		}
		switch mode {
		case secDrop:
			continue
		case secDeliveryBoilerplate:
			if line == "" ||
				line == legacyCollabDeliveryFooterArtifact ||
				line == legacyCollabDeliveryFooterReadOnly ||
				line == CollabDeliveryFooterArtifact ||
				line == CollabDeliveryFooterReadOnly {
				continue
			}
			out = append(out, rawLine)
		case secAuditBoilerplate:
			if line == "" || line == "已划掉项明确排除，不得重新加入本次任务。" {
				continue
			}
			out = append(out, rawLine)
		default:
			out = append(out, rawLine)
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func stripNegatedMutationPhrases(text string) string {
	return negatedMutateClauseRe.ReplaceAllString(text, " ")
}

// HasSubstantiveTextAnswer reports whether output contains real text content
// beyond empty whitespace or a bare "no changes made" disclaimer.
func HasSubstantiveTextAnswer(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	remainder := noChangesOutputRe.ReplaceAllString(trimmed, " ")
	remainder = textAnswerTrimRe.ReplaceAllString(remainder, "")
	return len([]rune(remainder)) >= 12
}

// IsConsultationGoal reports whether a topic reads like a pure advisory/Q&A
// request that does not require workspace file edits.
func IsConsultationGoal(text string, expectedFiles []string) bool {
	if len(expectedFiles) > 0 {
		return false
	}
	trimmed := StripCollabPromptBoilerplate(text)
	if trimmed == "" || !consultCueRe.MatchString(trimmed) {
		return false
	}
	affirmative := stripNegatedMutationPhrases(trimmed)
	if strings.Contains(trimmed, "咨询：") || strings.Contains(trimmed, "咨询:") || strings.HasPrefix(trimmed, "请问") {
		return !strongMutateCueRe.MatchString(affirmative)
	}
	return !mutateCueRe.MatchString(affirmative)
}

// IsReadOnlyReportGoal reports whether a topic explicitly requests a read-only
// inspection or report without workspace file modifications or artifacts.
func IsReadOnlyReportGoal(text string, expectedFiles []string) bool {
	if len(expectedFiles) > 0 {
		return false
	}
	trimmed := StripCollabPromptBoilerplate(text)
	if trimmed == "" {
		return false
	}
	if !readOnlyExplicitRe.MatchString(trimmed) {
		if !(noFileMutationCueRe.MatchString(trimmed) && readOnlyReportCueRe.MatchString(trimmed)) {
			return false
		}
	}
	affirmative := stripNegatedMutationPhrases(trimmed)
	return !mutateCueRe.MatchString(affirmative)
}

// IsTextOnlyDeliveryGoal reports whether a topic can legitimately complete with
// a substantive text result and zero workspace file changes (either consultation
// Q&A or an explicit read-only report goal).
func IsTextOnlyDeliveryGoal(text string, expectedFiles []string) bool {
	return IsConsultationGoal(text, expectedFiles) || IsReadOnlyReportGoal(text, expectedFiles)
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
