package companion

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/runner"
)

func TestServiceClientSwapRace(t *testing.T) {
	svc := testLocalService(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "{}") })
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 50 {
			if err := svc.UpdateConfig(svc.Config()); err != nil {
				t.Error(err)
			}
		}
	}()
	go func() {
		defer wg.Done()
		for range 50 {
			_ = svc.API()
			svc.SyncStatus(context.Background(), true)
		}
	}()
	wg.Wait()
}

func TestForcedSyncStatusCoalesces(t *testing.T) {
	svc := testLocalService(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"items":[{"id":"wi_1","status":"open"}],"total":1}`)
	})
	var calls atomic.Int32
	pollHook = func() { calls.Add(1) }
	defer func() { pollHook = nil }()
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if snap := svc.SyncStatus(t.Context(), true); snap.CollabRevision == "" {
				t.Errorf("%+v", snap)
			}
		})
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("polls: %d", calls.Load())
	}
}

func fakeGit(t *testing.T, script string) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte("#!/bin/sh\n"+script+"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
}

func TestRunGitTimeoutWithGrandchildHoldingPipe(t *testing.T) {
	fakeGit(t, "(sleep 30) &\nsleep 30")
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := runGit(ctx, "", "fetch"); err == nil || time.Since(start) >= 5*time.Second {
		t.Fatalf("elapsed %v: %v", time.Since(start), err)
	}
}

func TestGitOutputExcludesStderr(t *testing.T) {
	fakeGit(t, "echo warning >&2; echo abc123 refs/heads/main")
	out, err := gitOutput(t.Context(), "", "ls-remote")
	if err != nil || out != "abc123 refs/heads/main\n" {
		t.Fatalf("%q %v", out, err)
	}
}

func TestEnsureWorktreeConcurrentSameTicket(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	repo := initTempGitRepo(t)
	cfg := DefaultConfig()
	m, err := NewWorktreeManager(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	paths := make([]string, 8)
	for i := range paths {
		wg.Go(func() {
			e, err := m.EnsureWorktree(t.Context(), EnsureWorktreeRequest{RepoPath: repo, TicketID: "T-1"})
			if err != nil {
				t.Error(err)
				return
			}
			paths[i] = e.Path
		})
	}
	wg.Wait()
	for _, p := range paths {
		if p == "" || p != paths[0] {
			t.Fatalf("paths: %v", paths)
		}
	}
	out, err := gitOutput(t.Context(), repo, "worktree", "list", "--porcelain")
	if err != nil || strings.Count(out, "worktree ") != 2 {
		t.Fatalf("%s %v", out, err)
	}
}

func TestUpsertTasteAtomConcurrent(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			if _, err := UpsertTasteAtom(TasteAtom{Rule: fmt.Sprintf("rule %d", i)}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	atoms, err := LoadTasteStore()
	if err != nil || len(atoms) != 20 {
		t.Fatalf("atoms: %d %v", len(atoms), err)
	}
}

func TestSaveConfigAtomic(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	cfg := DefaultConfig()
	if err := SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			raw, err := os.ReadFile(ConfigPath())
			if err != nil || !json.Valid(raw) {
				t.Errorf("invalid config %v", err)
				return
			}
			select {
			case <-stop:
				return
			default:
			}
		}
	}()
	for i := range 50 {
		cfg.DefaultTUI = fmt.Sprint(i)
		if err := SaveConfig(cfg); err != nil {
			t.Error(err)
		}
	}
	close(stop)
	<-done
	if files, err := filepath.Glob(filepath.Join(HomeDir(), ".tmp-*")); err != nil || len(files) != 0 {
		t.Fatalf("%v %v", files, err)
	}
}

func TestEnvTokenNotPersisted(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_API_TOKEN", "env-tok")
	cfg, err := LoadConfig()
	if err != nil || cfg.APIToken != "env-tok" {
		t.Fatalf("load: %v", err)
	}
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = svc.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(ConfigPath())
	if err != nil || strings.Contains(string(raw), "env-tok") {
		t.Fatalf("env token persisted or read failed: %v", err)
	}
}

type delayedRunner struct{}

func (delayedRunner) Run(ctx context.Context) error {
	<-ctx.Done()
	time.Sleep(50 * time.Millisecond)
	return ctx.Err()
}

func TestRunnerBridgeStopStart(t *testing.T) {
	old := newRunnerDaemon
	defer func() { newRunnerDaemon = old }()
	newRunnerDaemon = func(runner.Config) (runnerDaemon, error) { return delayedRunner{}, nil }
	b := NewRunnerBridge()
	cfg := RunnerSettings{BootstrapToken: "test"}
	start := func() {
		if err := b.Start(cfg, "http://localhost"); err != nil {
			t.Fatal(err)
		}
	}
	start()
	b.Stop()
	start()
	defer b.Stop()
	time.Sleep(200 * time.Millisecond)
	if !b.Status(cfg).Running {
		t.Fatal("runner stopped after restart")
	}
}

func TestMaterializeContextBudget(t *testing.T) {
	req := MaterializeContextRequest{WorktreePath: t.TempDir()}
	for i := range 200 {
		req.Snippets = append(req.Snippets, ContextSnippet{Source: "rule", ID: fmt.Sprint(i), Content: strings.Repeat("规", 1200)})
	}
	req.Snippets = append([]ContextSnippet{req.Snippets[0]}, req.Snippets...)
	res, err := MaterializeContext(t.Context(), nil, nil, req)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(res.ContextFilePath)
	if err != nil || res.EstimatedTokens > 12500 || res.SnippetCount == 0 || strings.Count(string(raw), "## [rule]") != res.SnippetCount || !strings.Contains(string(raw), fmt.Sprintf("另有 %d 条", 200-res.SnippetCount)) {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestSyncStatusRefreshSkipsGit(t *testing.T) {
	svc := testLocalService(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"items":[{"id":"wi_1","status":"open"}],"total":1}`)
	})
	marker := filepath.Join(t.TempDir(), "git-called")
	t.Setenv("GIT_MARKER", marker)
	fakeGit(t, "touch \"$GIT_MARKER\"; exit 1")
	if err := os.MkdirAll(filepath.Join(svc.Config().GitKBLocalPath, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	svc.syncer.snapshot.KBSnippetCount = 7
	snap := svc.SyncStatus(t.Context(), false)
	if snap.CollabRevision == "" || snap.KBSnippetCount != 7 {
		t.Fatalf("%+v", snap)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("unexpected git invocation: %v", err)
	}
}

func TestStreamRejectsOversizeWithoutReplacingFile(t *testing.T) {
	dir := t.TempDir()
	writeKBTestFile(t, dir, "source", "original")
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err = collabWriteStream(root, "source", strings.NewReader("oversize"), 3); err == nil {
		t.Fatal("expected size error")
	}
	data, err := root.ReadFile("source")
	if err != nil || string(data) != "original" {
		t.Fatalf("%q %v", data, err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatalf("temporary file leaked: %v %v", files, err)
	}
}
