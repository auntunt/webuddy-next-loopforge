package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestParseLsRemoteBranches(t *testing.T) {
	sample := "ref: refs/heads/webuddy-dev\tHEAD\nabc123\tHEAD\nabc123\trefs/heads/webuddy-dev\ndef456\trefs/heads/main\n"
	def, branches := parseLsRemoteBranches(sample)
	if def != "webuddy-dev" {
		t.Fatalf("expected default branch webuddy-dev, got %q", def)
	}
	if !branches["webuddy-dev"] || !branches["main"] || branches["master"] {
		t.Fatalf("unexpected branches map: %#v", branches)
	}
}

func TestSilentHealProjectDefaultWorkflow(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer st.Close()
	_ = st.PutWorkflow(domain.WorkflowDefinition{ID: repo.PstackVerifiableDeliveryWorkflowID, Name: "pstack delivery"})
	_ = st.PutProject(domain.Project{ID: "compuplo", Key: "COMPUPLO", Name: "COMPUPLO", WorkflowID: "generic-backend-delivery"})

	d := &deps{repo: st}
	healed := d.silentHealAllProjectsOnBoot()
	if healed < 1 {
		t.Fatalf("expected >=1 healed project, got %d", healed)
	}
	got, ok := st.Project("compuplo")
	if !ok || got.WorkflowID != repo.PstackVerifiableDeliveryWorkflowID {
		t.Fatalf("expected project default workflow migrated to %q, got %q", repo.PstackVerifiableDeliveryWorkflowID, got.WorkflowID)
	}
}

func TestSilentHealerPreservesSharedSSHCloneURLBlocksSSRFAndBoundsSSHTimeout(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer st.Close()

	// 1. SSRF targets (cloud metadata, loopback, unspecified) must short-circuit immediately.
	for _, bad := range []string{
		"http://169.254.169.254/latest/meta-data",
		"http://127.0.0.2:8080/org/repo.git",
		"http://0.0.0.0/org/repo.git",
		"https://metadata.google.internal/a/b",
	} {
		if !isSyntheticOrLocalLoopbackHost(bad) {
			t.Errorf("isSyntheticOrLocalLoopbackHost(%q) = false, want true", bad)
		}
	}

	// 2. Converting SSH -> HTTPS for an actor with an HTTPS token must NOT mutate the shared DB record.
	_ = st.PutUser(domain.User{ID: 42, LoginName: "alice", GitToken: "ghp_testtoken1234567890"})
	_ = st.PutProject(domain.Project{ID: "p-ssh", Key: "PSSH", Name: "SSH Repo", OwnerID: 42})
	origRepo := domain.Repository{
		ID:            "repo-ssh",
		ProjectID:     "p-ssh",
		Name:          "demo",
		CloneURL:      "git@github.com:example-org/demo.git",
		DefaultBranch: "main",
	}
	_ = st.PutRepository(origRepo)

	d := &deps{repo: st}
	// Replace host with blackhole RFC 5737 IP to also assert bounded <= 6s timeout on unreachable SSH.
	sshBlackhole := domain.Repository{
		ID:            "repo-ssh-bh",
		ProjectID:     "p-ssh",
		Name:          "bh",
		CloneURL:      "git@192.0.2.1:owner/repo.git",
		DefaultBranch: "main",
	}
	_ = st.PutRepository(sshBlackhole)
	start := time.Now()
	_, _ = d.silentHealRepositoryBeforeDispatch(context.Background(), sshBlackhole, 42)
	if elapsed := time.Since(start); elapsed > 6*time.Second {
		t.Fatalf("silentHealRepositoryBeforeDispatch hung on unreachable SSH for %v", elapsed)
	}

	// With github.com HTTPS token, returned in-memory copy uses HTTPS while DB retains original SSH URL.
	healedRepo, _ := d.silentHealRepositoryBeforeDispatch(context.Background(), origRepo, 42)
	if healedRepo.CloneURL != "https://github.com/example-org/demo.git" {
		t.Fatalf("expected runtime HTTPS CloneURL, got %q", healedRepo.CloneURL)
	}
	stored, ok := st.Repository("repo-ssh")
	if !ok || stored.CloneURL != origRepo.CloneURL {
		t.Fatalf("expected shared DB CloneURL preserved as %q, got %q", origRepo.CloneURL, stored.CloneURL)
	}
}

func TestFullAutonomyRequiresPlatformAdmin(t *testing.T) {
	store, srv := setupSecurityRegressionServer(t)
	ckAdmin, _ := regSecurityUser(t, srv, store, "admin", "Admin")
	ckMember, memberID := regSecurityUser(t, srv, store, "member1", "Member")

	callProj := func(ck *http.Cookie, payload map[string]any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "http://example.com/api/projects", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		req.AddCookie(ck)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// Regular member cannot create a project with fullAutonomy=true (prevents danger-full-access escalation).
	recDeny := callProj(ckMember, map[string]any{
		"id": "p-member-auto", "key": "PMA", "name": "Member Auto", "fullAutonomy": true,
	})
	if recDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when non-admin enables fullAutonomy, got %d %s", recDeny.Code, recDeny.Body.String())
	}

	// Regular member can create normal project (fullAutonomy=false).
	recNormal := callProj(ckMember, map[string]any{
		"id": "p-member-norm", "key": "PMN", "name": "Member Normal", "fullAutonomy": false,
	})
	if recNormal.Code != http.StatusOK {
		t.Fatalf("expected 200 for normal project, got %d %s", recNormal.Code, recNormal.Body.String())
	}

	// Platform admin CAN enable fullAutonomy on that project.
	recAdmin := callProj(ckAdmin, map[string]any{
		"id": "p-member-norm", "key": "PMN", "name": "Member Normal", "ownerId": memberID, "fullAutonomy": true,
	})
	if recAdmin.Code != http.StatusOK {
		t.Fatalf("expected 200 when admin enables fullAutonomy, got %d %s", recAdmin.Code, recAdmin.Body.String())
	}
	if p, ok := store.Project("p-member-norm"); !ok || !p.FullAutonomy {
		t.Fatalf("expected fullAutonomy=true saved by admin, got %+v", p)
	}

	// Regular member editing description (omitting fullAutonomy) succeeds and preserves admin-approved setting.
	recEdit := callProj(ckMember, map[string]any{
		"id": "p-member-norm", "key": "PMN", "name": "Member Normal Edited",
	})
	if recEdit.Code != http.StatusOK {
		t.Fatalf("expected 200 on member partial edit, got %d %s", recEdit.Code, recEdit.Body.String())
	}
	if p, ok := store.Project("p-member-norm"); !ok || !p.FullAutonomy {
		t.Fatalf("expected fullAutonomy preserved on partial edit, got %+v", p)
	}
}

func TestWindowsInstallPS1UsesSafeSingleQuotingAndNoPersistedToken(t *testing.T) {
	if !strings.Contains(windowsInstallPS1, "function Quote-PsSingle") {
		t.Fatalf("runner_install.ps1 must define Quote-PsSingle for safe PowerShell escaping")
	}
	if strings.Contains(windowsInstallPS1, `$_ -replace '"', '\"'`) {
		t.Fatalf("runner_install.ps1 must not use broken C-style double-quote escaping")
	}
	if strings.Contains(windowsInstallPS1, `if ($Token) { $persistedArgs += @("-token", $Token) }`) {
		t.Fatalf("runner_install.ps1 must not persist bootstrap -token into start-runner.ps1")
	}
	if !strings.Contains(windowsInstallPS1, "AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN = $Token") {
		t.Fatalf("runner_install.ps1 should pass bootstrap token via process environment on initial service launch")
	}
}
