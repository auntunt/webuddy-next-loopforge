package companion

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSyncSnapshotPopulatesWorkItems(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/health":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case "/api/auth/me":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "loginName": "alice"})
		case "/api/projects":
			_ = json.NewEncoder(w).Encode([]any{})
		case "/api/repositories":
			_ = json.NewEncoder(w).Encode([]any{})
		case "/api/issues":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": "iss-rev", "projectId": "proj-1", "number": 12, "title": "验收单", "status": "in_review", "priority": "high"},
			})
		case "/api/runs":
			_ = json.NewEncoder(w).Encode([]any{})
		case "/api/reviews":
			_ = json.NewEncoder(w).Encode([]any{})
		case "/api/v1/work-items":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"id": "wi-rev", "key": "PROJ-12", "projectId": "proj-1", "title": "验收工作项", "status": "in_review", "deliveryStage": "awaiting_review"},
					{"id": "wi-open", "key": "PROJ-13", "projectId": "proj-1", "title": "继续做", "status": "open", "deliveryStage": "not_started"},
				},
				"total": 2,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "tok")
	snap := client.SyncSnapshot(context.Background(), "")
	if len(snap.WorkItems) != 2 {
		t.Fatalf("expected 2 workItems, got %d", len(snap.WorkItems))
	}
	if snap.WorkItems[0].ID != "wi-rev" || snap.WorkItems[0].DeliveryStage != "awaiting_review" {
		t.Fatalf("unexpected first workItem: %+v", snap.WorkItems[0])
	}
}

func TestSyncSnapshotTracksPartialFailedSections(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/health":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case "/api/auth/current":
			_ = json.NewEncoder(w).Encode(map[string]any{"user": map[string]any{"id": 1, "loginName": "alice"}})
		case "/api/projects":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "proj-1", "key": "P", "name": "P"}})
		case "/api/repositories":
			_ = json.NewEncoder(w).Encode([]any{})
		case "/api/issues":
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"issues temporarily unavailable"}`))
		case "/api/runs":
			_ = json.NewEncoder(w).Encode([]any{})
		case "/api/codereview/reviews":
			_ = json.NewEncoder(w).Encode(map[string]any{"reviews": []any{}})
		case "/api/v1/work-items":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "total": 0})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "tok")
	snap := client.SyncSnapshot(context.Background(), "")
	if !snap.Reachable || !snap.AuthOK {
		t.Fatalf("expected reachable+authOk snapshot on partial issues 503, got %+v", snap)
	}
	foundIssues := false
	for _, sec := range snap.FailedSections {
		if sec == "issues" {
			foundIssues = true
		}
	}
	if !foundIssues {
		t.Fatalf("expected FailedSections to contain 'issues', got %+v (warnings=%+v)", snap.FailedSections, snap.Warnings)
	}
}
