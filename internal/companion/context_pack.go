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
	"sort"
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
	contextEndPrefix     = "<!-- webuddy:context:end"
	contextEndMarker     = "<!-- webuddy:context:end -->"
	maxSnippetBodyRunes  = 1200
	mcpSchemaOverheadTok = 4500
	mcpRoundtripOverhead = 900
)

// ContextSnippet is a selectable unit of team knowledge, rules, or personal taste
// ready to be embedded directly into a local worktree without MCP roundtrips.
type ContextSnippet struct {
	ID              string   `json:"id"`
	Source          string   `json:"source"` // shared_kb | project_kb | rule | taste | git_kb
	Category        string   `json:"category,omitempty"`
	Title           string   `json:"title"`
	Summary         string   `json:"summary,omitempty"`
	Content         string   `json:"content"`
	Tags            []string `json:"tags,omitempty"`
	Version         int      `json:"version,omitempty"`
	ContentSHA256   string   `json:"contentSha256,omitempty"`
	Scope           string   `json:"scope,omitempty"`
	SourceProjectID string   `json:"sourceProjectId,omitempty"`
	ApprovalStatus  string   `json:"approvalStatus,omitempty"`
	Executable      *bool    `json:"executable,omitempty"`
}

// IsExecutable reports whether a snippet is approved and eligible to enter execution context.
func (sn ContextSnippet) IsExecutable() bool {
	if sn.Executable != nil && !*sn.Executable {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(sn.ApprovalStatus)) {
	case "draft", "pending", "rejected", "revoked":
		return false
	}
	return true
}

