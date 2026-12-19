package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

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
