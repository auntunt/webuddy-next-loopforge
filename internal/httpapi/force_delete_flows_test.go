package httpapi

import (
	"agentflow/internal/auth"
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func requestStatusAuthed(t *testing.T, h http.Handler, user domain.User, method, target string, wantStatus int) {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	tok, err := auth.NewClientFromEnv().SignUser(&auth.User{ID: user.ID, LoginName: user.LoginName, AuthTime: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: authCookieName, Value: tok})
	req.Header.Set("Origin", "http://"+req.Host)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != wantStatus {
		t.Fatalf("%s %s: status %d want %d: %s", method, target, rec.Code, wantStatus, rec.Body.String())
	}
}

func TestForceDeleteFlowsAcrossIssuesRunnersRunsAndCatalog(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "force-delete-flows-secret")
	t.Setenv("AGENTFLOW_SCHEDULER_ENABLED", "false")

	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)

	owner := domain.User{LoginName: "fdf-owner", PlatformRole: domain.PlatformRoleAdmin}
	if err := s.PutUser(owner); err != nil {
		t.Fatal(err)
	}
	owner, _ = s.UserByLoginName("fdf-owner")
	if err := s.PutProject(domain.Project{ID: "fdf-proj", Name: "强删验证项目", OwnerID: owner.ID}); err != nil {
		t.Fatal(err)
	}
	h := New(s, engine.New(s, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces"))), tracker.NewService(), "", "")

	// 1. Issue linked only to a background chat workspace can be closed and deleted directly.
	if err := s.PutIssue(domain.Issue{ID: "iss-ws", ProjectID: "fdf-proj", Title: "仅工作区需求", Status: "open"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutRun(domain.Run{
		ID:               "run-iss-ws",
		Kind:             domain.RunKindWorkspace,
		WorkflowID:       domain.ConversationWorkspaceWorkflowID,
		Status:           "running",
		ExecutionContext: domain.TelemetryContext{ProjectID: "fdf-proj", IssueID: "iss-ws"},
	}); err != nil {
		t.Fatal(err)
	}
	closedWs := requestJSONAuthed[domain.Issue](t, h, owner, http.MethodPost, "/api/issues/iss-ws/close", nil, 200)
	if closedWs.Status != "closed" {
		t.Fatalf("expected iss-ws closed, got %q", closedWs.Status)
	}
	requestStatusAuthed(t, h, owner, http.MethodDelete, "/api/issues/iss-ws", 204)

	// 2. Issue with an active SOP run blocks normally, but succeeds with ?force=1 (close) and ?force=true&stop=1 (delete).
	if err := s.PutIssue(domain.Issue{ID: "iss-live", ProjectID: "fdf-proj", Title: "运行中需求", Status: "open"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutRun(domain.Run{
		ID:               "run-iss-live",
		WorkflowID:       "pstack-verifiable-delivery",
		Status:           "waiting",
		ExecutionContext: domain.TelemetryContext{ProjectID: "fdf-proj", IssueID: "iss-live"},
		Nodes:            map[string]*domain.NodeRun{"n1": {NodeID: "n1", Status: "waiting"}},
	}); err != nil {
		t.Fatal(err)
	}
	requestJSONAuthed[map[string]any](t, h, owner, http.MethodPost, "/api/issues/iss-live/close", nil, 409)
	closedLive := requestJSONAuthed[domain.Issue](t, h, owner, http.MethodPost, "/api/issues/iss-live/close?force=1", nil, 200)
	if closedLive.Status != "closed" {
		t.Fatalf("expected iss-live closed with force=1, got %q", closedLive.Status)
	}

	// Re-create active run to test DELETE ?force=true&stop=1.
	if err := s.PutRun(domain.Run{
		ID:               "run-iss-live-2",
		WorkflowID:       "pstack-verifiable-delivery",
		Status:           "waiting",
		ExecutionContext: domain.TelemetryContext{ProjectID: "fdf-proj", IssueID: "iss-live"},
	}); err != nil {
		t.Fatal(err)
	}
	requestJSONAuthed[map[string]any](t, h, owner, http.MethodDelete, "/api/issues/iss-live?force=true", nil, 409)
	requestStatusAuthed(t, h, owner, http.MethodDelete, "/api/issues/iss-live?force=true&stop=1", 204)

	// 3. Active run DELETE returns Chinese error normally, and succeeds with ?force=1.
	if err := s.PutRun(domain.Run{
		ID:               "run-force-del",
		WorkflowID:       "pstack-verifiable-delivery",
		Status:           "waiting",
		ExecutionContext: domain.TelemetryContext{ProjectID: "fdf-proj"},
	}); err != nil {
		t.Fatal(err)
	}
	runErr := requestJSONAuthed[map[string]string](t, h, owner, http.MethodDelete, "/api/runs/run-force-del", nil, 400)
	if !strings.Contains(runErr["error"], "请先停止后再删除") {
		t.Fatalf("expected Chinese stop hint, got %v", runErr)
	}
	requestJSONAuthed[map[string]string](t, h, owner, http.MethodDelete, "/api/runs/run-force-del?force=1", nil, 200)

	// 4. Online runner blocks normally with canForce=true, and succeeds with ?force=1.
	now := time.Now().UTC()
	if err := s.PutRunner(domain.Runner{
		ID:          "runner-online-1",
		Name:        "在线测试机",
		OwnerUserID: owner.ID,
		Status:      domain.RunnerStatusOnline,
		LastSeenAt:  &now,
		CreatedAt:   now,
		UpdatedAt:   now,
	}); err != nil {
		t.Fatal(err)
	}
	runnerBlocked := requestJSONAuthed[map[string]string](t, h, owner, http.MethodDelete, "/api/runners/runner-online-1", nil, 409)
	if runnerBlocked["canForce"] != "true" {
		t.Fatalf("expected runner canForce=true, got %v", runnerBlocked)
	}
	requestJSONAuthed[map[string]bool](t, h, owner, http.MethodDelete, "/api/runners/runner-online-1?force=1", nil, 200)

	// 5. Shared unreferenced agent and rule block normally with canForce=true, and succeed with ?force=1.
	if err := s.PutAgent(domain.AgentDefinition{ID: "ag-shared", Name: "共享角色", ProjectID: "fdf-proj", Shared: true}); err != nil {
		t.Fatal(err)
	}
	agBlocked := requestJSONAuthed[map[string]string](t, h, owner, http.MethodDelete, "/api/agents/ag-shared", nil, 409)
	if agBlocked["canForce"] != "true" {
		t.Fatalf("expected agent canForce=true, got %v", agBlocked)
	}
	requestStatusAuthed(t, h, owner, http.MethodDelete, "/api/agents/ag-shared?force=1", 204)

	if err := s.PutRule(domain.RuleDefinition{ID: "rule-shared", Name: "共享规则", ProjectID: "fdf-proj", Shared: true}); err != nil {
		t.Fatal(err)
	}
	ruleBlocked := requestJSONAuthed[map[string]string](t, h, owner, http.MethodDelete, "/api/rules?id=rule-shared", nil, 409)
	if ruleBlocked["canForce"] != "true" {
		t.Fatalf("expected rule canForce=true, got %v", ruleBlocked)
	}
	requestStatusAuthed(t, h, owner, http.MethodDelete, "/api/rules?id=rule-shared&force=1", 204)
}
