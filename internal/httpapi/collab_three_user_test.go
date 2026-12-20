package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

type threeUserHarness struct {
	t             *testing.T
	store         *repo.Store
	srv           http.Handler
	ts            *httptest.Server
	notifProvider *e2eNotifProvider
	regIdx        int
	proj          domain.Project
	altProj       domain.Project
	repoObj       domain.Repository
	altRepoObj    domain.Repository
	userB         domain.User
	cookieB       *http.Cookie
	userA         domain.User
	cookieA       *http.Cookie
	userC         domain.User
	cookieC       *http.Cookie
	outsider      domain.User
	cookieOut     *http.Cookie
}

func newThreeUserHarness(t *testing.T, names [3]string, projName, altProjName string) *threeUserHarness {
	t.Helper()
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "three-user-test-session-secret")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())
	t.Setenv("WEBUDDY_TEAM_KB_DIR", t.TempDir())
	t.Setenv("AGENTFLOW_MCP_V2_STORE", filepath.Join(t.TempDir(), "mcp_v2.json"))
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())

	origTenant := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenant })

	origKB := defaultSharedKBStore
	defaultSharedKBStore = &sharedKBStore{path: filepath.Join(t.TempDir(), "shared_kb.json")}
	t.Cleanup(func() { defaultSharedKBStore = origKB })

	origMCP := defaultMCPv2Store
	defaultMCPv2Store = &sharedContextStore{entries: map[string]sharedContextEntry{}}
	t.Cleanup(func() { defaultMCPv2Store = origMCP })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	notifSvc := notification.New(store)
	notifSvc.PublicURL = "https://test.webuddy.local"
	notifProvider := &e2eNotifProvider{chats: []domain.BotChat{{ID: "chat-ops", Name: "项目协作群", Type: "group"}}}
	notifSvc.Provider = notifProvider

	srv := NewWithNotifications(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces"))), tracker.NewService(), "", "", notifSvc)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)

	h := &threeUserHarness{
		t:             t,
		store:         store,
		srv:           srv,
		ts:            ts,
		notifProvider: notifProvider,
	}

	// Register platform admin first so B/A/C/outsider are realistic non-admin members.
	h.register("platform_admin", "管理员")
	h.userB, h.cookieB = h.register("ops_b", names[0])
	h.userA, h.cookieA = h.register("tech_a", names[1])
	h.userC, h.cookieC = h.register("fin_c", names[2])
	h.outsider, h.cookieOut = h.register("outsider_d", "外人丁")

	// Create primary project & secondary project.
	h.proj = domain.Project{
		ID:                  "proj-retail",
		Key:                 "EXP",
		Name:                projName,
		OwnerID:             h.userA.ID,
		DefaultRepositoryID: "repo-export",
		Members: []domain.ProjectMember{
			{UserID: h.userB.ID, Role: "member"},
			{UserID: h.userA.ID, Role: "owner"},
			{UserID: h.userC.ID, Role: "member"},
		},
	}
	if err := store.PutProject(h.proj); err != nil {
		t.Fatalf("PutProject: %v", err)
	}
	h.altProj = domain.Project{
		ID:                  "proj-channel",
		Key:                 "CHN",
		Name:                altProjName,
		OwnerID:             h.userA.ID,
		DefaultRepositoryID: "repo-channel",
		Members: []domain.ProjectMember{
			{UserID: h.userA.ID, Role: "owner"},
		},
	}
	if err := store.PutProject(h.altProj); err != nil {
		t.Fatalf("PutProject alt: %v", err)
	}
	h.repoObj = domain.Repository{
		ID:            "repo-export",
		ProjectID:     h.proj.ID,
		Name:          "export-sample",
		DefaultBranch: "main",
		CloneURL:      "https://git.local/team/export-sample.git",
	}
	if err := store.PutRepository(h.repoObj); err != nil {
		t.Fatalf("PutRepository: %v", err)
	}
	h.altRepoObj = domain.Repository{
		ID:            "repo-channel",
		ProjectID:     h.altProj.ID,
		Name:          "channel-analytics",
		DefaultBranch: "main",
		CloneURL:      "https://git.local/team/channel-analytics.git",
	}
	if err := store.PutRepository(h.altRepoObj); err != nil {
		t.Fatalf("PutRepository alt: %v", err)
	}

	// Register online Companion device for tech A.
	_, err = store.UpsertCollabDevice(domain.CollabDevice{
		ID:          "dev-tech-a",
		OwnerUserID: h.userA.ID,
		OwnerName:   h.userA.ChineseName,
		Name:        h.userA.ChineseName + "的电脑",
		OS:          "darwin",
		Arch:        "arm64",
		Tools:       []string{"codex", "claude"},
		Status:      "online",
		LastSeenAt:  time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("UpsertCollabDevice: %v", err)
	}

	return h
}

func (h *threeUserHarness) register(login, name string) (domain.User, *http.Cookie) {
	h.t.Helper()
	h.regIdx++
	body, _ := json.Marshal(map[string]any{"login": login, "password": "test-password-12345", "name": name})
	req := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", bytes.NewReader(body))
	req.RemoteAddr = fmt.Sprintf("10.20.0.%d:12345", h.regIdx)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://example.com")
	w := httptest.NewRecorder()
	h.srv.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		h.t.Fatalf("register %s failed: %d %s", login, w.Code, w.Body.String())
	}
	var out struct {
		User domain.User `json:"user"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if name != "" && out.User.ID > 0 {
		out.User.ChineseName = name
		if err := h.store.PutUser(out.User); err != nil {
			h.t.Fatalf("PutUser(%s): %v", login, err)
		}
	}
	for _, ck := range w.Result().Cookies() {
		if ck.Name == authCookieName {
			return out.User, ck
		}
	}
	h.t.Fatalf("missing auth cookie for %s", login)
	return domain.User{}, nil
}

func (h *threeUserHarness) call(ck *http.Cookie, method, path string, body any, wantCode int) (*httptest.ResponseRecorder, []byte) {
	h.t.Helper()
	var rdr *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			h.t.Fatal(err)
		}
		rdr = bytes.NewReader(raw)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, "http://example.com"+path, rdr)
	req.Header.Set("Origin", "http://example.com")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if ck != nil {
		req.AddCookie(ck)
	}
	w := httptest.NewRecorder()
	h.srv.ServeHTTP(w, req)
	if wantCode > 0 && w.Code != wantCode {
		h.t.Fatalf("%s %s: got %d want %d: %s", method, path, w.Code, wantCode, w.Body.String())
	}
	return w, w.Body.Bytes()
}

func TestThreeUserPR1WorkRequestLifecycleAndIdempotency(t *testing.T) {
	h := newThreeUserHarness(t, [3]string{"周悦", "林溪", "苏宁"}, "零售运营", "渠道分析")

	fullDesc := "零售运营的对账表请林溪处理，只要已核验订单，按原顺序导出 result.csv，单列 id，苏宁复核，我签收。这是一段超过八十个字符的完整业务要求说明，用来确认后端绝不会截断执行正文，且所有细节都能原样交给执行人和复核人。"
	payload := map[string]any{
		"requestId":      "wr-req-001",
		"projectId":      h.proj.ID,
		"repositoryId":   h.repoObj.ID,
		"title":          "导出对账表",
		"description":    fullDesc,
		"assigneeUserId": h.userA.ID,
		"reviewerUserId": h.userC.ID,
	}

	_, raw1 := h.call(h.cookieB, http.MethodPost, "/api/collab/work-requests", payload, http.StatusCreated)
	var res1 struct {
		OK                bool               `json:"ok"`
		Replayed          bool               `json:"replayed"`
		IssueID           string             `json:"issueId"`
		IssueKey          string             `json:"issueKey"`
		TopicID           string             `json:"topicId"`
		TakeoverRequestID string             `json:"takeoverRequestId"`
		Topic             domain.CollabTopic `json:"topic"`
	}
	if err := json.Unmarshal(raw1, &res1); err != nil {
		t.Fatalf("decode work-request: %v", err)
	}
	if !res1.OK || res1.Replayed || res1.IssueID == "" || res1.IssueKey != "EXP-1" || res1.TopicID == "" || res1.TakeoverRequestID == "" {
		t.Fatalf("unexpected work-request response: %+v", res1)
	}
	if res1.Topic.DocMarkdown != fullDesc {
		t.Fatalf("description truncated/mutated: got %q", res1.Topic.DocMarkdown)
	}
	if res1.Topic.LinkedIssueID != res1.IssueID || !res1.Topic.SourceIssueExplicit {
		t.Fatalf("topic linkedIssue mismatch: %+v", res1.Topic)
	}
	if res1.Topic.ReviewerUserID != h.userC.ID || res1.Topic.SignerUserID != h.userB.ID {
		t.Fatalf("expected reviewer=%d signer=%d, got reviewer=%d signer=%d", h.userC.ID, h.userB.ID, res1.Topic.ReviewerUserID, res1.Topic.SignerUserID)
	}

	// Zero CLI execution before takeover.
	runs, _ := h.store.ListCollabDispatchRuns(res1.TopicID, 20)
	cmds, _ := h.store.ListCollabCommands(res1.TopicID, 20)
	if len(runs) != 0 || len(cmds) != 0 {
		t.Fatalf("expected 0 CLI runs/commands before takeover, got runs=%d cmds=%d", len(runs), len(cmds))
	}

	// Idempotent replay with identical requestId + payload returns 200 and same IDs.
	_, raw2 := h.call(h.cookieB, http.MethodPost, "/api/collab/work-requests", payload, http.StatusOK)
	var res2 struct {
		Replayed          bool   `json:"replayed"`
		IssueID           string `json:"issueId"`
		IssueKey          string `json:"issueKey"`
		TopicID           string `json:"topicId"`
		TakeoverRequestID string `json:"takeoverRequestId"`
	}
	_ = json.Unmarshal(raw2, &res2)
	if !res2.Replayed || res2.IssueID != res1.IssueID || res2.TopicID != res1.TopicID || res2.TakeoverRequestID != res1.TakeoverRequestID {
		t.Fatalf("replay mismatch: res1=%+v res2=%+v", res1, res2)
	}

	// Same requestId with different payload MUST fail with 409 conflict.
	mutated := map[string]any{
		"requestId":      "wr-req-001",
		"projectId":      h.proj.ID,
		"repositoryId":   h.repoObj.ID,
		"title":          "改了标题",
		"description":    "不同的需求内容",
		"assigneeUserId": h.userA.ID,
		"reviewerUserId": h.userC.ID,
	}
	h.call(h.cookieB, http.MethodPost, "/api/collab/work-requests", mutated, http.StatusConflict)

	// Tech A accepts takeover -> still ONLY 1 visible primary issue (no EXP-2!).
	h.call(h.cookieA, http.MethodPost, "/api/collab/topics/"+res1.TopicID+"/accept-takeover", map[string]any{
		"requestId": "at-001",
	}, http.StatusCreated)

	issues := h.store.Issues()
	if len(issues) != 1 || issues[0].ID != res1.IssueID {
		t.Fatalf("expected exactly 1 visible primary issue (%s), got %d: %+v", res1.IssueID, len(issues), issues)
	}
}

func TestThreeUserPR1PreserveSourceIssueAndRejectDeletedOrCrossProject(t *testing.T) {
	h := newThreeUserHarness(t, [3]string{"吴宁", "陈航", "沈青"}, "结算中心", "风控中心")

	// Create an existing issue first (simulating old issue creation entry point).
	orig := domain.Issue{
		ID:             "iss-orig-1",
		ProjectID:      h.proj.ID,
		RepositoryID:   h.repoObj.ID,
		Title:          "导出结算对账清单",
		Description:    "原始需求完整描述：保留所有已核验记录，按原顺序输出 settlement.csv，单列 id。",
		Status:         "todo",
		Kind:           "requirement",
		SOPMode:        "none",
		AssigneeUserID: h.userA.ID,
	}
	if err := h.store.PutIssue(orig); err != nil {
		t.Fatalf("PutIssue: %v", err)
	}
	savedOrig, _ := h.store.Issue(orig.ID)
	origVer := savedOrig.UpdatedAt.UTC().Format(time.RFC3339Nano)

	// Stale sourceVersion returns 409 with diff and does not overwrite.
	h.call(h.cookieB, http.MethodPost, "/api/collab/work-requests", map[string]any{
		"requestId":      "wr-stale-ver",
		"projectId":      h.proj.ID,
		"sourceIssueId":  orig.ID,
		"sourceVersion":  "2020-01-01T00:00:00Z",
		"title":          orig.Title,
		"description":    orig.Description,
		"assigneeUserId": h.userA.ID,
	}, http.StatusConflict)

	// Cross-project sourceIssueId rejected with 409.
	h.call(h.cookieA, http.MethodPost, "/api/collab/work-requests", map[string]any{
		"requestId":      "wr-cross-proj",
		"projectId":      h.altProj.ID,
		"sourceIssueId":  orig.ID,
		"title":          orig.Title,
		"description":    orig.Description,
		"assigneeUserId": h.userA.ID,
	}, http.StatusConflict)

	// Concurrent work-requests targeting the same sourceIssueId converge to ONE primary topic & ONE issue.
	var wg sync.WaitGroup
	topicIDs := make([]string, 4)
	errs := make([]string, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			w, raw := h.call(h.cookieB, http.MethodPost, "/api/collab/work-requests", map[string]any{
				"requestId":      fmt.Sprintf("wr-conc-%d", idx),
				"projectId":      h.proj.ID,
				"sourceIssueId":  orig.ID,
				"sourceVersion":  origVer,
				"title":          orig.Title,
				"description":    orig.Description,
				"assigneeUserId": h.userA.ID,
				"reviewerUserId": h.userC.ID,
			}, 0)
			if w.Code != http.StatusCreated && w.Code != http.StatusOK {
				errs[idx] = fmt.Sprintf("status %d: %s", w.Code, string(raw))
				return
			}
			var out struct {
				TopicID string `json:"topicId"`
				IssueID string `json:"issueId"`
			}
			_ = json.Unmarshal(raw, &out)
			if out.IssueID != orig.ID {
				errs[idx] = fmt.Sprintf("issueId mismatch: got %s want %s", out.IssueID, orig.ID)
				return
			}
			topicIDs[idx] = out.TopicID
		}(i)
	}
	wg.Wait()
	for i, e := range errs {
		if e != "" {
			t.Fatalf("concurrent worker %d failed: %s", i, e)
		}
	}
	for i := 1; i < len(topicIDs); i++ {
		if topicIDs[i] == "" || topicIDs[i] != topicIDs[0] {
			t.Fatalf("concurrent work-requests produced distinct topics: %v", topicIDs)
		}
	}
	if len(h.store.Issues()) != 1 {
		t.Fatalf("expected 1 issue, got %d", len(h.store.Issues()))
	}

	// If explicit source issue is deleted before takeover/dispatch, acceptTakeover and dispatch MUST stop without resurrecting or creating iss_ct_*.
	if err := h.store.DeleteIssue(orig.ID); err != nil {
		t.Fatalf("DeleteIssue: %v", err)
	}
	h.call(h.cookieA, http.MethodPost, "/api/collab/topics/"+topicIDs[0]+"/accept-takeover", map[string]any{
		"requestId": "at-deleted-src",
	}, http.StatusConflict)
	h.call(h.cookieA, http.MethodPost, "/api/collab/topics/"+topicIDs[0]+"/dispatch", map[string]any{
		"requestId": "dp-deleted-src",
		"tool":      "codex",
	}, http.StatusConflict)
	if len(h.store.Issues()) != 0 {
		t.Fatalf("deleted source issue must not be resurrected or recreated, got %+v", h.store.Issues())
	}

	// Two standalone topics with empty linked_issue_id must coexist without colliding on empty string.
	h.call(h.cookieB, http.MethodPost, "/api/collab/topics", map[string]any{
		"projectId": h.proj.ID, "title": "独立议题一", "status": "draft",
	}, http.StatusCreated)
	h.call(h.cookieB, http.MethodPost, "/api/collab/topics", map[string]any{
		"projectId": h.proj.ID, "title": "独立议题二", "status": "draft",
	}, http.StatusCreated)
}

func TestThreeUserPR1IssueGroupSessionDeduplicationAndPrivacy(t *testing.T) {
	h := newThreeUserHarness(t, [3]string{"周悦", "林溪", "苏宁"}, "零售运营", "渠道分析")

	_, raw := h.call(h.cookieB, http.MethodPost, "/api/collab/work-requests", map[string]any{
		"requestId":      "wr-grp-001",
		"projectId":      h.proj.ID,
		"title":          "对账表导出",
		"description":    "请导出对账表",
		"assigneeUserId": h.userA.ID,
		"reviewerUserId": h.userC.ID,
		"privateNote":    "仅给技术同事看的私密备注-SECRET-99",
	}, http.StatusCreated)
	var wr struct {
		IssueID string `json:"issueId"`
		TopicID string `json:"topicId"`
	}
	_ = json.Unmarshal(raw, &wr)

	// Concurrent group-session creation across B, A, C must converge to 1 room.
	cookies := []*http.Cookie{h.cookieB, h.cookieA, h.cookieC}
	sessionIDs := make([]string, len(cookies))
	createdCount := 0
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i, ck := range cookies {
		wg.Add(1)
		go func(idx int, cookie *http.Cookie) {
			defer wg.Done()
			w, body := h.call(cookie, http.MethodPost, "/api/issues/"+wr.IssueID+"/group-session", nil, 0)
			if w.Code != http.StatusOK && w.Code != http.StatusCreated {
				t.Errorf("worker %d status %d: %s", idx, w.Code, string(body))
				return
			}
			var out struct {
				Created bool                    `json:"created"`
				Session domain.AssistantSession `json:"session"`
			}
			_ = json.Unmarshal(body, &out)
			mu.Lock()
			sessionIDs[idx] = out.Session.ID
			if out.Created {
				createdCount++
			}
			mu.Unlock()
		}(i, ck)
	}
	wg.Wait()
	if createdCount != 1 {
		t.Fatalf("expected exactly 1 group creation under concurrency, got %d (ids=%v)", createdCount, sessionIDs)
	}
	for i := 1; i < len(sessionIDs); i++ {
		if sessionIDs[i] == "" || sessionIDs[i] != sessionIDs[0] {
			t.Fatalf("expected identical issue group session ID, got %v", sessionIDs)
		}
	}

	// Outsider is blocked from accessing issue group.
	h.call(h.cookieOut, http.MethodPost, "/api/issues/"+wr.IssueID+"/group-session", nil, http.StatusForbidden)

	// Private note must NEVER leak into group messages or notifications.
	sess, ok := h.store.FindIssueGroupSession(h.proj.ID, wr.IssueID)
	if !ok {
		t.Fatalf("expected issue group session to exist")
	}
	for _, m := range sess.Messages {
		if bytes.Contains([]byte(m.Content), []byte("SECRET-99")) {
			t.Fatalf("private note leaked into issue group message: %s", m.Content)
		}
	}

	// Normal project group with identical title stays independent (not merged by title).
	_, gRaw := h.call(h.cookieB, http.MethodPost, "/api/assistant/groups", map[string]any{
		"projectId": h.proj.ID,
		"title":     sess.Title,
	}, http.StatusCreated)
	var normalGroup domain.AssistantSession
	_ = json.Unmarshal(gRaw, &normalGroup)
	if normalGroup.ID == "" || normalGroup.ID == sess.ID {
		t.Fatalf("normal project group must remain separate from issue group: normal=%s issue=%s", normalGroup.ID, sess.ID)
	}
}

func TestThreeUserPR2InboxAndOneClickTakeover(t *testing.T) {
	h := newThreeUserHarness(t, [3]string{"周悦", "林溪", "苏宁"}, "零售运营", "渠道分析")

	// B creates work-request for A (executor) and C (reviewer).
	_, raw := h.call(h.cookieB, http.MethodPost, "/api/collab/work-requests", map[string]any{
		"requestId":      "wr-pr2-001",
		"projectId":      h.proj.ID,
		"repositoryId":   h.repoObj.ID,
		"title":          "导出对账表",
		"description":    "零售运营的对账表请林溪处理，只要已核验订单，按原顺序导出 result.csv，单列 id，苏宁复核，我签收。",
		"assigneeUserId": h.userA.ID,
		"reviewerUserId": h.userC.ID,
	}, http.StatusCreated)
	var wr struct {
		IssueID  string `json:"issueId"`
		IssueKey string `json:"issueKey"`
		TopicID  string `json:"topicId"`
	}
	_ = json.Unmarshal(raw, &wr)

	// B cannot invoke A's device before takeover (403/409).
	h.call(h.cookieB, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/dispatch", map[string]any{
		"requestId": "dp-unauthorized-b",
		"deviceId":  "dev-tech-a",
		"tool":      "codex",
	}, http.StatusForbidden)

	// A queries cross-project inbox (without projectId filter) -> sees 零售运营 EXP-1 item with executionTarget!
	_, inboxRaw := h.call(h.cookieA, http.MethodGet, "/api/collab/inbox", nil, http.StatusOK)
	var inbox struct {
		NeedsAction []struct {
			TopicID         string                     `json:"topicId"`
			ProjectName     string                     `json:"projectName"`
			IssueKey        string                     `json:"issueKey"`
			State           string                     `json:"state"`
			ForMe           bool                       `json:"forMe"`
			PrimaryAction   string                     `json:"primaryAction"`
			AllowedActions  []string                   `json:"allowedActions"`
			ExecutionTarget *CollabExecutionTargetView `json:"executionTarget"`
		} `json:"needsAction"`
	}
	if err := json.Unmarshal(inboxRaw, &inbox); err != nil {
		t.Fatalf("decode inbox: %v", err)
	}
	if len(inbox.NeedsAction) != 1 {
		t.Fatalf("expected 1 inbox item for tech A, got %d", len(inbox.NeedsAction))
	}
	it := inbox.NeedsAction[0]
	if it.TopicID != wr.TopicID || it.ProjectName != "零售运营" || it.IssueKey != "EXP-1" || !it.ForMe || it.PrimaryAction != "接手并开始" {
		t.Fatalf("unexpected inbox item for A: %+v", it)
	}
	if it.ExecutionTarget == nil || it.ExecutionTarget.DeviceName != "林溪的电脑" || it.ExecutionTarget.RepoName != "export-sample" || it.ExecutionTarget.Branch != "main" {
		t.Fatalf("unexpected executionTarget for A: %+v", it.ExecutionTarget)
	}
	if it.ExecutionTarget.AuthBoundaryNote == "" {
		t.Fatalf("expected non-empty authBoundaryNote")
	}

	// Outsider D sees 0 items.
	_, outRaw := h.call(h.cookieOut, http.MethodGet, "/api/collab/inbox", nil, http.StatusOK)
	var outInbox struct {
		NeedsAction []any `json:"needsAction"`
	}
	_ = json.Unmarshal(outRaw, &outInbox)
	if len(outInbox.NeedsAction) != 0 {
		t.Fatalf("outsider must not see project inbox items, got %d", len(outInbox.NeedsAction))
	}

	// A clicks one-click accept-takeover (replay-safe, 1 command queued, no second /dispatch).
	_, accRaw1 := h.call(h.cookieA, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/accept-takeover", map[string]any{
		"requestId": "at-pr2-001",
	}, http.StatusCreated)
	var acc1 struct {
		OK               bool   `json:"ok"`
		TargetDeviceID   string `json:"targetDeviceId"`
		TargetDeviceName string `json:"targetDeviceName"`
	}
	_ = json.Unmarshal(accRaw1, &acc1)
	if !acc1.OK || acc1.TargetDeviceID != "dev-tech-a" {
		t.Fatalf("unexpected accept-takeover response: %+v", acc1)
	}
	// Replay same requestId -> 200 replay, still only 1 queued start command.
	h.call(h.cookieA, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/accept-takeover", map[string]any{
		"requestId": "at-pr2-001",
	}, http.StatusOK)
	cmds, _ := h.store.ListCollabCommands(wr.TopicID, 20)
	if len(cmds) != 1 || cmds[0].Kind != "start" || cmds[0].TargetDeviceID != "dev-tech-a" {
		t.Fatalf("expected exactly 1 start command for dev-tech-a, got %+v", cmds)
	}
}
