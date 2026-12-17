package companion

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	contextDirName       = ".webuddy"
	contextFileName      = "context.md"
	contextMetaFileName  = "context.meta.json"
	contextStartMarker   = "<!-- webuddy:context:start"
	contextStartPrefix   = "<!-- webuddy:context:start sha256="
	contextStartSuffix   = " -->"
	contextEndMarker     = "<!-- webuddy:context:end -->"
	maxSnippetBodyRunes  = 1200
	mcpSchemaOverheadTok = 4500
	mcpRoundtripOverhead = 900
)

// ContextSnippet is a selectable unit of team knowledge, rules, or personal taste
// ready to be embedded directly into a local worktree without MCP roundtrips.
type ContextSnippet struct {
	ID       string   `json:"id"`
	Source   string   `json:"source"` // shared_kb | project_kb | rule | taste | git_kb
	Category string   `json:"category,omitempty"`
	Title    string   `json:"title"`
	Summary  string   `json:"summary,omitempty"`
	Content  string   `json:"content"`
	Tags     []string `json:"tags,omitempty"`
}

// KBSnippetKey builds a collision-free identity key across knowledge sources.
func KBSnippetKey(source, id string) string {
	sid := strings.TrimSpace(id)
	if sid == "" {
		return ""
	}
	return strings.TrimSpace(source) + ":" + sid
}

// MaterializeContextRequest configures writing .webuddy/context.md and optional TUI prompt injection.
type MaterializeContextRequest struct {
	WorktreeID      string           `json:"worktreeId,omitempty"`
	WorktreePath    string           `json:"worktreePath,omitempty"`
	ProjectID       string           `json:"projectId,omitempty"`
	Snippets        []ContextSnippet `json:"snippets"`
	SelectedKeys    []string         `json:"selectedKeys,omitempty"`
	VerifyCatalog   bool             `json:"verifyCatalog,omitempty"`
	Mode            string           `json:"mode,omitempty"` // ""|"safe"|"append"|"preserve_and_replace"|"backup_and_replace"|"replace"
	Clear           bool             `json:"clear,omitempty"`
	InjectSessionID string           `json:"injectSessionId,omitempty"`
	ExtraNote       string           `json:"extraNote,omitempty"`
}

// MaterializeContextResult reports where context was mounted and token savings vs MCP.
type MaterializeContextResult struct {
	ContextFilePath   string `json:"contextFilePath"`
	SnippetCount      int    `json:"snippetCount"`
	RequestedCount    int    `json:"requestedCount"`
	OmittedCount      int    `json:"omittedCount"`
	CharCount         int    `json:"charCount"`
	EstimatedTokens   int    `json:"estimatedTokens"`
	MCPBaselineTokens int    `json:"mcpBaselineTokens"`
	PreservedManual   bool   `json:"preservedManual"`
	BackupPath        string `json:"backupPath,omitempty"`
	Cleared           bool   `json:"cleared,omitempty"`
	UpdatedAt         string `json:"updatedAt,omitempty"`
	InjectedSessionID string `json:"injectedSessionId,omitempty"`
	InjectPrompt      string `json:"injectPrompt,omitempty"`
}

// EstimateTokens estimates prompt token usage cleanly across CJK and ASCII text.
func EstimateTokens(text string) int {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0
	}
	runes := []rune(text)
	asciiCount := 0
	cjkCount := 0
	for _, r := range runes {
		if r <= 0x7f {
			asciiCount++
		} else {
			cjkCount++
		}
	}
	// ~4 chars per token for ASCII, ~1.4 runes per token for CJK.
	est := (asciiCount+3)/4 + (cjkCount*7+9)/10
	if est < 1 {
		return 1
	}
	return est
}

var (
	ErrSessionWorktreeMismatch = errors.New("目标终端会话不属于当前工作区，已拦截注入")
	ErrEmptyContextSelection   = errors.New("当前未勾选任何知识或规则，且无额外指令，未修改 .webuddy/context.md")
	ErrWorktreeProjectMismatch = errors.New("当前工作区与请求的项目不匹配，已中止写入")
)

// ContextConflictError indicates .webuddy/context.md contains manual edits that
// cannot be merged automatically without user confirmation.
type ContextConflictError struct {
	Code            string
	Reason          string
	Message         string
	ExistingPreview string
	ResolvedPreview string
	AllowedModes    []string
	MarkerCount     int
}

