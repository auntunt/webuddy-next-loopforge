package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestCoreBackendViewModelBlindSpotLockAndPickupReceipt(t *testing.T) {
	origMCP := defaultMCPv2Store
	defaultMCPv2Store = &sharedContextStore{entries: map[string]sharedContextEntry{}, tokenPolicies: map[string]tokenScopePolicy{}}
	t.Cleanup(func() { defaultMCPv2Store = origMCP })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	rt := runtime.NewManager(filepath.Join(t.TempDir(), "ws"))
	eng := engine.New(store, rt)
	srv := New(store, eng, tracker.NewService(), "", "")

	if err := store.PutProject(domain.Project{ID: "proj-vm", Key: "VM", Name: "老系统改造"}); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	runGitCmd(t, dir, "init", "-b", "main")
	_ = os.WriteFile(filepath.Join(dir, "order.go"), []byte("package order\nfunc Pay() int { return 1 }\n"), 0o644)
	runGitCmd(t, dir, "add", "-A")
	runGitCmd(t, dir, "commit", "-m", "init")
	baseHead := strings.TrimSpace(runGitCmd(t, dir, "rev-parse", "HEAD"))

	_ = os.WriteFile(filepath.Join(dir, "order.go"), []byte("package order\nimport \"database/sql\"\nfunc Pay(db *sql.DB, id string) {\n\tdb.Exec(fmt.Sprintf(\"UPDATE orders SET status=1 WHERE id=%s\", id))\n}\n"), 0o644)
	runGitCmd(t, dir, "add", "-A")
	runGitCmd(t, dir, "commit", "-m", "feat: dynamic sql update")

	doReq := func(method, path string, body any) *httptest.ResponseRecorder {
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		return w
	}

	// Create review on repo commit with dynamic SQL blind spot + advisory item
	wCreate := doReq(http.MethodPost, "/api/codereview/reviews", map[string]any{
		"projectId": "proj-vm",
		"repoPath":  dir,
		"baseRef":   baseHead,
		"headRef":   "HEAD",
		"title":     "订单支付规则调整",
		"advisory":  []string{"可补充注释"},
	})
	if wCreate.Code != http.StatusOK {
		t.Fatalf("create review failed: %d %s", wCreate.Code, wCreate.Body.String())
	}
	var created domain.CodeReviewRecord
	_ = json.Unmarshal(wCreate.Body.Bytes(), &created)

	// Attach a dynamic_sql blind spot explicitly via diff pattern check or verify GET View-Model
	wGet := doReq(http.MethodGet, "/api/codereview/reviews/"+created.ID, nil)
	if wGet.Code != http.StatusOK {
		t.Fatalf("get review failed: %d %s", wGet.Code, wGet.Body.String())
	}
	var vm struct {
		RiskTier                 string                 `json:"riskTier"`
		Exempt409                bool                   `json:"exempt409"`
		BlindSpots               []domain.BlindSpotItem `json:"blindSpots"`
		UnacknowledgedBlindSpots int                    `json:"unacknowledgedBlindSpots"`
		HasPickupReceipt         bool                   `json:"hasPickupReceipt"`
		DisplayState             string                 `json:"displayState"`
		AllowedActions           []string               `json:"allowedActions"`
		BlockingReasons          []string               `json:"blockingReasons"`
		Review                   struct {
			Binding          string `json:"binding"`
			RiskTier         string `json:"riskTier"`
			HasPickupReceipt bool   `json:"hasPickupReceipt"`
		} `json:"review"`
	}
	_ = json.Unmarshal(wGet.Body.Bytes(), &vm)

	if vm.RiskTier != "RED_LINE" || vm.Review.RiskTier != "RED_LINE" {
		t.Fatalf("expected RED_LINE for order.go dynamic SQL, got %q / %q", vm.RiskTier, vm.Review.RiskTier)
	}
	if vm.HasPickupReceipt || vm.Review.HasPickupReceipt {
		t.Fatalf("hasPickupReceipt must be false before real wb_task_pickup receipt")
	}
	if vm.UnacknowledgedBlindSpots == 0 || len(vm.BlindSpots) == 0 {
		// Force a db.Raw blind spot check if fmt.Sprintf wasn't matched by SQL keyword
		t.Fatalf("expected >=1 blindSpot on SQL fmt.Sprintf, got %+v", vm.BlindSpots)
	}
	if vm.DisplayState != "blindspots_pending" {
		t.Fatalf("expected displayState=blindspots_pending, got %q", vm.DisplayState)
	}

	// Hard 422 lock when pushing to business signoff while unacknowledgedBlindSpots > 0
	wPushLocked := doReq(http.MethodPost, "/api/codereview/reviews/"+created.ID+"/push-business-signoff", map[string]any{})
	if wPushLocked.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 hard lock on push-business-signoff, got %d %s", wPushLocked.Code, wPushLocked.Body.String())
	}

	// Ack without note -> 400
	wAckBad := doReq(http.MethodPost, "/api/codereview/reviews/"+created.ID+"/blindspots/ack", map[string]any{
		"ackAll": true,
		"note":   "",
	})
	if wAckBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when blindspot ack note is empty, got %d", wAckBad.Code)
	}

	// Ack all blind spots -> unlocks push-business-signoff!
	wAck := doReq(http.MethodPost, "/api/codereview/reviews/"+created.ID+"/blindspots/ack", map[string]any{
		"ackAll":   true,
		"action":   "manual_verified",
		"note":     "已人工核查动态 SQL 参数化边界",
		"verifier": "zhangsan",
	})
	if wAck.Code != http.StatusOK {
		t.Fatalf("ack blindspots failed: %d %s", wAck.Code, wAck.Body.String())
	}
	wPushOK := doReq(http.MethodPost, "/api/codereview/reviews/"+created.ID+"/push-business-signoff", map[string]any{"note": "请复核订单流程"})
	if wPushOK.Code != http.StatusOK {
		t.Fatalf("expected 200 push-business-signoff after ack, got %d %s", wPushOK.Code, wPushOK.Body.String())
	}
	if strings.Contains(wPushOK.Body.String(), "dynamic_sql") {
		t.Fatalf("business endorsement must not leak raw technical jargon: %s", wPushOK.Body.String())
	}

	// Revising a pushed verification must not leave a stale full endorsement.
	wSample := doReq(http.MethodPost, "/api/codereview/reviews/"+created.ID+"/blindspots/ack", map[string]any{
		"ackAll": true, "action": "spot_check", "note": "仅抽查订单查询", "verifier": "lisi",
	})
	var revised struct {
		Review domain.CodeReviewRecord `json:"review"`
	}
	if wSample.Code != http.StatusOK || json.Unmarshal(wSample.Body.Bytes(), &revised) != nil {
		t.Fatalf("spot check failed: %d %s", wSample.Code, wSample.Body.String())
	}
	text := revised.Review.BusinessEndorsement
	if !strings.Contains(text, "抽查") || !strings.Contains(text, "lisi") || !strings.Contains(text, "请复核订单流程") ||
		strings.Contains(text, "核查全部") || strings.Contains(text, "确认风险可控") {
		t.Fatalf("unexpected revised endorsement: %s", text)
	}

	// Advisory feedback without reason + reject saves rework:<id> context, STILL hasPickupReceipt == false!
	wReject := doReq(http.MethodPost, "/api/codereview/reviews/"+created.ID+"/feedback", map[string]any{
		"requestId": "req-vm-reject",
		"binding":   vm.Review.Binding,
		"decision":  "request_changes",
		"minutes":   2,
		"findings": []map[string]any{
			{"id": "advisory:0", "verdict": "false_positive", "reason": ""},
		},
		"note": "请改用参数绑定",
	})
	if wReject.Code != http.StatusOK {
		t.Fatalf("reject with empty advisory reason failed: %d %s", wReject.Code, wReject.Body.String())
	}
	wAfterReject := doReq(http.MethodGet, "/api/codereview/reviews/"+created.ID, nil)
	_ = json.Unmarshal(wAfterReject.Body.Bytes(), &vm)
	if vm.HasPickupReceipt {
		t.Fatalf("saving rework context on reject must NOT set hasPickupReceipt=true")
	}

	// Real IDE pickup receipt upgrades hasPickupReceipt -> true
	wPickup := doReq(http.MethodPost, "/api/codereview/reviews/"+created.ID+"/pickup-receipt", map[string]any{
		"client":   "cursor-ide",
		"ticketId": "WB-101",
	})
	if wPickup.Code != http.StatusOK {
		t.Fatalf("pickup receipt failed: %d %s", wPickup.Code, wPickup.Body.String())
	}
	wAfterPickup := doReq(http.MethodGet, "/api/codereview/reviews/"+created.ID, nil)
	_ = json.Unmarshal(wAfterPickup.Body.Bytes(), &vm)
	if !vm.HasPickupReceipt {
		t.Fatalf("expected hasPickupReceipt=true after real pickup receipt")
	}

	// Comment-only commit on repo sets exempt409=true without marking review stale!
	_ = os.WriteFile(filepath.Join(dir, "label.js"), []byte("const title = 'Hello';\n"), 0o644)
	runGitCmd(t, dir, "add", "-A")
	runGitCmd(t, dir, "commit", "-m", "feat: add label")
	labelBase := strings.TrimSpace(runGitCmd(t, dir, "rev-parse", "HEAD~1"))
	wLabel := doReq(http.MethodPost, "/api/codereview/reviews", map[string]any{
		"projectId": "proj-vm",
		"repoPath":  dir,
		"baseRef":   labelBase,
		"headRef":   "HEAD",
		"title":     "文案微调",
	})
	if wLabel.Code != http.StatusOK {
		t.Fatalf("create label review failed: %d %s", wLabel.Code, wLabel.Body.String())
	}
	var labelRec domain.CodeReviewRecord
	_ = json.Unmarshal(wLabel.Body.Bytes(), &labelRec)

	_ = os.WriteFile(filepath.Join(dir, "label.js"), []byte("// Pure comment clarifying label\nconst title = 'Hello';\n"), 0o644)
	runGitCmd(t, dir, "add", "-A")
	runGitCmd(t, dir, "commit", "-m", "docs: clarify label comment")

	wAfterComment := doReq(http.MethodGet, "/api/codereview/reviews/"+labelRec.ID, nil)
	var afterComment struct {
		RiskTier        string `json:"riskTier"`
		Stale           bool   `json:"stale"`
		Exempt409       bool   `json:"exempt409"`
		Exempt409Reason string `json:"exempt409Reason"`
	}
	_ = json.Unmarshal(wAfterComment.Body.Bytes(), &afterComment)
	if afterComment.RiskTier != "FAST_TRACK" || afterComment.Stale || !afterComment.Exempt409 || afterComment.Exempt409Reason != "COMMENT_OR_FORMAT_ONLY" {
		t.Fatalf("expected FAST_TRACK + exempt409=true COMMENT_OR_FORMAT_ONLY on comment commit, got %+v", afterComment)
	}
}

