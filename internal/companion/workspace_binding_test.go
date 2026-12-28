package companion

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func TestWorkspaceBindingLookups(t *testing.T) {
	var r WorkspaceBindingResolver
	for _, tc := range []struct {
		name                  string
		paths                 map[string]string
		id, project, explicit string
	}{
		{"bare", map[string]string{"p": "one"}, "p", "one", "one"},
		{"canonical", map[string]string{"project:p": "two"}, "p", "two", ""},
		{"prefixed input", map[string]string{"p": "one"}, "project:p", "one", ""},
		{"explicit prefix", map[string]string{"project:p": "two"}, " project:p ", "two", "two"},
		{"canonical wins", map[string]string{"p": " one ", "project:p": " two "}, " p ", "two", "one"},
		{"empty canonical", map[string]string{"p": " one ", "project:p": "  "}, " project: p ", "one", ""},
		{"repeated prefix", map[string]string{"project:p": "two"}, "project: project:p", "two", ""},
		{"separate repo", map[string]string{"r": "repo", "project:p": "project"}, "p", "project", ""},
		{"empty", map[string]string{"": "invalid", "project:": "invalid"}, " ", "", ""},
		{"nil", nil, "p", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{RepoPaths: tc.paths}
			if got := r.LookupProjectRepoPath(cfg, tc.id); got != tc.project {
				t.Errorf("project = %q, want %q", got, tc.project)
			}
			if got := r.LookupExplicitRepoPath(cfg, tc.id); got != tc.explicit {
				t.Errorf("explicit = %q, want %q", got, tc.explicit)
			}
		})
	}
}

func TestProjectBindingKeys(t *testing.T) {
	for _, tc := range []struct{ input, bare, key string }{
		{" p ", "p", "project:p"},
		{" project: p ", "p", "project:p"},
		{"project:project:p", "p", "project:p"},
		{"project:  ", "", ""},
		{" ", "", ""},
	} {
		if bare, key := NormalizeProjectRepoKey(tc.input); bare != tc.bare || key != tc.key {
			t.Errorf("NormalizeProjectRepoKey(%q) = (%q, %q), want (%q, %q)", tc.input, bare, key, tc.bare, tc.key)
		}
	}
	for _, tc := range []struct {
		key, id string
		want    bool
	}{
		{"p", "p", true},
		{"project:p", "p", true},
		{" p ", " project:p ", true},
		{" project:p ", " p ", true},
		{"project:q", "p", false},
		{"r", "p", false},
		{"project:", " ", false},
		{"", "", false},
	} {
		if got := ProjectBindingKeyMatches(tc.key, tc.id); got != tc.want {
			t.Errorf("ProjectBindingKeyMatches(%q, %q) = %v, want %v", tc.key, tc.id, got, tc.want)
		}
	}
}

func TestSetProjectRepoPath(t *testing.T) {
	var r WorkspaceBindingResolver
	for _, tc := range []struct {
		name     string
		cfg      *Config
		id, path string
		changed  bool
		want     map[string]string
	}{
		{"nil", nil, "p", "dir", false, nil},
		{"empty id", &Config{}, " ", "dir", false, nil},
		{"empty prefixed id", &Config{}, "project: ", "dir", false, nil},
		{"empty path", &Config{}, "p", " ", false, nil},
		{"bare", &Config{}, " p ", " dir ", true, map[string]string{"project:p": "dir"}},
		{"prefixed", &Config{}, "project:p", "dir", true, map[string]string{"project:p": "dir"}},
		{"unchanged", &Config{RepoPaths: map[string]string{"project:p": "dir"}}, "p", " dir ", false, map[string]string{"project:p": "dir"}},
		{"update", &Config{RepoPaths: map[string]string{"project:p": "old", "p": "legacy"}}, " project: p ", "new", true, map[string]string{"project:p": "new", "p": "legacy"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := r.SetProjectRepoPath(tc.cfg, tc.id, tc.path); got != tc.changed {
				t.Errorf("changed = %v, want %v", got, tc.changed)
			}
			if tc.cfg != nil && (!maps.Equal(tc.cfg.RepoPaths, tc.want) || (tc.want == nil && tc.cfg.RepoPaths != nil)) {
				t.Errorf("bindings = %v, want %v", tc.cfg.RepoPaths, tc.want)
			}
		})
	}
	cfg := Config{}
	if HasRepoPaths(cfg) || !r.SetExplicitRepoPath(&cfg, " r ", " dir ") || !HasRepoPaths(cfg) || r.SetExplicitRepoPath(&cfg, "r", "dir") {
		t.Fatal("unexpected explicit binding change")
	}
	snapshot := RepoPathsSnapshot(cfg)
	snapshot["r"] = "changed"
	if got := r.LookupExplicitRepoPath(cfg, "r"); got != "dir" {
		t.Fatalf("snapshot mutated binding: %q", got)
	}
}

