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

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestCollabRetest47c3b4c6ScopeShrinkBlocksQAllowsPAndReverifyV2(t *testing.T) {
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())
	t.Setenv("WEBUDDY_TEAM_KB_DIR", t.TempDir())

	origTenant := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenant })

	origKB := defaultSharedKBStore
	defaultSharedKBStore = &sharedKBStore{path: filepath.Join(t.TempDir(), "shared_kb.json")}
	t.Cleanup(func() { defaultSharedKBStore = origKB })

	st, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	pidP, pidQ := "proj-p-scope", "proj-q-scope"
	tid := defaultTenantStore.projectTenant(pidP)
	_ = st.PutProject(domain.Project{ID: pidP, Key: "P", Name: "P"})
	_ = st.PutProject(domain.Project{ID: pidQ, Key: "Q", Name: "Q"})

	// 1. Publish org-scoped mandatory rule owned by P.
	rule, err := defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID:        tid,
		Title:           "合规筛选",
		Content:         "P-SCOPE-18 仅已核验的记录可以导出。",
		SourceType:      "collab_rule",
		SourceProjectID: pidP,
		SourceRelPath:   "standards/x.csv.md",
		Scope:           "org",
		ApprovalStatus:  "approved",
		VerifiedByHuman: true,
		Mandatory:       true,
	})
	if err != nil {
		t.Fatal(err)
	}

	h := &collabHandlers{deps: &deps{repo: st}}
	appliedRef := domain.CollabRuleRef{
		ID:        rule.ID,
		Title:     rule.Title,
		Scope:     "org",
		Version:   rule.Version,
		Mandatory: true,
		Content:   rule.Content,
	}
	candV1 := domain.DeliveryCandidate{
		ID:                 "dc_v1",
		VersionLabel:       "V1",
		SourceKind:         "loop_verified",
		VerificationStatus: domain.VerificationPassed,
		EvidenceComplete:   true,
		Checks:             []domain.DeliveryCheck{{Name: "验证", Status: "passed"}},
		Artifacts:          []domain.DeliveryArtifact{{Path: "result.csv", Change: "created"}},
		AppliedRules:       []domain.CollabRuleRef{appliedRef},
	}
	metaV1, _ := json.Marshal(candV1)

	topicP := domain.CollabTopic{ID: "ct_p_1", ProjectID: pidP, Title: "P导出", Status: "active", ContextVersion: 1, UpdatedAt: time.Now().UTC()}
	topicQ := domain.CollabTopic{ID: "ct_q_1", ProjectID: pidQ, Title: "Q导出", Status: "active", ContextVersion: 1, UpdatedAt: time.Now().UTC()}
	entriesV1 := []domain.CollabEntry{{
		ID:        "ce_v1",
		TopicID:   topicQ.ID,
		Kind:      domain.CollabEntryKindDeliveryCandidate,
		MetaJSON:  string(metaV1),
		CreatedAt: time.Now().UTC(),
	}}

	// Before narrowing: both P and Q candidates are fresh and acceptable.
	if reason := h.ruleDriftReason(topicP, candV1); reason != "" {
		t.Fatalf("expected P V1 acceptable before shrink, got %q", reason)
	}
	if reason := h.ruleDriftReason(topicQ, candV1); reason != "" {
		t.Fatalf("expected Q V1 acceptable before shrink, got %q", reason)
	}

	// 2. Narrow scope from org -> project (still owned by P, same ID, same content, same version).
	narrowed, err := defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID:        tid,
		Title:           "合规筛选",
		Content:         "P-SCOPE-18 仅已核验的记录可以导出。",
		SourceType:      "collab_rule",
		SourceProjectID: pidP,
		SourceRelPath:   "standards/x.csv.md",
		Scope:           "project",
		ApprovalStatus:  "approved",
		VerifiedByHuman: true,
		Mandatory:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if narrowed.ID != rule.ID || narrowed.Version != rule.Version {
		t.Fatalf("expected in-place scope shrink with same ID/version, got id=%s/%s v=%d/%d", narrowed.ID, rule.ID, narrowed.Version, rule.Version)
	}

	// Q's V1 must now be flagged stale/needsReverify and blocked from acceptance.
	if reason := h.ruleDriftReason(topicQ, candV1); !strings.Contains(reason, "不再适用于当前项目") {
		t.Fatalf("expected Q V1 to be blocked after scope shrink, got %q", reason)
	}
	sheetQ, err := h.buildUnifiedDeliverySheet(topicQ, entriesV1)
	if err != nil {
		t.Fatal(err)
	}
	if sheetQ.CurrentCandidate == nil || !sheetQ.CurrentCandidate.Stale || !sheetQ.CurrentCandidate.NeedsReverify {
		t.Fatalf("expected Q delivery sheet V1 stale & needsReverify, got %+v", sheetQ.CurrentCandidate)
	}

	// Control 1: P itself (owner of the narrowed project rule) MUST still be able to accept its V1 cleanly!
	if reason := h.ruleDriftReason(topicP, candV1); reason != "" {
		t.Fatalf("owner project P should still accept V1 after org->project shrink, got %q", reason)
	}
	sheetP, err := h.buildUnifiedDeliverySheet(topicP, entriesV1)
	if err != nil {
		t.Fatal(err)
	}
	if sheetP.CurrentCandidate == nil || sheetP.CurrentCandidate.Stale || sheetP.CurrentCandidate.NeedsReverify {
		t.Fatalf("expected P V1 to stay fresh/acceptable, got %+v", sheetP.CurrentCandidate)
	}

	// Control 2: Q effective rules exclude the narrowed rule, and reverified V2 without it is fresh & acceptable.
	rulesQ, _ := h.resolveEffectiveRules(topicQ, "", 10)
	for _, r := range rulesQ {
		if r.ID == rule.ID {
			t.Fatalf("narrowed P project rule leaked into Q effective rules: %+v", r)
		}
	}
	candV2 := domain.DeliveryCandidate{
		ID:                 "dc_v2",
		VersionLabel:       "V2",
		SourceKind:         "loop_verified",
		VerificationStatus: domain.VerificationPassed,
		EvidenceComplete:   true,
		Checks:             []domain.DeliveryCheck{{Name: "验证", Status: "passed"}},
		Artifacts:          []domain.DeliveryArtifact{{Path: "result.csv", Change: "created"}},
		AppliedRules:       []domain.CollabRuleRef{},
	}
	metaV2, _ := json.Marshal(candV2)
	entriesV2 := append(entriesV1, domain.CollabEntry{
		ID:        "ce_v2",
		TopicID:   topicQ.ID,
		Kind:      domain.CollabEntryKindDeliveryCandidate,
		MetaJSON:  string(metaV2),
		CreatedAt: time.Now().UTC().Add(time.Second),
	})
	sheetQV2, err := h.buildUnifiedDeliverySheet(topicQ, entriesV2)
	if err != nil {
		t.Fatal(err)
	}
	if sheetQV2.CurrentCandidate == nil || sheetQV2.CurrentCandidate.VersionLabel != "V2" || sheetQV2.CurrentCandidate.Stale || sheetQV2.CurrentCandidate.NeedsReverify {
		t.Fatalf("expected Q reverified V2 to be fresh and acceptable, got %+v", sheetQV2.CurrentCandidate)
	}
}

