package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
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

type adeNotifProvider struct {
	mu       sync.Mutex
	chats    []domain.BotChat
	messages []string
}

func (p *adeNotifProvider) Sessions(context.Context, string, string) ([]domain.BotChat, error) {
	return p.chats, nil
}
func (p *adeNotifProvider) Send(_ context.Context, _, _, _, content string) error {
	p.mu.Lock()
	p.messages = append(p.messages, content)
	p.mu.Unlock()
	return nil
}

type adeThreeUserHarness struct {
	t             *testing.T
	store         *repo.Store
	engine        *engine.Engine
	srv           http.Handler
	notifProvider *adeNotifProvider
	regIdx        int
	proj          domain.Project
	altProj       domain.Project
	repoObj       domain.Repository
	userB         domain.User
	cookieB       *http.Cookie
	userA         domain.User
	cookieA       *http.Cookie
	userC         domain.User
	cookieC       *http.Cookie
	outsider      domain.User
	cookieOut     *http.Cookie
}

func newADEThreeUserHarness(t *testing.T, names [3]string, projName, altProjName string) *adeThreeUserHarness {
	t.Helper()
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	resetFileBackedStoresForTest(tmpHome)
	t.Cleanup(func() { resetFileBackedStoresForTest("") })

	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "ade-three-user-test-session-secret")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())
	t.Setenv("WEBUDDY_TEAM_KB_DIR", t.TempDir())
	t.Setenv("WEBUDDY_TAKEOVER_SNAPSHOT_DIR", t.TempDir())
	t.Setenv("AGENTFLOW_MCP_V2_STORE", filepath.Join(t.TempDir(), "mcp_v2.json"))
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())

	origMCP := defaultMCPv2Store
	defaultMCPv2Store = &sharedContextStore{entries: map[string]sharedContextEntry{}}
	t.Cleanup(func() { defaultMCPv2Store = origMCP })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	eng := engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces")))
	notifSvc := notification.New(store)
	notifSvc.PublicURL = "https://test.webuddy.local"
	notifProvider := &adeNotifProvider{chats: []domain.BotChat{{ID: "chat-ops", Name: "项目协作群", Type: "group"}}}
	notifSvc.Provider = notifProvider

	srv := NewWithNotifications(store, eng, tracker.NewService(), "", "", notifSvc)

	h := &adeThreeUserHarness{
		t:             t,
		store:         store,
		engine:        eng,
		srv:           srv,
		notifProvider: notifProvider,
	}

	h.register("platform_admin", "管理员")
	h.userB, h.cookieB = h.register("ops_b", names[0])
	h.userA, h.cookieA = h.register("tech_a", names[1])
	h.userC, h.cookieC = h.register("fin_c", names[2])
	h.outsider, h.cookieOut = h.register("outsider_d", "外人丁")

	teamTenantID := "tenant-ade-team"
	defaultTenantStore.ensureLoaded()
	defaultTenantStore.mu.Lock()
	nowRFC := time.Now().UTC().Format(time.RFC3339)
	defaultTenantStore.state.Tenants[teamTenantID] = Tenant{
		ID:      teamTenantID,
		Name:    "ADE 协作团队",
		Slug:    "ade-team",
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
	return h
}

