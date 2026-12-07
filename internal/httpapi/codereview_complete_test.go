package httpapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/codereview"
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestCompleteLocalDelivery(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "complete-local-secret")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")

	origTenant := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenant })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()

	srv := New(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces"))), tracker.NewService(), "", "")

	body, _ := json.Marshal(map[string]any{"login": "alice", "password": "password123", "name": "Alice"})
	regReq := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", bytes.NewReader(body))
	regReq.Header.Set("Content-Type", "application/json")
	regReq.Header.Set("Origin", "http://example.com")
	regW := httptest.NewRecorder()
	srv.ServeHTTP(regW, regReq)
	if regW.Code != http.StatusOK {
		t.Fatalf("register failed: %d %s", regW.Code, regW.Body.String())
	}
	var regOut struct {
		User domain.User `json:"user"`
	}
	_ = json.Unmarshal(regW.Body.Bytes(), &regOut)
	var ck *http.Cookie
	for _, c := range regW.Result().Cookies() {
		if c.Name == authCookieName {
			ck = c
			break
		}
	}
	if ck == nil {
		t.Fatal("missing session cookie")
	}

	repoDir := t.TempDir()
	runGit := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		out, gerr := cmd.CombinedOutput()
		if gerr != nil {
			t.Fatalf("git %v failed: %v: %s", args, gerr, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init")
	runGit("config", "user.email", "alice@example.com")
	runGit("config", "user.name", "Alice")
	_ = os.WriteFile(filepath.Join(repoDir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "init")
	baseCommit := runGit("rev-parse", "HEAD")

	_ = os.WriteFile(filepath.Join(repoDir, "main.go"), []byte("package main\nfunc main() { println(1) }\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "feat")
	headCommit := runGit("rev-parse", "HEAD")
	diffCmd := exec.Command("git", "-C", repoDir, "diff", "--no-ext-diff", baseCommit+".."+headCommit, "--")
	diffRaw, derr := diffCmd.Output()
	if derr != nil {
		t.Fatalf("git diff failed: %v", derr)
	}
	diffText := string(diffRaw)

	const pid = "proj-complete-1"
	const iid = "issue-complete-1"
	_ = store.PutProject(domain.Project{ID: pid, Name: "LocalApp", OwnerID: regOut.User.ID})
	_ = defaultTenantStore.bindProjectTenant(pid, defaultTenantStore.activeTenantForUser(regOut.User.ID, false))
	_ = store.PutIssue(domain.Issue{
		ID: iid, ProjectID: pid, Title: "Local task", Status: "in_progress", Priority: "P1",
	})

	const revID = "rev-local-1"
	sum := sha256.Sum256([]byte(diffText))
	diffHash := hex.EncodeToString(sum[:])
	now := time.Now().UTC()
	rec := domain.CodeReviewRecord{
		ID: revID, ProjectID: pid, IssueID: iid,
		Title: "Local delivery change", Writer: "developer", Reviewer: "codex", Source: "manual",
		RepoPath: repoDir, BaseCommit: baseCommit, HeadCommit: headCommit,
		DiffPreview: diffText, DiffSHA256: diffHash,
		Verdict:    "pass",
		Complete:   true,
		TotalParts: 1,
		CreatedAt:  now,
	}
	rec.Binding = codereview.ComputeBinding(rec)
	_ = store.PutCodeReview(rec)

	callComplete := func(headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://example.com/api/codereview/reviews/"+revID+"/complete", nil)
		req.Header.Set("Origin", "http://example.com")
		req.AddCookie(ck)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		return w
	}

	// 1. Before human signoff, manual review fails delivery gate (409).
	w1 := callComplete(nil)
	if w1.Code != http.StatusConflict {
		t.Fatalf("expected 409 before signoff, got %d: %s", w1.Code, w1.Body.String())
	}

	// 2. Bearer/executor caller must be rejected (403).
	w2 := callComplete(map[string]string{"X-Webuddy-Executor": "bot"})
	if w2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for executor header, got %d: %s", w2.Code, w2.Body.String())
	}

	// 3. Submit human signoff, then complete local delivery -> 200 & issue marked delivered.
	_ = store.PutCodeReviewFeedback(domain.CodeReviewFeedback{
		ID: "fb-local-1", ReviewID: revID, ProjectID: pid,
		Binding: rec.Binding, Decision: "approve", Actor: "alice",
		Minutes: 2, Note: "approved", Current: true, CreatedAt: now,
	})
	w3 := callComplete(nil)
	if w3.Code != http.StatusOK {
		t.Fatalf("expected 200 after signoff, got %d: %s", w3.Code, w3.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(w3.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["deliveredPr"] != "local-delivered" || resp["issueClosed"] != true {
		t.Fatalf("unexpected complete response: %+v", resp)
	}
	gotRev, ok := store.CodeReview(revID)
	if !ok || gotRev.MergedAt == nil || gotRev.DeliveredPR != "local-delivered" {
		t.Fatalf("expected persisted MergedAt & local-delivered, got %+v", gotRev)
	}
	gotIss, ok := store.Issue(iid)
	if !ok || gotIss.Status != "done" || gotIss.DeliveryMRURL != "local-delivered" {
		t.Fatalf("expected linked issue marked done, got %+v", gotIss)
	}
}
