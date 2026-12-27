package companion

import (
	"agentflow/internal/domain"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestHandleVerifyOrCreateCandidatePR_PushesExactFrozenCommitAndCreatesPR(t *testing.T) {
	ctx := context.Background()
	bareDir := t.TempDir()
	workDir := t.TempDir()

	if err := runGit(ctx, bareDir, "init", "--bare", "-b", "main"); err != nil {
		t.Fatalf("init bare: %v", err)
	}
	if err := runGit(ctx, workDir, "init", "-b", "main"); err != nil {
		t.Fatalf("init work: %v", err)
	}
	for _, kv := range [][2]string{{"user.name", "Test User"}, {"user.email", "test@example.com"}} {
		if err := runGit(ctx, workDir, "config", "--local", kv[0], kv[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(workDir, "README.md"), []byte("baseline\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runGit(ctx, workDir, "add", "README.md"); err != nil {
		t.Fatal(err)
	}
	if err := runGit(ctx, workDir, "commit", "-m", "init"); err != nil {
		t.Fatal(err)
	}
	if err := runGit(ctx, workDir, "remote", "add", "origin", bareDir); err != nil {
		t.Fatal(err)
	}
	if err := runGit(ctx, workDir, "push", "-u", "origin", "main"); err != nil {
		t.Fatal(err)
	}

	// Create candidate frozen commit V2.
	if err := os.WriteFile(filepath.Join(workDir, "exam.html"), []byte("trial-v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runGit(ctx, workDir, "add", "exam.html"); err != nil {
		t.Fatal(err)
	}
	if err := runGit(ctx, workDir, "commit", "-m", "feat: v2 trial prompt"); err != nil {
		t.Fatal(err)
	}
	frozenCommit := strings.TrimSpace(mustGitOut(t, workDir, "rev-parse", "HEAD"))
	frozenTree := strings.TrimSpace(mustGitOut(t, workDir, "rev-parse", "HEAD^{tree}"))

	// Advance local HEAD with an unreviewed commit that MUST NOT be pushed!
	if err := os.WriteFile(filepath.Join(workDir, "unreviewed.txt"), []byte("do not push\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runGit(ctx, workDir, "add", "unreviewed.txt"); err != nil {
		t.Fatal(err)
	}
	if err := runGit(ctx, workDir, "commit", "-m", "wip: unreviewed"); err != nil {
		t.Fatal(err)
	}
	movedHead := strings.TrimSpace(mustGitOut(t, workDir, "rev-parse", "HEAD"))
	if movedHead == frozenCommit {
		t.Fatal("expected HEAD to move past frozenCommit")
	}

	var mu sync.Mutex
	var prVerifyCalls int
	var lastPayload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/work-items/wi_1/delivery-sheet":
			_ = json.NewEncoder(w).Encode(domain.WorkItemDeliverySheet{
				WorkItem: domain.WorkItem{
					ID:           "wi_1",
					Key:          "WEX-1",
					ProjectID:    "wexam",
					RepositoryID: "repo-gh-wexam",
					Title:        "试考开考前也提示计入绩效",
					BaseBranch:   "main",
				},
				Candidates: []domain.Candidate{{
					ID:              "cand_v2",
					WorkItemID:      "wi_1",
					VersionLabel:    "V2",
					RepositoryID:    "repo-gh-wexam",
					BaseBranch:      "main",
					CommitSHA:       frozenCommit,
					TreeSHA:         frozenTree,
					EvidenceSummary: "试考明确不计成绩，正式考试保留绩效提醒",
				}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/work-items/wi_1/candidates/cand_v2/pr-verify":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			prVerifyCalls++
			callNo := prVerifyCalls
			lastPayload = body
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"status": map[string]any{
					"prUrl":              "https://github.com/cloudwaveai/wexam/pull/12",
					"prNumber":           12,
					"prBaseBranch":       body["targetBranch"],
					"sourceBranch":       body["sourceBranch"],
					"prHeadSha":          frozenCommit,
					"prTreeSha":          frozenTree,
					"duplicateBlocked":   callNo > 1,
					"remoteStepVerified": true,
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	cfg := Config{
		ServerURL:     srv.URL,
		APIToken:      "tok_test",
		WorktreeRoot:  filepath.Join(homeDir, "wt"),
		RepoCacheRoot: filepath.Join(homeDir, "repos"),
		RepoPaths:     map[string]string{"wexam": workDir},
	}
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	h := NewServer(svc)

	// 1. First click pushes exact frozen commit & creates PR.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/work-items/wi_1/candidates/cand_v2/pr-verify", bytes.NewReader([]byte(`{"createRemotePr":true}`)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify bare origin has webuddy/wex-1-v2 pointing strictly at frozenCommit (NOT movedHead!).
	remoteSHA := strings.TrimSpace(mustGitOut(t, bareDir, "rev-parse", "refs/heads/webuddy/wex-1-v2"))
	if remoteSHA != frozenCommit {
		t.Fatalf("expected pushed branch sha %s, got %s (movedHead=%s)", frozenCommit, remoteSHA, movedHead)
	}
	if _, exists := lastPayload["repoPath"]; exists {
		t.Fatalf("did not expect local repoPath to be forwarded to server: %+v", lastPayload)
	}
	if lastPayload["sourceBranch"] != "webuddy/wex-1-v2" || lastPayload["targetBranch"] != "main" {
		t.Fatalf("unexpected branch payload: %+v", lastPayload)
	}

	// 2. Second click is idempotent.
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/work-items/wi_1/candidates/cand_v2/pr-verify", bytes.NewReader([]byte(`{"createRemotePr":true}`)))
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), `"duplicateBlocked":true`) {
		t.Fatalf("expected idempotent 200 duplicateBlocked, got %d: %s", rec2.Code, rec2.Body.String())
	}

	// 3. Conflicting remote branch fails closed (no force push!).
	baseMain := strings.TrimSpace(mustGitOut(t, bareDir, "rev-parse", "refs/heads/main"))
	if err := runGit(ctx, bareDir, "update-ref", "refs/heads/webuddy/wex-1-v2", baseMain); err != nil {
		t.Fatal(err)
	}
	req3 := httptest.NewRequest(http.MethodPost, "/api/v1/work-items/wi_1/candidates/cand_v2/pr-verify", bytes.NewReader([]byte(`{"createRemotePr":true}`)))
	req3.Header.Set("Content-Type", "application/json")
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict on diverged remote branch, got %d: %s", rec3.Code, rec3.Body.String())
	}
}

func TestPublishHubKnowledgeRule_ReadsAtomIDAndPublishesMandatory(t *testing.T) {
	var seen []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/hub/knowledge/rules" {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		seen = append(seen, body)
		w.Header().Set("Content-Type", "application/json")
		if body["action"] == "create" {
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":   true,
				"atom": map[string]any{"id": "atom_123"},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "tok_test")
	id, err := c.PublishHubKnowledgeRule(context.Background(), GitKBPublishRequest{
		Title:     "试考规则",
		Content:   "试考不计成绩",
		ProjectID: "wexam",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if id != "atom_123" {
		t.Fatalf("expected atom_123, got %q", id)
	}
	if len(seen) != 2 || seen[1]["action"] != "publish" || seen[1]["id"] != "atom_123" || seen[1]["projectId"] != "wexam" || seen[1]["mandatory"] != true {
		t.Fatalf("unexpected hub calls: %+v", seen)
	}
}

func mustGitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gitOutput(context.Background(), dir, args...)
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return out
}