func (h *adeThreeUserHarness) register(login, name string) (domain.User, *http.Cookie) {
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

func (h *adeThreeUserHarness) call(ck *http.Cookie, method, path string, body any, wantCode int) (*httptest.ResponseRecorder, []byte) {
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

func (h *adeThreeUserHarness) issueChallenge(ck *http.Cookie, wiID, candID, action string) map[string]any {
	h.t.Helper()
	_, raw := h.call(ck, http.MethodPost, "/api/v1/work-items/"+wiID+"/candidates/"+candID+"/confirm-challenge", map[string]any{
		"action": action,
	}, http.StatusCreated)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
}

func TestWorkItemWriterNotReviewerAndABAProtection(t *testing.T) {
	h := newADEThreeUserHarness(t, [3]string{"周悦", "林溪", "苏宁"}, "零售运营", "渠道分析")

	// 1. Setting ReviewerUserID == AssigneeUserID must be rejected 422 self_review_forbidden.
	_, rawSelf := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items", map[string]any{
		"projectId":      h.proj.ID,
		"title":          "禁止自审工作项",
		"assigneeUserId": h.userA.ID,
		"reviewerUserId": h.userA.ID,
	}, http.StatusUnprocessableEntity)
	if !strings.Contains(string(rawSelf), "self_review_forbidden") {
		t.Fatalf("expected self_review_forbidden, got %s", string(rawSelf))
	}

	// 2. Create WorkItem with Assignee=A, Reviewer=C, Signer=B, RequireHumanReview=true.
	_, rawCreate := h.call(h.cookieB, http.MethodPost, "/api/v1/work-items/smart-entry", map[string]any{
		"projectId":      h.proj.ID,
		"prompt":         "修复结算精度问题并补充高风险路径核查",
		"assigneeUserId": h.userA.ID,
		"reviewerUserId": h.userC.ID,
		"signerUserId":   h.userB.ID,
		"policy": map[string]any{
			"requireHumanReview": true,
			"requireHeteroAi":    true,
		},
	}, http.StatusCreated)
	var createdOut struct {
		WorkItem domain.WorkItem `json:"workItem"`
	}
	_ = json.Unmarshal(rawCreate, &createdOut)
	wi := createdOut.WorkItem

	// Create candidate V1 authored by A.
	_, rawCand1 := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates", map[string]any{
		"commitSha":    "1111111111111111111111111111111111111111",
		"treeSha":      "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"writerKind":   "human",
		"writerId":     h.userA.LoginName,
		"writerFamily": "anthropic",
		"changedFiles": []string{"internal/billing/settle.go"},
	}, http.StatusCreated)
	var cand1Out struct {
		Candidate domain.Candidate `json:"candidate"`
		WorkItem  domain.WorkItem  `json:"workItem"`
	}
	_ = json.Unmarshal(rawCand1, &cand1Out)
	c1 := cand1Out.Candidate
	wi = cand1Out.WorkItem

	// 3. AI Automated Review guards: same writer blocked (422), same family when RequireHeteroAI blocked (422), manual pass blocked (422).
	h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+c1.ID+"/reviews/run", map[string]any{
		"reviewerExecutor": h.userA.LoginName,
		"reviewerFamily":   "openai",
		"verdict":          "pass",
	}, http.StatusUnprocessableEntity)
	h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+c1.ID+"/reviews/run", map[string]any{
		"reviewerExecutor": "claude-reviewer",
		"reviewerFamily":   "anthropic",
		"verdict":          "pass",
	}, http.StatusUnprocessableEntity)
	h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+c1.ID+"/reviews/run", map[string]any{
		"reviewerExecutor": "codex-reviewer",
		"reviewerFamily":   "openai",
		"source":           "manual",
		"verdict":          "pass",
	}, http.StatusUnprocessableEntity)
	// Heterogeneous AI reviewer passes cleanly!
	h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+c1.ID+"/reviews/run", map[string]any{
		"reviewerExecutor": "codex-reviewer",
		"reviewerFamily":   "openai",
		"source":           "ai",
		"verdict":          "pass",
		"summary":          "异构模型审查通过",
	}, http.StatusOK)

	// 4. Writer A cannot even mint review challenge when Reviewer=C (403); Signer B cannot mint review challenge (403).
	h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+c1.ID+"/confirm-challenge", map[string]any{
		"action": "review_approve",
	}, http.StatusForbidden)
	h.call(h.cookieB, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+c1.ID+"/confirm-challenge", map[string]any{
		"action": "review_approve",
	}, http.StatusForbidden)

	// 5. Reviewer C mints challenge #1, then context oscillates A -> B -> A before submit -> MUST fail 409 aba_state_changed!
	chal1 := h.issueChallenge(h.cookieC, wi.ID, c1.ID, "review_approve")
	h.call(h.cookieA, http.MethodPatch, "/api/v1/work-items/"+wi.ID, map[string]any{"title": "临时改动标题"}, http.StatusOK)
	h.call(h.cookieA, http.MethodPatch, "/api/v1/work-items/"+wi.ID, map[string]any{"title": wi.Title}, http.StatusOK) // back to original title ("A -> B -> A"), ContextVersion is now 3!

	// Wrong actor trying to consume Reviewer C's challenge fails 403
	h.call(h.cookieC, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+c1.ID+"/reviews", map[string]any{
		"decision":                 "approved",
		"note":                     "试探ABA",
		"challengeNonce":           chal1["nonce"],
		"expectedTreeSha":          c1.TreeSHA,
		"expectedContextVersion":   1,
		"expectedDecisionRevision": 0,
		"expectedRound":            1,
	}, http.StatusConflict) // aba_state_changed

	// 6. Reviewer C mints fresh challenge #2 at ContextVersion=3 and approves.
	chal2 := h.issueChallenge(h.cookieC, wi.ID, c1.ID, "review_approve")
	h.call(h.cookieC, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+c1.ID+"/reviews", map[string]any{
		"decision":                 "approved",
		"note":                     "复核通过 V1",
		"requestId":                "rev-req-1",
		"challengeNonce":           chal2["nonce"],
		"expectedTreeSha":          c1.TreeSHA,
		"expectedContextVersion":   3,
		"expectedDecisionRevision": 0,
		"expectedRound":            1,
	}, http.StatusOK)

	// Replaying chal2 with a different requestId fails 409 challenge_replayed!
	_, rawReplay := h.call(h.cookieC, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+c1.ID+"/reviews", map[string]any{
		"decision":                 "approved",
		"note":                     "重放挑战",
		"requestId":                "rev-req-replay",
		"challengeNonce":           chal2["nonce"],
		"expectedTreeSha":          c1.TreeSHA,
		"expectedContextVersion":   3,
		"expectedDecisionRevision": 0,
		"expectedRound":            1,
	}, http.StatusConflict)
	if !strings.Contains(string(rawReplay), "challenge_replayed") {
		t.Fatalf("expected challenge_replayed, got %s", string(rawReplay))
	}

	// 7. Decision entry bumps DecisionRevision -> invalidates previous FormalReview & blocks signoff!
	h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/entries", map[string]any{
		"kind":         "decision",
		"bodyMarkdown": "新增决议：金额必须使用分整型存储",
	}, http.StatusCreated)
	_, rawSheet := h.call(h.cookieB, http.MethodGet, "/api/v1/work-items/"+wi.ID+"/delivery-sheet", nil, http.StatusOK)
	var sheet domain.WorkItemDeliverySheet
	_ = json.Unmarshal(rawSheet, &sheet)
	if sheet.FormalReview == nil || sheet.FormalReview.Status != "invalidated" || sheet.FormalReview.Valid {
		t.Fatalf("expected FormalReview invalidated after decision entry, got %+v", sheet.FormalReview)
	}
	chalSignBlocked := h.issueChallenge(h.cookieB, wi.ID, c1.ID, "signoff_accept")
	_, rawSignBlocked := h.call(h.cookieB, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+c1.ID+"/signoffs", map[string]any{
		"stage":                    "business_accepted",
		"env":                      "local_sample",
		"note":                     "尝试跳过失效复核",
		"challengeNonce":           chalSignBlocked["nonce"],
		"expectedTreeSha":          c1.TreeSHA,
		"expectedContextVersion":   3,
		"expectedDecisionRevision": 1,
		"expectedRound":            1,
	}, http.StatusConflict)
	if !strings.Contains(string(rawSignBlocked), "review_invalidated") {
		t.Fatalf("expected review_invalidated on signoff, got %s", string(rawSignBlocked))
	}

	// 8. Reviewer C re-approves after DecisionRevision=1 -> Signer B completes signoff cleanly!
	chal3 := h.issueChallenge(h.cookieC, wi.ID, c1.ID, "review_approve")
	h.call(h.cookieC, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+c1.ID+"/reviews", map[string]any{
		"decision":                 "approved",
		"note":                     "决议更新后重新复核通过",
		"requestId":                "rev-req-2",
		"challengeNonce":           chal3["nonce"],
		"expectedTreeSha":          c1.TreeSHA,
		"expectedContextVersion":   3,
		"expectedDecisionRevision": 1,
		"expectedRound":            1,
	}, http.StatusOK)

	chalSignOK := h.issueChallenge(h.cookieB, wi.ID, c1.ID, "signoff_accept")
	_, rawSignOK := h.call(h.cookieB, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+c1.ID+"/signoffs", map[string]any{
		"stage":                    "business_accepted",
		"env":                      "staging",
		"note":                     "核验通过签收",
		"requestId":                "so-req-1",
		"challengeNonce":           chalSignOK["nonce"],
		"expectedTreeSha":          c1.TreeSHA,
		"expectedContextVersion":   3,
		"expectedDecisionRevision": 1,
		"expectedRound":            1,
	}, http.StatusOK)
	var soOut struct {
		WorkItem domain.WorkItem `json:"workItem"`
	}
	_ = json.Unmarshal(rawSignOK, &soOut)
	if soOut.WorkItem.DeliveryStage != domain.DeliveryStageSignedOff || soOut.WorkItem.Status != domain.WorkItemStatusCompleted {
		t.Fatalf("expected signed_off/completed WorkItem, got %+v", soOut.WorkItem)
	}
}

