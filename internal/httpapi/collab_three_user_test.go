package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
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

	// Place B, A, C in one shared team tenant (leaving outsider D completely isolated).
	teamTenantID := "tenant-three-user-team"
	defaultTenantStore.ensureLoaded()
	defaultTenantStore.mu.Lock()
	nowRFC := time.Now().UTC().Format(time.RFC3339)
	defaultTenantStore.state.Tenants[teamTenantID] = Tenant{
		ID:      teamTenantID,
		Name:    "协作测试团队",
		Slug:    "three-user-team",
		OwnerID: h.userA.ID,
		Members: []TenantMember{
			{UserID: h.userA.ID, Role: "owner", JoinedAt: nowRFC},
			{UserID: h.userB.ID, Role: "member", JoinedAt: nowRFC},
			{UserID: h.userC.ID, Role: "member", JoinedAt: nowRFC},
		},
		CreatedAt: nowRFC,
		UpdatedAt: nowRFC,
	}
	defaultTenantStore.state.UserActiveTenant[h.userA.ID] = teamTenantID
	defaultTenantStore.state.UserActiveTenant[h.userB.ID] = teamTenantID
	defaultTenantStore.state.UserActiveTenant[h.userC.ID] = teamTenantID
	defaultTenantStore.state.ProjectTenants["proj-retail"] = teamTenantID
	defaultTenantStore.state.ProjectTenants["proj-channel"] = teamTenantID
	_ = defaultTenantStore.saveLocked()
	defaultTenantStore.mu.Unlock()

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

