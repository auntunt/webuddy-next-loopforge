package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestCollabRetest9795d4c0ServerBlocksWrongRepoAndWrongBranchAcceptance(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "0")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())
	t.Setenv("WEBUDDY_TEAM_KB_DIR", t.TempDir())

	origTenant := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenant })

	origKB := defaultSharedKBStore
	defaultSharedKBStore = &sharedKBStore{path: filepath.Join(t.TempDir(), "shared_kb.json")}
	t.Cleanup(func() { defaultSharedKBStore = origKB })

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

	if err := store.PutProject(domain.Project{ID: "proj-p", Key: "P", Name: "P", DefaultRepositoryID: "repo-p"}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutRepository(domain.Repository{ID: "repo-p", ProjectID: "proj-p", Name: "orders", CloneURL: "https://git.example.invalid/team/orders.git", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutRepository(domain.Repository{ID: "repo-backend", ProjectID: "proj-p", Name: "backend", CloneURL: "https://git.example.invalid/team/backend.git", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}

	w := doReq(http.MethodPost, "/api/collab/topics", map[string]any{
		"projectId":    "proj-p",
		"repositoryId": "repo-backend",
		"title":        "后端仓导出",
		"docMarkdown":  "导出 backend result.csv",
	})
	if w.Code != http.StatusCreated {
		t.Fatalf("create topic status=%d body=%s", w.Code, w.Body.String())
	}
	var topic domain.CollabTopic
	if err := json.Unmarshal(w.Body.Bytes(), &topic); err != nil {
		t.Fatal(err)
	}

	// 1. Outcome reported from WRONG repository (repo-p / orders.git) MUST NOT be evidenceComplete or acceptable!
	evW := doReq(http.MethodPost, "/api/collab/topics/"+topic.ID+"/loop-events", map[string]any{
		"eventId":        "evt-wrong-repo",
		"kind":           "outcome",
		"runId":          "loop_1",
		"leaseId":        "lease_1",
		"round":          1,
		"attempt":        1,
		"tool":           "codex",
		"source":         "loop",
		"status":         "review",
		"repositoryId":   "repo-p",
		"repoOrigin":     "https://git.example.invalid/team/orders.git",
		"branch":         "monthly-export",
		"expectedBranch": "monthly-export",
		"summary":        "导出完成",
		"files":          []map[string]any{{"path": "result.csv", "change": "created", "preview": "id\nA\nC"}},
		"checks":         []map[string]any{{"name": "自动审查", "status": "passed"}},
	})
	if evW.Code != http.StatusOK {
		t.Fatalf("ingest wrong-repo outcome status=%d body=%s", evW.Code, evW.Body.String())
	}
	var evOut struct {
		Candidate *domain.DeliveryCandidate `json:"candidate"`
	}
	_ = json.Unmarshal(evW.Body.Bytes(), &evOut)
	if evOut.Candidate == nil || evOut.Candidate.EvidenceComplete {
		t.Fatalf("P0-A server regression: wrong-repo candidate must NOT be evidenceComplete, got %+v", evOut.Candidate)
	}

	sheetW := doReq(http.MethodGet, "/api/collab/topics/"+topic.ID+"/delivery-sheet", nil)
	var sheet domain.UnifiedDeliverySheet
	_ = json.Unmarshal(sheetW.Body.Bytes(), &sheet)
	if sheet.CurrentCandidate == nil || !sheet.CurrentCandidate.Stale || !sheet.CurrentCandidate.NeedsReverify || sheet.CurrentCandidate.EvidenceComplete {
		t.Fatalf("expected delivery-sheet to flag wrong-repo candidate as stale/needsReverify/!evidenceComplete, got %+v", sheet.CurrentCandidate)
	}

	accW := doReq(http.MethodPost, "/api/collab/topics/"+topic.ID+"/accept", map[string]any{
		"candidateId": evOut.Candidate.ID,
		"stage":       "business_accepted",
	})
	if accW.Code != http.StatusConflict && accW.Code != http.StatusUnprocessableEntity {
		t.Fatalf("P0-A server regression: accepting wrong-repo candidate must return 409/422, got HTTP %d (%s)", accW.Code, accW.Body.String())
	}

	// 2. Outcome reported from RIGHT repository but WRONG branch (release != backend-ci) MUST ALSO be blocked!
	evW2 := doReq(http.MethodPost, "/api/collab/topics/"+topic.ID+"/loop-events", map[string]any{
		"eventId":        "evt-wrong-branch",
		"kind":           "outcome",
		"runId":          "loop_2",
		"leaseId":        "lease_2",
		"round":          2,
		"attempt":        1,
		"tool":           "codex",
		"source":         "loop",
		"status":         "review",
		"repositoryId":   "repo-backend",
		"repoOrigin":     "https://git.example.invalid/team/backend.git",
		"branch":         "release",
		"expectedBranch": "backend-ci",
		"summary":        "导出完成",
		"files":          []map[string]any{{"path": "result.csv", "change": "created", "preview": "id\nR11"}},
		"checks":         []map[string]any{{"name": "自动审查", "status": "passed"}},
	})
	if evW2.Code != http.StatusOK {
		t.Fatalf("ingest wrong-branch outcome status=%d body=%s", evW2.Code, evW2.Body.String())
	}
	var evOut2 struct {
		Candidate *domain.DeliveryCandidate `json:"candidate"`
	}
	_ = json.Unmarshal(evW2.Body.Bytes(), &evOut2)
	if evOut2.Candidate == nil || evOut2.Candidate.EvidenceComplete {
		t.Fatalf("P0-B server regression: wrong-branch candidate must NOT be evidenceComplete, got %+v", evOut2.Candidate)
	}
	accW2 := doReq(http.MethodPost, "/api/collab/topics/"+topic.ID+"/accept", map[string]any{
		"candidateId": evOut2.Candidate.ID,
		"stage":       "business_accepted",
	})
	if accW2.Code != http.StatusConflict && accW2.Code != http.StatusUnprocessableEntity {
		t.Fatalf("P0-B server regression: accepting wrong-branch candidate must return 409/422, got HTTP %d (%s)", accW2.Code, accW2.Body.String())
	}

	// 3. Control: matching repositoryId, repoOrigin, and branch MUST succeed and resolve topic!
	evW3 := doReq(http.MethodPost, "/api/collab/topics/"+topic.ID+"/loop-events", map[string]any{
		"eventId":        "evt-right-repo-branch",
		"kind":           "outcome",
		"runId":          "loop_3",
		"leaseId":        "lease_3",
		"round":          3,
		"attempt":        1,
		"tool":           "codex",
		"source":         "loop",
		"status":         "review",
		"repositoryId":   "repo-backend",
		"repoOrigin":     "https://git.example.invalid/team/backend.git",
		"branch":         "backend-ci",
		"expectedBranch": "backend-ci",
		"summary":        "导出完成",
		"files":          []map[string]any{{"path": "result.csv", "change": "created", "preview": "id\nBACK12\nBACK18"}},
		"checks":         []map[string]any{{"name": "自动审查", "status": "passed"}},
	})
	if evW3.Code != http.StatusOK {
		t.Fatalf("ingest right outcome status=%d body=%s", evW3.Code, evW3.Body.String())
	}
	var evOut3 struct {
		Candidate *domain.DeliveryCandidate `json:"candidate"`
	}
	_ = json.Unmarshal(evW3.Body.Bytes(), &evOut3)
	if evOut3.Candidate == nil || !evOut3.Candidate.EvidenceComplete {
		t.Fatalf("control failed: matching repo+branch candidate should be evidenceComplete, got %+v", evOut3.Candidate)
	}
	accW3 := doReq(http.MethodPost, "/api/collab/topics/"+topic.ID+"/accept", map[string]any{
		"candidateId": evOut3.Candidate.ID,
		"stage":       "business_accepted",
	})
	if accW3.Code != http.StatusCreated {
		t.Fatalf("control failed: accepting right repo+branch candidate expected 201, got %d (%s)", accW3.Code, accW3.Body.String())
	}
}

func TestCollabRetest9795d4c0P1DWaitingRuleFixFairnessTiesConcurrencyAndBoundedScan(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "0")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())
	t.Setenv("WEBUDDY_TEAM_KB_DIR", t.TempDir())

	origTenant := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenant })

	origKB := defaultSharedKBStore
	defaultSharedKBStore = &sharedKBStore{path: filepath.Join(t.TempDir(), "shared_kb.json")}
	t.Cleanup(func() { defaultSharedKBStore = origKB })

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

	pidP, pidQ := "proj-p-fair", "proj-q-fair"
	_ = store.PutProject(domain.Project{ID: pidP, Key: "P", Name: "P"})
	_ = store.PutProject(domain.Project{ID: pidQ, Key: "Q", Name: "Q"})
	dev, err := store.UpsertCollabDevice(domain.CollabDevice{ID: "dev-fair-1", Name: "Dev1", Status: "online", LastSeenAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	makeLong := func(n int) string { return "RULE " + strings.Repeat("规", n) }
	setRule := func(pid, rel, content string) {
		_, err := defaultSharedKBStore.upsert(SharedKnowledgeItem{
			TenantID:        defaultTenantStore.projectTenant(pid),
			SourceProjectID: pid,
			SourceType:      "collab_rule",
			SourceRelPath:   rel,
			Title:           "强制规则-" + pid,
			Content:         content,
			Scope:           "project",
			ApprovalStatus:  "approved",
			VerifiedByHuman: true,
			Mandatory:       true,
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// Both P and Q start with oversized mandatory rules.
	setRule(pidP, "standards/p.md", makeLong(16001))
	setRule(pidQ, "standards/q.md", makeLong(16001))

	// Create 25 stuck P commands with IDENTICAL timestamps, 1 cancelled Q command, and 1 waiting_rule_fix Q command.
	sameTime := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)
	for i := 0; i < 25; i++ {
		id := fmt.Sprintf("ct_p_stuck_%02d", i)
		_, _ = store.CreateCollabTopic(domain.CollabTopic{ID: id, Slug: id, ProjectID: pidP, Title: id, DocMarkdown: "export", Status: "active", ActiveRound: 1, ExecutorDeviceID: dev.ID, ExecutorTool: "codex"})
		_, _ = store.CreateCollabDispatchRun(domain.CollabDispatchRun{ID: "run_" + id, TopicID: id, TargetDevice: dev.ID, Round: 1, Attempt: 1, Status: "waiting_rule_fix", Verdict: "waiting_rule_fix"})
		_, _ = store.CreateCollabCommand(domain.CollabCommand{ID: fmt.Sprintf("cmd_p_%02d", i), TopicID: id, RequestID: "req_" + id, Kind: "start", Status: "waiting_rule_fix", TargetDeviceID: dev.ID, TargetRunID: "run_" + id, TargetRound: 1, Tool: "codex", PayloadMarkdown: "p", CreatedAt: sameTime})
	}
	_, _ = store.CreateCollabTopic(domain.CollabTopic{ID: "ct_q_cancel", Slug: "ct_q_cancel", ProjectID: pidQ, Title: "Q Cancelled", DocMarkdown: "export", Status: "active", ActiveRound: 1, ExecutorDeviceID: dev.ID, ExecutorTool: "codex"})
	_, _ = store.CreateCollabCommand(domain.CollabCommand{ID: "cmd_q_cancel", TopicID: "ct_q_cancel", RequestID: "req_qc", Kind: "start", Status: "cancelled", TargetDeviceID: dev.ID, TargetRound: 1, Tool: "codex", PayloadMarkdown: "q", CreatedAt: sameTime})

	_, _ = store.CreateCollabTopic(domain.CollabTopic{ID: "ct_q_ready", Slug: "ct_q_ready", ProjectID: pidQ, Title: "Q Ready", DocMarkdown: "export", Status: "active", ActiveRound: 1, ExecutorDeviceID: dev.ID, ExecutorTool: "codex"})
	_, _ = store.CreateCollabDispatchRun(domain.CollabDispatchRun{ID: "run_q_ready", TopicID: "ct_q_ready", TargetDevice: dev.ID, Round: 1, Attempt: 1, Status: "waiting_rule_fix", Verdict: "waiting_rule_fix"})
	_, _ = store.CreateCollabCommand(domain.CollabCommand{ID: "cmd_q_ready", TopicID: "ct_q_ready", RequestID: "req_qr", Kind: "start", Status: "waiting_rule_fix", TargetDeviceID: dev.ID, TargetRunID: "run_q_ready", TargetRound: 1, Tool: "codex", PayloadMarkdown: "q", CreatedAt: sameTime})

	// 1. Shorten Q's rule -> event-driven wakeup + concurrent claims MUST claim cmd_q_ready EXACTLY ONCE on first poll!
	setRule(pidQ, "standards/q.md", makeLong(120))
	var claimedTotal atomic.Int32
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := doReq(http.MethodGet, "/api/collab/commands/claim?deviceId="+dev.ID, nil)
			if w.Code != 200 {
				return
			}
			var out struct {
				Commands []domain.CollabCommand `json:"commands"`
			}
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			claimedTotal.Add(int32(len(out.Commands)))
		}()
	}
	wg.Wait()
	if claimedTotal.Load() != 1 {
		t.Fatalf("P1-D regression: expected cmd_q_ready claimed exactly once behind 25 stuck P tasks, got claimed=%d", claimedTotal.Load())
	}
	qCmd, _, _ := store.GetCollabCommand("cmd_q_ready")
	if qCmd.Status != "claimed" {
		t.Fatalf("expected cmd_q_ready status=claimed, got %q", qCmd.Status)
	}
	cCmd, _, _ := store.GetCollabCommand("cmd_q_cancel")
	if cCmd.Status != "cancelled" {
		t.Fatalf("cancelled command must NEVER be revived, got %q", cCmd.Status)
	}

	// 2. Restart / no-wake-event scenario: reset in-memory wake hub AND create a fresh server instance
	//    to genuinely verify Pass 2's advancing bounded keyset cursor across 25 tied-timestamp P tasks
	//    with mid-queue deletion (no reliance on in-memory wake events!).
	origWakeHub := defaultRuleFixWakeHub
	defaultRuleFixWakeHub = &ruleFixWakeHub{projectSeq: map[string]uint64{}}
	t.Cleanup(func() { defaultRuleFixWakeHub = origWakeHub })

	_, _ = store.CreateCollabTopic(domain.CollabTopic{ID: "ct_q_cursor", Slug: "ct_q_cursor", ProjectID: pidQ, Title: "Q Cursor", DocMarkdown: "export", Status: "active", ActiveRound: 1, ExecutorDeviceID: dev.ID, ExecutorTool: "codex"})
	_, _ = store.CreateCollabDispatchRun(domain.CollabDispatchRun{ID: "run_q_cursor", TopicID: "ct_q_cursor", TargetDevice: dev.ID, Round: 1, Attempt: 1, Status: "waiting_rule_fix", Verdict: "waiting_rule_fix"})
	_, _ = store.CreateCollabCommand(domain.CollabCommand{ID: "cmd_q_cursor", TopicID: "ct_q_cursor", RequestID: "req_qcur", Kind: "start", Status: "waiting_rule_fix", TargetDeviceID: dev.ID, TargetRunID: "run_q_cursor", TargetRound: 1, Tool: "codex", PayloadMarkdown: "q2", CreatedAt: sameTime})

	srv2 := NewWithNotifications(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws2"))), tracker.NewService(), "", "", notification.New(store))
	foundQ2 := 0
	for poll := 0; poll < 5; poll++ {
		if poll == 1 {
			// Delete/cancel a row right on page boundary to test deletion-across-pages safety.
			if c09, ok, _ := store.GetCollabCommand("cmd_p_09"); ok {
				c09.Status = "cancelled"
				_, _ = store.UpdateCollabCommand(c09)
			}
		}
		req := httptest.NewRequest(http.MethodGet, "http://example.com/api/collab/commands/claim?deviceId="+dev.ID, nil)
		w := httptest.NewRecorder()
		srv2.ServeHTTP(w, req)
		var out struct {
			Commands []domain.CollabCommand `json:"commands"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		foundQ2 += len(out.Commands)
	}
	if foundQ2 != 1 {
		t.Fatalf("P1-D cursor regression: expected advancing bounded cursor to claim Q2 behind 25 tied-timestamp P tasks, got %d", foundQ2)
	}
	if c09, ok, _ := store.GetCollabCommand("cmd_p_09"); !ok || c09.Status != "cancelled" {
		t.Fatalf("cancelled boundary command must never be revived, got %+v", c09)
	}
}
