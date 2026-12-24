package companion

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func postEjectJSON(t *testing.T, router http.Handler, payload map[string]any) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal eject payload: %v", err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/eject", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec, body
}

func newEjectTestServer(t *testing.T, repos []map[string]any, issues []map[string]any, repoStatus int) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/health":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok"})
		case "/api/repositories":
			if repoStatus != 0 && repoStatus != http.StatusOK {
				w.WriteHeader(repoStatus)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "repositories unavailable"})
				return
			}
			_ = json.NewEncoder(w).Encode(repos)
		case "/api/issues":
			_ = json.NewEncoder(w).Encode(issues)
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "not found"})
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

func newIsolatedEjectService(t *testing.T, serverURL string, repoPaths map[string]string) (*Service, http.Handler) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", filepath.Join(root, "home"))
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	cfg := DefaultConfig()
	cfg.ServerURL = serverURL
	cfg.APIToken = "synthetic-eject-token"
	cfg.WorktreeRoot = filepath.Join(root, "worktrees")
	cfg.RepoCacheRoot = filepath.Join(root, "cache")
	if repoPaths != nil {
		cfg.RepoPaths = repoPaths
	}
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return svc, NewServer(svc)
}

func TestEjectProjectRepoResolution_NoRemoteRepoMappingAndBoundWorktree(t *testing.T) {
	const projID = "webuddy-real-ui-smoke-4479ac53-20261224"
	const ticketID = "iss_ct_smoke_1"

	t.Run("project_repoPaths_mapping_succeeds_for_sidebar_eject_payload", func(t *testing.T) {
		repoA := initMarkedGitRepo(t, filepath.Join(t.TempDir(), "scratch-a"), "SCRATCH-A")
		ts := newEjectTestServer(t, []map[string]any{}, []map[string]any{
			{"id": ticketID, "projectId": projID, "number": 1, "title": "smoke readme", "status": "blocked"},
		}, http.StatusOK)
		svc, router := newIsolatedEjectService(t, ts.URL, map[string]string{projID: repoA})

		// Exact payload shape produced by Sidebar.tsx remote.issues -> App.tsx onEjectItem.
		rec, body := postEjectJSON(t, router, map[string]any{
			"ticketId":     ticketID,
			"projectId":    projID,
			"repositoryId": "",
			"prompt":       "smoke readme",
			"noWake":       true,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 for mapped no-remote-repo project, got %d: %s", rec.Code, rec.Body.String())
		}
		wtMap, _ := body["worktree"].(map[string]any)
		wtPath, _ := wtMap["path"].(string)
		if wtPath == "" {
			t.Fatalf("expected worktree path in response, got %v", body)
		}
		marker, err := os.ReadFile(filepath.Join(wtPath, "PROJECT.txt"))
		if err != nil || strings.TrimSpace(string(marker)) != "SCRATCH-A" {
			t.Fatalf("expected SCRATCH-A marker in ejected worktree %s, got %q err=%v", wtPath, string(marker), err)
		}
		if gotPID, _ := wtMap["projectId"].(string); gotPID != projID {
			t.Fatalf("expected projectId=%q on ejected worktree, got %q", projID, gotPID)
		}
		if len(svc.Worktrees.List(t.Context(), nil)) != 1 {
			t.Fatalf("expected 1 registered worktree, got %d", len(svc.Worktrees.List(t.Context(), nil)))
		}
	})

	t.Run("project_mapping_and_consistent_bound_team_worktree_keeps_existing_dirty_worktree_isolated", func(t *testing.T) {
		repoA := initMarkedGitRepo(t, filepath.Join(t.TempDir(), "scratch-a"), "SCRATCH-A")
		ts := newEjectTestServer(t, []map[string]any{}, []map[string]any{
			{"id": ticketID, "projectId": projID, "number": 1, "title": "smoke readme", "status": "blocked"},
		}, http.StatusOK)
		svc, router := newIsolatedEjectService(t, ts.URL, map[string]string{projID: repoA})

		existingWT, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
			ProjectID:  projID,
			RepoPath:   repoA,
			Branch:     "smoke/real-ui-4479ac53",
			BaseBranch: "main",
		})
		if err != nil {
			t.Fatalf("seed bound team worktree: %v", err)
		}
		dirtyFile := filepath.Join(existingWT.Path, "README.md")
		if err := os.WriteFile(dirtyFile, []byte("<!-- keep-dirty -->\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		rec, body := postEjectJSON(t, router, map[string]any{
			"ticketId":     ticketID,
			"projectId":    projID,
			"repositoryId": "",
			"prompt":       "smoke readme",
			"noWake":       true,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 when mapping matches bound team worktree, got %d: %s", rec.Code, rec.Body.String())
		}
		wtMap, _ := body["worktree"].(map[string]any)
		ejectedPath, _ := wtMap["path"].(string)
		if canonicalPath(ejectedPath) == canonicalPath(existingWT.Path) {
			t.Fatalf("expected isolated ticket worktree separate from existing branch worktree %s", existingWT.Path)
		}
		gotDirty, err := os.ReadFile(dirtyFile)
		if err != nil || string(gotDirty) != "<!-- keep-dirty -->\n" {
			t.Fatalf("existing dirty worktree was unexpectedly altered: %q err=%v", string(gotDirty), err)
		}
	})

	t.Run("unambiguous_bound_team_worktree_without_repoPaths_ignores_other_project_and_local_only", func(t *testing.T) {
		base := t.TempDir()
		repoTarget := initMarkedGitRepo(t, filepath.Join(base, "target"), "TARGET")
		repoOther := initMarkedGitRepo(t, filepath.Join(base, "other"), "OTHER")
		repoLocal := initMarkedGitRepo(t, filepath.Join(base, "local"), "LOCAL")
		ts := newEjectTestServer(t, []map[string]any{}, []map[string]any{
			{"id": ticketID, "projectId": projID, "number": 1, "title": "smoke readme", "status": "blocked"},
		}, http.StatusOK)
		svc, router := newIsolatedEjectService(t, ts.URL, map[string]string{})

		if _, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
			ProjectID: projID, RepoPath: repoTarget, Branch: "smoke/target", BaseBranch: "main",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
			ProjectID: "other-project", RepoPath: repoOther, Branch: "feat/other", BaseBranch: "main",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
			LocalOnly: true, RepoPath: repoLocal, Branch: "local/scratch", BaseBranch: "main",
		}); err != nil {
			t.Fatal(err)
		}

		rec, body := postEjectJSON(t, router, map[string]any{
			"ticketId":     ticketID,
			"projectId":    projID,
			"repositoryId": "",
			"prompt":       "smoke readme",
			"noWake":       true,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 via unique bound team worktree, got %d: %s", rec.Code, rec.Body.String())
		}
		wtMap, _ := body["worktree"].(map[string]any)
		wtPath, _ := wtMap["path"].(string)
		marker, err := os.ReadFile(filepath.Join(wtPath, "PROJECT.txt"))
		if err != nil || strings.TrimSpace(string(marker)) != "TARGET" {
			t.Fatalf("expected TARGET marker, got %q err=%v", string(marker), err)
		}
	})
}

