package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRetest2a54291b_ServerFixes(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "0")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())
	t.Setenv("WEBUDDY_TEAM_KB_DIR", t.TempDir())

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })

	srv := NewWithNotifications(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "", notification.New(store))
	doReq := func(method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, "http://example.com"+path, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		return w
	}

	// Seed project with two repositories.
	_ = store.PutProject(domain.Project{ID: "proj-p", Key: "EXP", Name: "P", DefaultRepositoryID: "repo-p"})
	_ = store.PutRepository(domain.Repository{ID: "repo-p", ProjectID: "proj-p", Name: "export", CloneURL: "https://example.invalid/acme/export-sample.git"})
	_ = store.PutRepository(domain.Repository{ID: "repo-b", ProjectID: "proj-p", Name: "backend", CloneURL: "https://example.invalid/acme/backend.git"})

	h := &collabHandlers{deps: &deps{repo: store}}

	// P1-07: https://...:443 matches https://... while :2222 is rejected.
	if !sameGitOriginForProvenance(
		normalizeRepoOriginForProvenance("https://example.invalid/acme/export-sample.git"),
		normalizeRepoOriginForProvenance("https://example.invalid:443/acme/export-sample.git"),
	) {
		t.Fatalf("P1-07: expected explicit :443 HTTPS origin to match default HTTPS")
	}
	if sameGitOriginForProvenance(
		normalizeRepoOriginForProvenance("https://example.invalid/acme/export-sample.git"),
		normalizeRepoOriginForProvenance("ssh://git@example.invalid:2222/acme/export-sample.git"),
	) {
		t.Fatalf("P1-07 control: non-default port :2222 must not match")
	}

	// P0-03 & P0-04 server: topic requests monthly-export, candidate self-reports branch=v2-dev & expectedBranch=v2-dev -> MUST reject!
	mismatch := h.deliveryProvenanceMismatchReason(store, domain.CollabTopic{
		ID:           "ct_br",
		ProjectID:    "proj-p",
		RepositoryID: "repo-p",
		BaseBranch:   "monthly-export",
	}, domain.DeliveryCandidate{
		ID:             "cand_1",
		SourceKind:     "loop_verified",
		RepositoryID:   "repo-p",
		RepoOrigin:     "https://example.invalid:443/acme/export-sample.git",
		Branch:         "v2-dev",
		ExpectedBranch: "v2-dev",
	})
	if !strings.Contains(mismatch, "v2-dev") || !strings.Contains(mismatch, "monthly-export") {
		t.Fatalf("P0-03/P0-04: expected branch mismatch reason against topic.BaseBranch, got %q", mismatch)
	}

	// Positive control: matching branch + :443 HTTPS origin passes!
	okReason := h.deliveryProvenanceMismatchReason(store, domain.CollabTopic{
		ID:           "ct_br",
		ProjectID:    "proj-p",
		RepositoryID: "repo-p",
		BaseBranch:   "monthly-export",
	}, domain.DeliveryCandidate{
		ID:             "cand_2",
		SourceKind:     "loop_verified",
		RepositoryID:   "repo-p",
		RepoOrigin:     "https://example.invalid:443/acme/export-sample.git",
		Branch:         "monthly-export",
		ExpectedBranch: "monthly-export",
	})
	if okReason != "" {
		t.Fatalf("expected matching branch + :443 origin to pass provenance check, got %q", okReason)
	}

	// P2-02: accepted nextGap displays actual acceptor instead of repeating NextOwner.
	stage, gap := computeNextGap(domain.UnifiedDeliverySheet{
		NextOwner: "carol-e2e",
		CurrentCandidate: &domain.DeliveryCandidateView{
			DeliveryCandidate: domain.DeliveryCandidate{
				VersionLabel:       "V2",
				TargetEnv:          domain.DeliveryEnvLocalSample,
				VerificationStatus: domain.VerificationPassed,
			},
			LatestStage: domain.AcceptanceStageBusinessAccepted,
			Receipts: []domain.AcceptanceReceipt{
				{Stage: domain.AcceptanceStageBusinessAccepted, Env: domain.DeliveryEnvLocalSample, ActorName: "bob-e2e"},
			},
		},
	})
	if stage != "business_accepted" || !strings.Contains(gap, "签收人：bob-e2e") || strings.Contains(gap, "责任人：carol-e2e") {
		t.Fatalf("P2-02: expected 签收人：bob-e2e in accepted gap, got stage=%q gap=%q", stage, gap)
	}

	// P1-04: waiting_catalog counts as active run.
	if !isActiveCollabRun("waiting_catalog") {
		t.Fatalf("P1-04: expected waiting_catalog to be treated as active collab run")
	}

	// P1-03: POST /api/collab/topics persists boundWorkspaceId.
	rec := doReq(http.MethodPost, "/api/collab/topics", map[string]any{
		"title":            "绑定工作区测试",
		"projectId":        "proj-p",
		"repositoryId":     "repo-b",
		"boundWorkspaceId": "wt_monthly_123",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("P1-03 create topic failed: %d %s", rec.Code, rec.Body.String())
	}
	var created domain.CollabTopic
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.BoundWorkspaceID != "wt_monthly_123" {
		t.Fatalf("P1-03: expected boundWorkspaceId=wt_monthly_123 after POST, got %q", created.BoundWorkspaceID)
	}

	// Register modern & legacy devices.
	if w := doReq(http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{
		"deviceId": "dev_modern", "name": "Modern", "os": "darwin", "arch": "arm64", "tools": []string{"codex"},
		"capabilities": []string{"repo_provenance_v1"},
	}); w.Code != 200 {
		t.Fatalf("modern heartbeat: %d %s", w.Code, w.Body.String())
	}
	if w := doReq(http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{
		"deviceId": "dev_legacy", "name": "Legacy", "os": "darwin", "arch": "arm64", "tools": []string{"codex"},
	}); w.Code != 200 {
		t.Fatalf("legacy heartbeat: %d %s", w.Code, w.Body.String())
	}

	// P1-02 & P1-04: waiting_catalog run blocks duplicate dispatch AND refreshes MetaJSON on claim after topic changes!
	runCat, err := store.CreateCollabDispatchRun(domain.CollabDispatchRun{
		ID: "cdr_cat_move", TopicID: created.ID, TargetDevice: "dev_modern", Round: 1, Status: "waiting_catalog", Verdict: "waiting_catalog",
	})
	if err != nil {
		t.Fatal(err)
	}
	oldMeta, _ := json.Marshal(map[string]any{"repositoryId": "repo-b", "baseBranch": "backend-ci"})
	cmdCat, err := store.CreateCollabCommand(domain.CollabCommand{
		ID: "cmd_cat_move", TopicID: created.ID, RequestID: "req_cat_move", Kind: "start",
		Status: "waiting_catalog", TargetDeviceID: "dev_modern", TargetRunID: runCat.ID, TargetRound: 1, Tool: "codex",
		MetaJSON: string(oldMeta),
	})
	if err != nil {
		t.Fatal(err)
	}

	// P1-04: Duplicate dispatch while waiting_catalog must return alreadyActive=true and NOT create a 2nd start command!
	dupRec := doReq(http.MethodPost, "/api/collab/topics/"+created.ID+"/dispatch", map[string]any{
		"requestId": "req_dup_during_503", "tool": "codex", "deviceId": "dev_modern",
	})
	if dupRec.Code != http.StatusOK {
		t.Fatalf("P1-04: expected 200 alreadyActive during waiting_catalog, got %d: %s", dupRec.Code, dupRec.Body.String())
	}
	var dupResp struct {
		AlreadyActive bool `json:"alreadyActive"`
	}
	_ = json.Unmarshal(dupRec.Body.Bytes(), &dupResp)
	if !dupResp.AlreadyActive {
		t.Fatalf("P1-04: expected alreadyActive=true, got %s", dupRec.Body.String())
	}
	allCmds, _ := store.ListCollabCommands(created.ID, 50)
	if len(allCmds) != 1 {
		t.Fatalf("P1-04: expected still 1 start command during waiting_catalog, got %d", len(allCmds))
	}

	// Backdate updated_at so ClaimDueWaitingCatalogCommands picks it up immediately.
	store.DB.Exec("UPDATE collab_commands SET updated_at = ? WHERE id = ?", time.Now().UTC().Add(-10*time.Second), cmdCat.ID)

	// User changes topic repositoryId -> repo-p and baseBranch -> monthly-export while waiting_catalog.
	if putRec := doReq(http.MethodPut, "/api/collab/topics/"+created.ID, map[string]any{
		"title":        created.Title,
		"status":       "active",
		"repositoryId": "repo-p",
		"baseBranch":   "monthly-export",
	}); putRec.Code != http.StatusOK {
		t.Fatalf("P1-02 PUT topic failed: %d %s", putRec.Code, putRec.Body.String())
	}

	claimRec := doReq(http.MethodGet, "/api/collab/commands/claim?deviceId=dev_modern", nil)
	if claimRec.Code != http.StatusOK {
		t.Fatalf("P1-02 claim failed: %d %s", claimRec.Code, claimRec.Body.String())
	}
	var claimResp struct {
		Commands []domain.CollabCommand `json:"commands"`
	}
	if err := json.Unmarshal(claimRec.Body.Bytes(), &claimResp); err != nil {
		t.Fatal(err)
	}
	if len(claimResp.Commands) != 1 {
		t.Fatalf("P1-02: expected 1 refreshed waiting_catalog command, got %d", len(claimResp.Commands))
	}
	var refreshedMeta map[string]any
	if err := json.Unmarshal([]byte(claimResp.Commands[0].MetaJSON), &refreshedMeta); err != nil {
		t.Fatal(err)
	}
	if refreshedMeta["repositoryId"] != "repo-p" || refreshedMeta["baseBranch"] != "monthly-export" {
		t.Fatalf("P1-02: expected refreshed MetaJSON repositoryId=repo-p & baseBranch=monthly-export, got %+v", refreshedMeta)
	}

	// P1-05: Old client claim rejection updates linked issue status to blocked.
	_ = store.PutIssue(domain.Issue{ID: "iss_old_rej", ProjectID: "proj-p", Title: "旧端测试", Status: "in_progress"})
	tOld, err := store.CreateCollabTopic(domain.CollabTopic{
		ID: "ct_old_rej", ProjectID: "proj-p", RepositoryID: "repo-p", Title: "旧端多仓测试",
		Status: "active", LinkedIssueID: "iss_old_rej", ExecutorDeviceID: "dev_legacy",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateCollabDispatchRun(domain.CollabDispatchRun{
		ID: "cdr_old_rej", TopicID: tOld.ID, TargetDevice: "dev_legacy", Round: 1, Status: "queued", Verdict: "queued",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateCollabCommand(domain.CollabCommand{
		ID: "cmd_old_rej", TopicID: tOld.ID, RequestID: "req_old_rej", Kind: "start", Status: "queued",
		TargetDeviceID: "dev_legacy", TargetRunID: "cdr_old_rej", TargetRound: 1, Tool: "codex",
	}); err != nil {
		t.Fatal(err)
	}
	if legRec := doReq(http.MethodGet, "/api/collab/commands/claim?deviceId=dev_legacy", nil); legRec.Code != http.StatusOK {
		t.Fatalf("P1-05 legacy claim failed: %d", legRec.Code)
	}
	issAfter, ok := store.Issue("iss_old_rej")
	if !ok || issAfter.Status != "blocked" {
		t.Fatalf("P1-05: expected linked issue status=blocked after old-client rejection, got ok=%v status=%q", ok, issAfter.Status)
	}
}
