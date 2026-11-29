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
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestWebuddyP0SecurityIsolation(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "p0-security-secret")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")
	autotestDir := t.TempDir()
	t.Setenv("AGENTFLOW_AUTOTEST_DIR", autotestDir)
	t.Setenv("WEBUDDY_UPLOADED_REPOS_DIR", t.TempDir())

	origTenantStore := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenantStore })

	origATStore := defaultAutoTestStore
	defaultAutoTestStore = &autoTestStore{}
	t.Cleanup(func() { defaultAutoTestStore = origATStore })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()

	srv := New(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces"))), tracker.NewService(), "", "")

	doJSON := func(method, path string, body any, ck *http.Cookie) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, "http://example.com"+path, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		if ck != nil {
			req.AddCookie(ck)
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		return w
	}

	registerUser := func(login, password, name string) (domain.User, *http.Cookie) {
		w := doJSON(http.MethodPost, "/api/auth/register", map[string]any{
			"login":    login,
			"password": password,
			"name":     name,
		}, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("register %s failed: %d %s", login, w.Code, w.Body.String())
		}
		var out struct {
			User domain.User `json:"user"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode register %s: %v", login, err)
		}
		var sessionCookie *http.Cookie
		for _, ck := range w.Result().Cookies() {
			if ck.Name == authCookieName {
				sessionCookie = ck
				break
			}
		}
		if sessionCookie == nil {
			t.Fatalf("register %s did not return session cookie", login)
		}
		return out.User, sessionCookie
	}

	// #3: First registered user is platform admin; subsequent users get isolated personal tenants.
	admin, adminCookie := registerUser("secadmin", "Passw0rd1!", "Sec Admin")
	bob, bobCookie := registerUser("secbob", "Passw0rd1!", "Sec Bob")
	_, carolCookie := registerUser("seccarol", "Passw0rd1!", "Sec Carol")

	if tid := defaultTenantStore.activeTenantForUser(bob.ID, false); !strings.HasPrefix(tid, "tenant-personal-") {
		t.Fatalf("expected bob in personal tenant, got %q", tid)
	}
	if _, inDefault := defaultTenantStore.userTenantRole(DefaultTenantID, bob.ID); inDefault {
		t.Fatalf("self-registered user bob must not auto-join default tenant")
	}

	// Carol creates a team tenant and invites Bob as plain member; Bob must NOT see Carol's member list.
	wTeam := doJSON(http.MethodPost, "/api/tenants", map[string]any{"name": "Carol Team"}, carolCookie)
	if wTeam.Code != http.StatusOK {
		t.Fatalf("create carol team failed: %d %s", wTeam.Code, wTeam.Body.String())
	}
	var teamRes struct {
		Tenant Tenant `json:"tenant"`
	}
	_ = json.Unmarshal(wTeam.Body.Bytes(), &teamRes)
	_ = doJSON(http.MethodPost, "/api/tenants/"+teamRes.Tenant.ID+"/members", map[string]any{
		"loginName": bob.LoginName,
		"role":      "member",
	}, carolCookie)

	wTenants := doJSON(http.MethodGet, "/api/tenants", nil, bobCookie)
	if wTenants.Code != http.StatusOK {
		t.Fatalf("GET /api/tenants failed: %d", wTenants.Code)
	}
	var tenantsList struct {
		Tenants []struct {
			ID      string         `json:"id"`
			Members []TenantMember `json:"members"`
		} `json:"tenants"`
	}
	_ = json.Unmarshal(wTenants.Body.Bytes(), &tenantsList)
	for _, item := range tenantsList.Tenants {
		if item.ID == teamRes.Tenant.ID && len(item.Members) > 0 {
			t.Fatalf("non-manager bob should not see member list of carol's tenant: %+v", item.Members)
		}
	}

	// Seed admin project + resources in default tenant.
	projDir := t.TempDir()
	_ = store.PutProject(domain.Project{ID: "proj-a", Name: "Alpha Secret", OwnerID: admin.ID})
	_ = defaultTenantStore.bindProjectTenant("proj-a", DefaultTenantID)
	_ = store.PutRepository(domain.Repository{ID: "repo-a", ProjectID: "proj-a", Provider: "archive", Name: "secret-repo", LocalPath: projDir})
	_ = store.PutAgent(domain.AgentDefinition{ID: "agent-a", ProjectID: "proj-a", Name: "secret-agent", ExecutorID: "codex"})
	_ = store.PutSandbox(domain.SandboxProfile{ID: "sb-a", ProjectID: "proj-a", Name: "secret-sb", Driver: "local"})
	_ = store.PutRun(domain.Run{
		ID:         "run-a",
		WorkflowID: "pstack",
		Status:     "succeeded",
		ExecutionContext: domain.TelemetryContext{
			ProjectID:         "proj-a",
			ResponsibleUserID: admin.ID,
		},
	})
	_ = store.PutAssistantSession(admin.ID, domain.AssistantSession{
		ID:        "sess-a",
		ProjectID: "proj-a",
		Title:     "Alpha Secret Chat",
		UserID:    admin.ID,
		Messages:  []domain.AssistantMessage{{Role: "user", Content: "secret question", CreatedAt: time.Now().UTC()}},
	})
	shotDir := filepath.Join(autotestDir, "screenshots")
	_ = os.MkdirAll(shotDir, 0o755)
	_ = os.WriteFile(filepath.Join(shotDir, "shot-a.png"), []byte{0x89, 'P', 'N', 'G'}, 0o644)
	_ = defaultAutoTestStore.appendRun(AutoTestRun{
		ID:        "at-run-a",
		TenantID:  DefaultTenantID,
		ProjectID: "proj-a",
		CaseID:    "case-a",
		Status:    "passed",
		StepResults: []AutoTestStepResult{{
			StepIndex:     0,
			ScreenshotURL: "/api/webuddy/autotest/screenshots/shot-a.png",
		}},
	})

	// #1: Non-admin blocked from host-level previewStart/previewStop.
	if w := doJSON(http.MethodPost, "/api/webuddy/preview/start", map[string]any{"projectId": "proj-a"}, bobCookie); w.Code != http.StatusForbidden {
		t.Fatalf("non-admin preview/start must return 403, got %d %s", w.Code, w.Body.String())
	}
	if w := doJSON(http.MethodPost, "/api/webuddy/preview/stop", map[string]any{"projectId": "proj-a"}, bobCookie); w.Code != http.StatusForbidden {
		t.Fatalf("non-admin preview/stop must return 403, got %d %s", w.Code, w.Body.String())
	}

	// #2: Non-admin blocked from mount-kb; admin blocked from disallowed paths like /etc; overview strips host KBs/MCPs.
	if w := doJSON(http.MethodPost, "/api/webuddy/env/mount-kb", map[string]any{"localPath": "/etc"}, bobCookie); w.Code != http.StatusForbidden {
		t.Fatalf("non-admin mount-kb must return 403, got %d %s", w.Code, w.Body.String())
	}
	if w := doJSON(http.MethodPost, "/api/webuddy/env/mount-kb", map[string]any{"localPath": "/etc"}, adminCookie); w.Code != http.StatusForbidden {
		t.Fatalf("admin mount-kb on /etc must be rejected with 403, got %d %s", w.Code, w.Body.String())
	}
	wOv := doJSON(http.MethodGet, "/api/webuddy/env/overview", nil, bobCookie)
	if wOv.Code != http.StatusOK {
		t.Fatalf("GET /api/webuddy/env/overview failed: %d %s", wOv.Code, wOv.Body.String())
	}
	var ov struct {
		KnowledgeBases []any `json:"knowledgeBases"`
		ExternalMCPs   []any `json:"externalMcps"`
	}
	_ = json.Unmarshal(wOv.Body.Bytes(), &ov)
	if len(ov.KnowledgeBases) != 0 || len(ov.ExternalMCPs) != 0 {
		t.Fatalf("non-admin env/overview leaked host KBs/MCPs: %s", wOv.Body.String())
	}

	// #3 & #4: Cross-tenant read/list isolation across projects, runs, sessions, screenshots, catalog, and users.
	for _, tc := range []struct {
		name      string
		path      string
		forbidden string
	}{
		{"projects", "/api/projects", "proj-a"},
		{"runs", "/api/runs", "run-a"},
		{"repositories", "/api/repositories", "repo-a"},
		{"agents", "/api/agents", "agent-a"},
		{"sandboxes", "/api/sandboxes", "sb-a"},
		{"users", "/api/users", "secadmin"},
	} {
		w := doJSON(http.MethodGet, tc.path, nil, bobCookie)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s failed: %d %s", tc.name, w.Code, w.Body.String())
		}
		if bytes.Contains(w.Body.Bytes(), []byte(tc.forbidden)) {
			t.Fatalf("CROSS-TENANT LEAK in GET %s: found %q in %s", tc.name, tc.forbidden, w.Body.String())
		}
	}
	// While in his personal tenant, Bob sees only himself in /api/users; after switching
	// into Carol's shared team tenant, Bob sees co-tenant seccarol while secadmin stays hidden.
	if wUsers := doJSON(http.MethodGet, "/api/users", nil, bobCookie); bytes.Contains(wUsers.Body.Bytes(), []byte("secadmin")) || bytes.Contains(wUsers.Body.Bytes(), []byte("seccarol")) {
		t.Fatalf("expected bob in personal tenant to see only himself in /api/users, got %s", wUsers.Body.String())
	}
	if wSw := doJSON(http.MethodPost, "/api/tenants/switch", map[string]any{"tenantId": teamRes.Tenant.ID}, bobCookie); wSw.Code != http.StatusOK {
		t.Fatalf("switch bob to carol team failed: %d %s", wSw.Code, wSw.Body.String())
	}
	if wUsers := doJSON(http.MethodGet, "/api/users", nil, bobCookie); !bytes.Contains(wUsers.Body.Bytes(), []byte("seccarol")) || bytes.Contains(wUsers.Body.Bytes(), []byte("secadmin")) {
		t.Fatalf("expected bob to see co-tenant carol (and not secadmin) in /api/users, got %s", wUsers.Body.String())
	}

	for _, path := range []string{
		"/api/runs/run-a",
		"/api/runs/run-a/workspace",
		"/api/assistant/sessions/sess-a",
		"/api/webuddy/autotest/screenshots/shot-a.png",
	} {
		w := doJSON(http.MethodGet, path, nil, bobCookie)
		if w.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for cross-tenant GET %s, got %d %s", path, w.Code, w.Body.String())
		}
	}

	// Platform admin can read screenshot and gets private, no-store cache headers.
	wShot := doJSON(http.MethodGet, "/api/webuddy/autotest/screenshots/shot-a.png", nil, adminCookie)
	if wShot.Code != http.StatusOK || wShot.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("admin screenshot status=%d cache-control=%q", wShot.Code, wShot.Header().Get("Cache-Control"))
	}

	// /api/health reports KB bridge availability and resolution source.
	wHealth := doJSON(http.MethodGet, "/api/health", nil, nil)
	if wHealth.Code != http.StatusOK || !bytes.Contains(wHealth.Body.Bytes(), []byte(`"available":true`)) || !bytes.Contains(wHealth.Body.Bytes(), []byte(`"source":"`)) {
		t.Fatalf("expected /api/health kb.available=true and source, got %d %s", wHealth.Code, wHealth.Body.String())
	}

	// P0-B, P1-2, P2-12: Non-admin blocked from probe & pick-folder, and redacted on executors & kb/repos.
	if wProbe := doJSON(http.MethodPost, "/api/webuddy/env/probe?sync=1", nil, bobCookie); wProbe.Code != http.StatusForbidden {
		t.Fatalf("non-admin POST /api/webuddy/env/probe must return 403, got %d %s", wProbe.Code, wProbe.Body.String())
	}
	if wPick := doJSON(http.MethodPost, "/api/webuddy/kb/pick-folder", nil, bobCookie); wPick.Code != http.StatusForbidden {
		t.Fatalf("non-admin POST /api/webuddy/kb/pick-folder must return 403, got %d %s", wPick.Code, wPick.Body.String())
	}
	wExec := doJSON(http.MethodGet, "/api/codereview/executors", nil, bobCookie)
	if wExec.Code != http.StatusOK {
		t.Fatalf("GET /api/codereview/executors failed: %d %s", wExec.Code, wExec.Body.String())
	}
	var execOut struct {
		Host       string `json:"host"`
		CanPickDir bool   `json:"canPickDir"`
		Executors  []struct {
			Path     string `json:"path"`
			AuthHint string `json:"authHint"`
		} `json:"executors"`
	}
	_ = json.Unmarshal(wExec.Body.Bytes(), &execOut)
	if execOut.Host != "" || execOut.CanPickDir {
		t.Fatalf("non-admin codereview/executors leaked host=%q canPickDir=%v", execOut.Host, execOut.CanPickDir)
	}
	for _, ex := range execOut.Executors {
		if ex.Path != "" || ex.AuthHint != "" {
			t.Fatalf("non-admin codereview/executors leaked executor path/authHint: %+v", ex)
		}
	}
	wKBRepos := doJSON(http.MethodGet, "/api/webuddy/kb/repos", nil, bobCookie)
	if wKBRepos.Code != http.StatusOK {
		t.Fatalf("GET /api/webuddy/kb/repos failed: %d %s", wKBRepos.Code, wKBRepos.Body.String())
	}
	var kbReposOut struct {
		Host string `json:"host"`
	}
	_ = json.Unmarshal(wKBRepos.Body.Bytes(), &kbReposOut)
	if kbReposOut.Host != "" {
		t.Fatalf("non-admin kb/repos leaked host=%q", kbReposOut.Host)
	}

	// Empty localPath in mount-kb returns 400 (not 403).
	if wEmptyMount := doJSON(http.MethodPost, "/api/webuddy/env/mount-kb", map[string]any{"localPath": "  "}, adminCookie); wEmptyMount.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty mount-kb localPath, got %d %s", wEmptyMount.Code, wEmptyMount.Body.String())
	}

	// Non-admin env/overview redacts host paths, hostname, and gatewayUrl.
	var ovDetail struct {
		Server struct {
			Host string `json:"host"`
			CLIs []struct {
				Path       string `json:"path"`
				GatewayURL string `json:"gatewayUrl"`
			} `json:"clis"`
		} `json:"server"`
	}
	_ = json.Unmarshal(wOv.Body.Bytes(), &ovDetail)
	if ovDetail.Server.Host != "" {
		t.Fatalf("non-admin env/overview leaked server.host=%q", ovDetail.Server.Host)
	}
	for _, cli := range ovDetail.Server.CLIs {
		if cli.Path != "" || cli.GatewayURL != "" {
			t.Fatalf("non-admin env/overview leaked host CLI path/gateway: %+v", cli)
		}
	}

	// P0-2: GET /api/issues/:id rejects cross-tenant readers with 403.
	_ = store.PutIssue(domain.Issue{ID: "iss-secret-a", ProjectID: "proj-a", Title: "Confidential Issue", Source: "local", Status: "open"})
	if wIss := doJSON(http.MethodGet, "/api/issues/iss-secret-a", nil, bobCookie); wIss.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-tenant GET /api/issues/iss-secret-a, got %d %s", wIss.Code, wIss.Body.String())
	}

	// P0-3: Platform-admin created project gets non-zero OwnerID, and cross-tenant users cannot read/put/delete its chat sessions.
	wAdminProj := doJSON(http.MethodPost, "/api/projects", map[string]any{"id": "admin-secret", "name": "Admin Secret"}, adminCookie)
	if wAdminProj.Code != http.StatusOK {
		t.Fatalf("admin create project failed: %d %s", wAdminProj.Code, wAdminProj.Body.String())
	}
	adminProj, _ := store.Project("admin-secret")
	if adminProj.OwnerID != admin.ID {
		t.Fatalf("expected admin-created project OwnerID=%d, got %d", admin.ID, adminProj.OwnerID)
	}
	_ = store.PutAssistantSession(admin.ID, domain.AssistantSession{
		ID: "sess-admin-owned", ProjectID: "admin-secret", Title: "Admin Chat", UserID: admin.ID,
		Messages: []domain.AssistantMessage{{Role: "user", Content: "top secret", CreatedAt: time.Now().UTC()}},
	})
	if wGetSess := doJSON(http.MethodGet, "/api/assistant/sessions/sess-admin-owned", nil, bobCookie); wGetSess.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for bob reading admin-secret session, got %d %s", wGetSess.Code, wGetSess.Body.String())
	}
	if wDelSess := doJSON(http.MethodDelete, "/api/assistant/sessions/sess-admin-owned", nil, bobCookie); wDelSess.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for bob deleting admin-secret session, got %d %s", wDelSess.Code, wDelSess.Body.String())
	}
	if wPutSess := doJSON(http.MethodPut, "/api/assistant/sessions/sess-bob-inject", map[string]any{"id": "sess-bob-inject", "projectId": "admin-secret", "title": "Inject"}, bobCookie); wPutSess.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for bob writing session into admin-secret, got %d %s", wPutSess.Code, wPutSess.Body.String())
	}

	// P0-1: Archive upload collision guard (kb-audit vs kb.audit across tenants) & first-upload .tmh stripping.
	_ = doJSON(http.MethodPost, "/api/projects", map[string]any{"id": "kb-audit", "name": "KB Audit Admin"}, adminCookie)
	_ = doJSON(http.MethodPost, "/api/projects", map[string]any{"id": "kb.audit", "name": "KB Audit Bob"}, bobCookie)

	adminZip := buildTestZip(t, map[string]string{
		"repo/main.go":    "package main\nconst secret = \"admin-only\"\n",
		"repo/.tmh/kb.db": "FAKE-UNTRUSTED-KB-CACHE",
	})
	bobZip := buildTestZip(t, map[string]string{
		"repo/inject.go": "package main\n// bob\n",
	})

	uploadAuthed := func(pid string, ck *http.Cookie, z []byte) (int, map[string]any) {
		w := uploadArchiveReqWithCookie(t, srv, pid, "src.zip", z, ck)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}

	codeA, resA := uploadAuthed("kb-audit", adminCookie, adminZip)
	if codeA != http.StatusOK {
		t.Fatalf("admin upload kb-audit failed: %d %v", codeA, resA)
	}
	adminLP, _ := resA["localPath"].(string)
	if _, err := os.Stat(filepath.Join(adminLP, ".tmh", "kb.db")); err == nil {
		t.Fatal("first-time archive upload must strip untrusted .tmh/kb.db supplied inside the zip")
	}

	codeB, resB := uploadAuthed("kb.audit", bobCookie, bobZip)
	if codeB != http.StatusOK {
		t.Fatalf("bob upload kb.audit failed: %d %v", codeB, resB)
	}
	bobLP, _ := resB["localPath"].(string)
	if bobLP == "" || bobLP == adminLP || resB["repoId"] == resA["repoId"] {
		t.Fatalf("cross-tenant collision between kb-audit and kb.audit: admin=%v bob=%v", resA, resB)
	}
	if _, err := os.Stat(filepath.Join(adminLP, "main.go")); err != nil {
		t.Fatalf("admin kb-audit directory was corrupted by bob's kb.audit upload: %v", err)
	}
	if wCrossCR := doJSON(http.MethodPost, "/api/codereview/reviews", map[string]any{
		"projectId": "kb.audit",
		"repoPath":  adminLP,
		"diff":      "diff --git a/x b/x\n+x\n",
	}, bobCookie); wCrossCR.Code != http.StatusBadRequest && wCrossCR.Code != http.StatusForbidden {
		t.Fatalf("bob must not access admin's repoPath via codereview, got %d %s", wCrossCR.Code, wCrossCR.Body.String())
	}
}