func TestProjectKnowledgeAggregationAndPinBaseline(t *testing.T) {
	origShared := defaultSharedKBStore
	defaultSharedKBStore = &sharedKBStore{path: filepath.Join(t.TempDir(), "shared_kb_proj.json")}
	t.Cleanup(func() { defaultSharedKBStore = origShared })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	srv := New(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "")

	_ = store.PutProject(domain.Project{ID: "proj-kb", Key: "PKB", Name: "结算中心"})
	_ = store.PutRule(domain.RuleDefinition{
		ID:        "rule-proj-1",
		Name:      "结算金额必须非负",
		ProjectID: "proj-kb",
		Content:   "amount >= 0",
	})
	_ = store.PutSkill(domain.SkillDefinition{
		ID:        "skill-proj-1",
		Name:      "结算对账核验",
		ProjectID: "proj-kb",
	})
	_, _ = defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID:        DefaultTenantID,
		Title:           "结算经验：避免跨月重复入账",
		Summary:         "必须按账期加锁",
		Content:         "settle.go 需按 period_id 加分布式锁",
		SourceType:      "sop_lesson",
		SourceProjectID: "proj-kb",
	})

	// One-click pin as permanent redline
	pinBody, _ := json.Marshal(map[string]any{
		"projectId":    "proj-kb",
		"title":        "禁止对未支付订单发起负金额退款",
		"summary":      "临界真单核验底线",
		"caseId":       "case-refund-1",
		"evidenceRefs": []string{"refund.go:42"},
	})
	pinReq := httptest.NewRequest(http.MethodPost, "/api/webuddy/kb/shared/pin-baseline", bytes.NewReader(pinBody))
	pinReq.Header.Set("Content-Type", "application/json")
	pinRec := httptest.NewRecorder()
	srv.ServeHTTP(pinRec, pinReq)
	if pinRec.Code != http.StatusOK {
		t.Fatalf("pin-baseline failed: %d %s", pinRec.Code, pinRec.Body.String())
	}

	// Query aggregated project knowledge
	getReq := httptest.NewRequest(http.MethodGet, "/api/webuddy/kb/project-knowledge?projectId=proj-kb", nil)
	getRec := httptest.NewRecorder()
	srv.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("project-knowledge failed: %d %s", getRec.Code, getRec.Body.String())
	}
	var res struct {
		OK          bool                    `json:"ok"`
		ProjectID   string                  `json:"projectId"`
		Experiences []SharedKnowledgeItem   `json:"experiences"`
		Rules       []domain.RuleDefinition `json:"rules"`
		Skills      []domain.SkillDefinition `json:"skills"`
	}
	_ = json.Unmarshal(getRec.Body.Bytes(), &res)
	if !res.OK || len(res.Experiences) < 2 || len(res.Rules) < 2 || len(res.Skills) != 1 {
		t.Fatalf("expected >=2 experiences, >=2 rules (incl pinned redline), 1 skill, got exp=%d rules=%d skills=%d",
			len(res.Experiences), len(res.Rules), len(res.Skills))
	}
}

