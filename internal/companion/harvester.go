package companion

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// HarvestedMessage captures a single high-signal user/preference directive from a local session.
type HarvestedMessage struct {
	Role      string `json:"role"`
	Text      string `json:"text"`
	Timestamp string `json:"timestamp,omitempty"`
}

// HarvestedSession represents a read-only parsed session from a local AI tool or IDE.
type HarvestedSession struct {
	ID           string             `json:"id"`
	Source       string             `json:"source"` // claude | codex | cursor | workbuddy | companion
	Project      string             `json:"project,omitempty"`
	Title        string             `json:"title"`
	Path         string             `json:"path"`
	UpdatedAt    string             `json:"updatedAt"`
	MessageCount int                `json:"messageCount"`
	Messages     []HarvestedMessage `json:"messages"`
}

// HarvestSummary summarizes what local sessions were found across desktop & TUI agents.
type HarvestSummary struct {
	ScannedAt string             `json:"scannedAt"`
	Counts    map[string]int     `json:"counts"`
	Sessions  []HarvestedSession `json:"sessions"`
	Warnings  []string           `json:"warnings,omitempty"`
}

// HarvestOptions overrides default home paths for testing or custom installations.
type HarvestOptions struct {
	ClaudeDir      string
	CodexDir       string
	CursorDir      string
	WorkBuddyDir   string
	CompanionDir   string
	LimitPerSource int
}

type fileWithMtime struct {
	path  string
	mtime time.Time
}

var (
	reBearerSecret = regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._\-]{8,}`)
	reSkSecret     = regexp.MustCompile(`\b(sk-[A-Za-z0-9_\-]{12,}|ghp_[A-Za-z0-9]{16,}|gho_[A-Za-z0-9]{16,}|bind-[A-Za-z0-9_\-]{10,}|xoxb-[A-Za-z0-9\-]{12,})\b`)
	reJWTSecret    = regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{8,}\b`)
	reNoiseXML     = regexp.MustCompile(`(?s)<(system-reminder|command-message|local-command-caveat|environment_context)[^>]*>.*?</(system-reminder|command-message|local-command-caveat|environment_context)>`)
)

func redactSecrets(text string) string {
	text = reBearerSecret.ReplaceAllString(text, `${1}[REDACTED]`)
	text = reSkSecret.ReplaceAllString(text, `[REDACTED_TOKEN]`)
	text = reJWTSecret.ReplaceAllString(text, `[REDACTED_JWT]`)
	return text
}

func defaultHarvestOptions() HarvestOptions {
	home, _ := os.UserHomeDir()
	cursorDir := filepath.Join(home, "Library", "Application Support", "Cursor")
	switch runtime.GOOS {
	case "windows":
		if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
			cursorDir = filepath.Join(appData, "Cursor")
		} else {
			cursorDir = filepath.Join(home, "AppData", "Roaming", "Cursor")
		}
	case "linux":
		cursorDir = filepath.Join(home, ".config", "Cursor")
	}
	return HarvestOptions{
		ClaudeDir:      filepath.Join(home, ".claude"),
		CodexDir:       filepath.Join(home, ".codex"),
		CursorDir:      cursorDir,
		WorkBuddyDir:   filepath.Join(home, ".workbuddy"),
		CompanionDir:   HomeDir(),
		LimitPerSource: 25,
	}
}