func (e *ContextConflictError) Error() string { return e.Message }

// ContextSelectionError indicates selected KB items were incomplete, missing, or unavailable.
type ContextSelectionError struct {
	Code          string
	Message       string
	MissingKeys   []string
	MissingTitles []string
	Warnings      []string
}

func (e *ContextSelectionError) Error() string { return e.Message }

func resolveContextTarget(wtMgr *WorktreeManager, ptyMgr *PTYManager, req MaterializeContextRequest) (wtPath, wtProjectID string, sess *PTYSession, err error) {
	suppliedPath := strings.TrimSpace(req.WorktreePath)
	wtPath = suppliedPath
	resolved := false
	if req.WorktreeID != "" && wtMgr != nil {
		if wt, ok := wtMgr.Get(req.WorktreeID); ok {
			wtPath = wt.Path
			wtProjectID = strings.TrimSpace(wt.ProjectID)
			resolved = true
		}
	}
	sid := strings.TrimSpace(req.InjectSessionID)
	if sid != "" {
		if ptyMgr == nil {
			return "", "", nil, errors.New("PTY manager unavailable")
		}
		var ok bool
		sess, ok = ptyMgr.Get(sid)
		if !ok {
			return "", "", nil, fmt.Errorf("target PTY session %q not found", sid)
		}
		session := sess.Summary()
		sessionPath := filepath.Clean(session.WorktreePath)
		// Path-only PTYs may bind by the registry's verified path.
		idMismatch := req.WorktreeID != "" && session.WorktreeID != req.WorktreeID && (session.WorktreeID != "" || !resolved)
		if idMismatch ||
			(suppliedPath != "" && filepath.Clean(suppliedPath) != sessionPath) ||
			(wtPath != "" && filepath.Clean(wtPath) != sessionPath) {
			return "", "", nil, ErrSessionWorktreeMismatch
		}
		if session.State == "exited" {
			return "", "", nil, errors.New("target PTY session has exited")
		}
	}
	if wtPath == "" {
		return "", "", nil, errors.New("worktreeId or worktreePath is required")
	}
	if info, statErr := os.Stat(wtPath); statErr != nil || !info.IsDir() {
		return "", "", nil, fmt.Errorf("worktree directory not found: %s", wtPath)
	}
	return wtPath, wtProjectID, sess, nil
}

