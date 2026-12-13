package companion

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeKBTestFile(t *testing.T, root, rel, body string) {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestGitKBList(t *testing.T) {
	root := filepath.Join(t.TempDir(), "kb")
	store := GitKBStore{cfg: Config{GitKBLocalPath: root}}
	if items, err := store.List(""); err != nil || items == nil || len(items) != 0 {
		t.Fatalf("missing: %+v %v", items, err)
	}
	writeKBTestFile(t, root, "README.md", "# KB\n")
	writeKBTestFile(t, root, ".git/hidden.md", "hidden")
	writeKBTestFile(t, root, ".private/hidden.md", "hidden")
	writeKBTestFile(t, root, "ops/deep/note.md", "---\ntitle: Deployment\ncategory: infra\nsummary: Reliable rollout\ntags: [Go, Linux]\n---\n# Ignored title\nUniqueBody")
	writeKBTestFile(t, root, "ops/fallback.md", "# Heading title\nbody")
	writeKBTestFile(t, root, "clean-name.md", "---\ntags: one, two\n---\nbody")
	items, err := store.List("")
	if err != nil || len(items) != 3 {
		t.Fatalf("list: %+v %v", items, err)
	}
	for _, q := range []string{"DEPLOYMENT", "INFRA", "ROLLOUT", "LINUX", "uniquebody"} {
		got, err := store.List(q)
		if err != nil || len(got) != 1 || got[0].ID != "git_kb:ops/deep/note.md" || got[0].Source != "git_kb" || len(got[0].Tags) != 2 {
			t.Fatalf("query %s: %+v %v", q, got, err)
		}
	}
	if items[0].Title != "clean name" || items[0].Category != "general" || len(items[0].Tags) != 2 || items[2].Title != "Heading title" || items[2].Category != "ops" {
		t.Fatalf("fallbacks: %+v", items)
	}
	writeKBTestFile(t, root, "README.md", "# Useful knowledge\nThis documentation contains useful team instructions.")
	if got, err := store.List(""); err != nil || len(got) != 4 {
		t.Fatalf("informative README: %+v %v", got, err)
	}
}

func TestGitKBPublishSync(t *testing.T) {
	ctx := context.Background()
	root := initTempGitRepo(t)
	remote := filepath.Join(t.TempDir(), "remote.git")
	for _, args := range [][]string{{"init", "--bare", remote}, {"remote", "add", "origin", remote}, {"push", "-u", "origin", "main"}} {
		if err := runGit(ctx, root, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Publishing must leave unrelated staged changes out of its commit.
	writeKBTestFile(t, root, "unrelated.txt", "user edit")
	if err := runGit(ctx, root, "add", "unrelated.txt"); err != nil {
		t.Fatal(err)
	}
	store := GitKBStore{cfg: Config{GitKBLocalPath: root}}
	res, err := store.Publish(ctx, GitKBPublishRequest{Title: "部署 Guide", Content: "Team knowledge body", Commit: true, CreateBranch: true, Push: true})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Pushed || res.CommitSHA == "" || !strings.HasPrefix(res.Branch, "kb/部署-guide-") {
		t.Fatalf("publish: %+v", res)
	}
	files, err := gitOutput(ctx, root, "-c", "core.quotepath=false", "show", "--pretty=", "--name-only", "HEAD")
	if err != nil || strings.TrimSpace(files) != res.RelativePath {
		t.Fatalf("commit files: %q %v", files, err)
	}
	second := GitKBStore{cfg: Config{GitKBRepoURL: remote, GitKBBranch: res.Branch, GitKBLocalPath: filepath.Join(t.TempDir(), "nested", "kb")}}
	synced, err := second.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if synced.HeadSHA != res.CommitSHA || synced.SnippetCount != 1 || synced.Snippets[0].Title != "部署 Guide" || synced.SyncedAt == "" {
		t.Fatalf("sync: %+v", synced)
	}
	// Exercise fetch/pull on an existing checkout as well as clone.
	if _, err := second.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	writeKBTestFile(t, second.cfg.GitKBLocalPath, res.RelativePath, "local edits")
	if dirty, err := second.Sync(ctx); err != nil || !dirty.Dirty || len(dirty.DirtyFiles) != 1 || dirty.DirtyFiles[0] != res.RelativePath {
		t.Fatalf("dirty sync: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(second.cfg.GitKBLocalPath, res.RelativePath))
	if err != nil || string(raw) != "local edits" {
		t.Fatalf("lost edits: %q %v", raw, err)
	}
}

func TestGitKBPublishRedactionAndValidation(t *testing.T) {
	ctx := context.Background()
	store := GitKBStore{cfg: Config{GitKBLocalPath: t.TempDir()}}
	for _, req := range []GitKBPublishRequest{{Title: " ", Content: "body"}, {Title: "title"}} {
		if _, err := store.Publish(ctx, req); err == nil {
			t.Fatal("expected validation error")
		}
	}
	secret := "sk-abcdefghijklmnopqrstuv"
	res, err := store.Publish(ctx, GitKBPublishRequest{Title: "Title " + secret, Summary: secret, Content: "Bearer abcdefghijklmnop " + secret, Category: "../../ops/../部署", Tags: []string{"go", secret}})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(res.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) || strings.Contains(res.FilePath, secret) || strings.Contains(string(raw), "abcdefghijklmnop") {
		t.Fatalf("secret leaked: %s", raw)
	}
	if !strings.HasPrefix(res.RelativePath, "ops/部署/") {
		t.Fatalf("unsafe category: %s", res.RelativePath)
	}
	items, err := store.List("")
	if err != nil || len(items) != 1 || !strings.Contains(items[0].Summary, "REDACTED") {
		t.Fatalf("roundtrip: %+v %v", items, err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(store.cfg.GitKBLocalPath, "escape")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Publish(ctx, GitKBPublishRequest{Title: "test", Content: "body", Category: "escape"}); err == nil {
		t.Fatal("expected symlink rejection")
	}
}

func TestGitKBConfig(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	cfg := DefaultConfig()
	if cfg.GitKBBranch != "main" || cfg.GitKBLocalPath != filepath.Join(HomeDir(), "team-kb") {
		t.Fatalf("defaults: %+v", cfg)
	}
	cfg.GitKBBranch, cfg.GitKBLocalPath = "", ""
	normalizeConfig(&cfg)
	if cfg.GitKBBranch != "main" || cfg.GitKBLocalPath != filepath.Join(HomeDir(), "team-kb") {
		t.Fatal("normalization")
	}
	t.Setenv("WEBUDDY_GIT_KB_REPO", "https://example.com/team.git")
	t.Setenv("WEBUDDY_GIT_KB_BRANCH", "knowledge")
	t.Setenv("WEBUDDY_GIT_KB_PATH", "~/kb-test")
	loaded, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.GitKBRepoURL != "https://example.com/team.git" || loaded.GitKBBranch != "knowledge" || loaded.GitKBLocalPath != expandHome("~/kb-test") {
		t.Fatalf("env: %+v", loaded)
	}
}

func TestGitKBConcurrentPublishRebaseRetryAndLsRemoteFastPath(t *testing.T) {
	ctx := context.Background()
	seed := initTempGitRepo(t)
	remote := filepath.Join(t.TempDir(), "team-kb.git")
	for _, args := range [][]string{{"init", "--bare", remote}, {"remote", "add", "origin", remote}, {"push", "-u", "origin", "main"}} {
		if err := runGit(ctx, seed, args...); err != nil {
			t.Fatal(err)
		}
	}
	devA := GitKBStore{cfg: Config{GitKBRepoURL: remote, GitKBBranch: "main", GitKBLocalPath: filepath.Join(t.TempDir(), "kb-a")}}
	devB := GitKBStore{cfg: Config{GitKBRepoURL: remote, GitKBBranch: "main", GitKBLocalPath: filepath.Join(t.TempDir(), "kb-b")}}
	if _, err := devA.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := devB.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	// Second sync with unchanged remote must hit ls-remote fast-path.
	fast, err := devB.Sync(ctx)
	if err != nil || !fast.Unchanged {
		t.Fatalf("expected ls-remote unchanged fast-path, got %+v err=%v", fast, err)
	}
	// Device A pushes to main; Device B (still on old HEAD) publishes concurrently without pulling first.
	resA, err := devA.Publish(ctx, GitKBPublishRequest{Title: "规则A", Category: "rules", Content: "时效 90 天", Commit: true, Push: true})
	if err != nil || !resA.Pushed || resA.Branch != "main" {
		t.Fatalf("devA publish: %+v err=%v", resA, err)
	}
	resB, err := devB.Publish(ctx, GitKBPublishRequest{Title: "规则B", Category: "rules", Content: "题别与题型分离", Commit: true, Push: true})
	if err != nil || !resB.Pushed || resB.Branch != "main" || resB.FallbackBranch {
		t.Fatalf("devB rebase-retry publish failed: %+v err=%v", resB, err)
	}
	// Device A syncs and must see both rules with zero conflicts.
	afterA, err := devA.Sync(ctx)
	if err != nil || afterA.Unchanged || afterA.SnippetCount != 2 {
		t.Fatalf("devA after sync: %+v err=%v", afterA, err)
	}
}

func TestGitKBFallbackBranchDoesNotWedgeSync(t *testing.T) {
	ctx := t.Context()
	seed := initTempGitRepo(t)
	remote := filepath.Join(t.TempDir(), "remote.git")
	for _, args := range [][]string{{"init", "--bare", remote}, {"remote", "add", "origin", remote}, {"push", "-u", "origin", "main"}} {
		if err := runGit(ctx, seed, args...); err != nil {
			t.Fatal(err)
		}
	}
	device := func() GitKBStore {
		store := GitKBStore{cfg: Config{GitKBRepoURL: remote, GitKBBranch: "main", GitKBLocalPath: filepath.Join(t.TempDir(), "kb")}}
		if _, err := store.Sync(ctx); err != nil {
			t.Fatal(err)
		}
		return store
	}
	a, b := device(), device()
	req := GitKBPublishRequest{Title: "同名规则", Content: "A", Commit: true, Push: true}
	if r, err := a.Publish(ctx, req); err != nil || !r.Pushed {
		t.Fatalf("A: %+v %v", r, err)
	}
	req.Content = "B"
	r, err := b.Publish(ctx, req)
	if err != nil || !r.FallbackBranch || !r.Pushed {
		t.Fatalf("B: %+v %v", r, err)
	}
	res, err := b.Sync(ctx)
	if err != nil || res.SnippetCount != 1 || !strings.HasSuffix(res.Snippets[0].Content, "\nA") {
		t.Fatalf("sync: %+v %v", res, err)
	}
	branch, err := gitOutput(ctx, b.cfg.GitKBLocalPath, "branch", "--show-current")
	if err != nil || strings.TrimSpace(branch) != "main" {
		t.Fatalf("branch: %s %v", branch, err)
	}
	ref, err := gitOutput(ctx, b.cfg.GitKBLocalPath, "ls-remote", "origin", r.Branch)
	if err != nil || !strings.Contains(ref, r.CommitSHA) {
		t.Fatalf("fallback: %s %v", ref, err)
	}
}

func TestSyncDirtyTreeIsNonFatal(t *testing.T) {
	store := GitKBStore{cfg: Config{GitKBLocalPath: initTempGitRepo(t), GitKBRepoURL: "file:///unreachable"}}
	r, err := store.Publish(t.Context(), GitKBPublishRequest{Title: "未提交", Content: "draft", Commit: false})
	if err != nil {
		t.Fatal(err)
	}
	res, err := store.Sync(t.Context())
	if err != nil || !res.Dirty || len(res.DirtyFiles) != 1 || res.DirtyFiles[0] != r.RelativePath {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestGitKBListToleratesBadFrontmatter(t *testing.T) {
	root := t.TempDir()
	store := GitKBStore{cfg: Config{GitKBLocalPath: root}}
	bad := "---\ntitle: [unclosed\n---\nbody"
	writeKBTestFile(t, root, "a.md", "# Valid")
	writeKBTestFile(t, root, "b.md", bad)
	writeKBTestFile(t, root, "large.md", strings.Repeat("a", 1<<20+1))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 6 {
			if _, err := store.Sync(t.Context()); err != nil {
				t.Error(err)
			}
		}
	}()
	for range 6 {
		items, err := store.List("")
		if err != nil || len(items) != 2 || items[1].Content != bad {
			t.Errorf("list: %v %v", items, err)
		}
	}
	<-done
	_, warnings, err := store.list("")
	if err != nil || len(warnings) != 2 {
		t.Fatalf("warnings: %v %v", warnings, err)
	}
}

func TestGitKBPublishDedup(t *testing.T) {
	root := initTempGitRepo(t)
	store := GitKBStore{cfg: Config{GitKBLocalPath: root}}
	req := GitKBPublishRequest{Title: "Same", Category: "rules", Content: "rule", Commit: true}
	first, err := store.Publish(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	count := func() string {
		n, err := gitOutput(t.Context(), root, "rev-list", "--count", "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := count()
	second, err := store.Publish(t.Context(), req)
	if err != nil || !second.Deduplicated || first.FilePath != second.FilePath || count() != before {
		t.Fatalf("%+v %v", second, err)
	}
	files, err := os.ReadDir(filepath.Join(root, "rules"))
	if err != nil || len(files) != 1 {
		t.Fatalf("%v %v", files, err)
	}
}

func TestGitKBPublishDedupRetriesUnpushedCommit(t *testing.T) {
	ctx := t.Context()
	remote := filepath.Join(t.TempDir(), "remote.git")
	if err := runGit(ctx, t.TempDir(), "init", "--bare", remote); err != nil {
		t.Fatal(err)
	}
	seed := initTempGitRepo(t)
	if err := runGit(ctx, seed, "remote", "add", "origin", remote); err != nil {
		t.Fatal(err)
	}
	if err := runGit(ctx, seed, "push", "-u", "origin", "main"); err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(t.TempDir(), "local")
	store := GitKBStore{cfg: Config{GitKBRepoURL: remote, GitKBBranch: "main", GitKBLocalPath: local}}
	if _, err := store.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	// Break origin temporarily so the first publish commits locally but fails push.
	if err := runGit(ctx, local, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing.git")); err != nil {
		t.Fatal(err)
	}
	req := GitKBPublishRequest{Title: "RetryPush", Category: "rules", Content: "body", Commit: true, Push: true}
	if _, err := store.Publish(ctx, req); err == nil {
		t.Fatal("expected initial push to fail")
	}
	// Restore origin and retry: dedup must not skip pushing the unpushed commit.
	if err := runGit(ctx, local, "remote", "set-url", "origin", remote); err != nil {
		t.Fatal(err)
	}
	res, err := store.Publish(ctx, req)
	if err != nil || !res.Pushed {
		t.Fatalf("retry publish failed: res=%+v err=%v", res, err)
	}
	head, err := gitOutput(ctx, local, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	lsRemote, err := gitOutput(ctx, local, "ls-remote", "origin", "refs/heads/main")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(strings.TrimSpace(lsRemote), strings.TrimSpace(head)) {
		t.Fatalf("remote main %q does not match local HEAD %q", lsRemote, head)
	}
}
