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

func TestSim20261224_DispatchBoundWorkspaceAndToolPreservation(t *testing.T) {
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

	_ = store.PutProject(domain.Project{ID: "proj-wexam", Key: "WEX", Name: "WExam"})
	_ = store.PutProject(domain.Project{ID: "proj-other", Key: "OTH", Name: "Other"})
	_ = store.PutRepository(domain.Repository{ID: "repo-wexam", ProjectID: "proj-wexam", Name: "wexam", DefaultBranch: "vnet"})
	_ = store.PutRepository(domain.Repository{ID: "repo-wexam-2", ProjectID: "proj-wexam", Name: "wexam-admin", DefaultBranch: "main"})
	_ = store.PutRepository(domain.Repository{ID: "repo-other", ProjectID: "proj-other", Name: "other", DefaultBranch: "main"})

	if _, err := store.UpsertCollabDevice(domain.CollabDevice{
		ID:     "dev-sim-1",
		Name:   "Sim Mac",
		Status: "online",
		Tools:  []string{"codex", "claude"},
	}); err != nil {
		t.Fatalf("UpsertCollabDevice: %v", err)
	}

	srv := NewWithNotifications(
		store,
		engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))),
		tracker.NewService(),
		"",
		"",
		notification.New(store),
	)

	postJSON := func(path string, body any) (int, map[string]any, []byte) {
		t.Helper()
		var buf bytes.Buffer
		_ = json.NewEncoder(&buf).Encode(body)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+path, &buf)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out, w.Body.Bytes()
	}

	// (a) Unbound topic: dispatch forwards boundWorkspaceId, valid same-project repositoryId, and baseBranch into topic & command metadata,
	// rejects foreign repositoryId silently (never binds foreign repo), and NEVER overwrites an already-bound workspace/repo on later dispatch.
	topicA, err := store.CreateCollabTopic(domain.CollabTopic{
		ID:             "ct_sim_wb01_a",
		Slug:           "ct_sim_wb01_a",
		Title:          "WB-01 绑定工作区派发",
		DocMarkdown:    "验证 dispatch 传递 boundWorkspaceId",
		Status:         "active",
		ProjectID:      "proj-wexam",
		CreatedBy:      "alice",
		UpdatedBy:      "alice",
		ContextVersion: 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	// First dispatch with a foreign repoId -> boundWorkspaceId & baseBranch persist, foreign repoId is NOT bound.
	code, _, raw := postJSON("/api/collab/topics/"+topicA.ID+"/dispatch", map[string]any{
		"requestId":        "req-wb01-1",
		"deviceId":         "dev-sim-1",
		"tool":             "codex",
		"boundWorkspaceId": "wt_wexam_team_1",
		"repositoryId":     "repo-other",
		"baseBranch":       "vnet",
	})
	if code != http.StatusCreated {
		t.Fatalf("first dispatch failed: %d %s", code, string(raw))
	}
	var resp1 struct {
		Run     domain.CollabDispatchRun `json:"run"`
		Command domain.CollabCommand     `json:"command"`
	}
	if err := json.Unmarshal(raw, &resp1); err != nil {
		t.Fatal(err)
	}
	var meta1 map[string]any
	if err := json.Unmarshal([]byte(resp1.Command.MetaJSON), &meta1); err != nil {
		t.Fatal(err)
	}
	if meta1["boundWorkspaceId"] != "wt_wexam_team_1" || meta1["baseBranch"] != "vnet" {
		t.Fatalf("expected boundWorkspaceId & baseBranch in command meta, got %+v", meta1)
	}
	if meta1["repositoryId"] != "" {
		t.Fatalf("foreign repositoryId repo-other must NOT be bound onto proj-wexam topic, got %+v", meta1["repositoryId"])
	}
	gotTopicA, ok, err := store.GetCollabTopic(topicA.ID)
	if err != nil || !ok {
		t.Fatalf("GetCollabTopic: ok=%v err=%v", ok, err)
	}
	if gotTopicA.BoundWorkspaceID != "wt_wexam_team_1" || gotTopicA.BaseBranch != "vnet" || gotTopicA.RepositoryID != "" {
		t.Fatalf("unexpected persisted topic binding: %+v", gotTopicA)
	}

	// Mark run1 failed so we can dispatch again and test:
	// 1) valid repo-wexam populates previously empty RepositoryID;
	// 2) existing BoundWorkspaceID ("wt_wexam_team_1") and BaseBranch ("vnet") are NEVER overwritten!
	resp1.Run.Status = "failed"
	resp1.Run.Verdict = "failed"
	if _, err := store.UpdateCollabDispatchRun(resp1.Run); err != nil {
		t.Fatal(err)
	}
	code, _, raw = postJSON("/api/collab/topics/"+topicA.ID+"/dispatch", map[string]any{
		"requestId":        "req-wb01-2",
		"deviceId":         "dev-sim-1",
		"tool":             "codex",
		"boundWorkspaceId": "wt_should_not_overwrite",
		"repositoryId":     "repo-wexam",
		"baseBranch":       "other-branch",
	})
	if code != http.StatusCreated {
		t.Fatalf("second dispatch failed: %d %s", code, string(raw))
	}
	var resp2 struct {
		Run     domain.CollabDispatchRun `json:"run"`
		Command domain.CollabCommand     `json:"command"`
	}
	_ = json.Unmarshal(raw, &resp2)
	var meta2 map[string]any
	_ = json.Unmarshal([]byte(resp2.Command.MetaJSON), &meta2)
	if meta2["boundWorkspaceId"] != "wt_wexam_team_1" || meta2["baseBranch"] != "vnet" || meta2["repositoryId"] != "repo-wexam" {
		t.Fatalf("second dispatch must keep existing boundWorkspaceId/baseBranch and populate empty repositoryId, got %+v", meta2)
	}

	// Mark run2 failed and attempt to overwrite repositoryId -> MUST preserve repo-wexam.
	resp2.Run.Status = "failed"
	resp2.Run.Verdict = "failed"
	if _, err := store.UpdateCollabDispatchRun(resp2.Run); err != nil {
		t.Fatal(err)
	}
	code, _, raw = postJSON("/api/collab/topics/"+topicA.ID+"/dispatch", map[string]any{
		"requestId":    "req-wb01-3",
		"deviceId":     "dev-sim-1",
		"repositoryId": "repo-wexam-2",
	})
	if code != http.StatusCreated {
		t.Fatalf("third dispatch failed: %d %s", code, string(raw))
	}
	var resp3 struct {
		Run     domain.CollabDispatchRun `json:"run"`
		Command domain.CollabCommand     `json:"command"`
	}
	_ = json.Unmarshal(raw, &resp3)
	var meta3 map[string]any
	_ = json.Unmarshal([]byte(resp3.Command.MetaJSON), &meta3)
	if meta3["repositoryId"] != "repo-wexam" {
		t.Fatalf("existing repositoryId must never be overwritten on dispatch, got %+v", meta3["repositoryId"])
	}

	// (b) Tool preservation when in.Tool == "" vs explicit switch when in.Tool is provided.
	if resp3.Command.Tool != "codex" || resp3.Run.BuilderModel != "codex" {
		t.Fatalf("empty in.Tool must preserve topic.ExecutorTool=codex, got cmd.Tool=%q run.BuilderModel=%q", resp3.Command.Tool, resp3.Run.BuilderModel)
	}
	gotTopicA, _, _ = store.GetCollabTopic(topicA.ID)
	if gotTopicA.ExecutorTool != "codex" {
		t.Fatalf("topic.ExecutorTool drifted from codex to %q", gotTopicA.ExecutorTool)
	}

	// Explicit switch to claude on next dispatch.
	resp3.Run.Status = "failed"
	resp3.Run.Verdict = "failed"
	if _, err := store.UpdateCollabDispatchRun(resp3.Run); err != nil {
		t.Fatal(err)
	}
	code, _, raw = postJSON("/api/collab/topics/"+topicA.ID+"/dispatch", map[string]any{
		"requestId": "req-wb01-4",
		"deviceId":  "dev-sim-1",
		"tool":      "claude",
	})
	if code != http.StatusCreated {
		t.Fatalf("explicit tool switch dispatch failed: %d %s", code, string(raw))
	}
	var resp4 struct {
		Run     domain.CollabDispatchRun `json:"run"`
		Command domain.CollabCommand     `json:"command"`
	}
	_ = json.Unmarshal(raw, &resp4)
	if resp4.Command.Tool != "claude" || resp4.Run.BuilderModel != "claude" {
		t.Fatalf("expected explicit switch to claude, got cmd.Tool=%q run.BuilderModel=%q", resp4.Command.Tool, resp4.Run.BuilderModel)
	}
	gotTopicA, _, _ = store.GetCollabTopic(topicA.ID)
	if gotTopicA.ExecutorTool != "claude" {
		t.Fatalf("expected persisted ExecutorTool=claude, got %q", gotTopicA.ExecutorTool)
	}

	// (c) Fallback alias worktreeId & acceptTakeoverTopic metadata parity (boundWorkspaceId/repositoryId/baseBranch/headCommitSha).
	topicB, err := store.CreateCollabTopic(domain.CollabTopic{
		ID:               "ct_sim_wb01_b",
		Slug:             "ct_sim_wb01_b",
		Title:            "Takeover 元数据一致",
		DocMarkdown:      "验证 accept-takeover 透传工作区与分支元数据",
		Status:           "active",
		ProjectID:        "proj-wexam",
		RepositoryID:     "repo-wexam",
		BaseBranch:       "vnet",
		HeadCommitSHA:    "deadbeef1234",
		BoundWorkspaceID: "wt_wexam_takeover",
		ExecutorTool:     "codex",
		CreatedBy:        "alice",
		UpdatedBy:        "alice",
		ContextVersion:   1,
	})
	if err != nil {
		t.Fatal(err)
	}
	code, _, raw = postJSON("/api/collab/topics/"+topicB.ID+"/request-takeover", map[string]any{
		"reason": "请同事接手",
	})
	if code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("request-takeover failed: %d %s", code, string(raw))
	}
	code, _, raw = postJSON("/api/collab/topics/"+topicB.ID+"/accept-takeover", map[string]any{
		"requestId": "req-takeover-1",
		"deviceId":  "dev-sim-1",
	})
	if code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("accept-takeover failed: %d %s", code, string(raw))
	}
	var takeResp struct {
		Command domain.CollabCommand `json:"command"`
	}
	_ = json.Unmarshal(raw, &takeResp)
	var takeMeta map[string]any
	if err := json.Unmarshal([]byte(takeResp.Command.MetaJSON), &takeMeta); err != nil {
		t.Fatal(err)
	}
	if takeMeta["boundWorkspaceId"] != "wt_wexam_takeover" ||
		takeMeta["repositoryId"] != "repo-wexam" ||
		takeMeta["baseBranch"] != "vnet" ||
		takeMeta["headCommitSha"] != "deadbeef1234" {
		t.Fatalf("accept-takeover missing workspace/repo/branch metadata: %+v", takeMeta)
	}

	// Also verify worktreeId alias works when boundWorkspaceId is omitted on unbound topic.
	topicC, err := store.CreateCollabTopic(domain.CollabTopic{
		ID:             "ct_sim_wb01_c",
		Slug:           "ct_sim_wb01_c",
		Title:          "worktreeId 别名测试",
		DocMarkdown:    "验证 worktreeId 别名",
		Status:         "active",
		ProjectID:      "proj-wexam",
		CreatedBy:      "alice",
		UpdatedBy:      "alice",
		ContextVersion: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	code, _, raw = postJSON("/api/collab/topics/"+topicC.ID+"/dispatch", map[string]any{
		"requestId":  "req-wb01-alias",
		"deviceId":   "dev-sim-1",
		"tool":       "codex",
		"worktreeId": "wt_alias_1",
	})
	if code != http.StatusCreated {
		t.Fatalf("alias dispatch failed: %d %s", code, string(raw))
	}
	var aliasResp struct {
		Command domain.CollabCommand `json:"command"`
	}
	_ = json.Unmarshal(raw, &aliasResp)
	var aliasMeta map[string]any
	_ = json.Unmarshal([]byte(aliasResp.Command.MetaJSON), &aliasMeta)
	if aliasMeta["boundWorkspaceId"] != "wt_alias_1" {
		t.Fatalf("expected worktreeId alias to populate boundWorkspaceId, got %+v", aliasMeta)
	}
}