// HarvestLocalSessions scans local Claude Code, Codex CLI, Cursor, WorkBuddy, and Companion TUI
// stores strictly read-only, redacting secrets before returning sessions.
func HarvestLocalSessions(opts *HarvestOptions) HarvestSummary {
	opt := defaultHarvestOptions()
	if opts != nil {
		if opts.ClaudeDir != "" {
			opt.ClaudeDir = opts.ClaudeDir
		}
		if opts.CodexDir != "" {
			opt.CodexDir = opts.CodexDir
		}
		if opts.CursorDir != "" {
			opt.CursorDir = opts.CursorDir
		}
		if opts.WorkBuddyDir != "" {
			opt.WorkBuddyDir = opts.WorkBuddyDir
		}
		if opts.CompanionDir != "" {
			opt.CompanionDir = opts.CompanionDir
		}
		if opts.LimitPerSource > 0 {
			opt.LimitPerSource = opts.LimitPerSource
		}
	}

	summary := HarvestSummary{
		ScannedAt: time.Now().UTC().Format(time.RFC3339),
		Counts: map[string]int{
			"claude":    0,
			"codex":     0,
			"cursor":    0,
			"workbuddy": 0,
			"companion": 0,
		},
		Sessions: []HarvestedSession{},
	}

	var warnMu []string
	collect := func(src string, items []HarvestedSession, err error) {
		if err != nil {
			warnMu = append(warnMu, fmt.Sprintf("%s: %v", src, err))
		}
		summary.Counts[src] = len(items)
		summary.Sessions = append(summary.Sessions, items...)
	}

	cs, cErr := harvestClaudeSessions(opt.ClaudeDir, opt.LimitPerSource)
	collect("claude", cs, cErr)

	xs, xErr := harvestCodexSessions(opt.CodexDir, opt.LimitPerSource)
	collect("codex", xs, xErr)

	us, uErr := harvestCursorWorkspaces(opt.CursorDir, opt.LimitPerSource)
	collect("cursor", us, uErr)

	ws, wErr := harvestWorkBuddyProfiles(opt.WorkBuddyDir)
	collect("workbuddy", ws, wErr)

	ps, pErr := harvestCompanionSessions(opt.CompanionDir, opt.LimitPerSource)
	collect("companion", ps, pErr)

	summary.Warnings = warnMu
	sort.Slice(summary.Sessions, func(i, j int) bool {
		return summary.Sessions[i].UpdatedAt > summary.Sessions[j].UpdatedAt
	})
	return summary
}

func harvestClaudeSessions(claudeDir string, limit int) ([]HarvestedSession, error) {
	projRoot := filepath.Join(claudeDir, "projects")
	if st, err := os.Stat(projRoot); err != nil || !st.IsDir() {
		return nil, nil
	}
	files := collectRecentFiles(projRoot, ".jsonl", limit)
	out := make([]HarvestedSession, 0, len(files))
	for _, fm := range files {
		msgs := parseClaudeJSONL(fm.path)
		if len(msgs) == 0 {
			continue
		}
		proj := filepath.Base(filepath.Dir(fm.path))
		out = append(out, HarvestedSession{
			ID:           "claude:" + strings.TrimSuffix(filepath.Base(fm.path), ".jsonl"),
			Source:       "claude",
			Project:      humanizeClaudeProject(proj),
			Title:        truncateRunes(msgs[0].Text, 56),
			Path:         fm.path,
			UpdatedAt:    fm.mtime.UTC().Format(time.RFC3339),
			MessageCount: len(msgs),
			Messages:     msgs,
		})
	}
	return out, nil
}

func parseClaudeJSONL(path string) []HarvestedMessage {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	var msgs []HarvestedMessage
	sc := newLineScanner(f)
	for sc.Scan() {
		var row struct {
			Type        string `json:"type"`
			IsSidechain bool   `json:"isSidechain"`
			Timestamp   string `json:"timestamp"`
			Message     struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &row) != nil {
			continue
		}
		if row.Type != "user" || row.IsSidechain {
			continue
		}
		txt := extractFlexibleText(row.Message.Content)
		txt = cleanUserText(txt)
		if txt == "" {
			continue
		}
		msgs = append(msgs, HarvestedMessage{Role: "user", Text: txt, Timestamp: row.Timestamp})
	}
	return msgs
}

func harvestCodexSessions(codexDir string, limit int) ([]HarvestedSession, error) {
	sessRoot := filepath.Join(codexDir, "sessions")
	if st, err := os.Stat(sessRoot); err != nil || !st.IsDir() {
		return nil, nil
	}
	files := collectRecentFiles(sessRoot, ".jsonl", limit)
	out := make([]HarvestedSession, 0, len(files))
	for _, fm := range files {
		msgs, cwd := parseCodexJSONL(fm.path)
		if len(msgs) == 0 {
			continue
		}
		proj := filepath.Base(cwd)
		if proj == "" || proj == "." {
			proj = "codex"
		}
		out = append(out, HarvestedSession{
			ID:           "codex:" + strings.TrimSuffix(filepath.Base(fm.path), ".jsonl"),
			Source:       "codex",
			Project:      proj,
			Title:        truncateRunes(msgs[0].Text, 56),
			Path:         fm.path,
			UpdatedAt:    fm.mtime.UTC().Format(time.RFC3339),
			MessageCount: len(msgs),
			Messages:     msgs,
		})
	}
	return out, nil
}