func (h *threeUserHarness) uploadCSVArtifact(topicID string, ck *http.Cookie, fileName, content, leaseTag string, round int) (string, string) {
	h.t.Helper()
	attachName := fmt.Sprintf("r%d-%s-%s", max(1, round), leaseTag, fileName)
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("caption", "artifact:"+fileName+":"+leaseTag)
	fw, err := mw.CreateFormFile("file", attachName)
	if err != nil {
		h.t.Fatalf("CreateFormFile: %v", err)
	}
	_, _ = fw.Write([]byte(content))
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/collab/topics/"+topicID+"/sources", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if ck != nil {
		req.AddCookie(ck)
	}
	w := httptest.NewRecorder()
	h.srv.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		h.t.Fatalf("upload artifact status=%d body=%s", w.Code, w.Body.String())
	}
	var out struct {
		ID          string `json:"id"`
		DownloadURL string `json:"downloadUrl"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if out.ID == "" {
		h.t.Fatalf("empty source id: %s", w.Body.String())
	}
	return out.ID, out.DownloadURL
}

func (h *threeUserHarness) postVerifiedCandidate(topicID string, ck *http.Cookie, reqID, fileName, csvContent, commitSHA string, round int) string {
	h.t.Helper()
	_, dlURL := h.uploadCSVArtifact(topicID, ck, fileName, csvContent, reqID, round)
	_, raw := h.call(ck, http.MethodPost, "/api/collab/topics/"+topicID+"/loop-events", map[string]any{
		"eventId":      "ev-" + reqID,
		"kind":         "outcome",
		"deviceId":     "dev-tech-a",
		"deviceName":   "林溪的电脑",
		"runId":        "run-" + reqID,
		"leaseId":      "lease-" + reqID,
		"round":        round,
		"attempt":      1,
		"tool":         "codex",
		"source":       "loop",
		"status":       "review",
		"commitOrRef":  commitSHA,
		"repositoryId": h.repoObj.ID,
		"branch":       "main",
		"targetEnv":    "local_sample",
		"summary":      "导出与核验通过",
		"checks": []map[string]any{
			{"name": "csv_verify", "status": "passed", "summary": "row check ok"},
		},
		"files": []map[string]any{
			{
				"path":    fileName,
				"change":  "added",
				"preview": csvContent,
				"url":     dlURL,
			},
		},
	}, http.StatusOK)
	var out struct {
		Candidate *domain.DeliveryCandidate `json:"candidate"`
	}
	_ = json.Unmarshal(raw, &out)
	if out.Candidate == nil || out.Candidate.ID == "" {
		h.t.Fatalf("empty candidate from loop-events: %s", string(raw))
	}
	return out.Candidate.ID
}

func TestThreeUserPR3FormalReviewSignoffAndInvalidation(t *testing.T) {
	h := newThreeUserHarness(t, [3]string{"周悦", "林溪", "苏宁"}, "零售运营", "渠道分析")

	// B creates work-request with A executor, C reviewer, B signer.
	_, raw := h.call(h.cookieB, http.MethodPost, "/api/collab/work-requests", map[string]any{
		"requestId":      "wr-pr3-main",
		"projectId":      h.proj.ID,
		"repositoryId":   h.repoObj.ID,
		"title":          "导出已核验对账表",
		"description":    "零售运营的对账表请林溪处理，只要已核验订单，按原顺序导出 result.csv，单列 id，苏宁复核，我签收。",
		"assigneeUserId": h.userA.ID,
		"reviewerUserId": h.userC.ID,
		"signerUserId":   h.userB.ID,
	}, http.StatusCreated)
	var wr struct {
		IssueID string `json:"issueId"`
		TopicID string `json:"topicId"`
	}
	_ = json.Unmarshal(raw, &wr)

	// A accepts takeover.
	h.call(h.cookieA, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/accept-takeover", map[string]any{
		"requestId": "at-pr3-main",
	}, http.StatusCreated)
	// Mark queued start command applied so V1 delivery isn't masked by an active queued command.
	if cmds, err := h.store.ListCollabCommands(wr.TopicID, 20); err == nil {
		for _, cm := range cmds {
			cm.Status = "applied"
			_, _ = h.store.UpdateCollabCommand(cm)
		}
	}

	v1CSV := "id\nDD2019\nDD2008\nDD2031\nDD2042\nDD2026\nDD2067\n"
	v1ID := h.postVerifiedCandidate(wr.TopicID, h.cookieA, "cand-v1", "result.csv", v1CSV, "aaa1111", 1)

	// Inbox visibility check: C has waiting_review forMe=true; B & A do NOT have it in needsAction.
	checkInbox := func(ck *http.Cookie) (needs, running, completed []CollabWorkSummary) {
		_, r := h.call(ck, http.MethodGet, "/api/collab/inbox", nil, http.StatusOK)
		var out struct {
			NeedsAction []CollabWorkSummary `json:"needsAction"`
			Running     []CollabWorkSummary `json:"running"`
			Completed   []CollabWorkSummary `json:"completed"`
		}
		if err := json.Unmarshal(r, &out); err != nil {
			t.Fatalf("decode inbox: %v", err)
		}
		return out.NeedsAction, out.Running, out.Completed
	}
	cNeeds, _, _ := checkInbox(h.cookieC)
	if len(cNeeds) != 1 || cNeeds[0].State != "waiting_review" || !cNeeds[0].ForMe || cNeeds[0].PrimaryAction != "复核通过" {
		t.Fatalf("expected C inbox waiting_review forMe=true, got %+v", cNeeds)
	}
	if cNeeds[0].Artifact == nil || !cNeeds[0].Artifact.IsTable || cNeeds[0].Artifact.Table.TotalRows != 6 {
		t.Fatalf("expected inline 6-row CSV table on C inbox, got %+v", cNeeds[0].Artifact)
	}
	bNeeds, _, _ := checkInbox(h.cookieB)
	if len(bNeeds) != 1 || bNeeds[0].State != "waiting_review" || bNeeds[0].ForMe {
		t.Fatalf("expected B to see waiting_review with forMe=false (team scope, not mine), got needs=%+v", bNeeds)
	}

	// Gate 1: B cannot sign V1 before C's formal review -> 409 review_required.
	_, bSignEarly := h.call(h.cookieB, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/accept", map[string]any{
		"requestId": "acc-early-v1", "candidateId": v1ID, "stage": "business_accepted",
	}, http.StatusConflict)
	if !bytes.Contains(bSignEarly, []byte("review_required")) {
		t.Fatalf("expected review_required on early signoff, got %s", string(bSignEarly))
	}

	// Gate 2: A and B cannot submit formal review on behalf of C -> 403.
	h.call(h.cookieA, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/reviews", map[string]any{
		"requestId": "rev-a-forbid", "candidateId": v1ID, "decision": "approved",
	}, http.StatusForbidden)
	h.call(h.cookieB, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/reviews", map[string]any{
		"requestId": "rev-b-forbid", "candidateId": v1ID, "decision": "approved",
	}, http.StatusForbidden)

	// Gate 3: PUT status=resolved bypass blocked -> 409 acceptance_required.
	_, bypassRaw := h.call(h.cookieB, http.MethodPut, "/api/collab/topics/"+wr.TopicID, map[string]any{
		"status": "resolved",
	}, http.StatusConflict)
	if !bytes.Contains(bypassRaw, []byte("acceptance_required")) {
		t.Fatalf("expected acceptance_required on PUT resolved bypass, got %s", string(bypassRaw))
	}

	// C returns V1 for rework via /follow-up.
	h.call(h.cookieC, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/follow-up", map[string]any{
		"requestId": "fu-c-v1", "candidateId": v1ID, "feedback": "剔除 DD2031，其余不变",
	}, http.StatusCreated)
	// Simulate Companion claiming and finishing round 2 -> V2 candidate with 5 rows.
	if cmds, err := h.store.ListCollabCommands(wr.TopicID, 20); err == nil {
		for _, cm := range cmds {
			if cm.Kind == "continue" {
				cm.Status = "applied"
				_, _ = h.store.UpdateCollabCommand(cm)
			}
		}
	}
	if top, ok, _ := h.store.GetCollabTopic(wr.TopicID); ok {
		top.ActiveRound = 2
		_ = h.store.SaveCollabTopicMetadata(top)
	}
	v2CSV := "id\nDD2019\nDD2008\nDD2042\nDD2026\nDD2067\n"
	v2ID := h.postVerifiedCandidate(wr.TopicID, h.cookieA, "cand-v2", "result.csv", v2CSV, "bbb2222", 2)

	// C inbox now shows V2 with dynamic tabular diff (6 -> 5, DD2031 removed, order preserved).
	cNeedsV2, _, _ := checkInbox(h.cookieC)
	if len(cNeedsV2) != 1 || cNeedsV2[0].CandidateID != v2ID || cNeedsV2[0].Artifact == nil || cNeedsV2[0].Artifact.Diff == nil {
		t.Fatalf("expected C inbox V2 with diff, got %+v", cNeedsV2)
	}
	diff := cNeedsV2[0].Artifact.Diff
	if diff.PrevRowCount != 6 || diff.CurRowCount != 5 || !diff.OrderPreserved || !strings.Contains(diff.Summary, "DD2031") {
		t.Fatalf("unexpected V1->V2 diff: %+v", diff)
	}
	if len(cNeedsV2[0].Versions) != 2 || !cNeedsV2[0].Versions[0].Returned || !cNeedsV2[0].Versions[1].IsCurrent {
		t.Fatalf("expected 2 version records (V1 returned, V2 current), got %+v", cNeedsV2[0].Versions)
	}

	// C formally approves V2 -> 201; replay -> 200; topic stays active (NOT auto-signed).
	_, revRaw := h.call(h.cookieC, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/reviews", map[string]any{
		"requestId": "rev-c-v2", "candidateId": v2ID, "decision": "approved", "note": "5 笔核对无误，可签收",
	}, http.StatusCreated)
	var revResp struct {
		OK     bool                     `json:"ok"`
		Review domain.CollabTopicReview `json:"review"`
	}
	_ = json.Unmarshal(revRaw, &revResp)
	if !revResp.OK || revResp.Review.ReviewerUserID != h.userC.ID || revResp.Review.CandidateID != v2ID {
		t.Fatalf("unexpected review response: %s", string(revRaw))
	}
	h.call(h.cookieC, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/reviews", map[string]any{
		"requestId": "rev-c-v2", "candidateId": v2ID, "decision": "approved",
	}, http.StatusOK)

	topAfterRev, _, _ := h.store.GetCollabTopic(wr.TopicID)
	if topAfterRev.Status == "resolved" {
		t.Fatalf("formal review approval must NEVER auto-resolve/auto-signoff topic")
	}
	issAfterRev, _ := h.store.Issue(wr.IssueID)
	if issAfterRev.Status == "done" {
		t.Fatalf("formal review approval must NOT mark linked issue done before B signs")
	}

	// C cannot sign V2 -> 403 forbidden.
	h.call(h.cookieC, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/accept", map[string]any{
		"requestId": "acc-c-forbid", "candidateId": v2ID, "stage": "business_accepted",
	}, http.StatusForbidden)

	// B inbox shows waiting_signoff forMe=true with C's valid review summary.
	bNeedsV2, _, _ := checkInbox(h.cookieB)
	if len(bNeedsV2) != 1 || bNeedsV2[0].State != "waiting_signoff" || !bNeedsV2[0].ForMe || bNeedsV2[0].PrimaryAction != "签收 V2" {
		t.Fatalf("expected B waiting_signoff forMe=true, got %+v", bNeedsV2)
	}
	if bNeedsV2[0].Review == nil || !bNeedsV2[0].Review.Valid || bNeedsV2[0].Review.ReviewerName != "苏宁" {
		t.Fatalf("expected valid review by 苏宁 on B inbox, got %+v", bNeedsV2[0].Review)
	}

	// B signs V2 -> 201, topic resolved & linked issue atomically done, timestamp strictly after C review.
	time.Sleep(5 * time.Millisecond)
	_, accRaw := h.call(h.cookieB, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/accept", map[string]any{
		"requestId": "acc-b-v2", "candidateId": v2ID, "stage": "business_accepted",
	}, http.StatusCreated)
	var accReceipt domain.AcceptanceReceipt
	_ = json.Unmarshal(accRaw, &accReceipt)
	if !accReceipt.CreatedAt.After(revResp.Review.CreatedAt) {
		t.Fatalf("expected B signoff (%v) strictly after C review (%v)", accReceipt.CreatedAt, revResp.Review.CreatedAt)
	}
	topDone, _, _ := h.store.GetCollabTopic(wr.TopicID)
	issDone, _ := h.store.Issue(wr.IssueID)
	if topDone.Status != "resolved" || issDone.Status != "done" {
		t.Fatalf("expected atomic resolved+done, got topic=%s issue=%s", topDone.Status, issDone.Status)
	}
	// Replay B signoff -> 200.
	h.call(h.cookieB, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/accept", map[string]any{
		"requestId": "acc-b-v2", "candidateId": v2ID, "stage": "business_accepted",
	}, http.StatusOK)

	// --- Invalidation & Feature Flag checks ---
	makeReviewedTopic := func(tag string) (string, string) {
		_, r := h.call(h.cookieB, http.MethodPost, "/api/collab/work-requests", map[string]any{
			"requestId":      "wr-inv-" + tag,
			"projectId":      h.proj.ID,
			"repositoryId":   h.repoObj.ID,
			"title":          "失效测试-" + tag,
			"description":    "导出文件测试 " + tag,
			"assigneeUserId": h.userA.ID,
			"reviewerUserId": h.userC.ID,
			"signerUserId":   h.userB.ID,
		}, http.StatusCreated)
		var out struct {
			TopicID string `json:"topicId"`
		}
		_ = json.Unmarshal(r, &out)
		cid := h.postVerifiedCandidate(out.TopicID, h.cookieA, "cand-"+tag, "result.csv", v2CSV, "ccc3333", 1)
		h.call(h.cookieC, http.MethodPost, "/api/collab/topics/"+out.TopicID+"/reviews", map[string]any{
			"requestId": "rev-" + tag, "candidateId": cid, "decision": "approved",
		}, http.StatusCreated)
		return out.TopicID, cid
	}

	// 1. Doc/ContextVersion change invalidates review while preserving history.
	tDoc, cDoc := makeReviewedTopic("doc")
	h.call(h.cookieB, http.MethodPut, "/api/collab/topics/"+tDoc, map[string]any{
		"docMarkdown": "新增一条新口径要求",
	}, http.StatusOK)
	_, errDoc := h.call(h.cookieB, http.MethodPost, "/api/collab/topics/"+tDoc+"/accept", map[string]any{
		"requestId": "acc-inv-doc", "candidateId": cDoc, "stage": "business_accepted",
	}, http.StatusConflict)
	if !bytes.Contains(errDoc, []byte("candidate_stale")) && !bytes.Contains(errDoc, []byte("review_invalidated")) {
		t.Fatalf("expected stale/invalidated conflict after doc change, got %s", string(errDoc))
	}
	revsDoc, _ := h.store.ListCollabTopicReviews(tDoc)
	if len(revsDoc) != 1 {
		t.Fatalf("expected historical review row preserved after invalidation, got %d", len(revsDoc))
	}

	// 2. Reviewer change invalidates previous review.
	tRev, cRev := makeReviewedTopic("revchg")
	h.call(h.cookieB, http.MethodPut, "/api/collab/topics/"+tRev, map[string]any{
		"reviewerUserId": h.userA.ID,
	}, http.StatusOK)
	_, errRev := h.call(h.cookieB, http.MethodPost, "/api/collab/topics/"+tRev+"/accept", map[string]any{
		"requestId": "acc-inv-rev", "candidateId": cRev, "stage": "business_accepted",
	}, http.StatusConflict)
	if !bytes.Contains(errRev, []byte("review_invalidated")) {
		t.Fatalf("expected review_invalidated after reviewer change, got %s", string(errRev))
	}

	// 3. Staged rollout flag WEBUDDY_FORMAL_REVIEW_CREATE=0 blocks NEW reviewer-gated creation
	//    while existing in-progress reviewer-gated topics still strictly enforce review before signoff.
	_, rInProg := h.call(h.cookieB, http.MethodPost, "/api/collab/work-requests", map[string]any{
		"requestId":      "wr-flag-inprog",
		"projectId":      h.proj.ID,
		"repositoryId":   h.repoObj.ID,
		"title":          "灰度前已发起任务",
		"description":    "灰度开关关闭后，在途任务仍需复核门禁",
		"assigneeUserId": h.userA.ID,
		"reviewerUserId": h.userC.ID,
		"signerUserId":   h.userB.ID,
	}, http.StatusCreated)
	var inProg struct {
		TopicID string `json:"topicId"`
	}
	_ = json.Unmarshal(rInProg, &inProg)
	cInProg := h.postVerifiedCandidate(inProg.TopicID, h.cookieA, "cand-flag-1", "result.csv", v2CSV, "ddd4444", 1)

	t.Setenv("WEBUDDY_FORMAL_REVIEW_CREATE", "0")
	_, blockedNew := h.call(h.cookieB, http.MethodPost, "/api/collab/work-requests", map[string]any{
		"requestId":      "wr-flag-new",
		"projectId":      h.proj.ID,
		"title":          "灰度关闭时新建复核任务",
		"description":    "应被新发起灰度门控拦住",
		"assigneeUserId": h.userA.ID,
		"reviewerUserId": h.userC.ID,
	}, http.StatusForbidden)
	if !bytes.Contains(blockedNew, []byte("formal_review_disabled")) {
		t.Fatalf("expected formal_review_disabled, got %s", string(blockedNew))
	}
	// Existing in-progress topic STILL requires C's review before B can sign!
	_, blockedSign := h.call(h.cookieB, http.MethodPost, "/api/collab/topics/"+inProg.TopicID+"/accept", map[string]any{
		"requestId": "acc-flag-inprog", "candidateId": cInProg, "stage": "business_accepted",
	}, http.StatusConflict)
	if !bytes.Contains(blockedSign, []byte("review_required")) {
		t.Fatalf("in-progress topic must still require review when create flag is off, got %s", string(blockedSign))
	}
	t.Setenv("WEBUDDY_FORMAL_REVIEW_CREATE", "1")

	// 4. Legacy topic without reviewer/signer still accepts directly (including multi-env target).
	_, legRaw := h.call(h.cookieB, http.MethodPost, "/api/collab/topics", map[string]any{
		"projectId":    h.proj.ID,
		"repositoryId": h.repoObj.ID,
		"title":        "历史两步兼容议题",
		"docMarkdown":  "未指定复核人时直接可验收",
	}, http.StatusCreated)
	var leg domain.CollabTopic
	_ = json.Unmarshal(legRaw, &leg)
	_, legCandRaw := h.call(h.cookieA, http.MethodPost, "/api/collab/topics/"+leg.ID+"/candidates", map[string]any{
		"requestId":          "leg-cand-1",
		"commitOrRef":        "eee5555",
		"targetEnv":          "local_sample",
		"requiredTargetEnv":  "production",
		"verificationStatus": "passed",
		"evidenceSummary":    "legacy ok",
	}, http.StatusCreated)
	var legCand struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(legCandRaw, &legCand)
	h.call(h.cookieB, http.MethodPost, "/api/collab/topics/"+leg.ID+"/accept", map[string]any{
		"requestId": "leg-acc-local", "candidateId": legCand.ID, "stage": "business_accepted", "env": "local_sample",
	}, http.StatusCreated)
	topMid, _, _ := h.store.GetCollabTopic(leg.ID)
	if topMid.Status == "resolved" {
		t.Fatalf("multi-env legacy topic should stay active until requiredTargetEnv accepted")
	}
	h.call(h.cookieB, http.MethodPost, "/api/collab/topics/"+leg.ID+"/accept", map[string]any{
		"requestId": "leg-acc-prod", "candidateId": legCand.ID, "stage": "business_accepted", "env": "production",
	}, http.StatusCreated)
	topLegDone, _, _ := h.store.GetCollabTopic(leg.ID)
	if topLegDone.Status != "resolved" {
		t.Fatalf("expected legacy topic resolved after production env accept, got %s", topLegDone.Status)
	}
}

func TestThreeUserPR3ConcurrentAndLateFollowUp(t *testing.T) {
	h := newThreeUserHarness(t, [3]string{"周悦", "林溪", "苏宁"}, "零售运营", "渠道分析")

	_, raw := h.call(h.cookieB, http.MethodPost, "/api/collab/work-requests", map[string]any{
		"requestId":      "wr-pr3-coal",
		"projectId":      h.proj.ID,
		"repositoryId":   h.repoObj.ID,
		"title":          "并发修改意见合并测试",
		"description":    "测试两位同事并发提交修改意见与晚到意见",
		"assigneeUserId": h.userA.ID,
		"reviewerUserId": h.userC.ID,
		"signerUserId":   h.userB.ID,
	}, http.StatusCreated)
	var wr struct {
		TopicID string `json:"topicId"`
	}
	_ = json.Unmarshal(raw, &wr)

	v1CSV := "id\nDD2019\nDD2008\nDD2031\n"
	v1ID := h.postVerifiedCandidate(wr.TopicID, h.cookieA, "coal-v1", "result.csv", v1CSV, "aaa1111", 1)

	// 1. Peer C returns V1 first -> creates 1 queued continue command.
	_, r1 := h.call(h.cookieC, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/follow-up", map[string]any{
		"requestId": "fu-coal-1", "candidateId": v1ID, "feedback": "剔除 DD2031",
	}, http.StatusCreated)
	if bytes.Contains(r1, []byte(`"coalesced":true`)) {
		t.Fatalf("first follow-up should not be coalesced: %s", string(r1))
	}

	// 2. Peer B submits distinct valid feedback BEFORE command is claimed -> coalesced into SAME queued command!
	_, r2 := h.call(h.cookieB, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/follow-up", map[string]any{
		"requestId": "fu-coal-2", "candidateId": v1ID, "feedback": "同时确认文件头保持小写 id",
	}, http.StatusCreated)
	var resp2 struct {
		Coalesced    bool                 `json:"coalesced"`
		LateFeedback bool                 `json:"lateFeedback"`
		Command      domain.CollabCommand `json:"command"`
	}
	_ = json.Unmarshal(r2, &resp2)
	if !resp2.Coalesced || resp2.LateFeedback {
		t.Fatalf("expected coalesced=true lateFeedback=false, got %s", string(r2))
	}
	if !strings.Contains(resp2.Command.PayloadMarkdown, "剔除 DD2031") || !strings.Contains(resp2.Command.PayloadMarkdown, "文件头保持小写 id") {
		t.Fatalf("coalesced command missing combined feedbacks: %s", resp2.Command.PayloadMarkdown)
	}
	cmds, _ := h.store.ListCollabCommandsByFilter(wr.TopicID, nil, "continue", 0, 20)
	if len(cmds) != 1 {
		t.Fatalf("expected strictly 1 continue command after coalescing 2 peer feedbacks, got %d", len(cmds))
	}
	// Idempotent replay of coalesced request -> 200 replay=true.
	_, r2Rep := h.call(h.cookieB, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/follow-up", map[string]any{
		"requestId": "fu-coal-2", "candidateId": v1ID, "feedback": "同时确认文件头保持小写 id",
	}, http.StatusOK)
	if !bytes.Contains(r2Rep, []byte(`"replay":true`)) {
		t.Fatalf("expected replay=true on duplicate coalesced request, got %s", string(r2Rep))
	}

	// 3. Simulate Companion claiming the continue command (round 2 started).
	cmds[0].Status = "claimed"
	_, _ = h.store.UpdateCollabCommand(cmds[0])

	// Late peer feedback arrives after round 2 already started -> preserved as pendingNextRound, NO second command!
	_, r3 := h.call(h.cookieB, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/follow-up", map[string]any{
		"requestId": "fu-late-3", "candidateId": v1ID, "feedback": "顺便补一行汇总备注",
	}, http.StatusCreated)
	var resp3 struct {
		LateFeedback     bool `json:"lateFeedback"`
		PendingNextRound bool `json:"pendingNextRound"`
	}
	_ = json.Unmarshal(r3, &resp3)
	if !resp3.LateFeedback || !resp3.PendingNextRound {
		t.Fatalf("expected lateFeedback=true & pendingNextRound=true, got %s", string(r3))
	}
	cmdsAfterLate, _ := h.store.ListCollabCommandsByFilter(wr.TopicID, nil, "continue", 0, 20)
	if len(cmdsAfterLate) != 1 {
		t.Fatalf("late feedback must NOT create a duplicate rework command, got %d", len(cmdsAfterLate))
	}
	// Detail workSummary reports lateFeedbackCount >= 1.
	_, detRaw := h.call(h.cookieB, http.MethodGet, "/api/collab/topics/"+wr.TopicID, nil, http.StatusOK)
	var det struct {
		WorkSummary *CollabWorkSummary `json:"workSummary"`
	}
	_ = json.Unmarshal(detRaw, &det)
	if det.WorkSummary == nil || det.WorkSummary.LateFeedbackCount != 1 {
		t.Fatalf("expected lateFeedbackCount=1 on workSummary, got %+v", det.WorkSummary)
	}

	// 4. Concurrent POST /accept (B) vs POST /follow-up (C) on reviewed V2 -> strictly 1 succeeds (201) and 1 conflicts (409).
	cmdsAfterLate[0].Status = "applied"
	_, _ = h.store.UpdateCollabCommand(cmdsAfterLate[0])
	if top, ok, _ := h.store.GetCollabTopic(wr.TopicID); ok {
		top.ActiveRound = 2
		_ = h.store.SaveCollabTopicMetadata(top)
	}
	v2ID := h.postVerifiedCandidate(wr.TopicID, h.cookieA, "coal-v2", "result.csv", "id\nDD2019\nDD2008\n", "bbb2222", 2)
	h.call(h.cookieC, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/reviews", map[string]any{
		"requestId": "rev-race-v2", "candidateId": v2ID, "decision": "approved",
	}, http.StatusCreated)

	var accCode, fuCode int
	var wg sync.WaitGroup
	ready := make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-ready
		w, _ := h.call(h.cookieB, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/accept", map[string]any{
			"requestId": "race-acc-v2", "candidateId": v2ID, "stage": "business_accepted",
		}, 0)
		accCode = w.Code
	}()
	go func() {
		defer wg.Done()
		<-ready
		w, _ := h.call(h.cookieC, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/follow-up", map[string]any{
			"requestId": "race-fu-v2", "candidateId": v2ID, "feedback": "并发退回",
		}, 0)
		fuCode = w.Code
	}()
	close(ready)
	wg.Wait()
	if !((accCode == http.StatusCreated && fuCode == http.StatusConflict) || (accCode == http.StatusConflict && fuCode == http.StatusCreated)) {
		t.Fatalf("expected strictly one 201 and one 409 under concurrent accept vs follow-up, got accept=%d followUp=%d", accCode, fuCode)
	}
}

func TestThreeUserPR4UnifiedIssueSummaryAndLegacyCompat(t *testing.T) {
	h := newThreeUserHarness(t, [3]string{"周悦", "林溪", "苏宁"}, "零售运营", "渠道分析")

	// 1. Create a standard work-request (1 primary issue + 1 topic).
	_, raw := h.call(h.cookieB, http.MethodPost, "/api/collab/work-requests", map[string]any{
		"requestId":      "wr-pr4-001",
		"projectId":      h.proj.ID,
		"repositoryId":   h.repoObj.ID,
		"title":          "月度核验导出",
		"description":    "导出已核验对账结果，苏宁复核，我签收。",
		"assigneeUserId": h.userA.ID,
		"reviewerUserId": h.userC.ID,
		"signerUserId":   h.userB.ID,
	}, http.StatusCreated)
	var wr struct {
		IssueID string `json:"issueId"`
		TopicID string `json:"topicId"`
	}
	_ = json.Unmarshal(raw, &wr)

	// Also create 1 non-collab SOP issue and 2 legacy duplicate issues to verify zero interference.
	sopIss := domain.Issue{
		ID:        "iss-sop-only",
		ProjectID: h.proj.ID,
		Number:    99,
		Title:     "普通研发 SOP 需求",
		Status:    "todo",
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	leg1 := domain.Issue{
		ID:        "iss-legacy-dup-1",
		ProjectID: h.proj.ID,
		Number:    100,
		Title:     "历史重复单",
		Status:    "todo",
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	leg2 := domain.Issue{
		ID:        "iss-legacy-dup-2",
		ProjectID: h.proj.ID,
		Number:    101,
		Title:     "历史重复单",
		Status:    "todo",
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	for _, it := range []domain.Issue{sopIss, leg1, leg2} {
		if err := h.store.PutIssue(it); err != nil {
			t.Fatalf("PutIssue %s: %v", it.ID, err)
		}
	}

	fetchIssueFromList := func(ck *http.Cookie, issueID string) issueDeletionView {
		_, body := h.call(ck, http.MethodGet, "/api/issues?projectId="+h.proj.ID, nil, http.StatusOK)
		var list []issueDeletionView
		if err := json.Unmarshal(body, &list); err != nil {
			t.Fatalf("decode issues list: %v", err)
		}
		for _, v := range list {
			if v.ID == issueID {
				return v
			}
		}
		t.Fatalf("issue %s not found in list", issueID)
		return issueDeletionView{}
	}
	fetchIssueDetail := func(ck *http.Cookie, issueID string) issueDeletionView {
		_, body := h.call(ck, http.MethodGet, "/api/issues/"+issueID, nil, http.StatusOK)
		var det struct {
			Issue issueDeletionView `json:"issue"`
		}
		if err := json.Unmarshal(body, &det); err != nil {
			t.Fatalf("decode issue detail: %v", err)
		}
		return det.Issue
	}

	// Stage 1: waiting_takeover — visible on both list and detail with exact collabSummary.
	vList1 := fetchIssueFromList(h.cookieA, wr.IssueID)
	vDet1 := fetchIssueDetail(h.cookieA, wr.IssueID)
	if vList1.CollabSummary == nil || vList1.CollabSummary.State != "waiting_takeover" || !vList1.CollabSummary.ForMe || vList1.CollabSummary.TopicID != wr.TopicID {
		t.Fatalf("unexpected list collabSummary at waiting_takeover: %+v", vList1.CollabSummary)
	}
	if vDet1.CollabSummary == nil || vDet1.CollabSummary.State != "waiting_takeover" || vDet1.CollabSummary.TopicID != wr.TopicID {
		t.Fatalf("unexpected detail collabSummary at waiting_takeover: %+v", vDet1.CollabSummary)
	}

	// Non-collab SOP issue has nil CollabSummary; both legacy duplicate issues remain untouched.
	vSop := fetchIssueFromList(h.cookieB, sopIss.ID)
	if vSop.CollabSummary != nil {
		t.Fatalf("non-collab SOP issue must not get collabSummary, got %+v", vSop.CollabSummary)
	}
	_ = fetchIssueFromList(h.cookieB, leg1.ID)
	_ = fetchIssueFromList(h.cookieB, leg2.ID)

	// Stage 2: A takes over -> V1 delivered -> C sees waiting_review (70%, 6 rows inline).
	h.call(h.cookieA, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/accept-takeover", map[string]any{"requestId": "at-pr4"}, http.StatusCreated)
	if cmds, err := h.store.ListCollabCommands(wr.TopicID, 20); err == nil {
		for _, cm := range cmds {
			cm.Status = "applied"
			_, _ = h.store.UpdateCollabCommand(cm)
		}
	}
	v1CSV := "id\nDD2019\nDD2008\nDD2031\nDD2042\nDD2026\nDD2067\n"
	v1ID := h.postVerifiedCandidate(wr.TopicID, h.cookieA, "pr4-v1", "result.csv", v1CSV, "aaa1111", 1)

	vListC := fetchIssueFromList(h.cookieC, wr.IssueID)
	if vListC.CollabSummary == nil || vListC.CollabSummary.State != "waiting_review" || !vListC.CollabSummary.ForMe || vListC.CollabSummary.ProgressPct != 70 {
		t.Fatalf("expected C waiting_review 70%% on /api/issues, got %+v", vListC.CollabSummary)
	}
	if vListC.CollabSummary.Artifact == nil || vListC.CollabSummary.Artifact.Table == nil || vListC.CollabSummary.Artifact.Table.TotalRows != 6 {
		t.Fatalf("expected 6-row inline CSV on issue summary, got %+v", vListC.CollabSummary.Artifact)
	}

	// Stage 3: C returns V1 -> V2 delivered -> C approves V2 -> B sees waiting_signoff (85%, valid review).
	h.call(h.cookieC, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/follow-up", map[string]any{
		"requestId": "fu-pr4-v1", "candidateId": v1ID, "feedback": "剔除 DD2031",
	}, http.StatusCreated)
	if cmds, err := h.store.ListCollabCommands(wr.TopicID, 20); err == nil {
		for _, cm := range cmds {
			if cm.Kind == "continue" {
				cm.Status = "applied"
				_, _ = h.store.UpdateCollabCommand(cm)
			}
		}
	}
	if top, ok, _ := h.store.GetCollabTopic(wr.TopicID); ok {
		top.ActiveRound = 2
		_ = h.store.SaveCollabTopicMetadata(top)
	}
	v2CSV := "id\nDD2019\nDD2008\nDD2042\nDD2026\nDD2067\n"
	v2ID := h.postVerifiedCandidate(wr.TopicID, h.cookieA, "pr4-v2", "result.csv", v2CSV, "bbb2222", 2)
	h.call(h.cookieC, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/reviews", map[string]any{
		"requestId": "rev-pr4-v2", "candidateId": v2ID, "decision": "approved", "note": "已核对 5 笔",
	}, http.StatusCreated)

	vDetB := fetchIssueDetail(h.cookieB, wr.IssueID)
	if vDetB.CollabSummary == nil || vDetB.CollabSummary.State != "waiting_signoff" || !vDetB.CollabSummary.ForMe || vDetB.CollabSummary.ProgressPct != 85 {
		t.Fatalf("expected B waiting_signoff 85%% on /api/issues/:id, got %+v", vDetB.CollabSummary)
	}
	if vDetB.CollabSummary.Review == nil || !vDetB.CollabSummary.Review.Valid || vDetB.CollabSummary.Review.ReviewerName != "苏宁" {
		t.Fatalf("expected valid review by 苏宁 in issue detail, got %+v", vDetB.CollabSummary.Review)
	}

	// Stage 4: Create issue group + B signs V2 -> list & detail both show completed (100%, status=done, receipt + groupSessionId).
	h.call(h.cookieB, http.MethodPost, "/api/issues/"+wr.IssueID+"/group-session", nil, http.StatusCreated)
	h.call(h.cookieB, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/accept", map[string]any{
		"requestId": "acc-pr4-v2", "candidateId": v2ID, "stage": "business_accepted",
	}, http.StatusCreated)

	vListDone := fetchIssueFromList(h.cookieB, wr.IssueID)
	vDetDone := fetchIssueDetail(h.cookieB, wr.IssueID)
	for name, v := range map[string]issueDeletionView{"list": vListDone, "detail": vDetDone} {
		if v.Status != "done" {
			t.Fatalf("%s: expected issue status=done, got %s", name, v.Status)
		}
		if v.CollabSummary == nil || v.CollabSummary.State != "completed" || v.CollabSummary.ProgressPct != 100 {
			t.Fatalf("%s: expected completed 100%% collabSummary, got %+v", name, v.CollabSummary)
		}
		if v.CollabSummary.Receipt == nil || v.CollabSummary.Receipt.AcceptedBy != "周悦" || v.CollabSummary.Receipt.VersionLabel != "V2" {
			t.Fatalf("%s: expected signoff receipt by 周悦 V2, got %+v", name, v.CollabSummary.Receipt)
		}
		if v.CollabSummary.GroupSessionID == "" {
			t.Fatalf("%s: expected groupSessionId on collabSummary", name)
		}
	}
}