func TestWorkItemUnspecifiedReviewerAndGitTreeValidation(t *testing.T) {
	h := newADEThreeUserHarness(t, [3]string{"周悦", "林溪", "苏宁"}, "零售运营", "渠道分析")

	// Create a real local git repository to test TreeSHA verification.
	repoDir := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-b", "main")
	runGit("config", "user.email", "test@webuddy.local")
	runGit("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repoDir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "main.go")
	runGit("commit", "-m", "init")
	commitSHA := runGit("rev-parse", "HEAD")
	treeSHA := runGit("rev-parse", "HEAD^{tree}")

	if err := h.store.PutRepository(domain.Repository{
		ID:            "repo-git-check",
		ProjectID:     h.proj.ID,
		Name:          "git-check",
		LocalPath:     repoDir,
		DefaultBranch: "main",
	}); err != nil {
		t.Fatal(err)
	}

	// WorkItem with ReviewerUserID == 0 and SignerUserID == 0 in a multi-member project!
	_, rawWI := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items", map[string]any{
		"projectId":      h.proj.ID,
		"repositoryId":   "repo-git-check",
		"title":          "未指定复核人仍禁止作者自审",
		"assigneeUserId": h.userA.ID,
	}, http.StatusCreated)
	var wiOut struct {
		WorkItem domain.WorkItem `json:"workItem"`
	}
	_ = json.Unmarshal(rawWI, &wiOut)
	wi := wiOut.WorkItem

	// Forged TreeSHA against real git repo MUST fail 400 invalid_tree_sha!
	_, rawBadTree := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates", map[string]any{
		"commitSha": commitSHA,
		"treeSha":   "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef",
	}, http.StatusBadRequest)
	if !strings.Contains(string(rawBadTree), "invalid_tree_sha") {
		t.Fatalf("expected invalid_tree_sha, got %s", string(rawBadTree))
	}

	// Valid TreeSHA succeeds.
	_, rawCand := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates", map[string]any{
		"commitSha":  commitSHA,
		"treeSha":    treeSHA,
		"writerKind": "human",
		"writerId":   h.userA.LoginName,
	}, http.StatusCreated)
	var candOut struct {
		Candidate domain.Candidate `json:"candidate"`
	}
	_ = json.Unmarshal(rawCand, &candOut)
	cand := candOut.Candidate

	// Assignee/Creator A cannot self-review even when ReviewerUserID == 0!
	_, rawSelfRev := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+cand.ID+"/confirm-challenge", map[string]any{
		"action": "review_approve",
	}, http.StatusUnprocessableEntity)
	if !strings.Contains(string(rawSelfRev), "self_review_forbidden") {
		t.Fatalf("expected self_review_forbidden when ReviewerUserID==0, got %s", string(rawSelfRev))
	}

	// Assignee/Writer A cannot self-signoff even when SignerUserID == 0!
	_, rawSelfSign := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+cand.ID+"/confirm-challenge", map[string]any{
		"action": "signoff_accept",
	}, http.StatusUnprocessableEntity)
	if !strings.Contains(string(rawSelfSign), "self_signoff_forbidden") {
		t.Fatalf("expected self_signoff_forbidden when SignerUserID==0, got %s", string(rawSelfSign))
	}

	// Another project member C CAN review, and B CAN signoff!
	chalC := h.issueChallenge(h.cookieC, wi.ID, cand.ID, "review_approve")
	h.call(h.cookieC, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+cand.ID+"/reviews", map[string]any{
		"decision":                 "approved",
		"note":                     "独立成员复核通过",
		"challengeNonce":           chalC["nonce"],
		"expectedTreeSha":          cand.TreeSHA,
		"expectedContextVersion":   wi.ContextVersion,
		"expectedDecisionRevision": wi.DecisionRevision,
		"expectedRound":            wi.ActiveRound,
	}, http.StatusOK)

	chalB := h.issueChallenge(h.cookieB, wi.ID, cand.ID, "signoff_accept")
	h.call(h.cookieB, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+cand.ID+"/signoffs", map[string]any{
		"stage":                    "business_accepted",
		"note":                     "业务成员签收",
		"challengeNonce":           chalB["nonce"],
		"expectedTreeSha":          cand.TreeSHA,
		"expectedContextVersion":   wi.ContextVersion,
		"expectedDecisionRevision": wi.DecisionRevision,
		"expectedRound":            wi.ActiveRound,
	}, http.StatusOK)

	// SoloMode project (1 member only): single user can review and signoff.
	soloProj := domain.Project{ID: "proj-solo", Key: "SOLO", Name: "Solo", OwnerID: h.userA.ID}
	_ = h.store.PutProject(soloProj)
	defaultTenantStore.bindProjectTenant("proj-solo", "tenant-ade-team")
	_, rawSoloWI := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items", map[string]any{
		"projectId": soloProj.ID,
		"title":     "Solo project item",
	}, http.StatusCreated)
	var soloWIOut struct {
		WorkItem domain.WorkItem `json:"workItem"`
	}
	_ = json.Unmarshal(rawSoloWI, &soloWIOut)
	_, rawSoloCand := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+soloWIOut.WorkItem.ID+"/candidates", map[string]any{
		"commitSha":  commitSHA,
		"treeSha":    treeSHA,
		"writerKind": "human",
		"writerId":   h.userA.LoginName,
	}, http.StatusCreated)
	var soloCandOut struct {
		Candidate domain.Candidate `json:"candidate"`
	}
	_ = json.Unmarshal(rawSoloCand, &soloCandOut)
	chalSolo := h.issueChallenge(h.cookieA, soloWIOut.WorkItem.ID, soloCandOut.Candidate.ID, "review_approve")
	h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+soloWIOut.WorkItem.ID+"/candidates/"+soloCandOut.Candidate.ID+"/reviews", map[string]any{
		"decision":                 "approved",
		"note":                     "Solo mode review",
		"challengeNonce":           chalSolo["nonce"],
		"expectedTreeSha":          treeSHA,
		"expectedContextVersion":   1,
		"expectedDecisionRevision": 0,
		"expectedRound":            1,
	}, http.StatusOK)
}
