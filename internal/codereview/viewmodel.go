package codereview

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"agentflow/internal/domain"
)

var (
	redLineDDLRE        = regexp.MustCompile(`(?i)\b(ALTER\s+TABLE|CREATE\s+TABLE|DROP\s+TABLE|ADD\s+COLUMN|DROP\s+COLUMN|CREATE\s+INDEX|DROP\s+INDEX|TRUNCATE\s+TABLE|MIGRAT(E|ION))\b`)
	redLineAuthRE       = regexp.MustCompile(`(?i)\b(requireAuth|requireProject|tenantId|TenantID|Authorization|JWT|RBAC|Permission|CheckAccess|HasPermission|IsAdmin)\b`)
	redLineMoneyStateRE = regexp.MustCompile(`(?i)\b(refund|payout|withdraw|settlement|balance|ledger|wallet|payment|orderStatus|transition|statechart|Amount|Price)\b`)
	redLineAssertionRE  = regexp.MustCompile(`(?i)\b(assert|expect|t\.Fatal|t\.Fatalf|t\.Error|t\.Errorf|require\.|should\.|Assert\.)\b`)
	unsafeCommentRE     = regexp.MustCompile(`(?i)(nosec|nolint|@ts-ignore|@ts-nocheck|eslint-disable|debug\s*=|letmein|hardcoded|api_key|apikey)`)

	blindSpotDynamicSQLRE  = regexp.MustCompile(`(?i)(db\.Raw\s*\(|fmt\.Sprintf\s*\([^)]*(SELECT|UPDATE|DELETE|INSERT|WHERE)|\$\{[^}]+\}|(?:SELECT|UPDATE|DELETE|INSERT)\s+[^\n]*\+\s*[a-zA-Z_])`)
	blindSpotReflectionRE  = regexp.MustCompile(`\b(reflect\.(ValueOf|TypeOf|Indirect)|Class\.forName|getattr\s*\(|setattr\s*\(|Method\.invoke|eval\s*\(|new\s+Function\s*\()`)
	blindSpotStoredProcRE  = regexp.MustCompile(`(?i)\b(CREATE\s+(OR\s+REPLACE\s+)?PROCEDURE|CREATE\s+FUNCTION|CALL\s+[a-zA-Z0-9_]+\s*\(|EXEC\s+sp_[a-zA-Z0-9_]+)`)
	blindSpotCrossRepoRE   = regexp.MustCompile(`(?i)\b(grpc\.|NewRequestWithContext\s*\(|http\.NewRequest\s*\(|fetch\s*\(|axios\.(get|post|put|delete)|RestTemplate|WebClient|FeignClient)`)
)

// ClassifyRiskTier classifies a code review as RED_LINE (20% high-risk changes)
// or FAST_TRACK (80% low-friction changes).
func ClassifyRiskTier(rec domain.CodeReviewRecord, diffText string) string {
	if rec.Verdict == "fail" || len(rec.Blocking) > 0 {
		return "RED_LINE"
	}
	src := diffText
	if strings.TrimSpace(src) == "" {
		src = rec.DiffPreview
	}
	if len(DetectHardcodedSecretsInDiff(src)) > 0 {
		return "RED_LINE"
	}

	// Check changed files from diff or parts
	files := ExtractChangedFilesFromDiff(src)
	if len(files) == 0 {
		for _, p := range rec.Parts {
			if strings.TrimSpace(p.File) != "" {
				files = append(files, strings.TrimSpace(p.File))
			}
		}
	}
	for _, f := range files {
		low := filepath.ToSlash(strings.ToLower(strings.TrimSpace(f)))
		base := filepath.Base(low)
		if strings.HasSuffix(low, ".sql") ||
			strings.Contains(low, "migration") ||
			strings.Contains(low, "schema") ||
			strings.Contains(low, "/auth") || strings.HasPrefix(base, "auth") ||
			strings.Contains(low, "tenant") ||
			strings.Contains(low, "rbac") ||
			strings.Contains(low, "payment") || strings.Contains(low, "billing") ||
			strings.Contains(low, "refund") || strings.Contains(low, "wallet") ||
			strings.Contains(low, "statechart") ||
			base == ".env" || strings.HasPrefix(base, ".env.") ||
			strings.Contains(base, "secret") || strings.Contains(base, "credential") {
			return "RED_LINE"
		}
	}
	if strings.TrimSpace(rec.RepoPath) != "" && len(files) > 0 {
		if hits, _, _, cerr := DetectADEHighRiskHits(rec.RepoPath, files); len(hits) > 0 || cerr != nil {
			return "RED_LINE"
		}
	}

	curFile := ""
	for _, rawLine := range strings.Split(src, "\n") {
		if strings.HasPrefix(rawLine, "diff --git ") {
			fields := strings.Fields(rawLine)
			if len(fields) >= 4 {
				curFile = strings.TrimPrefix(fields[3], "b/")
			}
			continue
		}
		if strings.HasPrefix(rawLine, "+++") || strings.HasPrefix(rawLine, "---") {
			continue
		}
		if strings.HasPrefix(rawLine, "+") {
			body := rawLine[1:]
			if redLineDDLRE.MatchString(body) || redLineAuthRE.MatchString(body) || redLineMoneyStateRE.MatchString(body) || blindSpotDynamicSQLRE.MatchString(body) {
				return "RED_LINE"
			}
		}
		if strings.HasPrefix(rawLine, "-") && isTestFilePath(curFile) {
			if redLineAssertionRE.MatchString(rawLine[1:]) {
				return "RED_LINE"
			}
		}
	}
	return "FAST_TRACK"
}

