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
	"testing"
	"time"
)

func TestCollabRetest3548ec2dP03OldClientProvenanceCatalogDeferAndSSHHTTPS(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "0")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())
	t.Setenv("WEBUDDY_TEAM_KB_DIR", t.TempDir())

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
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

	// Setup multi-repo project P (repo-p + repo-backend) and single-repo project Q (repo-q).
	_ = store.PutProject(domain.Project{ID: "proj-p", Key: "P", Name: "P", DefaultRepositoryID: "repo-p"})
	_ = store.PutRepository(domain.Repository{ID: "repo-p", ProjectID: "proj-p", Name: "export-sample", CloneURL: "https://example.invalid/acme/export-sample.git"})
	_ = store.PutRepository(domain.Repository{ID: "repo-backend", ProjectID: "proj-p", Name: "backend", CloneURL: "https://git.example.invalid/team/backend.git"})
	_ = store.PutProject(domain.Project{ID: "proj-q", Key: "Q", Name: "Q", DefaultRepositoryID: "repo-q"})
	_ = store.PutRepository(domain.Repository{ID: "repo-q", ProjectID: "proj-q", Name: "orders-q", CloneURL: "https://example.invalid/acme/orders-q.git"})

	// Register old Companion (NO capabilities) and new Companion (WITH repo_provenance_v1).
	wHB1 := doReq(http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{
		"deviceId": "dev-old", "name": "Old Mac", "os": "darwin", "arch": "arm64", "tools": []string{"codex"},
	})
	if wHB1.Code != 200 {
		t.Fatalf("old heartbeat failed: %d %s", wHB1.Code, wHB1.Body.String())
	}
	wHB2 := doReq(http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{
		"deviceId": "dev-new", "name": "New Mac", "os": "darwin", "arch": "arm64", "tools": []string{"codex"},
		"capabilities": []string{"repo_provenance_v1", "workspace_guard_v1"},
	})
	if wHB2.Code != 200 {
		t.Fatalf("new heartbeat failed: %d %s", wHB2.Code, wHB2.Body.String())
	}

	// 1. Old Companion claiming multi-repo topic command -> server MUST block delivery & reject with upgrade guidance!
	tMulti, _ := store.CreateCollabTopic(domain.CollabTopic{
		ID: "ct_multi_old", Slug: "ct_multi_old", ProjectID: "proj-p", RepositoryID: "repo-backend",
		Title: "多仓旧端测试", DocMarkdown: "export", Status: "active", ActiveRound: 1, ExecutorDeviceID: "dev-old", ExecutorTool: "codex",
	})
	_, _ = store.CreateCollabDispatchRun(domain.CollabDispatchRun{ID: "run_m_old", TopicID: tMulti.ID, TargetDevice: "dev-old", Round: 1, Status: "queued", Verdict: "queued"})
	_, _ = store.CreateCollabCommand(domain.CollabCommand{
		ID: "cmd_m_old", TopicID: tMulti.ID, RequestID: "req_m_old", Kind: "start", Status: "queued",
		TargetDeviceID: "dev-old", TargetRunID: "run_m_old", TargetRound: 1, Tool: "codex", PayloadMarkdown: "go",
	})
	wClaimOld := doReq(http.MethodGet, "/api/collab/commands/claim?deviceId=dev-old", nil)
	var oldClaimResp struct {
		Commands []domain.CollabCommand `json:"commands"`
	}
	_ = json.Unmarshal(wClaimOld.Body.Bytes(), &oldClaimResp)
	if len(oldClaimResp.Commands) != 0 {
		t.Fatalf("P0-3 regression: old Companion without provenance capability must NOT claim multi-repo command, got %d", len(oldClaimResp.Commands))
	}
	cmdOldAfter, _, _ := store.GetCollabCommand("cmd_m_old")
	if cmdOldAfter.Status != "rejected" {
		t.Fatalf("P0-3 regression: multi-repo command for old Companion should be rejected with upgrade guidance, got status=%q reason=%q", cmdOldAfter.Status, cmdOldAfter.RejectReason)
	}

	// 1b. Control: old Companion on SINGLE-repo project Q MUST STILL work normally!
	tSingle, _ := store.CreateCollabTopic(domain.CollabTopic{
		ID: "ct_single_old", Slug: "ct_single_old", ProjectID: "proj-q", RepositoryID: "repo-q",
		Title: "单仓旧端对照", DocMarkdown: "export", Status: "active", ActiveRound: 1, ExecutorDeviceID: "dev-old", ExecutorTool: "codex",
	})
	_, _ = store.CreateCollabDispatchRun(domain.CollabDispatchRun{ID: "run_s_old", TopicID: tSingle.ID, TargetDevice: "dev-old", Round: 1, Status: "queued", Verdict: "queued"})
	_, _ = store.CreateCollabCommand(domain.CollabCommand{
		ID: "cmd_s_old", TopicID: tSingle.ID, RequestID: "req_s_old", Kind: "start", Status: "queued",
		TargetDeviceID: "dev-old", TargetRunID: "run_s_old", TargetRound: 1, Tool: "codex", PayloadMarkdown: "go",
	})
	wClaimSingle := doReq(http.MethodGet, "/api/collab/commands/claim?deviceId=dev-old", nil)
	var singleClaimResp struct {
		Commands []domain.CollabCommand `json:"commands"`
	}
	_ = json.Unmarshal(wClaimSingle.Body.Bytes(), &singleClaimResp)
	if len(singleClaimResp.Commands) != 1 {
		t.Fatalf("P0-3 control failed: old Companion on single-repo project must still claim normally, got %d", len(singleClaimResp.Commands))
	}

	// 2. Defense-in-depth: old Companion outcome with MISSING repositoryId & repoOrigin on multi-repo topic MUST be blocked from acceptance!
	evOld := doReq(http.MethodPost, "/api/collab/topics/"+tMulti.ID+"/loop-events", map[string]any{
		"eventId": "evt-old-missing-prov", "kind": "outcome", "runId": "run_m_old", "leaseId": "lease_old",
		"round": 1, "attempt": 1, "tool": "codex", "source": "loop", "status": "review",
		"summary": "导出完成", "files": []map[string]any{{"path": "result.csv", "change": "created"}},
		"checks": []map[string]any{{"name": "自动审查", "status": "passed"}},
	})
	if evOld.Code != 200 {
		t.Fatalf("ingest old outcome: %d %s", evOld.Code, evOld.Body.String())
	}
	var evOldOut struct {
		Candidate *domain.DeliveryCandidate `json:"candidate"`
	}
	_ = json.Unmarshal(evOld.Body.Bytes(), &evOldOut)
	if evOldOut.Candidate == nil || evOldOut.Candidate.EvidenceComplete {
		t.Fatalf("P0-3 regression: outcome missing provenance on multi-repo topic must NOT be evidenceComplete: %+v", evOldOut.Candidate)
	}
	accOld := doReq(http.MethodPost, "/api/collab/topics/"+tMulti.ID+"/accept", map[string]any{
		"candidateId": evOldOut.Candidate.ID, "stage": "business_accepted",
	})
	if accOld.Code != 409 && accOld.Code != 422 {
		t.Fatalf("P0-3 regression: accepting old outcome lacking provenance must fail 409/422, got %d (%s)", accOld.Code, accOld.Body.String())
	}

	// 3. SSH vs HTTPS same-host same-path origin compatibility + different-path rejection!
	tSSH, _ := store.CreateCollabTopic(domain.CollabTopic{
		ID: "ct_ssh_ok", Slug: "ct_ssh_ok", ProjectID: "proj-p", RepositoryID: "repo-p",
		Title: "SSH/HTTPS 对照", DocMarkdown: "export", Status: "active", ActiveRound: 1, ExecutorDeviceID: "dev-new", ExecutorTool: "codex",
	})
	evSSH := doReq(http.MethodPost, "/api/collab/topics/"+tSSH.ID+"/loop-events", map[string]any{
		"eventId": "evt-ssh-ok", "kind": "outcome", "runId": "run_ssh", "leaseId": "lease_ssh",
		"round": 1, "attempt": 1, "tool": "codex", "source": "loop", "status": "review",
		"repositoryId": "repo-p", "repoOrigin": "ssh://git@example.invalid/acme/export-sample.git",
		"branch": "monthly-export", "expectedBranch": "monthly-export",
		"summary": "导出完成", "files": []map[string]any{{"path": "result.csv", "change": "created"}},
		"checks": []map[string]any{{"name": "自动审查", "status": "passed"}},
	})
	var evSSHOut struct {
		Candidate *domain.DeliveryCandidate `json:"candidate"`
	}
	_ = json.Unmarshal(evSSH.Body.Bytes(), &evSSHOut)
	if evSSHOut.Candidate == nil || !evSSHOut.Candidate.EvidenceComplete {
		t.Fatalf("SSH/HTTPS regression: same host + path ssh vs https must pass provenance, got %+v", evSSHOut.Candidate)
	}
	accSSH := doReq(http.MethodPost, "/api/collab/topics/"+tSSH.ID+"/accept", map[string]any{
		"candidateId": evSSHOut.Candidate.ID, "stage": "business_accepted",
	})
	if accSSH.Code != 201 {
		t.Fatalf("SSH/HTTPS control: expected 201 accept, got %d (%s)", accSSH.Code, accSSH.Body.String())
	}

	// 3b. Different repo path or different non-default port MUST STILL be rejected!
	tMismatch, _ := store.CreateCollabTopic(domain.CollabTopic{
		ID: "ct_ssh_mismatch", Slug: "ct_ssh_mismatch", ProjectID: "proj-p", RepositoryID: "repo-p",
		Title: "SSH 路径/端口不匹配拦截", DocMarkdown: "export", Status: "active", ActiveRound: 1, ExecutorDeviceID: "dev-new", ExecutorTool: "codex",
	})
	evBadPort := doReq(http.MethodPost, "/api/collab/topics/"+tMismatch.ID+"/loop-events", map[string]any{
		"eventId": "evt-bad-port", "kind": "outcome", "runId": "run_bp", "leaseId": "lease_bp",
		"round": 1, "attempt": 1, "tool": "codex", "source": "loop", "status": "review",
		"repositoryId": "repo-p", "repoOrigin": "ssh://git@example.invalid:2222/acme/export-sample.git",
		"branch": "monthly-export", "expectedBranch": "monthly-export",
		"summary": "导出完成", "files": []map[string]any{{"path": "result.csv", "change": "created"}},
		"checks": []map[string]any{{"name": "自动审查", "status": "passed"}},
	})
	var evBadPortOut struct {
		Candidate *domain.DeliveryCandidate `json:"candidate"`
	}
	_ = json.Unmarshal(evBadPort.Body.Bytes(), &evBadPortOut)
	if evBadPortOut.Candidate == nil || evBadPortOut.Candidate.EvidenceComplete {
		t.Fatalf("SSH/HTTPS port guard failed: different non-default port must fail provenance, got %+v", evBadPortOut.Candidate)
	}

	// 4. Catalog outage defer ack -> waiting_catalog -> auto re-claim after backoff!
	origBackoff := collabCatalogRetryBackoff
	collabCatalogRetryBackoff = 15 * time.Millisecond
	t.Cleanup(func() { collabCatalogRetryBackoff = origBackoff })
	tCat, _ := store.CreateCollabTopic(domain.CollabTopic{
		ID: "ct_cat_defer", Slug: "ct_cat_defer", ProjectID: "proj-p", RepositoryID: "repo-backend",
		Title: "目录故障自动重试", DocMarkdown: "export", Status: "active", ActiveRound: 1, ExecutorDeviceID: "dev-new", ExecutorTool: "codex",
	})
	_, _ = store.CreateCollabDispatchRun(domain.CollabDispatchRun{ID: "run_cat", TopicID: tCat.ID, TargetDevice: "dev-new", Round: 1, Status: "queued", Verdict: "queued"})
	_, _ = store.CreateCollabCommand(domain.CollabCommand{
		ID: "cmd_cat", TopicID: tCat.ID, RequestID: "req_cat", Kind: "start", Status: "claimed",
		TargetDeviceID: "dev-new", ClaimedByDeviceID: "dev-new", TargetRunID: "run_cat", TargetRound: 1, Tool: "codex", PayloadMarkdown: "go",
	})
	wDefer := doReq(http.MethodPost, "/api/collab/commands/cmd_cat/ack", map[string]any{
		"deviceId": "dev-new", "status": "deferred", "reasonCode": "repo_catalog_unavailable", "reason": "仓库列表暂不可用",
	})
	if wDefer.Code != 200 {
		t.Fatalf("P0-3 defer ack failed: expected 200, got %d (%s)", wDefer.Code, wDefer.Body.String())
	}
	cAfter, _, _ := store.GetCollabCommand("cmd_cat")
	if cAfter.Status != "waiting_catalog" {
		t.Fatalf("expected cmd_cat status=waiting_catalog, got %q", cAfter.Status)
	}
	time.Sleep(30 * time.Millisecond)
	wReclaim := doReq(http.MethodGet, "/api/collab/commands/claim?deviceId=dev-new", nil)
	var reclaimResp struct {
		Commands []domain.CollabCommand `json:"commands"`
	}
	_ = json.Unmarshal(wReclaim.Body.Bytes(), &reclaimResp)
	if len(reclaimResp.Commands) != 1 || reclaimResp.Commands[0].ID != "cmd_cat" {
		t.Fatalf("P0-3 auto-retry regression: expected waiting_catalog command to be re-claimed automatically, got %+v", reclaimResp.Commands)
	}

	// 4b. Superseding a waiting_catalog command MUST keep it superseded (never revive after backoff).
	_, _ = store.CreateCollabCommand(domain.CollabCommand{
		ID: "cmd_cat_cancel", TopicID: tCat.ID, RequestID: "req_cat_cancel", Kind: "start", Status: "waiting_catalog",
		TargetDeviceID: "dev-new", TargetRunID: "run_cat", TargetRound: 1, Tool: "codex", PayloadMarkdown: "go",
	})
	if err := store.SupersedeQueuedCollabCommands(tCat.ID, ""); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	wAfterSup := doReq(http.MethodGet, "/api/collab/commands/claim?deviceId=dev-new", nil)
	var supResp struct {
		Commands []domain.CollabCommand `json:"commands"`
	}
	_ = json.Unmarshal(wAfterSup.Body.Bytes(), &supResp)
	for _, cm := range supResp.Commands {
		if cm.ID == "cmd_cat_cancel" {
			t.Fatalf("P0-3 regression: superseded waiting_catalog command revived!")
		}
	}
}
