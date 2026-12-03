package httpapi

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestWebuddyEventHubPublishesProjectScopedIssueAndWorkflowEvents(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)

	if err := st.PutProject(domain.Project{ID: "proj-sync-a", Name: "Sync A"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutProject(domain.Project{ID: "proj-sync-b", Name: "Sync B"}); err != nil {
		t.Fatal(err)
	}
	h := New(st, engine.New(st, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces"))), tracker.NewService(), "", "")

	chA, unsubA := defaultEventHub.subscribe(func(ev webuddySSEEvent) bool {
		return ev.ProjectID == "proj-sync-a"
	})
	defer unsubA()
	chB, unsubB := defaultEventHub.subscribe(func(ev webuddySSEEvent) bool {
		return ev.ProjectID == "proj-sync-b"
	})
	defer unsubB()

	created := requestJSON[domain.Issue](t, h, http.MethodPost, "/api/issues", map[string]any{
		"projectId": "proj-sync-a",
		"title":     "将附件上传表格组件迁移至 Vue 3",
		"kind":      "requirement",
	}, http.StatusOK)

	select {
	case ev := <-chA:
		if ev.Type != "issue_changed" || ev.ProjectID != "proj-sync-a" || ev.EntityID != created.ID {
			t.Fatalf("unexpected issue event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for issue_changed event on proj-sync-a")
	}

	select {
	case ev := <-chB:
		t.Fatalf("proj-sync-b should not receive proj-sync-a event: %+v", ev)
	default:
	}

	sopResp := requestJSON[map[string]any](t, h, http.MethodPost, "/api/webuddy/sop/quick-create", map[string]any{
		"projectId": "proj-sync-a",
		"name":      "Vue 迁移核验 SOP",
		"steps": []map[string]any{
			{"name": "影响评估", "prompt": "分析影响范围"},
		},
	}, http.StatusOK)
	if ok, _ := sopResp["ok"].(bool); !ok {
		t.Fatalf("expected ok quick-create response, got %+v", sopResp)
	}

	select {
	case ev := <-chA:
		if ev.Type != "workflow_changed" || ev.ProjectID != "proj-sync-a" || ev.EntityID == "" {
			t.Fatalf("unexpected workflow event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for workflow_changed event on proj-sync-a")
	}
}