func parseCodexJSONL(path string) ([]HarvestedMessage, string) {
	f, err := os.Open(path)
	if err != nil {
		return nil, ""
	}
	defer f.Close()

	var msgs []HarvestedMessage
	var cwd string
	sc := newLineScanner(f)
	for sc.Scan() {
		var row struct {
			Type      string         `json:"type"`
			Timestamp string         `json:"timestamp"`
			Payload   map[string]any `json:"payload"`
		}
		if json.Unmarshal(sc.Bytes(), &row) != nil || row.Payload == nil {
			continue
		}
		switch row.Type {
		case "session_meta":
			if s := strField(row.Payload, "cwd"); s != "" {
				cwd = s
			}
		case "event_msg":
			if strField(row.Payload, "type") == "user_message" {
				if txt := cleanUserText(strField(row.Payload, "message", "text")); txt != "" {
					msgs = append(msgs, HarvestedMessage{Role: "user", Text: txt, Timestamp: row.Timestamp})
				}
			}
		case "response_item":
			if strField(row.Payload, "type") == "message" && strField(row.Payload, "role") == "user" {
				rawContent, _ := json.Marshal(row.Payload["content"])
				if txt := cleanUserText(extractFlexibleText(rawContent)); txt != "" {
					msgs = append(msgs, HarvestedMessage{Role: "user", Text: txt, Timestamp: row.Timestamp})
				}
			}
		}
	}
	return msgs, cwd
}

func harvestCursorWorkspaces(cursorDir string, limit int) ([]HarvestedSession, error) {
	wsRoot := filepath.Join(cursorDir, "User", "workspaceStorage")
	if st, err := os.Stat(wsRoot); err != nil || !st.IsDir() {
		return nil, nil
	}
	dbs := collectRecentFiles(wsRoot, ".vscdb", limit)
	var out []HarvestedSession
	for _, fm := range dbs {
		if filepath.Base(fm.path) != "state.vscdb" {
			continue
		}
		msgs := readCursorPromptsRO(fm.path)
		if len(msgs) == 0 {
			continue
		}
		proj := readCursorWorkspaceName(filepath.Dir(fm.path))
		out = append(out, HarvestedSession{
			ID:           "cursor:" + filepath.Base(filepath.Dir(fm.path)),
			Source:       "cursor",
			Project:      proj,
			Title:        truncateRunes(msgs[0].Text, 56),
			Path:         fm.path,
			UpdatedAt:    fm.mtime.UTC().Format(time.RFC3339),
			MessageCount: len(msgs),
			Messages:     msgs,
		})
	}
	return out, nil
}

func readCursorPromptsRO(dbPath string) []HarvestedMessage {
	// Open strictly read-only to never interfere with a running Cursor IDE.
	dsn := "file:" + dbPath + "?mode=ro&_pragma=query_only(1)"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return nil
	}
	if sqlDB, err := db.DB(); err == nil {
		defer sqlDB.Close()
	}

	var rawVal string
	row := db.Raw("SELECT value FROM ItemTable WHERE key = ? LIMIT 1", "aiService.prompts").Row()
	if err := row.Scan(&rawVal); err != nil || strings.TrimSpace(rawVal) == "" {
		return nil
	}
	var prompts []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal([]byte(rawVal), &prompts) != nil {
		return nil
	}
	msgs := make([]HarvestedMessage, 0, len(prompts))
	for _, p := range prompts {
		txt := cleanUserText(p.Text)
		if txt == "" {
			continue
		}
		msgs = append(msgs, HarvestedMessage{Role: "user", Text: txt})
	}
	return msgs
}

func readCursorWorkspaceName(wsDir string) string {
	raw, err := os.ReadFile(filepath.Join(wsDir, "workspace.json"))
	if err != nil {
		return "cursor"
	}
	var obj struct {
		Folder string `json:"folder"`
	}
	if json.Unmarshal(raw, &obj) != nil || obj.Folder == "" {
		return "cursor"
	}
	folder := strings.TrimPrefix(obj.Folder, "file://")
	return firstNonEmptyStr(filepath.Base(folder), "cursor")
}