func TestEjectProjectRepoResolution_FailClosedAmbiguityAndIsolation(t *testing.T) {
	const projID = "proj-smoke"
	const ticketID = "iss_smoke_2"

	t.Run("multiple_bound_team_repos_for_same_project_fail_closed", func(t *testing.T) {
		base := t.TempDir()
		repoA := initMarkedGitRepo(t, filepath.Join(base, "repo-a"), "A")
		repoB := initMarkedGitRepo(t, filepath.Join(base, "repo-b"), "B")
		ts := newEjectTestServer(t, []map[string]any{}, []map[string]any{}, http.StatusOK)
		svc, router := newIsolatedEjectService(t, ts.URL, map[string]string{})

		if _, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
			ProjectID: projID, RepoPath: repoA, Branch: "feat/a", BaseBranch: "main",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
			ProjectID: projID, RepoPath: repoB, Branch: "feat/b", BaseBranch: "main",
		}); err != nil {
			t.Fatal(err)
		}

		beforeCount := len(svc.Worktrees.List(t.Context(), nil))
		rec, _ := postEjectJSON(t, router, map[string]any{
			"ticketId": ticketID, "projectId": projID, "noWake": true,
		})
		if rec.Code == http.StatusOK {
			t.Fatalf("expected fail-closed error for multi-repo bound worktrees, got 200: %s", rec.Body.String())
		}
		if after := len(svc.Worktrees.List(t.Context(), nil)); after != beforeCount {
			t.Fatalf("expected no new worktree on fail-closed reject, before=%d after=%d", beforeCount, after)
		}
	})

	t.Run("conflict_between_repoPaths_and_bound_team_worktree_fails_closed", func(t *testing.T) {
		base := t.TempDir()
		repoMapped := initMarkedGitRepo(t, filepath.Join(base, "repo-mapped"), "MAPPED")
		repoBound := initMarkedGitRepo(t, filepath.Join(base, "repo-bound"), "BOUND")
		ts := newEjectTestServer(t, []map[string]any{}, []map[string]any{}, http.StatusOK)
		svc, router := newIsolatedEjectService(t, ts.URL, map[string]string{projID: repoMapped})

		if _, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
			ProjectID: projID, RepoPath: repoBound, Branch: "feat/bound", BaseBranch: "main",
		}); err != nil {
			t.Fatal(err)
		}

		beforeCount := len(svc.Worktrees.List(t.Context(), nil))
		rec, _ := postEjectJSON(t, router, map[string]any{
			"ticketId": ticketID, "projectId": projID, "noWake": true,
		})
		if rec.Code == http.StatusOK {
			t.Fatalf("expected fail-closed conflict between repoPaths and bound worktree, got 200: %s", rec.Body.String())
		}
		if after := len(svc.Worktrees.List(t.Context(), nil)); after != beforeCount {
			t.Fatalf("expected no new worktree on conflict, before=%d after=%d", beforeCount, after)
		}
	})

	t.Run("local_only_cross_project_and_cwd_git_repo_are_never_guessed", func(t *testing.T) {
		base := t.TempDir()
		repoLocal := initMarkedGitRepo(t, filepath.Join(base, "local-only"), "LOCAL")
		repoOther := initMarkedGitRepo(t, filepath.Join(base, "other-proj"), "OTHER")
		repoCWD := initMarkedGitRepo(t, filepath.Join(base, "cwd-repo"), "CWD")
		t.Chdir(repoCWD)

		ts := newEjectTestServer(t, []map[string]any{}, []map[string]any{}, http.StatusOK)
		svc, router := newIsolatedEjectService(t, ts.URL, map[string]string{"other-project": repoOther})

		if _, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
			LocalOnly: true, RepoPath: repoLocal, Branch: "local/only", BaseBranch: "main",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
			ProjectID: "other-project", RepoPath: repoOther, Branch: "other/br", BaseBranch: "main",
		}); err != nil {
			t.Fatal(err)
		}

		beforeCount := len(svc.Worktrees.List(t.Context(), nil))
		rec, _ := postEjectJSON(t, router, map[string]any{
			"ticketId": ticketID, "projectId": projID, "noWake": true,
		})
		if rec.Code == http.StatusOK {
			t.Fatalf("expected fail-closed rejection (must not use local-only, other project, or CWD), got 200: %s", rec.Body.String())
		}
		if after := len(svc.Worktrees.List(t.Context(), nil)); after != beforeCount {
			t.Fatalf("expected no new worktree on isolation reject, before=%d after=%d", beforeCount, after)
		}
	})

	t.Run("broken_explicit_project_mapping_fails_closed_even_if_bound_worktree_exists", func(t *testing.T) {
		base := t.TempDir()
		repoBound := initMarkedGitRepo(t, filepath.Join(base, "repo-bound"), "BOUND")
		missingPath := filepath.Join(base, "does-not-exist")
		ts := newEjectTestServer(t, []map[string]any{}, []map[string]any{}, http.StatusOK)
		svc, router := newIsolatedEjectService(t, ts.URL, map[string]string{projID: missingPath})

		if _, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
			ProjectID: projID, RepoPath: repoBound, Branch: "feat/bound", BaseBranch: "main",
		}); err != nil {
			t.Fatal(err)
		}

		rec, _ := postEjectJSON(t, router, map[string]any{
			"ticketId": ticketID, "projectId": projID, "noWake": true,
		})
		if rec.Code == http.StatusOK {
			t.Fatalf("expected fail-closed when configured project mapping path is invalid, got 200: %s", rec.Body.String())
		}
	})

	t.Run("repositories_api_error_fails_closed_for_project_without_explicit_repo", func(t *testing.T) {
		repoA := initMarkedGitRepo(t, filepath.Join(t.TempDir(), "repo-a"), "A")
		ts := newEjectTestServer(t, nil, []map[string]any{}, http.StatusInternalServerError)
		_, router := newIsolatedEjectService(t, ts.URL, map[string]string{projID: repoA})

		rec, _ := postEjectJSON(t, router, map[string]any{
			"ticketId": ticketID, "projectId": projID, "noWake": true,
		})
		if rec.Code == http.StatusOK {
			t.Fatalf("expected fail-closed when /api/repositories fails, got 200: %s", rec.Body.String())
		}
	})

	t.Run("multi_remote_repo_project_without_repositoryId_still_fails_closed", func(t *testing.T) {
		base := t.TempDir()
		repoA := initMarkedGitRepo(t, filepath.Join(base, "repo-a"), "A")
		repoB := initMarkedGitRepo(t, filepath.Join(base, "repo-b"), "B")
		ts := newEjectTestServer(t, []map[string]any{
			{"id": "repo-a", "projectId": projID, "name": "a", "cloneUrl": "file://" + repoA},
			{"id": "repo-b", "projectId": projID, "name": "b", "cloneUrl": "file://" + repoB},
		}, []map[string]any{}, http.StatusOK)
		_, router := newIsolatedEjectService(t, ts.URL, map[string]string{projID: repoA})

		rec, _ := postEjectJSON(t, router, map[string]any{
			"ticketId": ticketID, "projectId": projID, "noWake": true,
		})
		if rec.Code == http.StatusOK {
			t.Fatalf("expected fail-closed for multi-repo project without repositoryId, got 200: %s", rec.Body.String())
		}
	})
}

