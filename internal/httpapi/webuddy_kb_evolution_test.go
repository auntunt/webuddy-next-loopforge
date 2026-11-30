package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/codereview"
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestWebuddyKnowledgeEvolution4Steps(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "kb-evo-secret")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")

	origTenant := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants_evo.json")}
	t.Cleanup(func() { defaultTenantStore = origTenant })

	origShared := defaultSharedKBStore
	defaultSharedKBStore = &sharedKBStore{path: filepath.Join(t.TempDir(), "shared_kb_evo.json")}
	t.Cleanup(func() { defaultSharedKBStore = origShared })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()
	srv := New(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "")

	regReq := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", strings.NewReader(`{"login":"admin-evo","password":"Password123!","name":"Admin Evo"}`))
	regReq.Header.Set("Content-Type", "application/json")
	regReq.Header.Set("Origin", "http://example.com")
	regRec := httptest.NewRecorder()
	srv.ServeHTTP(regRec, regReq)
	var ck *http.Cookie
	for _, c := range regRec.Result().Cookies() {
		if c.Name == authCookieName {
			ck = c
		}
	}
	if ck == nil {
		t.Fatalf("failed to register admin: %d %s", regRec.Code, regRec.Body.String())
	}

	_ = store.PutProject(domain.Project{ID: "proj-evo", Key: "EVO", Name: "报销系统", OwnerID: 1})

	// --- Step 1: Shared KB history preservation, conflict tagging & experience deduplication ---
	it1, err := defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID:        DefaultTenantID,
		Title:           "发票号唯一性约束",
		Summary:         "发票号必须建数据库唯一索引",
		Content:         "server/db.js 必须对 invoice_no 建立数据库唯一索引",
		SourceType:      "experience",
		SourceProjectID: "proj-evo",
		Author:          "alice",
	})
	if err != nil {
		t.Fatalf("upsert it1: %v", err)
	}
	// Duplicate identical experience -> deduplicated, HitCount == 2, same ID
	it1Dup, err := defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID:        DefaultTenantID,
		Title:           "发票号唯一性约束",
		Summary:         "发票号必须建数据库唯一索引",
		Content:         "server/db.js 必须对 invoice_no 建立数据库唯一索引",
		SourceType:      "experience",
		SourceProjectID: "proj-evo",
		Author:          "alice",
	})
	if err != nil || it1Dup.ID != it1.ID || it1Dup.HitCount != 2 {
		t.Fatalf("expected deduplication with same ID & HitCount=2, got id=%s hit=%d err=%v", it1Dup.ID, it1Dup.HitCount, err)
	}
	// Conflicting update by another author -> preserves old value in History & marks Conflict=true
	it1Conf, err := defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID:        DefaultTenantID,
		Title:           "发票号唯一性约束",
		Summary:         "改为非唯一索引",
		Content:         "server/db.js 仅使用非唯一普通索引，改由应用层检查",
		SourceType:      "experience",
		SourceProjectID: "proj-evo",
		Author:          "bob",
	})
	if err != nil || !it1Conf.Conflict || len(it1Conf.History) != 1 || it1Conf.Version != 2 {
		t.Fatalf("expected version=2, history=1, conflict=true, got ver=%d hist=%d conflict=%v note=%s", it1Conf.Version, len(it1Conf.History), it1Conf.Conflict, it1Conf.ConflictNote)
	}
	// Resolve conflict via API
	resConfReq := httptest.NewRequest(http.MethodPost, "/api/webuddy/kb/shared/"+it1Conf.ID+"/resolve-conflict", nil)
	resConfReq.AddCookie(ck)
	resConfRec := httptest.NewRecorder()
	srv.ServeHTTP(resConfRec, resConfReq)
	if resConfRec.Code != http.StatusOK || !strings.Contains(resConfRec.Body.String(), `"ok":true`) {
		t.Fatalf("resolve-conflict failed: %d %s", resConfRec.Code, resConfRec.Body.String())
	}

	// --- Step 2: Rejection missed bugs auto-distill to experience & inject into teamExperiencePrompt ---
	revReject := domain.CodeReviewRecord{
		ID:         "rev-evo-rej",
		ProjectID:  "proj-evo",
		Title:      "订单退款接口",
		Round:      1,
		BaseCommit: "manual-diff",
		DiffSHA256: "abc123",
		Writer:     "dev-other",
		Reviewer:   "codex",
		Verdict:    "pass",
		Complete:   true,
		TotalParts: 1,
		Source:     "ai",
		CreatedBy:  "dev-other",
		CreatedAt:  time.Now().UTC(),
	}
	revReject.Binding = codereview.ComputeBinding(revReject)
	_ = store.PutCodeReview(revReject)
	rejPayload, _ := json.Marshal(map[string]any{
		"requestId": "req-evo-rej-1",
		"binding":   revReject.Binding,
		"decision":  "request_changes",
		"minutes":   2,
		"missed":    []string{"退款接口未校验负数金额", "泄露测试 sk_live_1234567890abcdef 不应进入经验库"},
		"note":      "请改一下",
		"findings":  []any{},
	})
	rejReq := httptest.NewRequest(http.MethodPost, "/api/codereview/reviews/rev-evo-rej/feedback", bytes.NewReader(rejPayload))
	rejReq.Header.Set("Content-Type", "application/json")
	rejReq.AddCookie(ck)
	rejRec := httptest.NewRecorder()
	srv.ServeHTTP(rejRec, rejReq)
	if rejRec.Code != http.StatusOK {
		t.Fatalf("reject feedback failed: %d %s", rejRec.Code, rejRec.Body.String())
	}
	expPrompt := defaultSharedKBStore.teamExperiencePrompt(DefaultTenantID, "proj-evo", 6)
	if !strings.Contains(expPrompt, "退款接口未校验负数金额") {
		t.Fatalf("expected auto-distilled experience in teamExperiencePrompt, got: %s", expPrompt)
	}
	if strings.Contains(expPrompt, "sk_live_") || strings.Contains(expPrompt, "请改一下") {
		t.Fatalf("expected secret & generic note to be filtered from experience, got: %s", expPrompt)
	}

	// --- Step 3: Requirement Document layer & Requirement vs Code conflict detection ---
	_, _ = defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID:        DefaultTenantID,
		Title:           "报销表结构",
		Summary:         "idx_files_invno 为普通非唯一索引",
		Content:         "server/db.js:28 idx_files_invno 仅创建普通非唯一索引，采用应用层检查",
		SourceType:      "kb_page",
		SourceProjectID: "proj-evo",
		SourceRelPath:   ".tmh/knowledge/entities/claims.md",
	})
	reqDocPayload, _ := json.Marshal(map[string]any{
		"projectId": "proj-evo",
		"title":     "报销系统 V2 需求规格",
		"content":   "1. 发票号必须建数据库唯一索引防并发重复。\n2. 提供退款接口 /api/orders/refund 并校验管理员权限。",
	})
	reqDocReq := httptest.NewRequest(http.MethodPost, "/api/webuddy/kb/requirements", bytes.NewReader(reqDocPayload))
	reqDocReq.Header.Set("Content-Type", "application/json")
	reqDocReq.AddCookie(ck)
	reqDocRec := httptest.NewRecorder()
	srv.ServeHTTP(reqDocRec, reqDocReq)
	if reqDocRec.Code != http.StatusOK {
		t.Fatalf("upsert requirement doc failed: %d %s", reqDocRec.Code, reqDocRec.Body.String())
	}
	reqDocBody := reqDocRec.Body.String()
	if !strings.Contains(reqDocBody, "非唯一") || !strings.Contains(reqDocBody, "/api/orders/refund") {
		t.Fatalf("expected requirement vs code conflicts detected, got: %s", reqDocBody)
	}
	// Unconfirmed requirement doc MUST NOT be injected into review prompt yet
	if p := defaultSharedKBStore.requirementDocPrompt(DefaultTenantID, "proj-evo"); p != "" {
		t.Fatalf("expected unconfirmed requirement doc NOT injected, got: %s", p)
	}
	var reqDocResp struct {
		Item SharedKnowledgeItem `json:"item"`
	}
	_ = json.Unmarshal(reqDocRec.Body.Bytes(), &reqDocResp)
	confReq := httptest.NewRequest(http.MethodPost, "/api/webuddy/kb/shared/"+reqDocResp.Item.ID+"/confirm", nil)
	confReq.AddCookie(ck)
	confRec := httptest.NewRecorder()
	srv.ServeHTTP(confRec, confReq)
	if confRec.Code != http.StatusOK {
		t.Fatalf("confirm requirement doc failed: %d %s", confRec.Code, confRec.Body.String())
	}
	if p := defaultSharedKBStore.requirementDocPrompt(DefaultTenantID, "proj-evo"); !strings.Contains(p, "报销系统 V2 需求规格") {
		t.Fatalf("expected confirmed requirement doc injected, got: %s", p)
	}

	// --- Step 4: TMH Quantitative Impact Comparison (With TMH vs Without TMH) ---
	rWith := domain.CodeReviewRecord{
		ID: "rev-tmh-yes", ProjectID: "proj-evo", Title: "With TMH", Round: 1,
		TMHContextUsed: true, Verdict: "pass", Complete: true, Blocking: []string{"b1"},
		BaseCommit: "manual-diff", DiffSHA256: "d1", Source: "ai", CreatedAt: time.Now().UTC(),
	}
	rWith.Binding = codereview.ComputeBinding(rWith)
	_ = store.PutCodeReview(rWith)
	_ = store.PutCodeReviewFeedback(domain.CodeReviewFeedback{
		ID: "fb-tmh-yes", ReviewID: rWith.ID, ProjectID: "proj-evo", Actor: "peer1",
		Binding: rWith.Binding, Minutes: 2, Current: true,
		Findings:  []domain.CodeReviewFindingJudgment{{ID: "blocking:0", Verdict: "valid", Reason: "real"}},
		CreatedAt: time.Now().UTC(),
	})

	rWithout := domain.CodeReviewRecord{
		ID: "rev-tmh-no", ProjectID: "proj-evo", Title: "Without TMH", Round: 1,
		TMHContextUsed: false, Verdict: "fail", Complete: true, Blocking: []string{"b1"},
		BaseCommit: "manual-diff", DiffSHA256: "d2", Source: "ai", CreatedAt: time.Now().UTC(),
	}
	rWithout.Binding = codereview.ComputeBinding(rWithout)
	_ = store.PutCodeReview(rWithout)
	_ = store.PutCodeReviewFeedback(domain.CodeReviewFeedback{
		ID: "fb-tmh-no", ReviewID: rWithout.ID, ProjectID: "proj-evo", Actor: "peer1",
		Binding: rWithout.Binding, Minutes: 6, Current: true,
		Findings:  []domain.CodeReviewFindingJudgment{{ID: "blocking:0", Verdict: "false_positive", Reason: "fp"}},
		Missed:    []string{"missed bug"},
		CreatedAt: time.Now().UTC(),
	})

	impReq := httptest.NewRequest(http.MethodGet, "/api/codereview/tmh-impact?projectId=proj-evo", nil)
	impReq.AddCookie(ck)
	impRec := httptest.NewRecorder()
	srv.ServeHTTP(impRec, impReq)
	if impRec.Code != http.StatusOK {
		t.Fatalf("tmh-impact failed: %d %s", impRec.Code, impRec.Body.String())
	}
	impBody := impRec.Body.String()
	if !strings.Contains(impBody, `"reportType":"observational_history"`) || !strings.Contains(impBody, `"sampleSufficient":false`) || !strings.Contains(impBody, `"validRate":100`) {
		t.Fatalf("expected honest observational TMH report with sampleSufficient=false (<10 per cohort), got: %s", impBody)
	}
}