// ExpectedSnippetRef binds a previewed/selected snippet's identity, version, and digest.
type ExpectedSnippetRef struct {
	Key           string `json:"key"`
	Version       int    `json:"version,omitempty"`
	ContentSHA256 string `json:"contentSha256,omitempty"`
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
	WorktreeID             string               `json:"worktreeId,omitempty"`
	WorktreePath           string               `json:"worktreePath,omitempty"`
	ProjectID              string               `json:"projectId,omitempty"`
	Snippets               []ContextSnippet     `json:"snippets"`
	SelectedKeys           []string             `json:"selectedKeys,omitempty"`
	ExpectedSnippets       []ExpectedSnippetRef `json:"expectedSnippets,omitempty"`
	VerifyCatalog          bool                 `json:"verifyCatalog,omitempty"`
	Mode                   string               `json:"mode,omitempty"` // ""|"safe"|"append"|"preserve_and_replace"|"backup_and_replace"|"clear_managed_only"|"replace"
	Clear                  bool                 `json:"clear,omitempty"`
	ExpectedExistingSHA256 string               `json:"expectedExistingSha256,omitempty"`
	ExpectedExistingExists *bool                `json:"expectedExistingExists,omitempty"`
	InjectSessionID        string               `json:"injectSessionId,omitempty"`
	ExtraNote              string               `json:"extraNote,omitempty"`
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
	NoManagedBlock    bool   `json:"noManagedBlock,omitempty"`
	FileModified      bool   `json:"fileModified"`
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
	ExistingSHA256  string
	ExistingExists  bool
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

func resolveContextTarget(wtMgr *WorktreeManager, ptyMgr *PTYManager, req MaterializeContextRequest) (wtPath, wtProjectID string, wtLocalOnly bool, sess *PTYSession, err error) {
	suppliedPath := strings.TrimSpace(req.WorktreePath)
	wtPath = suppliedPath
	resolved := false
	if req.WorktreeID != "" && wtMgr != nil {
		if wt, ok := wtMgr.Get(req.WorktreeID); ok {
			wtPath = wt.Path
			wtProjectID = strings.TrimSpace(wt.ProjectID)
			wtLocalOnly = wt.LocalOnly
			resolved = true
		}
	} else if suppliedPath != "" && wtMgr != nil {
		if wt, ok := wtMgr.Get(suppliedPath); ok && canonicalPath(wt.Path) == canonicalPath(suppliedPath) {
			wtProjectID = strings.TrimSpace(wt.ProjectID)
			wtLocalOnly = wt.LocalOnly
		}
	}
	sid := strings.TrimSpace(req.InjectSessionID)
	if sid != "" {
		if ptyMgr == nil {
			return "", "", false, nil, errors.New("PTY manager unavailable")
		}
		var ok bool
		sess, ok = ptyMgr.Get(sid)
		if !ok {
			return "", "", false, nil, fmt.Errorf("target PTY session %q not found", sid)
		}
		session := sess.Summary()
		sessionPath := filepath.Clean(session.WorktreePath)
		// Path-only PTYs may bind by the registry's verified path.
		idMismatch := req.WorktreeID != "" && session.WorktreeID != req.WorktreeID && (session.WorktreeID != "" || !resolved)
		if idMismatch ||
			(suppliedPath != "" && filepath.Clean(suppliedPath) != sessionPath) ||
			(wtPath != "" && filepath.Clean(wtPath) != sessionPath) {
			return "", "", false, nil, ErrSessionWorktreeMismatch
		}
		if session.State == "exited" {
			return "", "", false, nil, errors.New("target PTY session has exited")
		}
	}
	if wtPath == "" {
		return "", "", false, nil, errors.New("worktreeId or worktreePath is required")
	}
	if info, statErr := os.Stat(wtPath); statErr != nil || !info.IsDir() {
		return "", "", false, nil, fmt.Errorf("worktree directory not found: %s", wtPath)
	}
	return wtPath, wtProjectID, wtLocalOnly, sess, nil
}

func validateContextTargetProjectScope(reqPID, wtProjectID string, wtLocalOnly, clear bool, snippets []ContextSnippet) error {
	reqPID = strings.TrimSpace(reqPID)
	wtProjectID = strings.TrimSpace(wtProjectID)
	if wtLocalOnly && reqPID != "" {
		return ErrWorktreeProjectMismatch
	}
	if reqPID != "" && wtProjectID != "" && !strings.EqualFold(reqPID, wtProjectID) {
		return ErrWorktreeProjectMismatch
	}
	if clear {
		return nil
	}
	targetPID := firstNonEmptyStr(wtProjectID, reqPID)
	for _, sn := range snippets {
		src := strings.ToLower(strings.TrimSpace(sn.Source))
		srcPID := strings.TrimSpace(sn.SourceProjectID)
		scope := strings.ToLower(strings.TrimSpace(sn.Scope))
		if wtLocalOnly {
			if srcPID != "" || (src != "" && src != "taste") {
				return ErrWorktreeProjectMismatch
			}
			continue
		}
		if srcPID != "" && scope != "org" {
			if targetPID == "" || !strings.EqualFold(srcPID, targetPID) {
				return ErrWorktreeProjectMismatch
			}
		}
	}
	return nil
}

func shortContextSHA256(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

func fullContextSHA256(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

type contextWrittenItem struct {
	Key           string `json:"key"`
	Source        string `json:"source"`
	ID            string `json:"id"`
	Title         string `json:"title,omitempty"`
	Summary       string `json:"summary,omitempty"`
	Content       string `json:"content,omitempty"`
	ContentSHA256 string `json:"contentSha256"`
	Version       int    `json:"version,omitempty"`
}

// ContextRevisedItem captures the previously materialized version and content of a
// still-authorized snippet whose catalog version/digest has changed, so reopening
// the desktop window or reloading the browser can show the exact diff and require adoption.
type ContextRevisedItem struct {
	Key             string `json:"key"`
	Source          string `json:"source,omitempty"`
	ID              string `json:"id,omitempty"`
	Title           string `json:"title,omitempty"`
	PreviousTitle   string `json:"previousTitle,omitempty"`
	PreviousSummary string `json:"previousSummary,omitempty"`
	PreviousContent string `json:"previousContent,omitempty"`
	PreviousVersion int    `json:"previousVersion,omitempty"`
	PreviousSHA256  string `json:"previousSha256,omitempty"`
	CurrentVersion  int    `json:"currentVersion,omitempty"`
	CurrentSHA256   string `json:"currentSha256,omitempty"`
}

type contextFileMeta struct {
	MetaVersion       int                  `json:"metaVersion,omitempty"`
	ProjectID         string               `json:"projectId,omitempty"`
	AutoManaged       bool                 `json:"autoManaged,omitempty"`
	SnippetCount      int                  `json:"snippetCount,omitempty"`
	MandatoryCount    int                  `json:"mandatoryCount,omitempty"`
	KnowledgeRevision string               `json:"knowledgeRevision,omitempty"`
	WrittenKeys       []string             `json:"writtenKeys"`
	WrittenItems      []contextWrittenItem `json:"writtenItems,omitempty"`
	UpdatedAt         string               `json:"updatedAt,omitempty"`
	ContextSHA256     string               `json:"contextSha256,omitempty"`
	InnerSHA256       string               `json:"innerSha256,omitempty"`
	LastInner         string               `json:"lastInner,omitempty"`
}

// ContextStaleStatus reports whether an existing .webuddy/context.md contains
// generated rules/knowledge that were revoked, expired, revised in place,
// unreachable to verify, or unverified by legacy metadata.
// Missing/revoked items only return opaque keys so revoked titles/bodies never leak;
// RevisedItems is only populated for items currently active and authorized in the catalog.
type ContextStaleStatus struct {
	HasStale            bool                 `json:"hasStale"`
	StaleCount          int                  `json:"staleCount"`
	StaleKeys           []string             `json:"staleKeys"`
	Status              string               `json:"status,omitempty"`
	SafeToAutoReference bool                 `json:"safeToAutoReference"`
	HasManagedFile      bool                 `json:"hasManagedFile,omitempty"`
	HasWrittenHistory   bool                 `json:"hasWrittenHistory,omitempty"`
	WrittenKeys         []string             `json:"writtenKeys,omitempty"`
	MissingKeys         []string             `json:"missingKeys,omitempty"`
	MissingCount        int                  `json:"missingCount,omitempty"`
	RevisedKeys         []string             `json:"revisedKeys,omitempty"`
	RevisedCount        int                  `json:"revisedCount,omitempty"`
	RevisedItems        []ContextRevisedItem `json:"revisedItems,omitempty"`
	UnreachableKeys     []string             `json:"unreachableKeys,omitempty"`
	UnreachableCount    int                  `json:"unreachableCount,omitempty"`
	UnverifiedLegacy    bool                 `json:"unverifiedLegacy,omitempty"`
	ActiveWrittenCount  int                  `json:"activeWrittenCount,omitempty"`
}

func snippetContentDigest(sn ContextSnippet) string {
	var cleanTags []string
	for _, t := range sn.Tags {
		t = strings.TrimSpace(t)
		if t != "" {
			cleanTags = append(cleanTags, t)
		}
	}
	sort.Strings(cleanTags)
	// Canonical content digest excludes updatedAt, hitCount, timestamps, and outside manual notes.
	content := strings.TrimSpace(sn.Content)
	if content == "" {
		content = strings.TrimSpace(sn.Summary)
	}
	payload := struct {
		Source   string   `json:"source"`
		ID       string   `json:"id"`
		Title    string   `json:"title"`
		Summary  string   `json:"summary,omitempty"`
		Content  string   `json:"content"`
		Category string   `json:"category,omitempty"`
		Tags     []string `json:"tags,omitempty"`
	}{
		Source:   strings.TrimSpace(sn.Source),
		ID:       strings.TrimSpace(sn.ID),
		Title:    strings.TrimSpace(sn.Title),
		Summary:  strings.TrimSpace(sn.Summary),
		Content:  content,
		Category: strings.TrimSpace(sn.Category),
		Tags:     cleanTags,
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func readContextMeta(ctxDir string) contextFileMeta {
	m, _ := readContextMetaWithFound(ctxDir)
	return m
}

func readContextMetaWithFound(ctxDir string) (contextFileMeta, bool) {
	raw, err := os.ReadFile(filepath.Join(ctxDir, contextMetaFileName))
	if err != nil {
		return contextFileMeta{}, false
	}
	var m contextFileMeta
	if json.Unmarshal(raw, &m) != nil {
		return contextFileMeta{}, false
	}
	return m, true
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

func writeContextMetaWithItems(ctxDir, projectID string, snippets []ContextSnippet, finalContent, inner, updatedAt string) {
	seen := make(map[string]bool, len(snippets))
	cleanKeys := make([]string, 0, len(snippets))
	items := make([]contextWrittenItem, 0, len(snippets))
	for _, sn := range snippets {
		k := KBSnippetKey(sn.Source, sn.ID)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		cleanKeys = append(cleanKeys, k)
		items = append(items, contextWrittenItem{
			Key:           k,
			Source:        strings.TrimSpace(sn.Source),
			ID:            strings.TrimSpace(sn.ID),
			Title:         strings.TrimSpace(sn.Title),
			Summary:       strings.TrimSpace(sn.Summary),
			Content:       strings.TrimSpace(sn.Content),
			ContentSHA256: snippetContentDigest(sn),
			Version:       sn.Version,
		})
	}
	m := contextFileMeta{
		MetaVersion:   2,
		ProjectID:     strings.TrimSpace(projectID),
		WrittenKeys:   cleanKeys,
		WrittenItems:  items,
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

func extractWrittenBodyFromInner(lastInner, title string) string {
	lastInner = strings.TrimSpace(lastInner)
	title = strings.TrimSpace(title)
	if lastInner == "" || title == "" {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(lastInner, "\r\n", "\n"), "\n")
	collecting := false
	var body []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "### ") {
			if collecting {
				break
			}
			if strings.Contains(trimmed, title) {
				collecting = true
				continue
			}
		} else if collecting {
			if strings.HasPrefix(trimmed, "## ") {
				break
			}
			body = append(body, line)
		}
	}
	return strings.TrimSpace(strings.Join(body, "\n"))
}

// CheckWorktreeContextStale checks whether wtPath/.webuddy/context.md still holds
// previously materialized items that are revoked, expired, revised in place,
// unreachable to verify, or lack digest proof in legacy metadata.
func CheckWorktreeContextStale(wtPath string, catalog []ContextSnippet, warnings []string) *ContextStaleStatus {
	return checkWorktreeContextStale(wtPath, true, catalog, warnings)
}

func checkWorktreeContextStale(wtPath string, projectIDQueried bool, catalog []ContextSnippet, warnings []string) *ContextStaleStatus {
	out := &ContextStaleStatus{StaleKeys: make([]string, 0), Status: "none"}
	if strings.TrimSpace(wtPath) == "" {
		return out
	}
	ctxDir := filepath.Join(wtPath, contextDirName)
	raw, err := os.ReadFile(filepath.Join(ctxDir, contextFileName))
	if err != nil {
		return out
	}
	rawStr := string(raw)
	if !strings.Contains(rawStr, contextStartMarker) && !strings.Contains(rawStr, contextEndPrefix) {
		out.Status = "manual_only"
		out.SafeToAutoReference = true
		return out
	}
	out.HasManagedFile = true

	prefix, oldInner, suffix, expectedHash, state := parseManagedContextBlock(rawStr)
	hashOK := state == "ok" && shortContextSHA256(oldInner) == expectedHash
	hasManual := strings.TrimSpace(prefix) != "" || strings.TrimSpace(suffix) != ""
	if hashOK && strings.TrimSpace(oldInner) == "" {
		out.Status = "empty"
		out.SafeToAutoReference = hasManual
		return out
	}

	meta, metaFound := readContextMetaWithFound(ctxDir)
	if !hashOK {
		out.UnverifiedLegacy = true
	}
	if !metaFound {
		out.UnverifiedLegacy = true
		out.Status = "unverified"
		return out
	}
	if meta.MetaVersion >= 2 && meta.InnerSHA256 != "" && state == "ok" && fullContextSHA256(oldInner) != meta.InnerSHA256 {
		out.UnverifiedLegacy = true
	}

	active := make(map[string]ContextSnippet, len(catalog))
	for _, sn := range catalog {
		if !sn.IsExecutable() {
			continue
		}
		if k := KBSnippetKey(sn.Source, sn.ID); k != "" {
			active[k] = sn
		}
	}
	failed := failedSourcesFromWarnings(warnings)
	isSourceUnreachable := func(src string) bool {
		if failed[src] {
			return true
		}
		if src == "project_kb" && !projectIDQueried {
			return true
		}
		return false
	}

	entries := make([]contextWrittenItem, 0, max(len(meta.WrittenItems), len(meta.WrittenKeys)))
	if meta.MetaVersion >= 2 && len(meta.WrittenItems) > 0 {
		entries = append(entries, meta.WrittenItems...)
	} else {
		for _, k := range meta.WrittenKeys {
			src, id, _ := strings.Cut(k, ":")
			entries = append(entries, contextWrittenItem{Key: k, Source: src, ID: id})
		}
		if len(entries) == 0 && meta.MetaVersion < 2 {
			out.UnverifiedLegacy = true
		}
	}

	seenStale := make(map[string]bool)
	seenWritten := make(map[string]bool)
	for _, ent := range entries {
		k := strings.TrimSpace(ent.Key)
		if k == "" {
			continue
		}
		if !seenWritten[k] {
			seenWritten[k] = true
			out.WrittenKeys = append(out.WrittenKeys, k)
		}
		src := strings.TrimSpace(ent.Source)
		if src == "" {
			src, _, _ = strings.Cut(k, ":")
		}
		cur, ok := active[k]
		if !ok {
			if isSourceUnreachable(src) {
				out.UnreachableKeys = append(out.UnreachableKeys, k)
				continue
			}
			out.MissingKeys = append(out.MissingKeys, k)
			if !seenStale[k] {
				seenStale[k] = true
				out.StaleKeys = append(out.StaleKeys, k)
			}
			continue
		}
		out.ActiveWrittenCount++
		if strings.TrimSpace(ent.ContentSHA256) == "" {
			out.UnverifiedLegacy = true
			continue
		}
		if curDigest := snippetContentDigest(cur); curDigest != ent.ContentSHA256 {
			out.RevisedKeys = append(out.RevisedKeys, k)
			prevTitle := strings.TrimSpace(ent.Title)
			if prevTitle == "" {
				prevTitle = strings.TrimSpace(cur.Title)
			}
			prevContent := strings.TrimSpace(ent.Content)
			if prevContent == "" {
				prevContent = extractWrittenBodyFromInner(meta.LastInner, prevTitle)
			}
			out.RevisedItems = append(out.RevisedItems, ContextRevisedItem{
				Key:             k,
				Source:          src,
				ID:              strings.TrimSpace(ent.ID),
				Title:           strings.TrimSpace(cur.Title),
				PreviousTitle:   prevTitle,
				PreviousSummary: strings.TrimSpace(ent.Summary),
				PreviousContent: prevContent,
				PreviousVersion: ent.Version,
				PreviousSHA256:  strings.TrimSpace(ent.ContentSHA256),
				CurrentVersion:  cur.Version,
				CurrentSHA256:   curDigest,
			})
			if !seenStale[k] {
				seenStale[k] = true
				out.StaleKeys = append(out.StaleKeys, k)
			}
		}
	}

	out.HasWrittenHistory = len(out.WrittenKeys) > 0
	out.MissingCount = len(out.MissingKeys)
	out.RevisedCount = len(out.RevisedKeys)
	out.UnreachableCount = len(out.UnreachableKeys)
	out.StaleCount = len(out.StaleKeys)
	out.HasStale = out.StaleCount > 0

	switch {
	case out.HasStale:
		out.Status = "stale"
	case out.UnreachableCount > 0:
		out.Status = "unreachable"
	case out.UnverifiedLegacy:
		out.Status = "unverified"
	default:
		out.Status = "fresh"
		out.SafeToAutoReference = true
	}
	return out
}

// EvaluateWorktreeContextForLaunch re-verifies an existing .webuddy/context.md
// independently of whether the UI reloaded the KB catalog. Pure handwritten files
// and untouched fresh managed blocks are safe to auto-reference.
func EvaluateWorktreeContextForLaunch(ctx context.Context, svc *Service, wtPath, projectID string) (*ContextStaleStatus, string) {
	if strings.TrimSpace(wtPath) == "" {
		return &ContextStaleStatus{Status: "none"}, ""
	}
	ctxDir := filepath.Join(wtPath, contextDirName)
	raw, err := os.ReadFile(filepath.Join(ctxDir, contextFileName))
	if err != nil {
		return &ContextStaleStatus{Status: "none"}, ""
	}
	rawStr := string(raw)
	if !strings.Contains(rawStr, contextStartMarker) && !strings.Contains(rawStr, contextEndPrefix) {
		return &ContextStaleStatus{Status: "manual_only", SafeToAutoReference: true}, ""
	}

	prefix, oldInner, suffix, expectedHash, state := parseManagedContextBlock(rawStr)
	hashOK := state == "ok" && shortContextSHA256(oldInner) == expectedHash
	hasManual := strings.TrimSpace(prefix) != "" || strings.TrimSpace(suffix) != ""
	if hashOK && strings.TrimSpace(oldInner) == "" {
		return &ContextStaleStatus{Status: "empty", SafeToAutoReference: hasManual}, ""
	}

	meta, metaFound := readContextMetaWithFound(ctxDir)
	if !metaFound {
		st := &ContextStaleStatus{
			StaleKeys:        make([]string, 0),
			Status:           "unverified",
			UnverifiedLegacy: true,
		}
		return st, "当前工作区 .webuddy/context.md 尚未核验（缺少元数据），已跳过自动引用并直接启动助手。"
	}

	pid := firstNonEmptyStr(strings.TrimSpace(projectID), strings.TrimSpace(meta.ProjectID))
	// Fast path for auto-managed project rules written by AutoApplyEffectiveKnowledge.
	if meta.AutoManaged && hashOK && (meta.InnerSHA256 == "" || fullContextSHA256(oldInner) == meta.InnerSHA256) && pid != "" && svc != nil {
		bundle, err := svc.fetchEffectiveKnowledgeBundle(ctx, pid)
		if err != nil {
			return &ContextStaleStatus{Status: "unreachable", UnreachableCount: max(1, meta.MandatoryCount)},
				"暂时无法核验自动应用的项目规范（来源不可达或不支持），已跳过自动引用并直接启动助手。"
		}
		if bundle.Revision == meta.KnowledgeRevision {
			return &ContextStaleStatus{Status: "fresh", SafeToAutoReference: true}, ""
		}
		return &ContextStaleStatus{Status: "stale", HasStale: true, StaleCount: max(1, meta.SnippetCount)},
			"项目规范已有更新或撤销，请刷新后再启动助手。"
	}
	needsRemote := false
	checkKeys := meta.WrittenKeys
	if meta.MetaVersion >= 2 && len(meta.WrittenItems) > 0 {
		checkKeys = checkKeys[:0]
		for _, it := range meta.WrittenItems {
			checkKeys = append(checkKeys, it.Key)
		}
	}
	for _, k := range checkKeys {
		src, _, _ := strings.Cut(strings.TrimSpace(k), ":")
		if src != "git_kb" && src != "taste" {
			needsRemote = true
			break
		}
	}

	wtLocalOnly := false
	if svc != nil && svc.Worktrees != nil {
		if wt, ok := svc.Worktrees.Get(wtPath); ok && canonicalPath(wt.Path) == canonicalPath(wtPath) {
			wtLocalOnly = wt.LocalOnly
		}
	}

	var catalog []ContextSnippet
	var warnings []string
	if svc != nil {
		if wtLocalOnly {
			catalog, warnings = svc.aggregateKBWithScope(ctx, "", "", true)
		} else if needsRemote {
			catalog, warnings = svc.aggregateKB(ctx, pid, "")
		} else {
			catalog, warnings = svc.localKBSnippetsForProject(pid, "", false)
		}
	} else if needsRemote {
		warnings = []string{"shared_kb: unavailable", "project_kb: unavailable", "rules: unavailable"}
	}

	st := checkWorktreeContextStale(wtPath, pid != "" && !wtLocalOnly, catalog, warnings)
	if st.SafeToAutoReference {
		return st, ""
	}
	switch st.Status {
	case "stale":
		return st, "当前工作区 .webuddy/context.md 包含已撤销或已更新的旧规则，已跳过自动引用并直接启动助手。"
	case "unreachable":
		return st, "暂时无法核验 .webuddy/context.md 中的规则（来源不可达），已跳过自动引用并直接启动助手。"
	default:
		return st, "当前工作区 .webuddy/context.md 尚未核验（旧格式元数据或生成区已改动），已跳过自动引用并直接启动助手。"
	}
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

// extractWellBoundedManagedClear verifies that every managed start/end marker in existing
// is balanced, non-nested, properly terminated on its header line, and non-overlapping.
// When bounded, it strips all managed block contents and returns either an empty managed
// placeholder flanked by the untouched outside manual notes, or removeFile=true when no
// non-whitespace outside text exists.
func extractWellBoundedManagedClear(existing string) (cleaned string, preservedManual bool, removeFile bool, ok bool) {
	var prefix string
	var between []string
	var suffix string
	pos := 0
	count := 0
	for pos < len(existing) {
		relSi := strings.Index(existing[pos:], contextStartMarker)
		relEi := strings.Index(existing[pos:], contextEndPrefix)
		if relSi < 0 {
			if relEi >= 0 {
				return "", false, false, false
			}
			suffix = existing[pos:]
			break
		}
		if relEi >= 0 && relEi < relSi {
			return "", false, false, false
		}
		si := pos + relSi
		if count == 0 {
			prefix = existing[:si]
		} else {
			between = append(between, existing[pos:si])
		}
		afterStart := si + len(contextStartMarker)
		nlRel := strings.IndexByte(existing[afterStart:], '\n')
		if nlRel < 0 {
			return "", false, false, false
		}
		startRest := existing[afterStart : afterStart+nlRel]
		if strings.Contains(startRest, contextStartMarker) || strings.Contains(startRest, contextEndPrefix) {
			return "", false, false, false
		}
		if !strings.HasSuffix(strings.TrimRight(startRest, "\r"), "-->") {
			return "", false, false, false
		}
		bodyStart := afterStart + nlRel + 1
		nextSi := strings.Index(existing[bodyStart:], contextStartMarker)
		nextEndPrefix := strings.Index(existing[bodyStart:], contextEndPrefix)
		if nextEndPrefix < 0 {
			return "", false, false, false
		}
		if nextSi >= 0 && nextSi < nextEndPrefix {
			return "", false, false, false
		}
		ei := bodyStart + nextEndPrefix
		if !strings.HasPrefix(existing[ei:], contextEndMarker) {
			return "", false, false, false
		}
		count++
		pos = ei + len(contextEndMarker)
	}
	if count == 0 {
		return "", false, false, false
	}
	hasOut := strings.TrimSpace(prefix) != "" || strings.TrimSpace(suffix) != ""
	for _, b := range between {
		if strings.TrimSpace(b) != "" {
			hasOut = true
			break
		}
	}
	if !hasOut {
		return "", false, true, true
	}
	return prefix + wrapManagedContextBlock("") + strings.Join(between, "") + suffix, true, false, true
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

func reconcileContextForPreserveAndReplace(existing, newInner, prevInner string) string {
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
	if prevInner != "" {
		addKnown(prevInner)
	}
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
		out.WriteString("\n\n## 历史人工修改内容（已归档，不再作为自动更新区）\n\n> 以下为恢复前位于自动生成区的历史归档内容，仅供人工核对，不再作为当前生效规则；原文件已完整备份。\n\n")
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
	wtPath, wtProjectID, wtLocalOnly, sess, err := resolveContextTarget(wtMgr, ptyMgr, req)
	if err != nil {
		return nil, err
	}
	if err := validateContextTargetProjectScope(req.ProjectID, wtProjectID, wtLocalOnly, req.Clear, req.Snippets); err != nil {
		return nil, err
	}

	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		mode = "safe"
	}
	switch mode {
	case "safe", "append", "preserve_and_replace", "backup_and_replace", "clear_managed_only", "replace":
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

	currentSHA := ""
	if exists {
		currentSHA = fullContextSHA256(existing)
	}
	if req.ExpectedExistingExists != nil && *req.ExpectedExistingExists != exists {
		if *req.ExpectedExistingExists && !exists {
			return nil, &ContextConflictError{
				Code:           "context_file_changed_since_preview",
				Reason:         "context_file_deleted_since_preview",
				Message:        "文件已在别处变化（.webuddy/context.md 已被删除），本次未修改；请重新发起操作。",
				ExistingExists: false,
				ExistingSHA256: "",
				AllowedModes:   []string{},
			}
		}
		if !*req.ExpectedExistingExists && exists {
			return nil, &ContextConflictError{
				Code:            "context_file_changed_since_preview",
				Reason:          "context_file_created_since_preview",
				Message:         "检测到 .webuddy/context.md 已在别处新建，本次未修改；请重新发起操作。",
				ExistingExists:  true,
				ExistingPreview: truncateRunes(existing, 1200),
				ExistingSHA256:  currentSHA,
				AllowedModes:    []string{},
			}
		}
	}
	if exp := strings.TrimSpace(req.ExpectedExistingSHA256); exp != "" && (!exists || exp != currentSHA) {
		if !exists {
			return nil, &ContextConflictError{
				Code:           "context_file_changed_since_preview",
				Reason:         "context_file_deleted_since_preview",
				Message:        "文件已在别处变化（.webuddy/context.md 已被删除），本次未修改；请重新发起操作。",
				ExistingExists: false,
				ExistingSHA256: "",
				AllowedModes:   []string{},
			}
		}
		if strings.TrimSpace(existing) == "" {
			return nil, &ContextConflictError{
				Code:            "context_file_changed_since_preview",
				Reason:          "context_file_emptied_since_preview",
				Message:         "文件已在别处变化（.webuddy/context.md 已被清空为空白），本次未修改；请重新发起操作。",
				ExistingExists:  true,
				ExistingPreview: existing,
				ExistingSHA256:  currentSHA,
				AllowedModes:    []string{},
			}
		}
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)
	inner := ""
	requested := 0
	mounted := 0
	var mountedSnippets []ContextSnippet
	if !req.Clear {
		inner, requested, mountedSnippets = renderContextPackMarkdownMounted(req, nowStr)
		mounted = len(mountedSnippets)
	}

	var finalContent string
	preservedManual := false
	backupPath := ""
	removeFile := false

	if !exists || strings.TrimSpace(existing) == "" {
		if req.Clear {
			if !exists {
				return &MaterializeContextResult{
					ContextFilePath: ctxFile,
					Cleared:         false,
					NoManagedBlock:  true,
					FileModified:    false,
					UpdatedAt:       nowStr,
				}, nil
			}
			removeFile = true
		} else {
			finalContent = wrapManagedContextBlock(inner) + "\n"
		}
	} else {
		prefix, oldInner, suffix, expectedHash, state := parseManagedContextBlock(existing)
		safeManaged := state == "ok" && shortContextSHA256(oldInner) == expectedHash
		hasManual := strings.TrimSpace(prefix) != "" || strings.TrimSpace(suffix) != ""
		hasEndPrefix := strings.Contains(existing, contextEndPrefix)
		markerCount := max(strings.Count(existing, contextStartMarker), strings.Count(existing, contextEndPrefix))
		prevInner := readContextMeta(ctxDir).LastInner
		var cleanedClear string
		var clearHasOut, clearRemoveFile, bounded bool
		if req.Clear {
			cleanedClear, clearHasOut, clearRemoveFile, bounded = extractWellBoundedManagedClear(existing)
		}

		buildConflictError := func(code, reason, msg string) *ContextConflictError {
			var allowed []string
			resolved := ""
			if req.Clear {
				if bounded {
					allowed = []string{"clear_managed_only", "backup_and_replace"}
					if clearRemoveFile {
						resolved = "（清空生成区后文件无外部手写内容，将备份原文件并移除 .webuddy/context.md）"
					} else {
						resolved = truncateRunes(cleanedClear, 2400)
					}
				} else {
					allowed = []string{"backup_and_replace"}
				}
			} else if state == "none" {
				allowed = []string{"append", "backup_and_replace"}
				resolved = truncateRunes(buildAppendContext(existing, inner), 2400)
			} else {
				allowed = []string{"preserve_and_replace", "backup_and_replace"}
				resolved = truncateRunes(reconcileContextForPreserveAndReplace(existing, inner, prevInner), 2400)
			}
			return &ContextConflictError{
				Code:            code,
				Reason:          reason,
				Message:         msg,
				ExistingPreview: truncateRunes(existing, 1200),
				ResolvedPreview: resolved,
				ExistingSHA256:  currentSHA,
				ExistingExists:  true,
				AllowedModes:    allowed,
				MarkerCount:     markerCount,
			}
		}

		if exp := strings.TrimSpace(req.ExpectedExistingSHA256); exp != "" && exp != currentSHA {
			return nil, buildConflictError(
				"context_file_changed_since_preview",
				"context_file_changed_since_preview",
				"检测到 .webuddy/context.md 在预览后已被外部修改，已取消本次写入，请重新核对最新预览后再确认。",
			)
		}

		unmarkedClearNoop := func() *MaterializeContextResult {
			return &MaterializeContextResult{
				ContextFilePath: ctxFile,
				PreservedManual: true,
				Cleared:         false,
				NoManagedBlock:  true,
				FileModified:    false,
				CharCount:       len([]rune(existing)),
				UpdatedAt:       nowStr,
			}
		}

		switch mode {
		case "safe":
			if req.Clear && state == "none" && !hasEndPrefix {
				return unmarkedClearNoop(), nil
			}
			if !safeManaged {
				if req.Clear {
					if !bounded {
						return nil, buildConflictError(
							"",
							"unbounded_markers_for_clear",
							"检测到 .webuddy/context.md 的标记区块未成对闭合或存在嵌套/异常，无法安全识别并仅清空生成区。默认已保留原文件；若需继续，仅支持「备份并移走整份文件」。",
						)
					}
					reason := "managed_block_modified"
					if state == "malformed" {
						reason = "malformed_markers"
					}
					return nil, buildConflictError(
						"",
						reason,
						"检测到 .webuddy/context.md 的自动生成区存在手动修改或重复区块。默认已保留原文件；可选择「备份并仅清空生成区」（保留区外手写备注），或「备份并移走整份文件」。",
					)
				}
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
				return nil, buildConflictError("", "clear_requires_replace_or_backup", "安全清空无法使用追加模式，请选择「备份并仅清空生成区」或「备份并移走整份文件」。")
			}
			if state != "none" || hasEndPrefix {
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
				return nil, buildConflictError("", "clear_requires_replace_or_backup", "安全清空无法使用保留重建模式，请选择「备份并仅清空生成区」或「备份并移走整份文件」。")
			}
			backupPath, err = writeContextBackup(ctxDir, existing)
			if err != nil {
				return nil, err
			}
			finalContent = reconcileContextForPreserveAndReplace(existing, inner, prevInner)
			preservedManual = true
		case "clear_managed_only":
			if !req.Clear {
				return nil, fmt.Errorf("mode clear_managed_only requires clear=true")
			}
			if state == "none" && !hasEndPrefix {
				return unmarkedClearNoop(), nil
			}
			if !bounded {
				return nil, buildConflictError(
					"",
					"unbounded_markers_for_clear",
					"当前 .webuddy/context.md 的标记未成对闭合或存在嵌套，无法仅清空生成区。默认已保留原文件；仅支持「备份并移走整份文件」。",
				)
			}
			backupPath, err = writeContextBackup(ctxDir, existing)
			if err != nil {
				return nil, err
			}
			if clearRemoveFile {
				removeFile = true
			} else {
				finalContent = cleanedClear
				preservedManual = clearHasOut
			}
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
			FileModified:    true,
			UpdatedAt:       nowStr,
		}, nil
	}

	if err := os.MkdirAll(ctxDir, 0o755); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(ctxFile, []byte(finalContent), 0o600); err != nil {
		return nil, err
	}
	if req.Clear {
		mountedSnippets = nil
	}
	writeContextMetaWithItems(ctxDir, firstNonEmptyStr(strings.TrimSpace(req.ProjectID), wtProjectID), mountedSnippets, finalContent, inner, nowStr)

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
		FileModified:      true,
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
	inner, total, mounted := renderContextPackMarkdownMounted(req, nowStr)
	return inner, total, len(mounted)
}

func renderContextPackMarkdownMounted(req MaterializeContextRequest, nowStr string) (string, int, []ContextSnippet) {
	var b strings.Builder
	b.WriteString("# Webuddy Embedded Knowledge Context\n\n")
	b.WriteString(fmt.Sprintf("> Generated locally by Webuddy Companion at %s (Zero-MCP direct mount)\n\n", nowStr))

	if note := strings.TrimSpace(req.ExtraNote); note != "" {
		b.WriteString("## Task Directive\n\n" + redactSecrets(note) + "\n\n")
	}

	if len(req.Snippets) == 0 {
		return b.String(), 0, nil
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
			return b.String(), len(unique), unique[:i]
		}
		b.WriteString(section.String())
	}
	return b.String(), len(unique), unique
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