func TestEjectProjectRepoResolution_LegacyExplicitAndRemoteRepoCompat(t *testing.T) {
	t.Run("explicit_repoPath_still_works_unchanged", func(t *testing.T) {
		repoExplicit := initMarkedGitRepo(t, filepath.Join(t.TempDir(), "explicit"), "EXPLICIT")
		ts := newEjectTestServer(t, []map[string]any{}, []map[string]any{}, http.StatusOK)
		_, router := newIsolatedEjectService(t, ts.URL, map[string]string{})

		rec, body := postEjectJSON(t, router, map[string]any{
			"ticketId": "ISS-EXPLICIT",
			"repoPath": repoExplicit,
			"branch":   "feat/explicit",
			"noWake":   true,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 for explicit repoPath, got %d: %s", rec.Code, rec.Body.String())
		}
		wtMap, _ := body["worktree"].(map[string]any)
		wtPath, _ := wtMap["path"].(string)
		marker, err := os.ReadFile(filepath.Join(wtPath, "PROJECT.txt"))
		if err != nil || strings.TrimSpace(string(marker)) != "EXPLICIT" {
			t.Fatalf("expected EXPLICIT marker, got %q err=%v", string(marker), err)
		}
	})

	t.Run("single_remote_repo_with_cloneUrl_keeps_legacy_flow", func(t *testing.T) {
		repoRemote := initMarkedGitRepo(t, filepath.Join(t.TempDir(), "remote-single"), "REMOTE-SINGLE")
		originURL := "file://" + repoRemote
		if err := runGit(t.Context(), repoRemote, "remote", "add", "origin", originURL); err != nil {
			t.Fatal(err)
		}
		ts := newEjectTestServer(t, []map[string]any{
			{"id": "repo-single", "projectId": "proj-remote", "name": "remote-single", "cloneUrl": originURL, "defaultBranch": "main"},
		}, []map[string]any{}, http.StatusOK)
		_, router := newIsolatedEjectService(t, ts.URL, map[string]string{})

		rec, body := postEjectJSON(t, router, map[string]any{
			"ticketId":  "ISS-REMOTE-1",
			"projectId": "proj-remote",
			"noWake":    true,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 for single remote repo cloneUrl flow, got %d: %s", rec.Code, rec.Body.String())
		}
		wtMap, _ := body["worktree"].(map[string]any)
		wtPath, _ := wtMap["path"].(string)
		marker, err := os.ReadFile(filepath.Join(wtPath, "PROJECT.txt"))
		if err != nil || strings.TrimSpace(string(marker)) != "REMOTE-SINGLE" {
			t.Fatalf("expected REMOTE-SINGLE marker, got %q err=%v", string(marker), err)
		}
	})

	t.Run("explicit_repositoryId_in_multi_repo_project_not_overridden_by_project_mapping", func(t *testing.T) {
		base := t.TempDir()
		repoPrimary := initMarkedGitRepo(t, filepath.Join(base, "primary"), "PRIMARY")
		repoSecondary := initMarkedGitRepo(t, filepath.Join(base, "secondary"), "SECONDARY")
		originPrimary := "file://" + repoPrimary
		originSecondary := "file://" + repoSecondary
		if err := runGit(t.Context(), repoPrimary, "remote", "add", "origin", originPrimary); err != nil {
			t.Fatal(err)
		}
		if err := runGit(t.Context(), repoSecondary, "remote", "add", "origin", originSecondary); err != nil {
			t.Fatal(err)
		}
		ts := newEjectTestServer(t, []map[string]any{
			{"id": "repo-primary", "projectId": "proj-multi", "name": "primary", "cloneUrl": originPrimary},
			{"id": "repo-secondary", "projectId": "proj-multi", "name": "secondary", "cloneUrl": originSecondary},
		}, []map[string]any{}, http.StatusOK)
		_, router := newIsolatedEjectService(t, ts.URL, map[string]string{"proj-multi": repoPrimary})

		rec, body := postEjectJSON(t, router, map[string]any{
			"ticketId":     "ISS-SEC-1",
			"projectId":    "proj-multi",
			"repositoryId": "repo-secondary",
			"noWake":       true,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 for explicit repositoryId, got %d: %s", rec.Code, rec.Body.String())
		}
		wtMap, _ := body["worktree"].(map[string]any)
		wtPath, _ := wtMap["path"].(string)
		marker, err := os.ReadFile(filepath.Join(wtPath, "PROJECT.txt"))
		if err != nil || strings.TrimSpace(string(marker)) != "SECONDARY" {
			t.Fatalf("expected SECONDARY marker, got %q err=%v", string(marker), err)
		}
	})
}

func TestEjectProjectRepoResolution_ExplicitRepoIDEmptyCloneAndLocalPath(t *testing.T) {
	t.Run("single_repo_project_explicit_repoID_empty_clone_uses_project_mapping", func(t *testing.T) {
		repoA := initMarkedGitRepo(t, filepath.Join(t.TempDir(), "single-a"), "SINGLE-A")
		ts := newEjectTestServer(t, []map[string]any{
			{"id": "repo-only", "projectId": "proj-single", "name": "only", "cloneUrl": "", "localPath": ""},
		}, []map[string]any{}, http.StatusOK)
		_, router := newIsolatedEjectService(t, ts.URL, map[string]string{"proj-single": repoA})

		rec, body := postEjectJSON(t, router, map[string]any{
			"ticketId":     "ISS-SINGLE-1",
			"projectId":    "proj-single",
			"repositoryId": "repo-only",
			"noWake":       true,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 for single-repo explicit repoID with project mapping, got %d: %s", rec.Code, rec.Body.String())
		}
		wtMap, _ := body["worktree"].(map[string]any)
		wtPath, _ := wtMap["path"].(string)
		marker, err := os.ReadFile(filepath.Join(wtPath, "PROJECT.txt"))
		if err != nil || strings.TrimSpace(string(marker)) != "SINGLE-A" {
			t.Fatalf("expected SINGLE-A marker, got %q err=%v", string(marker), err)
		}
	})

	t.Run("multi_repo_project_explicit_repoID_empty_clone_uses_exact_repoID_bound_worktree", func(t *testing.T) {
		base := t.TempDir()
		repoA := initMarkedGitRepo(t, filepath.Join(base, "repo-a"), "REPO-A")
		repoB := initMarkedGitRepo(t, filepath.Join(base, "repo-b"), "REPO-B")
		ts := newEjectTestServer(t, []map[string]any{
			{"id": "repo-a", "projectId": "proj-multi", "name": "svc", "cloneUrl": "", "localPath": ""},
			{"id": "repo-b", "projectId": "proj-multi", "name": "svc", "cloneUrl": "", "localPath": ""},
		}, []map[string]any{}, http.StatusOK)
		// Even with proj-multi mapped to repoA, explicit repo-b MUST resolve repo-b's exact bound worktree!
		svc, router := newIsolatedEjectService(t, ts.URL, map[string]string{"proj-multi": repoA})

		if _, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
			ProjectID: "proj-multi", RepoID: "repo-b", RepoPath: repoB, Branch: "feat/b", BaseBranch: "main",
		}); err != nil {
			t.Fatal(err)
		}

		rec, body := postEjectJSON(t, router, map[string]any{
			"ticketId":     "ISS-MULTI-B",
			"projectId":    "proj-multi",
			"repositoryId": "repo-b",
			"noWake":       true,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 via exact (projectId, repoId) bound worktree, got %d: %s", rec.Code, rec.Body.String())
		}
		wtMap, _ := body["worktree"].(map[string]any)
		wtPath, _ := wtMap["path"].(string)
		marker, err := os.ReadFile(filepath.Join(wtPath, "PROJECT.txt"))
		if err != nil || strings.TrimSpace(string(marker)) != "REPO-B" {
			t.Fatalf("expected REPO-B marker, got %q err=%v", string(marker), err)
		}
	})

	t.Run("multi_repo_project_explicit_repoID_empty_clone_rejects_project_mapping_untyped_cross_project_and_local_only", func(t *testing.T) {
		base := t.TempDir()
		repoA := initMarkedGitRepo(t, filepath.Join(base, "repo-a"), "REPO-A")
		repoB := initMarkedGitRepo(t, filepath.Join(base, "repo-b"), "REPO-B")
		repoUntyped := initMarkedGitRepo(t, filepath.Join(base, "repo-untyped"), "UNTYPED")
		ts := newEjectTestServer(t, []map[string]any{
			{"id": "repo-a", "projectId": "proj-multi", "name": "a", "cloneUrl": "", "localPath": ""},
			{"id": "repo-b", "projectId": "proj-multi", "name": "b", "cloneUrl": "", "localPath": ""},
		}, []map[string]any{}, http.StatusOK)
		svc, router := newIsolatedEjectService(t, ts.URL, map[string]string{"proj-multi": repoA})

		// Untyped worktree (RepoID=="") in proj-multi, repo-a worktree in proj-multi,
		// cross-project repo-b worktree in other-proj, and local-only worktree in repoB:
		// NONE may satisfy explicit (proj-multi, repo-b).
		if _, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
			ProjectID: "proj-multi", RepoPath: repoUntyped, Branch: "feat/untyped", BaseBranch: "main",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
			ProjectID: "proj-multi", RepoID: "repo-a", RepoPath: repoA, Branch: "feat/a", BaseBranch: "main",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
			ProjectID: "other-proj", RepoID: "repo-b", RepoPath: repoB, Branch: "feat/other-b", BaseBranch: "main",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
			LocalOnly: true, RepoPath: repoB, Branch: "local/b", BaseBranch: "main",
		}); err != nil {
			t.Fatal(err)
		}

		beforeCount := len(svc.Worktrees.List(t.Context(), nil))
		rec, _ := postEjectJSON(t, router, map[string]any{
			"ticketId":     "ISS-MULTI-B-DENY",
			"projectId":    "proj-multi",
			"repositoryId": "repo-b",
			"noWake":       true,
		})
		if rec.Code == http.StatusOK {
			t.Fatalf("expected fail-closed 400 when multi-repo explicit repo-b has no exact binding, got 200: %s", rec.Body.String())
		}
		if after := len(svc.Worktrees.List(t.Context(), nil)); after != beforeCount {
			t.Fatalf("expected no new worktree on fail-closed reject, before=%d after=%d", beforeCount, after)
		}
	})

	t.Run("explicit_repoID_empty_clone_without_project_identity_fails_closed", func(t *testing.T) {
		repoOrphan := initMarkedGitRepo(t, filepath.Join(t.TempDir(), "orphan"), "ORPHAN")
		ts := newEjectTestServer(t, []map[string]any{
			{"id": "repo-orphan", "projectId": "", "name": "orphan", "cloneUrl": "", "localPath": ""},
		}, []map[string]any{}, http.StatusOK)
		svc, router := newIsolatedEjectService(t, ts.URL, map[string]string{"other-proj": repoOrphan})

		if _, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
			ProjectID: "other-proj", RepoID: "repo-orphan", RepoPath: repoOrphan, Branch: "feat/orphan", BaseBranch: "main",
		}); err != nil {
			t.Fatal(err)
		}

		rec, _ := postEjectJSON(t, router, map[string]any{
			"ticketId":     "ISS-ORPHAN",
			"repositoryId": "repo-orphan",
			"noWake":       true,
		})
		if rec.Code == http.StatusOK {
			t.Fatalf("expected fail-closed when both request and repo record lack projectId, got 200: %s", rec.Body.String())
		}
	})

	t.Run("multi_repo_explicit_repoID_conflicting_multiple_exact_bound_repos_fails_closed", func(t *testing.T) {
		base := t.TempDir()
		repoB1 := initMarkedGitRepo(t, filepath.Join(base, "repo-b1"), "B1")
		repoB2 := initMarkedGitRepo(t, filepath.Join(base, "repo-b2"), "B2")
		ts := newEjectTestServer(t, []map[string]any{
			{"id": "repo-a", "projectId": "proj-multi", "name": "a", "cloneUrl": "", "localPath": ""},
			{"id": "repo-b", "projectId": "proj-multi", "name": "b", "cloneUrl": "", "localPath": ""},
		}, []map[string]any{}, http.StatusOK)
		svc, router := newIsolatedEjectService(t, ts.URL, map[string]string{})

		if _, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
			ProjectID: "proj-multi", RepoID: "repo-b", RepoPath: repoB1, Branch: "feat/b1", BaseBranch: "main",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
			ProjectID: "proj-multi", RepoID: "repo-b", RepoPath: repoB2, Branch: "feat/b2", BaseBranch: "main",
		}); err != nil {
			t.Fatal(err)
		}

		beforeCount := len(svc.Worktrees.List(t.Context(), nil))
		rec, _ := postEjectJSON(t, router, map[string]any{
			"ticketId":     "ISS-MULTI-B-AMBIG",
			"projectId":    "proj-multi",
			"repositoryId": "repo-b",
			"noWake":       true,
		})
		if rec.Code == http.StatusOK {
			t.Fatalf("expected fail-closed when multiple distinct repos claim exact (proj-multi, repo-b), got 200: %s", rec.Body.String())
		}
		if after := len(svc.Worktrees.List(t.Context(), nil)); after != beforeCount {
			t.Fatalf("expected no new worktree on ambiguous reject, before=%d after=%d", beforeCount, after)
		}
	})
}