func TestIssueLaunchNowContractAndTicketBudgetROIEject(t *testing.T) {
	origMCP := defaultMCPv2Store
	defaultMCPv2Store = &sharedContextStore{entries: map[string]sharedContextEntry{}, tokenPolicies: map[string]tokenScopePolicy{}}
	t.Cleanup(func() { defaultMCPv2Store = origMCP })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	rt := runtime.NewManager(filepath.Join(t.TempDir(), "ws"))
	eng := engine.New(store, rt)
	srv := New(store, eng, tracker.NewService(), "", "")

	_ = store.PutUser(domain.User{ID: 1, LoginName: "dev", ChineseName: "开发者", PlatformRole: "admin"})
	_ = store.PutSandbox(domain.SandboxProfile{ID: "sb-1", Name: "默认沙箱", Shared: true, Driver: "local"})
	_ = store.PutWorkflow(domain.WorkflowDefinition{
		ID:               "wf-launch-test",
		Name:             "标准交付流",
		ProjectID:        "proj-launch",
		Shared:           true,
		SandboxProfileID: "sb-1",
		Nodes:            []domain.WorkflowNode{{ID: "gate", Name: "人工确认", Type: "approval"}},
	})
	_ = store.PutProject(domain.Project{
		ID:         "proj-launch",
		Key:        "LNC",
		Name:       "启动测试项目",
		WorkflowID: "wf-launch-test",
		OwnerID:    1,
	})

	postJSON := func(method, path string, body any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		return w
	}

	// 1. launchNow: false -> stays backlog, launched=false
	wDraft := postJSON(http.MethodPost, "/api/issues", map[string]any{
		"projectId":  "proj-launch",
		"title":      "仅存草稿需求",
		"workflowId": "wf-launch-test",
		"launchNow":  false,
	})
	if wDraft.Code != http.StatusOK {
		t.Fatalf("draft issue create failed: %d %s", wDraft.Code, wDraft.Body.String())
	}
	var draftResp struct {
		ID       string `json:"id"`
		Status   string `json:"status"`
		Launched bool   `json:"launched"`
		RunID    string `json:"runId"`
	}
	_ = json.Unmarshal(wDraft.Body.Bytes(), &draftResp)
	if draftResp.Status != "backlog" || draftResp.Launched || draftResp.RunID != "" {
		t.Fatalf("launchNow=false must remain backlog without run, got %+v", draftResp)
	}

	// 2. launchNow: true -> creates issue AND immediately starts run!
	wLaunch := postJSON(http.MethodPost, "/api/issues", map[string]any{
		"projectId":  "proj-launch",
		"title":      "立即启动需求",
		"workflowId": "wf-launch-test",
		"launchNow":  true,
	})
	if wLaunch.Code != http.StatusOK {
		t.Fatalf("launchNow=true issue create failed: %d %s", wLaunch.Code, wLaunch.Body.String())
	}
	var launchResp struct {
		ID       string `json:"id"`
		Status   string `json:"status"`
		Launched bool   `json:"launched"`
		RunID    string `json:"runId"`
	}
	_ = json.Unmarshal(wLaunch.Body.Bytes(), &launchResp)
	if !launchResp.Launched || launchResp.RunID == "" || launchResp.Status != "in_progress" {
		t.Fatalf("launchNow=true must start run immediately and move to in_progress, got %+v", launchResp)
	}

	// 3. Create Space linked to the launched issue, test budget circuit breaker, ROI ledger, and Eject
	wSpace := postJSON(http.MethodPost, "/api/spaces", map[string]any{
		"projectId": "proj-launch",
		"title":     "需求空间",
		"issueId":   launchResp.ID,
	})
	if wSpace.Code != http.StatusCreated {
		t.Fatalf("create space failed: %d %s", wSpace.Code, wSpace.Body.String())
	}
	var spaceObj struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(wSpace.Body.Bytes(), &spaceObj)

	// Record token usage on the run to exceed a custom budget limit and trigger circuit breaker
	if r, ok := store.RunState(launchResp.RunID); ok {
		r.Usage = domain.TokenUsage{TotalTokens: 55000, CostUSD: 0.55}
		r.UpdatedAt = time.Now().UTC()
		_ = store.PutRun(r)
	}
	wSetBudget := postJSON(http.MethodPut, "/api/spaces/"+spaceObj.ID+"/budget", map[string]any{
		"tokenLimit": 50000,
	})
	if wSetBudget.Code != http.StatusOK {
		t.Fatalf("set budget failed: %d %s", wSetBudget.Code, wSetBudget.Body.String())
	}
	var budgetRes ticketBudgetProjection
	_ = json.Unmarshal(wSetBudget.Body.Bytes(), &budgetRes)
	if !budgetRes.CircuitBroken || budgetRes.Status != "tripped" || budgetRes.TokensUsed < 55000 {
		t.Fatalf("expected tripped circuit breaker at >=50000 tokens, got %+v", budgetRes)
	}

	// Verify insights ticket budget & ROI ledger endpoints
	wInsBudget := httptest.NewRecorder()
	srv.ServeHTTP(wInsBudget, httptest.NewRequest(http.MethodGet, "/api/insights/v1/tickets/"+launchResp.ID+"/budget", nil))
	if wInsBudget.Code != http.StatusOK {
		t.Fatalf("insights ticket budget failed: %d %s", wInsBudget.Code, wInsBudget.Body.String())
	}
	wROI := httptest.NewRecorder()
	srv.ServeHTTP(wROI, httptest.NewRequest(http.MethodGet, "/api/insights/v1/tickets/"+launchResp.ID+"/roi", nil))
	if wROI.Code != http.StatusOK {
		t.Fatalf("insights ticket ROI failed: %d %s", wROI.Code, wROI.Body.String())
	}
	var roiRes ticketROILedger
	_ = json.Unmarshal(wROI.Body.Bytes(), &roiRes)
	if !roiRes.OK || roiRes.TokensUsed < 55000 || roiRes.ROIMultiple <= 0 {
		t.Fatalf("unexpected ROI ledger: %+v", roiRes)
	}

	// Verify Eject to Local Cursor exports MCP command, contextKey, and writes MCP v2 context
	wEject := postJSON(http.MethodPost, "/api/spaces/"+spaceObj.ID+"/eject", map[string]any{})
	if wEject.Code != http.StatusOK {
		t.Fatalf("eject failed: %d %s", wEject.Code, wEject.Body.String())
	}
	var ejectRes map[string]any
	_ = json.Unmarshal(wEject.Body.Bytes(), &ejectRes)
	if okVal, _ := ejectRes["ejected"].(bool); !okVal || !strings.Contains(ejectRes["mcpCommand"].(string), "wb_task_pickup") {
		t.Fatalf("unexpected eject response: %+v", ejectRes)
	}
	if _, ok := defaultMCPv2Store.getContext("proj-launch", "eject:"+launchResp.ID, ""); !ok {
		t.Fatalf("expected eject context persisted in MCP v2 store")
	}
}