func shortContextSHA256(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

func fullContextSHA256(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

type contextFileMeta struct {
	WrittenKeys   []string `json:"writtenKeys"`
	UpdatedAt     string   `json:"updatedAt,omitempty"`
	ContextSHA256 string   `json:"contextSha256,omitempty"`
	InnerSHA256   string   `json:"innerSha256,omitempty"`
	LastInner     string   `json:"lastInner,omitempty"`
}

// ContextStaleStatus reports whether an existing .webuddy/context.md contains
// generated keys that are no longer active in the current effective catalog.
// Only opaque keys and counts are returned so revoked titles/bodies never leak.
type ContextStaleStatus struct {
	HasStale   bool     `json:"hasStale"`
	StaleCount int      `json:"staleCount"`
	StaleKeys  []string `json:"staleKeys"`
}

func readContextMeta(ctxDir string) contextFileMeta {
	raw, err := os.ReadFile(filepath.Join(ctxDir, contextMetaFileName))
	if err != nil {
		return contextFileMeta{}
	}
	var m contextFileMeta
	if json.Unmarshal(raw, &m) != nil {
		return contextFileMeta{}
	}
	return m
}

func writeContextMeta(ctxDir string, keys []string, finalContent, inner, updatedAt string) {
	seen := make(map[string]bool, len(keys))
	cleanKeys := make([]string, 0, len(keys))
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k != "" && !seen[k] {
			seen[k] = true
			cleanKeys = append(cleanKeys, k)
		}
	}
	m := contextFileMeta{
		WrittenKeys:   cleanKeys,
		UpdatedAt:     updatedAt,
		ContextSHA256: fullContextSHA256(finalContent),
		InnerSHA256:   fullContextSHA256(inner),
		LastInner:     inner,
	}
	if raw, err := json.Marshal(m); err == nil {
		_ = writeFileAtomic(filepath.Join(ctxDir, contextMetaFileName), raw, 0o600)
	}
}

func failedSourcesFromWarnings(warnings []string) map[string]bool {
	failed := make(map[string]bool)
	for _, w := range warnings {
		switch {
		case strings.HasPrefix(w, "shared_kb:"):
			failed["shared_kb"] = true
		case strings.HasPrefix(w, "project_kb:"):
			failed["project_kb"] = true
		case strings.HasPrefix(w, "rules:"):
			failed["rule"] = true
		case strings.HasPrefix(w, "git_kb:"):
			failed["git_kb"] = true
		}
	}
	return failed
}

// CheckWorktreeContextStale checks whether wtPath/.webuddy/context.md still holds
// previously materialized keys absent from the current active catalog.
func CheckWorktreeContextStale(wtPath string, catalog []ContextSnippet, warnings []string) *ContextStaleStatus {
	out := &ContextStaleStatus{StaleKeys: make([]string, 0)}
	if strings.TrimSpace(wtPath) == "" {
		return out
	}
	ctxDir := filepath.Join(wtPath, contextDirName)
	raw, err := os.ReadFile(filepath.Join(ctxDir, contextFileName))
	if err != nil || !strings.Contains(string(raw), contextStartMarker) {
		return out
	}
	meta := readContextMeta(ctxDir)
	if len(meta.WrittenKeys) == 0 {
		return out
	}
	active := make(map[string]bool, len(catalog))
	for _, sn := range catalog {
		if k := KBSnippetKey(sn.Source, sn.ID); k != "" {
			active[k] = true
		}
	}
	failed := failedSourcesFromWarnings(warnings)
	for _, k := range meta.WrittenKeys {
		if active[k] {
			continue
		}
		if src, _, has := strings.Cut(k, ":"); has && failed[src] {
			continue
		}
		out.StaleKeys = append(out.StaleKeys, k)
	}
	out.StaleCount = len(out.StaleKeys)
	out.HasStale = out.StaleCount > 0
	return out
}

func isLowerHex16(s string) bool {
	if len(s) != 16 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func wrapManagedContextBlock(inner string) string {
	if inner != "" && !strings.HasSuffix(inner, "\n") {
		inner += "\n"
	}
	return fmt.Sprintf("%s%s%s\n%s%s", contextStartPrefix, shortContextSHA256(inner), contextStartSuffix, inner, contextEndMarker)
}

func parseManagedContextBlock(raw string) (prefix, inner, suffix, expectedHash, state string) {
	startCount := strings.Count(raw, contextStartMarker)
	endCount := strings.Count(raw, contextEndMarker)
	if startCount == 0 && endCount == 0 {
		return "", "", "", "", "none"
	}
	if startCount != 1 || endCount != 1 {
		return "", "", "", "", "malformed"
	}
	startIdx := strings.Index(raw, contextStartMarker)
	endIdx := strings.Index(raw, contextEndMarker)
	if endIdx < startIdx {
		return "", "", "", "", "malformed"
	}
	nlRel := strings.IndexByte(raw[startIdx:], '\n')
	if nlRel < 0 || startIdx+nlRel >= endIdx {
		return "", "", "", "", "malformed"
	}
	line := strings.TrimRight(raw[startIdx:startIdx+nlRel], "\r")
	if !strings.HasPrefix(line, contextStartPrefix) || !strings.HasSuffix(line, contextStartSuffix) {
		return "", "", "", "", "malformed"
	}
	hash := strings.TrimSuffix(strings.TrimPrefix(line, contextStartPrefix), contextStartSuffix)
	if !isLowerHex16(hash) {
		return "", "", "", "", "malformed"
	}
	return raw[:startIdx], raw[startIdx+nlRel+1 : endIdx], raw[endIdx+len(contextEndMarker):], hash, "ok"
}

func writeContextBackup(ctxDir, existing string) (string, error) {
	if err := os.MkdirAll(ctxDir, 0o755); err != nil {
		return "", err
	}
	backupName := fmt.Sprintf("context.backup-%s-%s.md", time.Now().UTC().Format("20060102-150405"), strings.ToLower(rand.Text())[:6])
	backupPath := filepath.Join(ctxDir, backupName)
	if err := writeFileAtomic(backupPath, []byte(existing), 0o600); err != nil {
		return "", fmt.Errorf("write backup %s: %w", backupPath, err)
	}
	return backupPath, nil
}

func buildAppendContext(existing, inner string) string {
	sep := "\n"
	if !strings.HasSuffix(existing, "\n") {
		sep = "\n\n"
	} else if !strings.HasSuffix(existing, "\n\n") {
		sep = "\n"
	} else {
		sep = ""
	}
	return existing + sep + wrapManagedContextBlock(inner) + "\n"
}

func neutralizeContextMarkers(s string) string {
	s = strings.ReplaceAll(s, contextStartMarker, "[webuddy-context:start")
	s = strings.ReplaceAll(s, contextEndMarker, "[webuddy-context:end]")
	s = strings.ReplaceAll(s, "<!-- webuddy:context:end", "[webuddy-context:end")
	return s
}

func isContextBoilerplateLine(trimmed string) bool {
	if trimmed == "# Webuddy Embedded Knowledge Context" {
		return true
	}
	if strings.HasPrefix(trimmed, "> Generated locally by Webuddy Companion at ") {
		return true
	}
	if strings.HasPrefix(trimmed, "> 另有 ") && strings.Contains(trimmed, "因 token 预算未挂载") {
		return true
	}
	return false
}

func reconcileContextForPreserveAndReplace(existing, newInner string) string {
	var prefix string
	var innerBodies []string
	var between []string
	var suffix string

	pos := 0
	foundStart := false
	for pos < len(existing) {
		relSi := strings.Index(existing[pos:], contextStartMarker)
		if relSi < 0 {
			break
		}
		si := pos + relSi
		if !foundStart {
			prefix = existing[:si]
			foundStart = true
		} else if seg := existing[pos:si]; strings.TrimSpace(seg) != "" {
			between = append(between, seg)
		}
		relEi := strings.Index(existing[si+len(contextStartMarker):], contextEndMarker)
		if relEi < 0 {
			if nl := strings.IndexByte(existing[si:], '\n'); nl >= 0 {
				innerBodies = append(innerBodies, existing[si+nl+1:])
			}
			pos = len(existing)
			break
		}
		ei := si + len(contextStartMarker) + relEi
		bodyStart := ei
		if nl := strings.IndexByte(existing[si:ei], '\n'); nl >= 0 {
			bodyStart = si + nl + 1
		}
		innerBodies = append(innerBodies, existing[bodyStart:ei])
		pos = ei + len(contextEndMarker)
	}
	if !foundStart {
		prefix = existing
	} else if pos < len(existing) {
		suffix = existing[pos:]
	}

	prefixOut := neutralizeContextMarkers(prefix)
	suffixOut := neutralizeContextMarkers(suffix)
	betweenOut := make([]string, 0, len(between))
	for _, seg := range between {
		betweenOut = append(betweenOut, neutralizeContextMarkers(seg))
	}

	knownLines := make(map[string]bool)
	addKnown := func(text string) {
		for _, line := range strings.Split(text, "\n") {
			if tr := strings.TrimSpace(strings.TrimRight(line, "\r")); tr != "" {
				knownLines[tr] = true
			}
		}
	}
	addKnown(newInner)
	addKnown(prefixOut)
	addKnown(suffixOut)
	for _, bp := range betweenOut {
		addKnown(bp)
	}

	seenArchived := make(map[string]bool)
	var archivedLines []string
	for _, body := range innerBodies {
		for _, rawLine := range strings.Split(body, "\n") {
			clean := neutralizeContextMarkers(strings.TrimRight(rawLine, "\r"))
			trimmed := strings.TrimSpace(clean)
			if trimmed == "" || isContextBoilerplateLine(trimmed) || knownLines[trimmed] || seenArchived[trimmed] {
				continue
			}
			seenArchived[trimmed] = true
			archivedLines = append(archivedLines, clean)
		}
	}

	var out strings.Builder
	if prefixOut != "" {
		out.WriteString(prefixOut)
		if !strings.HasSuffix(prefixOut, "\n") {
			out.WriteString("\n")
		}
	}
	out.WriteString(wrapManagedContextBlock(newInner))
	if len(archivedLines) > 0 {
		out.WriteString("\n\n## 历史人工修改内容（已归档，不再作为自动更新区）\n\n> 以下为恢复前位于自动生成区内、与当前生效规则不同的历史内容；原文件已完整备份。\n\n")
		out.WriteString(strings.Join(archivedLines, "\n"))
		out.WriteString("\n")
	}
	for _, bp := range betweenOut {
		cur := out.String()
		if !strings.HasPrefix(bp, "\n") && !strings.HasSuffix(cur, "\n") {
			out.WriteString("\n\n")
		} else if !strings.HasPrefix(bp, "\n") && !strings.HasSuffix(cur, "\n\n") {
			out.WriteString("\n")
		}
		out.WriteString(bp)
	}
	if suffixOut != "" {
		cur := out.String()
		if !strings.HasPrefix(suffixOut, "\n") && !strings.HasSuffix(cur, "\n") {
			out.WriteString("\n\n")
		} else if !strings.HasPrefix(suffixOut, "\n") && !strings.HasSuffix(cur, "\n\n") {
			out.WriteString("\n")
		}
		out.WriteString(suffixOut)
	}
	if !strings.HasSuffix(out.String(), "\n") {
		out.WriteString("\n")
	}
	return out.String()
}

// MaterializeContext writes a token-budgeted .webuddy/context.md inside the target worktree,
// ignores .webuddy/ in .git/info/exclude so git status stays clean, protects existing
// manual edits, and optionally sends a short ~30-token activation pointer into a running PTY session.
func MaterializeContext(ctx context.Context, wtMgr *WorktreeManager, ptyMgr *PTYManager, req MaterializeContextRequest) (*MaterializeContextResult, error) {
	wtPath, wtProjectID, sess, err := resolveContextTarget(wtMgr, ptyMgr, req)
	if err != nil {
		return nil, err
	}
	if pid := strings.TrimSpace(req.ProjectID); pid != "" && wtProjectID != "" && pid != wtProjectID {
		return nil, ErrWorktreeProjectMismatch
	}

	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		mode = "safe"
	}
	switch mode {
	case "safe", "append", "preserve_and_replace", "backup_and_replace", "replace":
	default:
		return nil, fmt.Errorf("unsupported materialize mode: %s", mode)
	}

	if !req.Clear {
		if len(req.SelectedKeys) > 0 {
			present := make(map[string]bool, len(req.Snippets))
			for _, sn := range req.Snippets {
				if k := KBSnippetKey(sn.Source, sn.ID); k != "" {
					present[k] = true
				}
			}
			var missing []string
			seenKey := make(map[string]bool, len(req.SelectedKeys))
			for _, rawKey := range req.SelectedKeys {
				k := strings.TrimSpace(rawKey)
				if k == "" || seenKey[k] {
					continue
				}
				seenKey[k] = true
				if !present[k] {
					missing = append(missing, k)
				}
			}
			if len(missing) > 0 {
				return nil, &ContextSelectionError{
					Code:        "incomplete_context_selection",
					Message:     fmt.Sprintf("有 %d 条已选知识未完整提交（共缺失 %d 项），已阻止写入以防漏写", len(missing), len(missing)),
					MissingKeys: missing,
				}
			}
		}
		if len(req.SelectedKeys) == 0 && len(req.Snippets) == 0 && strings.TrimSpace(req.ExtraNote) == "" {
			return nil, ErrEmptyContextSelection
		}
	}

	ctxDir := filepath.Join(wtPath, contextDirName)
	ctxFile := filepath.Join(ctxDir, contextFileName)

	var existing string
	exists := false
	if rawBytes, readErr := os.ReadFile(ctxFile); readErr == nil {
		existing = string(rawBytes)
		exists = true
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return nil, readErr
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)
	inner := ""
	requested := 0
	mounted := 0
	if !req.Clear {
		inner, requested, mounted = renderContextPackMarkdown(req, nowStr)
	}

	var finalContent string
	preservedManual := false
	backupPath := ""
	removeFile := false

	if !exists || strings.TrimSpace(existing) == "" {
		if req.Clear {
			removeFile = exists
		} else {
			finalContent = wrapManagedContextBlock(inner) + "\n"
		}
	} else {
		prefix, oldInner, suffix, expectedHash, state := parseManagedContextBlock(existing)
		safeManaged := state == "ok" && shortContextSHA256(oldInner) == expectedHash
		hasManual := strings.TrimSpace(prefix) != "" || strings.TrimSpace(suffix) != ""
		markerCount := max(strings.Count(existing, contextStartMarker), strings.Count(existing, contextEndMarker))

		buildConflictError := func(code, reason, msg string) *ContextConflictError {
			var allowed []string
			resolved := ""
			if req.Clear {
				allowed = []string{"backup_and_replace"}
			} else if state == "none" {
				allowed = []string{"append", "backup_and_replace"}
				resolved = truncateRunes(buildAppendContext(existing, inner), 2400)
			} else {
				allowed = []string{"preserve_and_replace", "backup_and_replace"}
				resolved = truncateRunes(reconcileContextForPreserveAndReplace(existing, inner), 2400)
			}
			return &ContextConflictError{
				Code:            code,
				Reason:          reason,
				Message:         msg,
				ExistingPreview: truncateRunes(existing, 1200),
				ResolvedPreview: resolved,
				AllowedModes:    allowed,
				MarkerCount:     markerCount,
			}
		}

		switch mode {
		case "safe":
			if !safeManaged {
				reason := "managed_block_modified"
				msg := "检测到 .webuddy/context.md 的生成区内容被手动修改，默认已取消覆盖，请选择保留人工改动并重建或备份覆盖。"
				if state == "none" {
					reason = "unmarked_existing_file"
					msg = "检测到现有 .webuddy/context.md 包含未标记的人工内容，默认已保留原文件，请选择备份覆盖或追加。"
				} else if state == "malformed" {
					reason = "malformed_markers"
					msg = "检测到 .webuddy/context.md 的标记区块不完整或重复，默认已保留原文件，请选择保留人工改动并重建或备份覆盖。"
				}
				return nil, buildConflictError("", reason, msg)
			}
			if req.Clear {
				if hasManual {
					finalContent = prefix + wrapManagedContextBlock("") + suffix
					preservedManual = true
				} else {
					removeFile = true
				}
			} else {
				finalContent = prefix + wrapManagedContextBlock(inner) + suffix
				preservedManual = hasManual
			}
		case "append":
			if req.Clear {
				return nil, buildConflictError("", "clear_requires_replace_or_backup", "安全清空无法使用追加模式，请选择备份并清空。")
			}
			if state != "none" {
				return nil, buildConflictError(
					"append_would_duplicate_markers",
					"append_would_duplicate_markers",
					"当前 .webuddy/context.md 已包含 Webuddy 托管标记，继续追加会造成重复区块。请改为「保留人工改动并重建」或「备份并覆盖」。",
				)
			}
			finalContent = buildAppendContext(existing, inner)
			preservedManual = true
		case "preserve_and_replace":
			if req.Clear {
				return nil, buildConflictError("", "clear_requires_replace_or_backup", "安全清空无法使用保留重建模式，请选择备份并清空。")
			}
			backupPath, err = writeContextBackup(ctxDir, existing)
			if err != nil {
				return nil, err
			}
			finalContent = reconcileContextForPreserveAndReplace(existing, inner)
			preservedManual = true
		case "backup_and_replace":
			backupPath, err = writeContextBackup(ctxDir, existing)
			if err != nil {
				return nil, err
			}
			if req.Clear {
				removeFile = true
			} else {
				finalContent = wrapManagedContextBlock(inner) + "\n"
			}
		case "replace":
			if req.Clear {
				removeFile = true
			} else {
				finalContent = wrapManagedContextBlock(inner) + "\n"
			}
		}
	}

	if commonDir, err := gitCommonDir(ctx, wtPath); err == nil && commonDir != "" {
		_ = ensureGitExclude(commonDir, []string{".webuddy/", ".webuddy-handoff.md", ".webuddy-tmh-mcp.json"})
	}

	if removeFile {
		if rmErr := os.Remove(ctxFile); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return nil, rmErr
		}
		_ = os.Remove(filepath.Join(ctxDir, contextMetaFileName))
		return &MaterializeContextResult{
			ContextFilePath: ctxFile,
			PreservedManual: preservedManual,
			BackupPath:      backupPath,
			Cleared:         true,
			UpdatedAt:       nowStr,
		}, nil
	}

	if err := os.MkdirAll(ctxDir, 0o755); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(ctxFile, []byte(finalContent), 0o600); err != nil {
		return nil, err
	}
	var writtenKeys []string
	if !req.Clear {
		for _, sn := range req.Snippets {
			if k := KBSnippetKey(sn.Source, sn.ID); k != "" {
				writtenKeys = append(writtenKeys, k)
			}
		}
	}
	writeContextMeta(ctxDir, writtenKeys, finalContent, inner, nowStr)

	estTok := EstimateTokens(inner)
	if estTok == 0 && finalContent != "" {
		estTok = EstimateTokens(finalContent)
	}
	baseline := mcpSchemaOverheadTok + estTok + mounted*mcpRoundtripOverhead
	if mounted == 0 && strings.TrimSpace(req.ExtraNote) == "" {
		baseline = estTok
	}

	res := &MaterializeContextResult{
		ContextFilePath:   ctxFile,
		SnippetCount:      mounted,
		RequestedCount:    requested,
		OmittedCount:      max(0, requested-mounted),
		CharCount:         len([]rune(finalContent)),
		EstimatedTokens:   estTok,
		MCPBaselineTokens: baseline,
		PreservedManual:   preservedManual,
		BackupPath:        backupPath,
		Cleared:           req.Clear,
		UpdatedAt:         nowStr,
	}

	if sess != nil && !req.Clear {
		prompt := "请先阅读并严格遵循工作区 .webuddy/context.md 中已挂载的团队知识与个人品味规范，再继续当前任务。"
		if err := sess.Write([]byte(prompt + "\r")); err != nil {
			return nil, fmt.Errorf("inject into PTY session: %w", err)
		}
		res.InjectedSessionID = req.InjectSessionID
		res.InjectPrompt = prompt
	}
	return res, nil
}