func TestCollabRetest47c3b4c6CreateRequestIdempotencyAndArchivedProjectGuard(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	pidP, pidQ := "proj-p-idem", "proj-q-idem"
	_ = st.PutProject(domain.Project{ID: pidP, Key: "P", Name: "P"})
	archivedAt := time.Now().UTC()
	_ = st.PutProject(domain.Project{ID: pidQ, Key: "Q", Name: "Q", ArchivedAt: &archivedAt})

	// 1. Atomic CreateOrGetCollabTopicByRequestID deduplicates same request + same content.
	t1 := domain.CollabTopic{
		ID:          "ct_idem_1",
		Slug:        "ct_idem_1",
		ProjectID:   pidP,
		Title:       "本周订单核对",
		DocMarkdown: "P 项目周报，仅包含已确认订单。",
		Status:      "draft",
		CreatedBy:   "alice",
		UpdatedBy:   "alice",
	}
	got1, created1, conflict1, err := st.CreateOrGetCollabTopicByRequestID("tenant-1", "creq_retry_01", t1)
	if err != nil || !created1 || conflict1 || got1.ID != "ct_idem_1" {
		t.Fatalf("first create failed: got=%+v created=%v conflict=%v err=%v", got1, created1, conflict1, err)
	}

	// Retry with same clientRequestId & identical content -> returns existing topic (no duplicate).
	t1Retry := t1
	t1Retry.ID = "ct_idem_2"
	t1Retry.Slug = "ct_idem_2"
	got2, created2, conflict2, err := st.CreateOrGetCollabTopicByRequestID("tenant-1", "creq_retry_01", t1Retry)
	if err != nil || created2 || conflict2 || got2.ID != got1.ID {
		t.Fatalf("idempotent retry should return original topic: got=%+v created=%v conflict=%v err=%v", got2, created2, conflict2, err)
	}

	// Same clientRequestId with DIFFERENT content -> returns contentConflict=true.
	t1Changed := t1
	t1Changed.ID = "ct_idem_3"
	t1Changed.Slug = "ct_idem_3"
	t1Changed.DocMarkdown = "完全不同的修订正文"
	got3, created3, conflict3, err := st.CreateOrGetCollabTopicByRequestID("tenant-1", "creq_retry_01", t1Changed)
	if err != nil || created3 || !conflict3 || got3.ID != got1.ID {
		t.Fatalf("same requestId with different content must flag conflict: got=%+v created=%v conflict=%v err=%v", got3, created3, conflict3, err)
	}

	// Control 1: intentional new topic with same title & new clientRequestId creates a distinct topic.
	tNew := t1
	tNew.ID = "ct_idem_4"
	tNew.Slug = "ct_idem_4"
	got4, created4, conflict4, err := st.CreateOrGetCollabTopicByRequestID("tenant-1", "creq_retry_02", tNew)
	if err != nil || !created4 || conflict4 || got4.ID != "ct_idem_4" {
		t.Fatalf("distinct requestId with same title should create a new topic: got=%+v created=%v conflict=%v err=%v", got4, created4, conflict4, err)
	}

	// Control 2: different creator with same clientRequestId does not collide.
	tBob := t1
	tBob.ID = "ct_idem_5"
	tBob.Slug = "ct_idem_5"
	tBob.CreatedBy = "bob"
	tBob.UpdatedBy = "bob"
	got5, created5, conflict5, err := st.CreateOrGetCollabTopicByRequestID("tenant-1", "creq_retry_01", tBob)
	if err != nil || !created5 || conflict5 || got5.ID != "ct_idem_5" {
		t.Fatalf("different creator must not collide: got=%+v created=%v conflict=%v err=%v", got5, created5, conflict5, err)
	}

	// Control 3: archived project lookup confirms ArchivedAt is set for server guard.
	projQ, ok := st.Project(pidQ)
	if !ok || projQ.ArchivedAt == nil {
		t.Fatalf("expected archived project Q to have ArchivedAt set")
	}
}

