package companion

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func writeOutcomeFile(t *testing.T, dir, path, content string) {
	t.Helper()
	name := filepath.Join(dir, path)
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestOutcomeWorkspace(t *testing.T) {
	dir := initTempGitRepo(t)
	writeOutcomeFile(t, dir, "README.md", "pre-existing")
	writeOutcomeFile(t, dir, "old.txt", "untouched")
	writeOutcomeFile(t, dir, ".webuddy/input", "context")
	if err := runGit(t.Context(), dir, "add", "README.md"); err != nil {
		t.Fatal(err)
	}
	base := CaptureWorkspaceBaseline(dir)
	if base == nil || base.Head == "" || len(base.Dirty) != 2 {
		t.Fatal(base)
	}
	writeOutcomeFile(t, dir, ".webuddy/output", "more")
	writeOutcomeFile(t, dir, "报告 1.md", "added")
	if err := runGit(t.Context(), dir, "add", "报告 1.md"); err != nil {
		t.Fatal(err)
	}
	// Advance only the disposable fixture's HEAD, including the user's staged file.
	tree, err := gitOutput(t.Context(), dir, "write-tree")
	if err != nil {
		t.Fatal(err)
	}
	next, err := gitOutput(t.Context(), dir, "commit-tree", strings.TrimSpace(tree), "-p", base.Head, "-m", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := runGit(t.Context(), dir, "update-ref", "HEAD", strings.TrimSpace(next)); err != nil {
		t.Fatal(err)
	}
	files := DiffWorkspaceSinceBaseline(dir, base)
	if len(files) != 1 || files[0].Path != "报告 1.md" || files[0].Change != "added" {
		t.Fatal(files)
	}
	writeOutcomeFile(t, dir, "old.txt", "edited during run")
	writeOutcomeFile(t, dir, "new/doc.pdf", "new")
	files = DiffWorkspaceSinceBaseline(dir, base)
	if len(files) != 3 || files[0].Path != "new/doc.pdf" || files[1].Change != "modified" {
		t.Fatal(files)
	}
}

func TestOutcomeTerminal(t *testing.T) {
	raw := "\x1b]0;noise\x07\x1b]8;;hidden\x1b\\⠋ Working...\r\n20%\r\x1b[32m结果X\b完成\x1b[0m\r\nBearer abcdefghijkl"
	if clean := CleanTerminalText([]byte(raw)); clean != "结果完成\nBearer [REDACTED]" {
		t.Fatalf("%q", clean)
	}
	if len([]rune(CleanTerminalText([]byte(strings.Repeat("字", 2000))))) != 1800 {
		t.Fatal("tail")
	}
	for _, line := range []string{"[y/N]", "(y/n)", "Approve", "Allow", "confirm", "请输入路径", "请选择", "Do you want to continue?", "Proceed?"} {
		s := &PTYSession{lastOutputAt: time.Now(), ring: []byte(line)}
		if s.Summary().State != "working" {
			t.Fatal(line)
		}
		s.lastOutputAt = time.Now().Add(-3500 * time.Millisecond)
		if s.Summary().State != "needs_input" {
			t.Fatal(line)
		}
		s.SnapshotOutput()[0] = 'X'
		if string(s.ring) != line {
			t.Fatal("shared buffer")
		}
		s.ring = append(s.ring, []byte("\r\nRunning tests")...)
		s.lastOutputAt = time.Now().Add(-time.Minute)
		if s.Summary().State != "working" {
			t.Fatal("stale prompt")
		}
	}
}

func outcomeEntries(t *testing.T, u *loopUpstream) []domain.WorkItemEntry {
	t.Helper()
	var out []domain.WorkItemEntry
	for _, line := range strings.Split(u.log(), "\n") {
		if body, ok := strings.CutPrefix(line, "POST /api/v1/work-items/t/entries "); ok {
			var entry domain.WorkItemEntry
			if err := json.Unmarshal([]byte(body), &entry); err != nil {
				t.Fatal(err)
			}
			out = append(out, entry)
		}
	}
	return out
}

func TestOutcomePTYExit(t *testing.T) {
	for _, tc := range []struct {
		status, kind, text string
		code               int
	}{
		{"review", domain.WorkItemEntryKindHandoff, "修复完成", 0}, {"failed", domain.WorkItemEntryKindComment, "发生错误", 2}, {"stopped", domain.WorkItemEntryKindComment, "", 0}, {"waiting_input", domain.WorkItemEntryKindComment, "Proceed?", 0},
	} {
		t.Run(tc.status, func(t *testing.T) {
			l, state, u := loopFixture(t)
			dir := state.WorkspacePath
			if err := runGit(t.Context(), dir, "init"); err != nil {
				t.Fatal(err)
			}
			s := &PTYSession{id: "a", topicID: "t", worktreePath: dir, baseline: CaptureWorkspaceBaseline(dir), ring: []byte(tc.text)}
			if tc.status != "waiting_input" {
				writeOutcomeFile(t, dir, "new.md", "hello")
			}
			if tc.status == "stopped" {
				s.Close()
			}
			var wg sync.WaitGroup
			for range 4 {
				wg.Go(func() { l.svc.HandlePTYExit(t.Context(), s, tc.code) })
			}
			wg.Wait()
			entries := outcomeEntries(t, u)
			var o TaskOutcome
			if len(entries) != 1 || entries[0].Kind != tc.kind || json.Unmarshal([]byte(entries[0].MetaJSON), &o) != nil || o.Status != tc.status || o.EventID != "pty:a:exit" || tc.status != "waiting_input" && (len(o.Files) != 1 || !strings.Contains(entries[0].BodyMarkdown, "new.md")) {
				t.Fatal(u.log())
			}
		})
	}
}

func outcomeLoopEvents(t *testing.T, u *loopUpstream) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, entry := range outcomeEntries(t, u) {
		if entry.MetaJSON == "" {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(entry.MetaJSON), &ev); err != nil {
			t.Fatal(err)
		}
		if ev["kind"] == "outcome" {
			out = append(out, ev)
		}
	}
	return out
}

func TestOutcomeLoopReceipt(t *testing.T) {
	for _, accept := range []bool{false, true} {
		l, s, u := loopFixture(t)
		s.RequireHumanAcceptance = accept
		if err := runGit(t.Context(), s.WorkspacePath, "init"); err != nil {
			t.Fatal(err)
		}
		l.run = func(_ context.Context, s CollabLoopState) (string, error) {
			return "生成报告", os.WriteFile(filepath.Join(s.WorkspacePath, "report.md"), []byte("ok"), 0600)
		}
		if _, err := l.StartLoop(s); err != nil {
			t.Fatal(err)
		}
		want := "done"
		if accept {
			want = "waiting_human"
		}
		end := loopIdle(t, l, want)
		events := outcomeLoopEvents(t, u)
		if end.ExecutionOutput != "生成报告" || end.LastEvidence != "passed" || len(events) != 1 {
			t.Fatalf("accept=%v end=%+v events=%d log=%s", accept, end, len(events), u.log())
		}
		ev := events[0]
		files, _ := ev["files"].([]any)
		checks, _ := ev["checks"].([]any)
		if ev["kind"] != "outcome" || ev["source"] != "loop" || ev["status"] != "review" ||
			ev["summary"] != "生成报告" || !strings.Contains(ev["detail"].(string), "passed") ||
			ev["eventId"] == "" || len(files) != 1 || len(checks) != 1 {
			t.Fatalf("unexpected loop-event payload: %#v", ev)
		}
	}
}

func TestOutcomePreviewAndEntry(t *testing.T) {
	l, s, u := loopFixture(t)
	h := NewServer(l.svc)
	dir := s.WorkspacePath
	writeOutcomeFile(t, dir, "a/报告.md", strings.Repeat("a", previewLimit-1)+"好")
	writeOutcomeFile(t, dir, "bad.bin", "hello\x00")
	writeOutcomeFile(t, dir, "invalid", "\xff")
	writeOutcomeFile(t, dir, ".env", "blocked")
	outside := t.TempDir()
	writeOutcomeFile(t, outside, "file", "outside")
	for name, target := range map[string]string{"alias": ".env", "escape": outside} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/work-items/t/artifact-preview?workspacePath="+url.QueryEscape(outside)+"&path="+url.QueryEscape(path), nil))
		return w
	}
	for _, path := range []string{".git/config", "../file", "/etc/hosts", "a/../file", ".env", ".ENV.prod", "secret.md", "a/toKen.txt", "a.pem", "foo.KEY", "alias", "escape/file", "bad.bin", "invalid", "file", ""} {
		if w := get(path); w.Code < 400 || w.Code >= 500 {
			t.Fatal(path, w.Code)
		}
	}
	var out struct {
		OK, Truncated       bool
		Name, Content, Path string
		Size                int
	}
	w := get("a/报告.md")
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || !out.OK || !out.Truncated || out.Size != previewLimit+2 || len(out.Content) != previewLimit-1 || out.Name != "报告.md" {
		t.Fatal(w.Code, out.Size, len(out.Content))
	}
	req := httptest.NewRequest("POST", "/api/v1/work-items/t/entries", strings.NewReader(`{"kind":"handoff","metaJson":"{\"schemaVersion\":1}"}`))
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if entries := outcomeEntries(t, u); w.Code != 201 || len(entries) != 1 || entries[0].MetaJSON != `{"schemaVersion":1}` {
		t.Fatal(w.Code, w.Body.String(), u.log())
	}
}