func isTestFilePath(fp string) bool {
	low := filepath.ToSlash(strings.ToLower(strings.TrimSpace(fp)))
	base := filepath.Base(low)
	return strings.HasSuffix(low, "_test.go") ||
		strings.Contains(low, ".test.") ||
		strings.Contains(low, ".spec.") ||
		strings.HasPrefix(base, "test_") ||
		strings.Contains(low, "/__tests__/")
}

// DetectBlindSpots extracts deterministic static-analysis blind spots from diff
// patterns and uncovered review batches, preserving any existing acknowledgements.
func DetectBlindSpots(rec domain.CodeReviewRecord, diffText string) []domain.BlindSpotItem {
	src := diffText
	if strings.TrimSpace(src) == "" {
		src = rec.DiffPreview
	}

	existingByID := make(map[string]domain.BlindSpotItem, len(rec.BlindSpots))
	for _, existing := range rec.BlindSpots {
		if existing.ID != "" {
			existingByID[existing.ID] = existing
		}
	}

	seen := make(map[string]bool)
	out := make([]domain.BlindSpotItem, 0, len(rec.BlindSpots))

	addItem := func(kind, title, file string, line int, desc string) {
		anchor := file
		if file != "" && line > 0 {
			anchor = fmt.Sprintf("%s:%d", file, line)
		}
		id := "bs-" + sha256Hex(kind+"|"+file+"|"+title)[:12]
		if seen[id] {
			return
		}
		seen[id] = true
		item := domain.BlindSpotItem{
			ID:          id,
			Kind:        kind,
			Title:       title,
			File:        file,
			Line:        line,
			Anchor:      anchor,
			Description: desc,
			Status:      "unacknowledged",
		}
		if prev, ok := existingByID[id]; ok {
			if prev.Status == "acknowledged" {
				item.Status = "acknowledged"
				item.AckedBy = prev.AckedBy
				item.AckNote = prev.AckNote
				item.AckAction = prev.AckAction
				item.Verifier = prev.Verifier
				item.AckedAt = prev.AckedAt
			}
		}
		out = append(out, item)
	}

	// Preserve any explicitly attached blind spots first (if not already regenerated)
	curFile := ""
	headLine := 0
	inHunk := false
	for _, rawLine := range strings.Split(src, "\n") {
		if strings.HasPrefix(rawLine, "diff --git ") {
			inHunk = false
			if idx := strings.Index(rawLine, " b/"); idx >= 0 {
				curFile = strings.TrimSpace(rawLine[idx+3:])
			}
			continue
		}
		if strings.HasPrefix(rawLine, "+++ ") || strings.HasPrefix(rawLine, "--- ") {
			inHunk = false
			continue
		}
		if m := hunkHeaderRE.FindStringSubmatch(rawLine); len(m) == 2 {
			fmt.Sscanf(m[1], "%d", &headLine)
			inHunk = true
			continue
		}
		if !inHunk {
			continue
		}
		if strings.HasPrefix(rawLine, "+") {
			body := rawLine[1:]
			lineNo := headLine
			headLine++
			if curFile == "" || isTestFilePath(curFile) {
				continue
			}
			switch {
			case blindSpotDynamicSQLRE.MatchString(body):
				addItem("dynamic_sql", "动态 SQL 拼接或原生执行边界", curFile, lineNo,
					"检测到动态 SQL 拼接或 Raw SQL 调用，静态图谱无法穿透运行时表/列路由。")
			case blindSpotReflectionRE.MatchString(body):
				addItem("reflection", "反射或动态调用边界", curFile, lineNo,
					"检测到反射/动态求值调用，静态调用链无法确认所有下游目标。")
			case blindSpotStoredProcRE.MatchString(body):
				addItem("stored_proc", "存储过程 / 数据库内嵌逻辑", curFile, lineNo,
					"检测到数据库存储过程或内嵌函数调用，需人工核查库内副作用与事务边界。")
			case blindSpotCrossRepoRE.MatchString(body):
				addItem("cross_repo_rpc", "跨仓 HTTP/RPC 外部调用边界", curFile, lineNo,
					"检测到跨服务或跨仓 RPC/HTTP 调用，单仓静态图谱无法穿透对端契约变更。")
			}
		} else if !strings.HasPrefix(rawLine, "-") && !strings.HasPrefix(rawLine, `\`) {
			headLine++
		}
	}

	if rec.Source != "manual" || rec.BinaryDetected {
		for _, u := range rec.Uncovered {
			ut := strings.TrimSpace(u)
			if ut == "" {
				continue
			}
			addItem("depth_truncated", "未完全覆盖的审查批次/边界", "", 0, ut)
		}
	}
	for _, g := range rec.Scope.Gaps {
		gt := strings.TrimSpace(g)
		if gt == "" {
			continue
		}
		addItem("unknown", "审查声明的待核查边界", "", 0, gt)
	}
	if strings.TrimSpace(rec.RepoPath) != "" {
		files := ExtractChangedFilesFromDiff(src)
		if len(files) == 0 {
			for _, p := range rec.Parts {
				if strings.TrimSpace(p.File) != "" {
					files = append(files, strings.TrimSpace(p.File))
				}
			}
		}
		collectADEHighRiskBlindSpots(rec.RepoPath, files, addItem)
	}

	// Keep any manually-registered blind spots already saved on rec that weren't matched above.
	for _, prev := range rec.BlindSpots {
		if prev.ID == "" || seen[prev.ID] {
			continue
		}
		seen[prev.ID] = true
		if prev.Status == "" {
			prev.Status = "unacknowledged"
		}
		out = append(out, prev)
	}
	return out
}

// CountUnacknowledgedBlindSpots returns how many blind spots have not yet been acknowledged.
func CountUnacknowledgedBlindSpots(items []domain.BlindSpotItem) int {
	n := 0
	for _, item := range items {
		if item.Status != "acknowledged" {
			n++
		}
	}
	return n
}

// BuildBusinessEndorsement distinguishes complete verification from sampling.
func BuildBusinessEndorsement(rec domain.CodeReviewRecord, blindSpots []domain.BlindSpotItem) string {
	if len(blindSpots) == 0 {
		return "研发已完成影响面核验，当前变更无未穿透的技术边界。"
	}
	verified, sampled := 0, 0
	actors := make([]string, 0, len(blindSpots))
	seen := make(map[string]bool)
	for _, bs := range blindSpots {
		if bs.Status != "acknowledged" {
			continue
		}
		switch bs.AckAction {
		case "manual_verified":
			verified++
		case "spot_check":
			sampled++
		}
		name := strings.TrimSpace(bs.Verifier)
		if name == "" {
			name = strings.TrimSpace(bs.AckedBy)
		}
		if name != "" && !seen[name] {
			seen[name] = true
			actors = append(actors, name)
		}
	}
	who := "研发团队"
	if len(actors) > 0 {
		who = strings.Join(actors, "、")
	}
	if remaining := len(blindSpots) - verified; remaining > 0 {
		return fmt.Sprintf("研发（%s）已完成人工核查 %d 处，抽查 %d 处。仍有 %d 处未完整核查，尚未验证全覆盖，未覆盖范围及相关风险需由业务方独立确认。", who, verified, sampled, remaining)
	}
	return fmt.Sprintf("研发（%s）已人工兜底核查全部 %d 处动态逻辑与外部调用边界，确认风险可控。", who, len(blindSpots))
}

type commentStyle int

const (
	commentStyleNone commentStyle = iota
	commentStyleC                 // // and /* */
	commentStyleHash              // #
	commentStyleSQL               // -- and /* */
	commentStyleHTML              // <!-- -->
)

func commentStyleForFile(fp string) commentStyle {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(fp)))
	switch ext {
	case ".go", ".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs", ".java", ".kt", ".c", ".cpp", ".cc", ".h", ".hpp", ".cs", ".rs", ".php", ".swift", ".css", ".scss", ".less", ".vue", ".svelte":
		return commentStyleC
	case ".py", ".sh", ".bash", ".zsh", ".yaml", ".yml", ".rb", ".pl", ".toml", ".conf", ".ini":
		return commentStyleHash
	case ".sql", ".lua":
		return commentStyleSQL
	case ".html", ".xml", ".svg":
		return commentStyleHTML
	default:
		return commentStyleNone
	}
}

func stripCommentsAndWhitespace(src string, style commentStyle) string {
	var b strings.Builder
	n := len(src)
	i := 0
	var quote byte
	inBlockComment := false
	inHTMLComment := false

	for i < n {
		ch := src[i]
		if inBlockComment {
			if ch == '*' && i+1 < n && src[i+1] == '/' {
				inBlockComment = false
				i += 2
				continue
			}
			i++
			continue
		}
		if inHTMLComment {
			if ch == '-' && i+2 < n && src[i+1] == '-' && src[i+2] == '>' {
				inHTMLComment = false
				i += 3
				continue
			}
			i++
			continue
		}
		if quote != 0 {
			if !unicode.IsSpace(rune(ch)) {
				b.WriteByte(ch)
			}
			if ch == '\\' && quote != '`' && i+1 < n {
				i++
				if !unicode.IsSpace(rune(src[i])) {
					b.WriteByte(src[i])
				}
				i++
				continue
			}
			if ch == quote {
				quote = 0
			}
			i++
			continue
		}

		// Check comments when outside string literals
		switch style {
		case commentStyleC:
			if ch == '/' && i+1 < n && src[i+1] == '/' {
				for i < n && src[i] != '\n' {
					i++
				}
				continue
			}
			if ch == '/' && i+1 < n && src[i+1] == '*' {
				inBlockComment = true
				i += 2
				continue
			}
		case commentStyleHash:
			if ch == '#' {
				for i < n && src[i] != '\n' {
					i++
				}
				continue
			}
		case commentStyleSQL:
			if ch == '-' && i+1 < n && src[i+1] == '-' {
				for i < n && src[i] != '\n' {
					i++
				}
				continue
			}
			if ch == '/' && i+1 < n && src[i+1] == '*' {
				inBlockComment = true
				i += 2
				continue
			}
		case commentStyleHTML:
			if ch == '<' && i+3 < n && src[i+1] == '!' && src[i+2] == '-' && src[i+3] == '-' {
				inHTMLComment = true
				i += 4
				continue
			}
		}

		if ch == '"' || ch == '\'' || ch == '`' {
			quote = ch
			b.WriteByte(ch)
			i++
			continue
		}
		if !unicode.IsSpace(rune(ch)) {
			b.WriteByte(ch)
		}
		i++
	}
	return b.String()
}

