package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/codereview"
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
	"agentflow/internal/webuddykb"
)

func TestWebuddyKBMCPProjectAuthAndSensitiveFileGuard(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "step1-sec-secret")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")

	origTenantStore := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenantStore })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()

	srv := New(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces"))), tracker.NewService(), "", "")

	register := func(login string) (domain.User, *http.Cookie) {
		body, _ := json.Marshal(map[string]any{"login": login, "password": "password123", "name": login})
		req := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("register %s failed (%d): %s", login, w.Code, w.Body.String())
		}
		var out struct {
			User domain.User `json:"user"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		for _, ck := range w.Result().Cookies() {
			if ck.Name == authCookieName {
				return out.User, ck
			}
		}
		t.Fatalf("missing session cookie for %s", login)
		return domain.User{}, nil
	}

	userA, ckA := register("alice-kb")
	userB, ckB := register("bob-kb")

	repoA := t.TempDir()
	_ = os.WriteFile(filepath.Join(repoA, "main.go"), []byte("package main\nfunc main(){}\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repoA, ".env"), []byte("DB_PASS=super-secret-value\n"), 0o644)

	repoB := t.TempDir()
	_ = os.WriteFile(filepath.Join(repoB, "secret.go"), []byte("package secret\n"), 0o644)

	_ = store.PutProject(domain.Project{ID: "proj-a", Name: "Project A", OwnerID: userA.ID})
	_ = store.PutProject(domain.Project{ID: "proj-b", Name: "Project B", OwnerID: userB.ID})
	_ = defaultTenantStore.bindProjectTenant("proj-a", defaultTenantStore.activeTenantForUser(userA.ID, false))
	_ = defaultTenantStore.bindProjectTenant("proj-b", defaultTenantStore.activeTenantForUser(userB.ID, false))

	_ = store.PutRepository(domain.Repository{ID: "repo-a", ProjectID: "proj-a", Name: "Repo A", LocalPath: repoA, CloneURL: "https://github.com/acme/repo-a.git"})
	_ = store.PutRepository(domain.Repository{ID: "repo-b", ProjectID: "proj-b", Name: "Repo B", LocalPath: repoB, CloneURL: "https://github.com/acme/repo-b.git"})

	callKBMCP := func(ck *http.Cookie, toolName string, args map[string]any) map[string]any {
		payload := map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      toolName,
				"arguments": args,
			},
		}
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "http://example.com/api/webuddy/kb/mcp", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		req.AddCookie(ck)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}

	// 1. User B MUST be blocked from reading User A's repo via explicit repoPath!
	resCross := callKBMCP(ckB, "kb_fetch", map[string]any{"repoPath": repoA, "path": "main.go"})
	resultMap, _ := resCross["result"].(map[string]any)
	if isErr, _ := resultMap["isError"].(bool); !isErr {
		t.Fatalf("expected cross-tenant KB MCP call to be rejected with isError=true, got: %+v", resCross)
	}

	// 2. User A reading .env in their own authorized repo via repoRemote MUST be blocked!
	resEnv := callKBMCP(ckA, "kb_fetch", map[string]any{"repoRemote": "https://github.com/acme/repo-a.git", "path": ".env"})
	envResult, _ := resEnv["result"].(map[string]any)
	if isErr, _ := envResult["isError"].(bool); !isErr {
		t.Fatalf("expected .env read to be blocked, got: %+v", resEnv)
	}
	envJSON, _ := json.Marshal(envResult)
	if strings.Contains(string(envJSON), "super-secret-value") {
		t.Fatalf("secret leaked in response: %s", string(envJSON))
	}

	// 3. User A reading normal main.go via SSH-formatted repoRemote MUST succeed!
	resOK := callKBMCP(ckA, "kb_fetch", map[string]any{"repoRemote": "git@github.com:acme/repo-a.git", "path": "main.go"})
	okResult, _ := resOK["result"].(map[string]any)
	if isErr, _ := okResult["isError"].(bool); isErr {
		t.Fatalf("expected authorized repoRemote read of main.go to succeed, got: %+v", resOK)
	}
	okJSON, _ := json.Marshal(okResult)
	if !strings.Contains(string(okJSON), "package main") {
		t.Fatalf("expected main.go content, got: %s", string(okJSON))
	}

	// 4. Direct bridge.py verify_evidence on .env must also fail cleanly!
	svc := webuddykb.NewService()
	if _, err := svc.VerifyEvidence(t.Context(), repoA, ".env:1"); err == nil {
		t.Fatalf("expected VerifyEvidence on .env:1 to be blocked")
	}
}

func TestDeliveryGateBlocksManualUnknownAndIncomplete(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	_ = f.s.PutProject(domain.Project{ID: "proj-gate", Name: "Gate Project", OwnerID: f.user.ID})

	cases := []struct {
		name   string
		record domain.CodeReviewRecord
	}{
		{
			name: "manual source rejected even if verdict pass",
			record: domain.CodeReviewRecord{
				ID: "cr-manual", ProjectID: "proj-gate", Source: "manual",
				RepoPath: "/tmp/nonexistent-ok", BaseCommit: "abc", HeadCommit: "def",
				Verdict: "pass", Complete: true,
			},
		},
		{
			name: "incomplete review rejected",
			record: domain.CodeReviewRecord{
				ID: "cr-incomp", ProjectID: "proj-gate", Source: "ai",
				RepoPath: "/tmp/nonexistent-ok", BaseCommit: "abc", HeadCommit: "def",
				Verdict: "pass", Complete: false, Uncovered: []string{"二进制内容需专门验证"},
			},
		},
		{
			name: "unknown verdict rejected",
			record: domain.CodeReviewRecord{
				ID: "cr-unknown", ProjectID: "proj-gate", Source: "ai",
				RepoPath: "/tmp/nonexistent-ok", BaseCommit: "abc", HeadCommit: "def",
				Verdict: "unknown", Complete: true,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := tc.record
			rec.Binding = codereview.ComputeBinding(rec)
			if err := f.s.PutCodeReview(rec); err != nil {
				t.Fatalf("put review: %v", err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/codereview/reviews/"+rec.ID+"/deliver-pr", bytes.NewReader([]byte(`{}`)))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			f.h.ServeHTTP(w, req)
			if w.Code != http.StatusConflict {
				t.Fatalf("expected 409 Conflict for %s, got %d (%s)", tc.name, w.Code, w.Body.String())
			}
		})
	}
}