func renderContextPackMarkdown(req MaterializeContextRequest, nowStr string) (string, int, int) {
	var b strings.Builder
	b.WriteString("# Webuddy Embedded Knowledge Context\n\n")
	b.WriteString(fmt.Sprintf("> Generated locally by Webuddy Companion at %s (Zero-MCP direct mount)\n\n", nowStr))

	if note := strings.TrimSpace(req.ExtraNote); note != "" {
		b.WriteString("## Task Directive\n\n" + redactSecrets(note) + "\n\n")
	}

	if len(req.Snippets) == 0 {
		return b.String(), 0, 0
	}

	seen := make(map[[2]string]bool)
	unique := make([]ContextSnippet, 0, len(req.Snippets))
	for _, sn := range req.Snippets {
		key := [2]string{sn.Source, sn.ID}
		if sn.ID == "" {
			key = [2]string{"", sn.Title}
		}
		if key[1] != "" && seen[key] {
			continue
		}
		seen[key] = true
		unique = append(unique, sn)
	}
	for i, sn := range unique {
		var section strings.Builder
		srcLabel := firstNonEmptyStr(sn.Source, "knowledge")
		title := firstNonEmptyStr(sn.Title, sn.ID, fmt.Sprintf("Item %d", i+1))
		section.WriteString(fmt.Sprintf("## [%s] %s\n", srcLabel, title))
		if sn.Category != "" || len(sn.Tags) > 0 {
			meta := []string{}
			if sn.Category != "" {
				meta = append(meta, "维度: "+sn.Category)
			}
			if len(sn.Tags) > 0 {
				meta = append(meta, "标签: "+strings.Join(sn.Tags, ", "))
			}
			section.WriteString("_" + strings.Join(meta, " · ") + "_\n\n")
		}
		if sum := strings.TrimSpace(sn.Summary); sum != "" && sum != strings.TrimSpace(sn.Content) {
			section.WriteString("**摘要**：" + truncateRunes(redactSecrets(sum), 320) + "\n\n")
		}
		body := strings.TrimSpace(sn.Content)
		if body == "" {
			body = strings.TrimSpace(sn.Summary)
		}
		if body != "" {
			section.WriteString(truncateRunes(redactSecrets(body), maxSnippetBodyRunes) + "\n\n")
		}
		if EstimateTokens(b.String()+section.String()) > 12000 {
			fmt.Fprintf(&b, "> 另有 %d 条因 token 预算未挂载\n", len(unique)-i)
			return b.String(), len(unique), i
		}
		b.WriteString(section.String())
	}
	return b.String(), len(unique), len(unique)
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}