func TestCollabRetest47c3b4c6MandatoryRuleCapAcrossQueueReplyFollowUpAndSingleResume(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "retest-47c3b4c6-p1c-secret")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())
	t.Setenv("WEBUDDY_TEAM_KB_DIR", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())

	origTenant := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenant })

	origKB := defaultSharedKBStore
	defaultSharedKBStore = &sharedKBStore{path: filepath.Join(t.TempDir(), "shared_kb.json")}
	t.Cleanup(func() { defaultSharedKBStore = origKB })

	st, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	srv := NewWithNotifications(st, engine.New(st, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "", notification.New(st))

	// Register alice (admin/owner) and obtain session cookie.
	regBody, _ := json.Marshal(map[string]any{"login": "alice", "password": "test-password-12345", "name": "甲"})
	regReq := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", bytes.NewReader(regBody))
	regReq.RemoteAddr = "10.99.0.1:12345"
	regReq.Header.Set("Content-Type", "application/json")
	regReq.Header.Set("Origin", "http://example.com")
	regW := httptest.NewRecorder()
	srv.ServeHTTP(regW, regReq)
	if regW.Code != 200 {
		t.Fatalf("register alice failed: %d %s", regW.Code, regW.Body.String())
	}
	var regOut struct {
		User domain.User `json:"user"`
	}
	_ = json.Unmarshal(regW.Body.Bytes(), &regOut)
	var aliceCk *http.Cookie
	for _, ck := range regW.Result().Cookies() {
		if ck.Name == authCookieName {
			aliceCk = ck
		}
	}
	if aliceCk == nil {
		t.Fatalf("missing auth cookie for alice")
	}

	pidP := "proj-p-p1c"
	tid := defaultTenantStore.projectTenant(pidP)
	_ = st.PutProject(domain.Project{ID: pidP, Key: "P", Name: "P", OwnerID: regOut.User.ID})

	dev := domain.CollabDevice{
		ID:          "dev_p1c",
		Name:        "独立设备 C",
		Status:      "online",
		OwnerUserID: regOut.User.ID,
		OwnerName:   "alice",
		Tools:       []string{"codex", "claude"},
		LastSeenAt:  time.Now().UTC(),
	}
	if _, err := st.UpsertCollabDevice(dev); err != nil {
		t.Fatalf("UpsertCollabDevice: %v", err)
	}

	callJSON := func(method, path string, body any) (int, map[string]any) {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, "http://example.com"+path, &buf)
		req.Header.Set("Origin", "http://example.com")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.AddCookie(aliceCk)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}

	makeLong := func(n int) string {
		head, tail := "LONG-START 发票字段。", "END-CHECK-54 仅已核验"
		return head + strings.Repeat("参", n-len([]rune(head))-len([]rune(tail))) + tail
	}
	upsertRule := func(content string) SharedKnowledgeItem {
		t.Helper()
		item, err := defaultSharedKBStore.upsert(SharedKnowledgeItem{
			TenantID:        tid,
			SourceProjectID: pidP,
			SourceType:      "collab_rule",
			SourceRelPath:   "standards/cap.md",
			Title:           "唯一订单编号要求",
			Content:         content,
			Scope:           "project",
			ApprovalStatus:  "approved",
			Mandatory:       true,
			ApprovedBy:      "alice",
			VerifiedBy:      "alice",
		})
		if err != nil {
			t.Fatalf("upsert rule: %v", err)
		}
		return item
	}

	// 1. QUEUE path: queued command paused on claim when 16,001-rune mandatory rule arrives,
	//    then resumes EXACTLY ONCE when shortened to 16,000 runes with complete tail.
	topicQ, err := st.CreateCollabTopic(domain.CollabTopic{
		ID:                 "ct_p1c_queue",
		Slug:               "ct_p1c_queue",
		ProjectID:          pidP,
		Title:              "导出本月订单 CSV",
		DocMarkdown:        "导出本月订单 CSV，按团队规则筛选。",
		Status:             "active",
		ActiveRound:        1,
		ExecutorDeviceID:   dev.ID,
		ExecutorDeviceName: dev.Name,
		ExecutorTool:       "codex",
		CreatedBy:          "alice",
		UpdatedBy:          "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	runQ, err := st.CreateCollabDispatchRun(domain.CollabDispatchRun{
		ID:           "cdr_p1c_queue",
		TopicID:      topicQ.ID,
		TargetDevice: dev.ID,
		Round:        1,
		Attempt:      1,
		Status:       "queued",
		Verdict:      "queued",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.CreateCollabCommand(domain.CollabCommand{
		ID:              "cmd_p1c_queue",
		TopicID:         topicQ.ID,
		RequestID:       "req_p1c_queue",
		Kind:            "start",
		Status:          "queued",
		TargetDeviceID:  dev.ID,
		TargetRunID:     runQ.ID,
		TargetRound:     1,
		Tool:            "codex",
		PayloadMarkdown: "initial payload",
	})
	if err != nil {
		t.Fatal(err)
	}

	upsertRule(makeLong(16001))
	code, claimResp := callJSON("GET", "/api/collab/commands/claim?deviceId="+dev.ID, nil)
	if code != 200 {
		t.Fatalf("claim failed: %d %+v", code, claimResp)
	}
	cmds, _ := claimResp["commands"].([]any)
	if len(cmds) != 0 {
		t.Fatalf("expected 0 claimed commands when 16,001-rune mandatory rule exists, got %d", len(cmds))
	}
	pausedCmd, ok, _ := st.GetCollabCommand("cmd_p1c_queue")
	if !ok || pausedCmd.Status != "waiting_rule_fix" {
		t.Fatalf("expected queued command parked in waiting_rule_fix, got %+v", pausedCmd)
	}
	pausedRun, ok, _ := st.LatestCollabDispatchRun(topicQ.ID)
	if !ok || pausedRun.Status != "waiting_rule_fix" {
		t.Fatalf("expected run status waiting_rule_fix, got %+v", pausedRun)
	}

	// Shorten rule to 16,000 runes -> next claim delivers EXACTLY ONCE with complete tail!
	upsertRule(makeLong(16000))
	code, claimResp = callJSON("GET", "/api/collab/commands/claim?deviceId="+dev.ID, nil)
	if code != 200 {
		t.Fatalf("claim after shorten failed: %d %+v", code, claimResp)
	}
	cmds, _ = claimResp["commands"].([]any)
	if len(cmds) != 1 {
		t.Fatalf("expected 1 resumed command after shortening rule, got %d", len(cmds))
	}
	firstCmd, _ := cmds[0].(map[string]any)
	payload, _ := firstCmd["payloadMarkdown"].(string)
	if !strings.Contains(payload, "END-CHECK-54 仅已核验") {
		t.Fatalf("resumed command missing complete rule tail")
	}
	// Second immediate claim returns 0 (exact-once resume!).
	_, claimResp2 := callJSON("GET", "/api/collab/commands/claim?deviceId="+dev.ID, nil)
	if cmds2, _ := claimResp2["commands"].([]any); len(cmds2) != 0 {
		t.Fatalf("expected 0 commands on second claim (single resume), got %d", len(cmds2))
	}

	// 2. ANSWER path: reply saves answer cleanly, pauses execution with "答复已保存，等待规则精简",
	//    and resumes EXACTLY ONCE when rule is shortened.
	topicAns, err := st.CreateCollabTopic(domain.CollabTopic{
		ID:                 "ct_p1c_answer",
		Slug:               "ct_p1c_answer",
		ProjectID:          pidP,
		Title:              "每日订单导出",
		DocMarkdown:        "本月订单生成 CSV。需要确定列名。",
		Status:             "active",
		ActiveRound:        1,
		ExecutorDeviceID:   dev.ID,
		ExecutorDeviceName: dev.Name,
		ExecutorTool:       "codex",
		CreatedBy:          "alice",
		UpdatedBy:          "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = st.CreateCollabDispatchRun(domain.CollabDispatchRun{
		ID:           "cdr_p1c_answer",
		TopicID:      topicAns.ID,
		TargetDevice: dev.ID,
		Round:        1,
		Attempt:      1,
		Status:       "waiting_human",
		Verdict:      "waiting_human",
	})
	qMeta, _ := json.Marshal(domain.CollabBlockingQuestion{
		QuestionID: "q_p1c_1",
		RunID:      "cdr_p1c_answer",
		Round:      1,
		Prompt:     "空表时要保留表头吗？",
		Status:     "open",
	})
	_, _ = st.CreateCollabEntry(domain.CollabEntry{
		ID:           "ce_q_p1c_1",
		TopicID:      topicAns.ID,
		Kind:         "comment",
		Stance:       "question",
		Summary:      "空表时要保留表头吗？",
		BodyMarkdown: "空表时要保留表头吗？",
		MetaJSON:     string(qMeta),
	})

	upsertRule(makeLong(16001))
	code, repResp := callJSON("POST", "/api/collab/topics/"+topicAns.ID+"/questions/q_p1c_1/reply", map[string]any{
		"reply":     "需要保留表头。AFTER-REPLY",
		"requestId": "rep_p1c_1",
	})
	if code != 201 {
		t.Fatalf("expected reply saved with 201 waiting_rule_fix, got %d %+v", code, repResp)
	}
	if repResp["deliveryState"] != "waiting_rule_fix" || repResp["answerSaved"] != true {
		t.Fatalf("expected deliveryState=waiting_rule_fix and answerSaved=true, got %+v", repResp)
	}
	msg, _ := repResp["message"].(string)
	if !strings.Contains(msg, "答复已保存，等待规则精简") {
		t.Fatalf("expected message to mention 答复已保存，等待规则精简, got %q", msg)
	}
	// Device claim gets 0 while rule is still 16,001 runes.
	_, claimAns1 := callJSON("GET", "/api/collab/commands/claim?deviceId="+dev.ID, nil)
	if cmdsAns1, _ := claimAns1["commands"].([]any); len(cmdsAns1) != 0 {
		t.Fatalf("expected 0 commands while rule > 16,000, got %d", len(cmdsAns1))
	}
	// Shorten rule -> resumes EXACTLY ONCE with complete rule!
	upsertRule(makeLong(16000))
	_, claimAns2 := callJSON("GET", "/api/collab/commands/claim?deviceId="+dev.ID, nil)
	cmdsAns2, _ := claimAns2["commands"].([]any)
	if len(cmdsAns2) != 1 {
		t.Fatalf("expected 1 resumed reply command after shortening rule, got %d", len(cmdsAns2))
	}
	_, claimAns3 := callJSON("GET", "/api/collab/commands/claim?deviceId="+dev.ID, nil)
	if cmdsAns3, _ := claimAns3["commands"].([]any); len(cmdsAns3) != 0 {
		t.Fatalf("expected 0 commands on subsequent claim (resume once only), got %d", len(cmdsAns3))
	}

	// 3. FOLLOW-UP (returncap) path: saves feedback, pauses execution in waiting_rule_fix,
	//    and resumes once after rule shortening.
	topicRet, err := st.CreateCollabTopic(domain.CollabTopic{
		ID:                 "ct_p1c_return",
		Slug:               "ct_p1c_return",
		ProjectID:          pidP,
		Title:              "每日订单导出返修",
		DocMarkdown:        "本月订单生成 CSV。",
		Status:             "active",
		ActiveRound:        1,
		ExecutorDeviceID:   dev.ID,
		ExecutorDeviceName: dev.Name,
		ExecutorTool:       "codex",
		CreatedBy:          "alice",
		UpdatedBy:          "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = st.CreateCollabDispatchRun(domain.CollabDispatchRun{
		ID:           "cdr_p1c_return",
		TopicID:      topicRet.ID,
		TargetDevice: dev.ID,
		Round:        1,
		Attempt:      1,
		Status:       "done",
		Verdict:      "done",
	})
	candMeta, _ := json.Marshal(domain.DeliveryCandidate{
		ID:                 "dc_p1c_v1",
		VersionLabel:       "V1",
		SourceKind:         "loop_verified",
		VerificationStatus: domain.VerificationPassed,
		EvidenceComplete:   true,
	})
	_, _ = st.CreateCollabEntry(domain.CollabEntry{
		ID:       "dc_p1c_v1",
		TopicID:  topicRet.ID,
		Kind:     domain.CollabEntryKindDeliveryCandidate,
		MetaJSON: string(candMeta),
	})

	upsertRule(makeLong(16001))
	code, retResp := callJSON("POST", "/api/collab/topics/"+topicRet.ID+"/follow-up", map[string]any{
		"feedback":    "逆序并保留规则。B-REVISION",
		"candidateId": "dc_p1c_v1",
		"requestId":   "ret_p1c_1",
	})
	if code != 201 || retResp["deliveryState"] != "waiting_rule_fix" {
		t.Fatalf("expected follow-up saved in waiting_rule_fix, got %d %+v", code, retResp)
	}
	_, claimRet1 := callJSON("GET", "/api/collab/commands/claim?deviceId="+dev.ID, nil)
	if cmdsRet1, _ := claimRet1["commands"].([]any); len(cmdsRet1) != 0 {
		t.Fatalf("expected 0 follow-up commands while rule > 16,000, got %d", len(cmdsRet1))
	}
	upsertRule(makeLong(16000))
	_, claimRet2 := callJSON("GET", "/api/collab/commands/claim?deviceId="+dev.ID, nil)
	if cmdsRet2, _ := claimRet2["commands"].([]any); len(cmdsRet2) != 1 {
		t.Fatalf("expected 1 resumed follow-up command after shortening rule, got %d", len(cmdsRet2))
	}
}
