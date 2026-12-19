package companion

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSyncSnapshotPopulatesCollabTopicID(t *testing.T) {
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
				{"id": "iss-open", "projectId": "proj-1", "number": 13, "title": "继续做", "status": "todo", "priority": "medium"},
			})
		case "/api/runs":
			_ = json.NewEncoder(w).Encode([]any{})
		case "/api/reviews":
			_ = json.NewEncoder(w).Encode([]any{})
		case "/api/collab/topics":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": "topic-rev", "projectId": "proj-1", "title": "验收议题", "linkedIssueId": "iss-rev"},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "tok")
	snap := client.SyncSnapshot(context.Background(), "")
	if len(snap.Issues) != 2 {
		t.Fatalf("expected 2 issues, got %d", len(snap.Issues))
	}
	if snap.Issues[0].CollabTopicID != "topic-rev" {
		t.Fatalf("expected CollabTopicID=topic-rev, got %q", snap.Issues[0].CollabTopicID)
	}
	if snap.Issues[1].CollabTopicID != "" {
		t.Fatalf("expected empty CollabTopicID for unlinked issue, got %q", snap.Issues[1].CollabTopicID)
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
		case "/api/collab/topics":
			_ = json.NewEncoder(w).Encode([]any{})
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