func harvestWorkBuddyProfiles(workBuddyDir string) ([]HarvestedSession, error) {
	if st, err := os.Stat(workBuddyDir); err != nil || !st.IsDir() {
		return nil, nil
	}
	var out []HarvestedSession
	for _, name := range []string{"USER.md", "SOUL.md", "IDENTITY.md"} {
		p := filepath.Join(workBuddyDir, name)
		info, err := os.Stat(p)
		if err != nil || info.IsDir() {
			continue
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var msgs []HarvestedMessage
		for _, line := range strings.Split(string(raw), "\n") {
			txt := cleanUserText(strings.TrimLeft(line, "#-* "))
			if len([]rune(txt)) < 10 {
				continue
			}
			msgs = append(msgs, HarvestedMessage{Role: "user", Text: txt})
		}
		if len(msgs) == 0 {
			continue
		}
		out = append(out, HarvestedSession{
			ID:           "workbuddy:" + name,
			Source:       "workbuddy",
			Project:      "WorkBuddy Profile",
			Title:        "WorkBuddy " + name,
			Path:         p,
			UpdatedAt:    info.ModTime().UTC().Format(time.RFC3339),
			MessageCount: len(msgs),
			Messages:     msgs,
		})
	}
	return out, nil
}

func harvestCompanionSessions(companionDir string, limit int) ([]HarvestedSession, error) {
	sessRoot := filepath.Join(companionDir, "sessions")
	if st, err := os.Stat(sessRoot); err != nil || !st.IsDir() {
		return nil, nil
	}
	files := collectRecentFiles(sessRoot, ".jsonl", limit)
	out := make([]HarvestedSession, 0, len(files))
	for _, fm := range files {
		msgs, tool, wtPath := parseCompanionJSONL(fm.path)
		if len(msgs) == 0 {
			continue
		}
		proj := filepath.Base(wtPath)
		if proj == "" || proj == "." {
			proj = firstNonEmptyStr(tool, "companion")
		}
		out = append(out, HarvestedSession{
			ID:           "companion:" + strings.TrimSuffix(filepath.Base(fm.path), ".jsonl"),
			Source:       "companion",
			Project:      proj,
			Title:        truncateRunes(msgs[0].Text, 56),
			Path:         fm.path,
			UpdatedAt:    fm.mtime.UTC().Format(time.RFC3339),
			MessageCount: len(msgs),
			Messages:     msgs,
		})
	}
	return out, nil
}

func parseCompanionJSONL(path string) ([]HarvestedMessage, string, string) {
	f, err := os.Open(path)
	if err != nil {
		return nil, "", ""
	}
	defer f.Close()

	var msgs []HarvestedMessage
	var tool, wtPath string
	sc := newLineScanner(f)
	for sc.Scan() {
		var row struct {
			Type         string `json:"type"`
			Tool         string `json:"tool"`
			WorktreePath string `json:"worktreePath"`
			Text         string `json:"text"`
			TS           string `json:"ts"`
		}
		if json.Unmarshal(sc.Bytes(), &row) != nil {
			continue
		}
		switch row.Type {
		case "meta":
			tool = row.Tool
			wtPath = row.WorktreePath
		case "user":
			if txt := cleanUserText(row.Text); txt != "" {
				msgs = append(msgs, HarvestedMessage{Role: "user", Text: txt, Timestamp: row.TS})
			}
		}
	}
	return msgs, tool, wtPath
}

func collectRecentFiles(root, suffix string, limit int) []fileWithMtime {
	var all []fileWithMtime
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(d.Name(), suffix) {
			if info, iErr := d.Info(); iErr == nil {
				all = append(all, fileWithMtime{path: p, mtime: info.ModTime()})
			}
		}
		return nil
	})
	sort.Slice(all, func(i, j int) bool {
		return all[i].mtime.After(all[j].mtime)
	})
	if limit > 0 && len(all) > limit {
		all = all[:limit]
	}
	return all
}

func newLineScanner(r io.Reader) *bufio.Scanner {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	return sc
}

func extractFlexibleText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var arr []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &arr) == nil {
		var parts []string
		for _, item := range arr {
			if strings.TrimSpace(item.Text) != "" {
				parts = append(parts, item.Text)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func cleanUserText(s string) string {
	s = reNoiseXML.ReplaceAllString(s, " ")
	s = redactSecrets(s)
	s = strings.TrimSpace(s)
	if s == "" || strings.HasPrefix(s, "# AGENTS.md instructions") || strings.HasPrefix(s, "<INSTRUCTIONS>") {
		return ""
	}
	return s
}

func humanizeClaudeProject(slug string) string {
	parts := strings.Split(strings.Trim(slug, "-"), "-")
	if len(parts) == 0 {
		return slug
	}
	return parts[len(parts)-1]
}