func TestOutcomeExitCallback(t *testing.T) {
	l, state, u := loopFixture(t)
	m := l.svc.PTYs
	s := &PTYSession{id: "session", topicID: "t", worktreePath: state.WorkspacePath, ring: []byte("完成任务"), startedAt: time.Now()}
	m.sessions[s.id] = s
	state.Status = "running"
	state.ID = "managed"
	l.states = []CollabLoopState{state}
	m.OnSessionExit(s.id, "", 0)
	if s.exitFiles != nil {
		t.Fatal("loop owns this exit")
	}
	state.Status = "done"
	state.UpdatedAt = time.Now()
	l.states = []CollabLoopState{state}
	m.OnSessionExit(s.id, "", 0)
	if s.exitFiles != nil {
		t.Fatal("loop already reported this exit")
	}
	independent := &PTYSession{id: "new", topicID: "t", worktreePath: state.WorkspacePath, ring: []byte("完成任务"), startedAt: state.UpdatedAt.Add(time.Second)}
	m.sessions[independent.id] = independent
	m.OnSessionExit(independent.id, "", 0)
	for until := time.Now().Add(3 * time.Second); time.Now().Before(until); {
		if entries := outcomeEntries(t, u); len(entries) > 0 {
			if len(entries) != 1 || !strings.Contains(entries[0].MetaJSON, "pty:new:exit") {
				t.Fatal(entries)
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal(u.log())
}
