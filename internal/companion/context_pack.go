package companion

import (
	"context"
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
	maxSnippetBodyRunes  = 1200
	mcpSchemaOverheadTok = 4500
	mcpRoundtripOverhead = 900
)

// ContextSnippet is a selectable unit of team knowledge, rules, or personal taste
// ready to be embedded directly into a local worktree without MCP roundtrips.
type ContextSnippet struct {
	ID       string   `json:"id"`
	Source   string   `json:"source"` // shared_kb | project_kb | rule | taste
	Category string   `json:"category,omitempty"`
	Title    string   `json:"title"`
	Summary  string   `json:"summary,omitempty"`
	Content  string   `json:"content"`
	Tags     []string `json:"tags,omitempty"`
}

// MaterializeContextRequest configures writing .webuddy/context.md and optional TUI prompt injection.
type MaterializeContextRequest struct {
	WorktreeID      string           `json:"worktreeId,omitempty"`
	WorktreePath    string           `json:"worktreePath,omitempty"`
	Snippets        []ContextSnippet `json:"snippets"`
	InjectSessionID string           `json:"injectSessionId,omitempty"`
	ExtraNote       string           `json:"extraNote,omitempty"`
}

// MaterializeContextResult reports where context was mounted and token savings vs MCP.
type MaterializeContextResult struct {
	ContextFilePath   string `json:"contextFilePath"`
	SnippetCount      int    `json:"snippetCount"`
	CharCount         int    `json:"charCount"`
	EstimatedTokens   int    `json:"estimatedTokens"`
	MCPBaselineTokens int    `json:"mcpBaselineTokens"`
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

var ErrSessionWorktreeMismatch = errors.New("目标终端会话不属于当前工作区，已拦截注入")

// MaterializeContext writes a token-budgeted .webuddy/context.md inside the target worktree,
// ignores .webuddy/ in .git/info/exclude so git status stays clean, and optionally sends a
// short ~30-token activation pointer into a running PTY session.
func MaterializeContext(ctx context.Context, wtMgr *WorktreeManager, ptyMgr *PTYManager, req MaterializeContextRequest) (*MaterializeContextResult, error) {
	suppliedPath := strings.TrimSpace(req.WorktreePath)
	wtPath := suppliedPath
	resolved := false
	if req.WorktreeID != "" && wtMgr != nil {
		if wt, ok := wtMgr.Get(req.WorktreeID); ok {
			wtPath = wt.Path
			resolved = true
		}
	}
	sid := strings.TrimSpace(req.InjectSessionID)
	var sess *PTYSession
	if sid != "" {
		if ptyMgr == nil {
			return nil, errors.New("PTY manager unavailable")
		}
		var ok bool
		sess, ok = ptyMgr.Get(sid)
		if !ok {
			return nil, fmt.Errorf("target PTY session %q not found", sid)
		}
		session := sess.Summary()
		sessionPath := filepath.Clean(session.WorktreePath)
		// Path-only PTYs may bind by the registry's verified path.
		idMismatch := req.WorktreeID != "" && session.WorktreeID != req.WorktreeID && (session.WorktreeID != "" || !resolved)
		if idMismatch ||
			(suppliedPath != "" && filepath.Clean(suppliedPath) != sessionPath) ||
			(wtPath != "" && filepath.Clean(wtPath) != sessionPath) {
			return nil, ErrSessionWorktreeMismatch
		}
		if session.State == "exited" {
			return nil, errors.New("target PTY session has exited")
		}
	}
	if wtPath == "" {
		return nil, errors.New("worktreeId or worktreePath is required")
	}
	if info, err := os.Stat(wtPath); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("worktree directory not found: %s", wtPath)
	}

	if commonDir, err := gitCommonDir(ctx, wtPath); err == nil && commonDir != "" {
		_ = ensureGitExclude(commonDir, []string{".webuddy/", ".webuddy-handoff.md", ".webuddy-tmh-mcp.json"})
	}

	ctxDir := filepath.Join(wtPath, contextDirName)
	if err := os.MkdirAll(ctxDir, 0o755); err != nil {
		return nil, err
	}
	ctxFile := filepath.Join(ctxDir, contextFileName)
	markdown, mounted := renderContextPackMarkdown(req)
	if err := os.WriteFile(ctxFile, []byte(markdown), 0o600); err != nil {
		return nil, err
	}

	estTok := EstimateTokens(markdown)
	baseline := mcpSchemaOverheadTok + estTok + mounted*mcpRoundtripOverhead
	if len(req.Snippets) == 0 && strings.TrimSpace(req.ExtraNote) == "" {
		baseline = estTok
	}

	res := &MaterializeContextResult{
		ContextFilePath:   ctxFile,
		SnippetCount:      mounted,
		CharCount:         len([]rune(markdown)),
		EstimatedTokens:   estTok,
		MCPBaselineTokens: baseline,
	}

	if sess != nil {
		prompt := "请先阅读并严格遵循工作区 .webuddy/context.md 中已挂载的团队知识与个人品味规范，再继续当前任务。"
		if err := sess.Write([]byte(prompt + "\r")); err != nil {
			return nil, fmt.Errorf("inject into PTY session: %w", err)
		}
		res.InjectedSessionID = sid
		res.InjectPrompt = prompt
	}
	return res, nil
}

func renderContextPackMarkdown(req MaterializeContextRequest) (string, int) {
	var b strings.Builder
	b.WriteString("# Webuddy Embedded Knowledge Context\n\n")
	b.WriteString(fmt.Sprintf("> Generated locally by Webuddy Companion at %s (Zero-MCP direct mount)\n\n", time.Now().UTC().Format(time.RFC3339)))

	if note := strings.TrimSpace(req.ExtraNote); note != "" {
		b.WriteString("## Task Directive\n\n" + redactSecrets(note) + "\n\n")
	}

	if len(req.Snippets) == 0 {
		b.WriteString("_No knowledge snippets selected yet._\n")
		return b.String(), 0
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
			return b.String(), i
		}
		b.WriteString(section.String())
	}
	return b.String(), len(unique)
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
