package companion

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientSyncAndEject(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/health" && r.Header.Get("Authorization") != "Bearer tok-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"missing token"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/health":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "status": "ok"})
		case "/api/auth/current":
			_ = json.NewEncoder(w).Encode(map[string]any{"user": map[string]any{"id": 7, "loginName": "auntlee", "chineseName": "Lee"}})
		case "/api/projects":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "p1", "key": "WB", "name": "Webuddy"}})
		case "/api/repositories":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "r1", "projectId": "p1", "name": "webuddy-loopforge", "defaultBranch": "webuddy-v2"}})
		case "/api/issues":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "i1", "projectId": "p1", "number": 101, "title": "Add Companion", "status": "in_progress", "priority": "high"}})
		case "/api/runs":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "run1", "status": "running", "executionContext": map[string]any{"projectId": "p1", "issueId": "i1", "workBranch": "feat/companion"}}})
		case "/api/codereview/reviews":
			_ = json.NewEncoder(w).Encode(map[string]any{"reviews": []map[string]any{{"id": "rev1", "projectId": "p1", "issueId": "i1", "title": "CR #1", "status": "changes_requested", "riskTier": "RED_LINE"}}})
		case "/api/codereview/reviews/rev1/eject":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "ejected": true, "ticketId": "i1", "projectId": "p1", "branch": "feat/companion", "baseBranch": "webuddy-v2"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "tok-secret")
	snap := c.SyncSnapshot(context.Background(), "")
	if !snap.Reachable || !snap.AuthOK || snap.User == nil || snap.User.LoginName != "auntlee" {
		t.Fatalf("unexpected snapshot health/auth: %+v", snap)
	}
	if len(snap.Projects) != 1 || len(snap.Repositories) != 1 || len(snap.Issues) != 1 || len(snap.Runs) != 1 || len(snap.Reviews) != 1 {
		t.Fatalf("expected all 5 lists populated, got %+v", snap)
	}
	if snap.Runs[0].Branch != "feat/companion" || snap.Runs[0].ProjectID != "p1" {
		t.Fatalf("expected nested executionContext parsed, got %+v", snap.Runs[0])
	}

	eject, err := c.EjectReview(context.Background(), "rev1")
	if err != nil {
		t.Fatalf("EjectReview failed: %v", err)
	}
	if !eject.Ejected || eject.Branch != "feat/companion" {
		t.Fatalf("unexpected eject payload: %+v", eject)
	}
}