// IsCommentOrFormatOnlyDiff reports whether a unified diff contains ONLY
// comment and/or whitespace/formatting edits across supported source files.
// Any structural change, binary change, file rename/delete, or non-comment
// code edit returns false so 409 anti-tamper protection cannot be bypassed.
func IsCommentOrFormatOnlyDiff(diffText string) bool {
	if strings.TrimSpace(diffText) == "" {
		return false
	}
	type fileDiff struct {
		path  string
		minus strings.Builder
		plus  strings.Builder
	}
	var current *fileDiff
	var files []*fileDiff
	hasChanges := false

	for _, rawLine := range strings.Split(diffText, "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		if strings.HasPrefix(line, "diff --git ") {
			path := ""
			if idx := strings.Index(line, " b/"); idx >= 0 {
				path = strings.TrimSpace(line[idx+3:])
			}
			current = &fileDiff{path: path}
			files = append(files, current)
			continue
		}
		if strings.HasPrefix(line, "GIT binary patch") ||
			(strings.HasPrefix(line, "Binary files ") && strings.HasSuffix(line, " differ")) ||
			strings.HasPrefix(line, "new file mode ") ||
			strings.HasPrefix(line, "deleted file mode ") ||
			strings.HasPrefix(line, "rename from ") ||
			strings.HasPrefix(line, "rename to ") {
			return false
		}
		if strings.HasPrefix(line, "+++ ") || strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "@@ ") || strings.HasPrefix(line, "index ") {
			continue
		}
		if current == nil {
			continue
		}
		if strings.HasPrefix(line, "-") {
			hasChanges = true
			if unsafeCommentRE.MatchString(line[1:]) {
				return false
			}
			current.minus.WriteString(line[1:])
			current.minus.WriteByte('\n')
		} else if strings.HasPrefix(line, "+") {
			hasChanges = true
			if unsafeCommentRE.MatchString(line[1:]) {
				return false
			}
			current.plus.WriteString(line[1:])
			current.plus.WriteByte('\n')
		}
	}
	if !hasChanges || len(files) == 0 {
		return false
	}
	for _, f := range files {
		style := commentStyleForFile(f.path)
		if style == commentStyleNone {
			return false
		}
		normMinus := stripCommentsAndWhitespace(f.minus.String(), style)
		normPlus := stripCommentsAndWhitespace(f.plus.String(), style)
		if normMinus != normPlus {
			return false
		}
	}
	return true
}