func TestWorkspaceBindingResolveRepoPath(t *testing.T) {
	explicit, repo, url, trimmed, name := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	file := filepath.Join(explicit, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{RepoPaths: map[string]string{"id": repo, "origin.git": url, "origin": trimmed, "name": name, "file": file}}
	for _, tc := range []struct{ test, path, id, clone, want string }{
		{"explicit", " " + explicit + " ", "id", "origin.git", explicit},
		{"repo ID", file, "id", "origin.git", repo},
		{"clone URL", "", "file", "origin.git", url},
		{"clone without suffix", "", "", "origin.git.git", url},
		{"name", "", "", "missing", name},
	} {
		t.Run(tc.test, func(t *testing.T) {
			if got := cfg.ResolveRepoPath(tc.path, tc.id, "name", tc.clone); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
	delete(cfg.RepoPaths, "origin.git")
	if got := cfg.ResolveRepoPath("", "", "name", "origin.git"); got != trimmed {
		t.Errorf("without .git = %q, want %q", got, trimmed)
	}
	if got := cfg.ResolveRepoPath(file, "file", "", ""); got != "" {
		t.Errorf("accepted regular file %q", got)
	}
}

func bindingWorktrees(entries ...WorktreeEntry) *WorktreeManager {
	if len(entries) == 0 {
		return nil
	}
	m := &WorktreeManager{entries: make(map[string]WorktreeEntry)}
	for _, e := range entries {
		m.entries[e.Path] = e
	}
	return m
}

func TestResolveProjectLocalRepoForEject(t *testing.T) {
	ctx := context.Background()
	a, b := canonicalPath(initTempGitRepo(t)), canonicalPath(initTempGitRepo(t))
	linked := canonicalPath(filepath.Join(t.TempDir(), "linked"))
	if err := runGit(ctx, a, "worktree", "add", "--detach", linked, "HEAD"); err != nil {
		t.Fatal(err)
	}
	linked = canonicalPath(linked)
	missing, nonGit := filepath.Join(t.TempDir(), "missing"), t.TempDir()
	team := WorktreeEntry{ProjectID: "p", RepoID: "r", Path: linked, RepoPath: a}
	other := WorktreeEntry{ProjectID: "p", RepoID: "s", Path: b}
	local := WorktreeEntry{ProjectID: "p", RepoID: "r", Path: b, LocalOnly: true}
	untyped := WorktreeEntry{ProjectID: "p", Path: b}
	mismatch := WorktreeEntry{ProjectID: "p", RepoID: "r", Path: linked, RepoPath: b}
	for _, tc := range []struct {
		name          string
		paths         map[string]string
		trees         *WorktreeManager
		project, repo string
		allow, exact  bool
		want, errPart string
	}{
		{"bare", map[string]string{"p": a}, nil, "p", "", true, false, a, ""},
		{"canonical", map[string]string{"project:p": a}, nil, " p ", "", true, false, a, ""},
		{"prefixed input", map[string]string{"p": a}, nil, " project:p ", "", true, false, a, ""},
		{"same Git common dir", map[string]string{"p": a, "project:p": linked}, bindingWorktrees(team), "p", "r", true, false, linked, ""},
		{"conflicting keys", map[string]string{"p": a, "project:p": b}, nil, "p", "", true, false, "", "冲突"},
		{"broken bare", map[string]string{"p": missing, "project:p": a}, bindingWorktrees(team), "p", "", true, false, "", "不存在"},
		{"broken canonical", map[string]string{"p": a, "project:p": missing}, nil, "p", "", true, false, "", "不存在"},
		{"broken exact mapping", map[string]string{"r": missing, "project:p": a}, bindingWorktrees(team), "p", "r", true, false, "", "不存在"},
		{"non git", map[string]string{"project:p": nonGit}, nil, "p", "", true, false, "", "不是有效的 Git"},
		{"local only", nil, bindingWorktrees(local), "p", "r", true, false, "", "纯本地"},
		{"team wins over local", nil, bindingWorktrees(local, team), "p", "", true, false, a, ""},
		{"ambiguous", nil, bindingWorktrees(team, other), "p", "", true, false, "", "歧义"},
		{"wrong registered root", nil, bindingWorktrees(mismatch), "p", "r", true, false, "", "身份不一致"},
		{"wrong mapped root", map[string]string{"project:p": b}, bindingWorktrees(team), "p", "r", true, false, "", "不一致"},
		{"exact only", nil, bindingWorktrees(team, untyped), "p", "r", false, true, a, ""},
		{"reject untyped", nil, bindingWorktrees(untyped), "p", "r", false, true, "", "未找到"},
		{"reject different ID", nil, bindingWorktrees(other), "p", "r", false, true, "", "未找到"},
		{"reject empty ID", nil, bindingWorktrees(team), "p", "", false, true, "", "未找到"},
		{"ignore mappings", map[string]string{"p": missing, "project:p": b}, bindingWorktrees(team), "p", "r", false, true, a, ""},
		{"no mapping fallback", map[string]string{"p": a, "project:p": a}, nil, "p", "", false, false, "", "未找到"},
		{"no project", nil, bindingWorktrees(team), "project: ", "", true, false, "", "缺少"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := workspaceBindings.ResolveProjectLocalRepoForEject(ctx, tc.trees, Config{RepoPaths: tc.paths}, tc.project, tc.repo, tc.allow, tc.exact)
			if got != tc.want || (tc.errPart == "" && err != nil) || (tc.errPart != "" && (err == nil || !strings.Contains(err.Error(), tc.errPart))) {
				t.Errorf("got (%q, %v), want (%q, error containing %q)", got, err, tc.want, tc.errPart)
			}
		})
	}
}

func TestResolveCandidateRepoPaths(t *testing.T) {
	ctx := context.Background()
	explicit, topic, repo, project := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	mapped, bare, prefixed := t.TempDir(), t.TempDir(), t.TempDir()
	trees := bindingWorktrees(
		WorktreeEntry{Path: topic, TicketID: "t", RepoID: "r", ProjectID: "p", LastUsedAt: "1"},
		WorktreeEntry{Path: repo, RepoID: "r", ProjectID: "p", LastUsedAt: "2"},
		WorktreeEntry{Path: project, ProjectID: "p", LastUsedAt: "3"},
		WorktreeEntry{Path: t.TempDir(), TicketID: "t", RepoID: "r", ProjectID: "p", LocalOnly: true},
		WorktreeEntry{Path: filepath.Join(t.TempDir(), "gone"), TicketID: "t"},
		WorktreeEntry{Path: t.TempDir(), ProjectID: "q"},
	)
	t.Setenv("HOME", explicit)
	for _, tc := range []struct {
		name              string
		paths             map[string]string
		trees             *WorktreeManager
		explicit, project string
		want              []string
	}{
		{"ordered groups", map[string]string{"r": mapped, "p": bare, "project:p": prefixed}, trees, " " + explicit + " ", "project:p", []string{explicit, topic, repo, project, mapped, prefixed}},
		{"bare with repo", map[string]string{"r": mapped, "p": bare}, nil, "", "p", []string{mapped, bare}},
		{"bare only", map[string]string{"p": bare}, nil, "", "project:p", []string{bare}},
		{"canonical only", map[string]string{"project:p": prefixed}, nil, "", "p", []string{prefixed}},
		{"bare and canonical", map[string]string{"p": bare, "project:p": prefixed}, nil, "", "p", []string{bare, prefixed}},
		{"deduplicate", map[string]string{"r": topic, "project:p": repo}, trees, topic, "p", []string{topic, repo, project}},
		{"expanded duplicate", map[string]string{"r": explicit, "p": "~"}, nil, " ~ ", "p", []string{explicit}},
		{"empty", nil, nil, "", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := workspaceBindings.ResolveCandidateRepoPaths(ctx, tc.trees, Config{RepoPaths: tc.paths}, tc.explicit, "t", "r", tc.project)
			if !slices.Equal(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestInferAuthorizedProjectFromRepoPaths(t *testing.T) {
	target := initTempGitRepo(t)
	sub := filepath.Join(target, "sub")
	if err := os.Mkdir(sub, 0755); err != nil {
		t.Fatal(err)
	}
	authorized := map[string]bool{"p": true, "q": true, "shared": true}
	repos := map[string]string{"r": "p", "s": "q", "unknown": "private", "shared": "p"}
	for _, tc := range []struct {
		name  string
		paths map[string]string
		want  string
	}{
		{"bare", map[string]string{"p": target}, "p"},
		{"canonical", map[string]string{"project:p": target}, "p"},
		{"repo", map[string]string{"r": target}, "p"},
		{"git top level", map[string]string{" project:p ": sub}, "p"},
		{"same project", map[string]string{"r": target, "project:p": target, "p": target}, "p"},
		{"ambiguous", map[string]string{"project:p": target, "q": target}, ""},
		{"project and repository ID collision", map[string]string{"shared": target}, ""},
		{"ambiguous via repo", map[string]string{"p": target, "s": target}, ""},
		{"unauthorized", map[string]string{"project:private": target, "unknown": target}, ""},
		{"ignore unauthorized", map[string]string{"project:private": target, "p": target}, "p"},
		{"different directory", map[string]string{"p": t.TempDir()}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := workspaceBindings.InferAuthorizedProjectFromRepoPaths(context.Background(), Config{RepoPaths: tc.paths}, target, authorized, repos)
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestManagedGitExcludePatterns(t *testing.T) {
	want := []string{".webuddy/context*", ".webuddy/loop-prompt.md", ".webuddy/notes.md", ".webuddy/*.json", ".webuddy-handoff.md", ".webuddy-tmh-mcp.json"}
	got := ManagedGitExcludePatterns()
	if !slices.Equal(got, want) {
		t.Fatalf("patterns = %q, want %q", got, want)
	}
	got[0] = "mutated"
	if !slices.Equal(ManagedGitExcludePatterns(), want) {
		t.Fatal("pattern slice is shared")
	}

	ctx := context.Background()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	for _, tc := range []struct {
		name  string
		extra []string
	}{
		{"standard", nil},
		{"baseline", []string{".webuddy/baseline.sha256"}},
		{"checkpoint", []string{".webuddy/checkpoint-handoff.md"}},
		{"session", []string{".webuddy/session-handoff/session.md"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := initTempGitRepo(t)
			common, err := canonicalGitCommonDir(ctx, dir)
			if err != nil {
				t.Fatal(err)
			}
			patterns := ManagedGitExcludePatternsWith(tc.extra...)
			if !slices.Equal(patterns, append(slices.Clone(want), tc.extra...)) {
				t.Fatalf("patterns = %q", patterns)
			}
			if err := ensureGitExclude(common, patterns); err != nil {
				t.Fatal(err)
			}
			write := func(rel string) {
				t.Helper()
				path := filepath.Join(dir, rel)
				if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("test\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			managed := []string{".webuddy/context.md", ".webuddy/context.meta.json", ".webuddy/context.generated.md", ".webuddy/context.backup-test.md", ".webuddy/loop-prompt.md", ".webuddy/notes.md", ".webuddy/foo.json", ".webuddy-handoff.md", ".webuddy-tmh-mcp.json"}
			for _, rel := range append(managed, tc.extra...) {
				write(rel)
			}
			status := func(want string) {
				t.Helper()
				got, err := gitOutput(ctx, dir, "status", "--porcelain", "--untracked-files=all")
				if err != nil || strings.TrimSpace(got) != want {
					t.Fatalf("git status = %q, %v, want %q", got, err, want)
				}
			}
			status("")
			write(".webuddy/ade.yaml")
			status("?? .webuddy/ade.yaml")
		})
	}
}

func TestWorkspaceBindingManagedWorkflows(t *testing.T) {
	ctx := t.Context()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	svc := &Service{cfg: Config{RepoCacheRoot: t.TempDir()}}
	source := initTempGitRepo(t)
	if err := os.Mkdir(filepath.Join(source, contextDirName), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, contextDirName, "loop-prompt.md"), []byte("prompt"), 0o600); err != nil {
		t.Fatal(err)
	}
	frozen, err := svc.FreezeCandidateSnapshot(ctx, FreezeCandidateRequest{
		WorktreePath: source, ProjectID: "p", TopicID: "t", CandidateID: "c", SnapshotDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	m := frozen.Manifest
	restored, err := svc.initRepoFromBaselineTarGz(ctx, "p", "main", m.SnapshotArchiveSHA256, m.FrozenTreeSHA, frozen.SnapshotArchiveBytes)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(restored, contextDirName, "baseline.sha256")); err != nil {
		t.Fatal(err)
	}
	contextRepo := initTempGitRepo(t)
	_, err = MaterializeContext(ctx, nil, nil, MaterializeContextRequest{
		WorktreePath: contextRepo,
		Snippets:     []ContextSnippet{{Source: "rule", ID: "one", Content: "Example project rule"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	for name, dir := range map[string]string{"freeze": source, "baseline": restored, "context": contextRepo} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(dir, contextDirName, "ade.yaml"), []byte("version: 1\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			status, err := gitOutput(ctx, dir, "status", "--porcelain", "--untracked-files=all")
			if err != nil || strings.TrimSpace(status) != "?? .webuddy/ade.yaml" {
				t.Fatalf("expected only project configuration in git status, got %q, %v", status, err)
			}
		})
	}
}

func TestEnsureGitExcludeUpgradesLegacyBlanketEntries(t *testing.T) {
	ctx := t.Context()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)

	for _, blanket := range []string{".webuddy", ".webuddy/"} {
		t.Run(strings.ReplaceAll(blanket, "/", "_slash"), func(t *testing.T) {
			dir := initTempGitRepo(t)
			commonDir, err := canonicalGitCommonDir(ctx, dir)
			if err != nil {
				t.Fatal(err)
			}
			excludePath := filepath.Join(commonDir, "info", "exclude")
			legacy := "# custom header\n" + blanket + "\n*.local\n"
			if err := os.MkdirAll(filepath.Dir(excludePath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(excludePath, []byte(legacy), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(dir, contextDirName), 0o755); err != nil {
				t.Fatal(err)
			}
			for _, rel := range []string{
				".webuddy/context.md",
				".webuddy/loop-prompt.md",
				".webuddy/checkpoint-handoff.md",
				".webuddy/session-handoff/wi_1.md",
				".webuddy/baseline.sha256",
				".webuddy/drop-active.md",
				".webuddy/collab-drop.md",
				".webuddy/task.md",
				".webuddy/work-items/note.md",
				".webuddy/ade.yaml",
				"debug.local",
			} {
				full := filepath.Join(dir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte("x\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			// Simulate a caller that previously only appended non-directory excludes.
			if err := ensureGitExclude(commonDir, []string{".webuddy-handoff.md", ".webuddy-tmh-mcp.json"}); err != nil {
				t.Fatal(err)
			}
			updated, err := os.ReadFile(excludePath)
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range strings.Split(string(updated), "\n") {
				if tr := strings.TrimSpace(line); tr == ".webuddy" || tr == ".webuddy/" {
					t.Fatalf("legacy blanket line %q survived upgrade:\n%s", tr, updated)
				}
			}
			if !strings.Contains(string(updated), "# custom header") || !strings.Contains(string(updated), "*.local") {
				t.Fatalf("lost existing user exclude lines:\n%s", updated)
			}
			status, err := gitOutput(ctx, dir, "status", "--porcelain", "--untracked-files=all")
			if err != nil || strings.TrimSpace(status) != "?? .webuddy/ade.yaml" {
				t.Fatalf("expected only .webuddy/ade.yaml visible after blanket upgrade, got %q, %v", status, err)
			}
		})
	}
}

func TestIsValidCachedProjectRepoVerifiesOrigin(t *testing.T) {
	ctx := t.Context()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	svc := &Service{}
	repoNoOrigin := initTempGitRepo(t)
	repoWrongOrigin := initTempGitRepo(t)
	if err := runGit(ctx, repoWrongOrigin, "remote", "add", "origin", "https://example.invalid/acme/other.git"); err != nil {
		t.Fatal(err)
	}
	repoMatchOrigin := initTempGitRepo(t)
	if err := runGit(ctx, repoMatchOrigin, "remote", "add", "origin", "https://example.invalid/acme/target.git"); err != nil {
		t.Fatal(err)
	}
	spec := &domain.ProjectWorkspaceSpec{
		ProjectID:    "proj-origin",
		RepositoryID: "repo-target",
		RepoCloneURL: "https://example.invalid/acme/target.git",
	}
	if got, ok := svc.isValidCachedProjectRepo(ctx, repoNoOrigin, spec); ok || got != "" {
		t.Fatalf("expected repo without origin to fail validation, got %q %v", got, ok)
	}
	if got, ok := svc.isValidCachedProjectRepo(ctx, repoWrongOrigin, spec); ok || got != "" {
		t.Fatalf("expected repo with wrong origin to fail validation, got %q %v", got, ok)
	}
	if got, ok := svc.isValidCachedProjectRepo(ctx, repoMatchOrigin, spec); !ok || canonicalPath(got) != canonicalPath(repoMatchOrigin) {
		t.Fatalf("expected matching repo to pass validation, got %q %v", got, ok)
	}
}

func TestContinueFromCheckpointRejectsUnverifiedLegacyProjectBinding(t *testing.T) {
	ctx := t.Context()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	unrelated := initTempGitRepo(t)
	if err := runGit(ctx, unrelated, "remote", "add", "origin", "https://example.invalid/acme/unrelated.git"); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name     string
		cloneURL string
		commit   string
	}{
		{"wrong origin", "https://example.invalid/acme/expected.git", ""},
		{"no remote missing commit", "", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cp := domain.WorkCheckpoint{
				ID:           "cp-legacy-1",
				ProjectID:    "proj-legacy",
				RepositoryID: "repo-expected",
				RepoCloneURL: tc.cloneURL,
				CommitSHA:    tc.commit,
				TreeSHA:      "1111111111111111111111111111111111111111",
				BaseBranch:   "main",
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"checkpoint": cp})
			}))
			defer srv.Close()

			cfg := Config{
				ServerURL:     srv.URL,
				APIToken:      "test-token",
				DeviceID:      "dev-test",
				WorktreeRoot:  t.TempDir(),
				RepoCacheRoot: t.TempDir(),
				RepoPaths:     map[string]string{"proj-legacy": unrelated},
			}
			svc, err := NewService(cfg)
			if err != nil {
				t.Fatal(err)
			}
			res, err := svc.ContinueFromCheckpoint(ctx, ContinueCheckpointRequest{CheckpointID: cp.ID, Wake: false})
			if err != nil {
				t.Fatalf("ContinueFromCheckpoint returned unexpected error: %v", err)
			}
			if res.Status != "incomplete" {
				t.Fatalf("expected incomplete status when legacy binding fails verification, got %+v", res)
			}
			if saved := workspaceBindings.LookupExplicitRepoPath(svc.Config(), "project:proj-legacy"); saved != "" {
				t.Fatalf("unverified legacy repo must not be persisted under canonical key, got %q", saved)
			}
		})
	}
}
