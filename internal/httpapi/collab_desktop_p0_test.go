package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func TestDesktopP03EnvBlockedRoutesToExecutorNotInitiatorOrReviewer(t *testing.T) {
	// userB = 伊默 (initiator & signer), userA = 林溪 (executor), userC = 苏宁 (formal reviewer)
	h := newThreeUserHarness(t, [3]string{"伊默", "林溪", "苏宁"}, "WExam", "OtherProj")

	// Register Linxi's personal device (online, codex detected).
	h.call(h.cookieA, http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{
		"deviceId": "dev-linxi",
		"name":     "林溪的电脑",
		"os":       "linux",
		"arch":     "amd64",
		"tools":    []string{"codex"},
	}, http.StatusOK)

	// 1. Yimo (no local repo, no device) creates WExam task assigned to Linxi + reviewer Suning + signer Yimo.
	_, rawWR := h.call(h.cookieB, http.MethodPost, "/api/collab/work-requests", map[string]any{
		"requestId":      "wr-wexam-p03",
		"projectId":      h.proj.ID,
		"title":          "统一试考提示，明确不计成绩",
		"description":    "进入试考、须知、答题、交卷统一说明不计成绩、不影响正式考试。",
		"assigneeUserId": h.userA.ID,
		"reviewerUserId": h.userC.ID,
		"signerUserId":   h.userB.ID,
	}, http.StatusCreated)
	var wr struct {
		Topic struct {
			ID string `json:"id"`
		} `json:"topic"`
	}
	if err := json.Unmarshal(rawWR, &wr); err != nil || wr.Topic.ID == "" {
		t.Fatalf("decode work-request: %v %s", err, rawWR)
	}
	topicID := wr.Topic.ID

	// 2. Linxi accepts takeover -> queued command MUST report stateLabel="已派发" (NOT "执行中") and separate readiness flags.
	h.call(h.cookieA, http.MethodPost, "/api/collab/topics/"+topicID+"/accept-takeover", map[string]any{
		"requestId": "at-linxi-1",
		"deviceId":  "dev-linxi",
		"tool":      "codex",
	}, http.StatusCreated)

	_, rawQueued := h.call(h.cookieB, http.MethodGet, "/api/collab/topics/"+topicID, nil, http.StatusOK)
	var queuedDetail struct {
		WorkSummary struct {
			State           string `json:"state"`
			StateLabel      string `json:"stateLabel"`
			ExecutionTarget struct {
				DeviceOnline    bool   `json:"deviceOnline"`
				CLIDetected     bool   `json:"cliDetected"`
				ToolInitialized bool   `json:"toolInitialized"`
				ModelRunning    bool   `json:"modelRunning"`
				Delivered       bool   `json:"delivered"`
				DispatchStage   string `json:"dispatchStage"`
			} `json:"executionTarget"`
		} `json:"workSummary"`
	}
	if err := json.Unmarshal(rawQueued, &queuedDetail); err != nil {
		t.Fatalf("decode queued detail: %v", err)
	}
	if queuedDetail.WorkSummary.State != "queued_for_device" || queuedDetail.WorkSummary.StateLabel != "已派发" {
		t.Fatalf("queued command must display 已派发 (never 执行中), got state=%q label=%q", queuedDetail.WorkSummary.State, queuedDetail.WorkSummary.StateLabel)
	}
	et := queuedDetail.WorkSummary.ExecutionTarget
	if !et.DeviceOnline || !et.CLIDetected || et.ModelRunning || et.Delivered || et.DispatchStage != "queued" {
		t.Fatalf("expected separated states (online=true cli=true modelRunning=false delivered=false stage=queued), got %+v", et)
	}

	// 3. Linxi's machine reports deterministic tool_init_failed (Read-only file system / state_5.sqlite).
	h.call(h.cookieA, http.MethodPost, "/api/collab/topics/"+topicID+"/loop-events", map[string]any{
		"eventId":        "evt-rofs-1",
		"kind":           "env_blocked",
		"deviceId":       "dev-linxi",
		"deviceName":     "林溪的电脑",
		"runId":          "loop_rofs_1",
		"leaseId":        "lease_rofs_1",
		"round":          1,
		"attempt":        1,
		"tool":           "codex",
		"source":         "loop",
		"status":         "env_blocked",
		"reason":         "tool_init_failed",
		"failureKind":    "tool_init_failed",
		"errorClass":     "state_db_unwritable",
		"summary":        "执行工具 codex 初始化失败：状态库不可写",
		"error":          "执行工具 codex 初始化失败：状态库不可写",
		"diagnostic":     "Error: failed to initialize in-process app-server client: Read-only file system (os error 30)\n/home/agent/.codex/state_5.sqlite",
		"executionStage": "env_blocked",
	}, http.StatusOK)

	// 4a. Check Linxi's detail & inbox -> routed to Linxi with diagnostic + recheck_env action!
	_, rawLinxi := h.call(h.cookieA, http.MethodGet, "/api/collab/topics/"+topicID, nil, http.StatusOK)
	var detailView struct {
		Questions []map[string]any `json:"questions"`
		EnvBlock  *struct {
			Reason     string `json:"reason"`
			ErrorClass string `json:"errorClass"`
			Diagnostic string `json:"diagnostic"`
			OwnerName  string `json:"ownerName"`
			CanRecheck bool   `json:"canRecheck"`
		} `json:"envBlock"`
		WorkSummary struct {
			State          string   `json:"state"`
			StateLabel     string   `json:"stateLabel"`
			Headline       string   `json:"headline"`
			PrimaryAction  string   `json:"primaryAction"`
			NextActor      string   `json:"nextActor"`
			ForMe          bool     `json:"forMe"`
			AllowedActions []string `json:"allowedActions"`
		} `json:"workSummary"`
	}
	if err := json.Unmarshal(rawLinxi, &detailView); err != nil {
		t.Fatalf("decode Linxi detail: %v", err)
	}
	if len(detailView.Questions) != 0 {
		t.Fatalf("env_blocked must NOT create a business blocking question, got %+v", detailView.Questions)
	}
	if detailView.WorkSummary.State != "env_blocked" || !detailView.WorkSummary.ForMe || detailView.WorkSummary.PrimaryAction != "重新检查并继续" {
		t.Fatalf("Linxi must see env_blocked with forMe=true and 重新检查并继续, got %+v", detailView.WorkSummary)
	}
	if detailView.EnvBlock == nil || detailView.EnvBlock.ErrorClass != "state_db_unwritable" || !detailView.EnvBlock.CanRecheck || !strings.Contains(detailView.EnvBlock.Diagnostic, "os error 30") {
		t.Fatalf("Linxi must receive structured envBlock with diagnostic and canRecheck=true, got %+v", detailView.EnvBlock)
	}

	// 4b. Check Yimo's detail & inbox -> NOT asked to answer, sees friendly status "林溪的电脑暂时无法启动任务，等林溪处理"!
	_, rawYimo := h.call(h.cookieB, http.MethodGet, "/api/collab/topics/"+topicID, nil, http.StatusOK)
	var yimoDetail struct {
		Questions   []map[string]any `json:"questions"`
		EnvBlock    *struct {
			CanRecheck bool `json:"canRecheck"`
		} `json:"envBlock"`
		WorkSummary struct {
			State          string   `json:"state"`
			Headline       string   `json:"headline"`
			ForMe          bool     `json:"forMe"`
			AllowedActions []string `json:"allowedActions"`
		} `json:"workSummary"`
	}
	if err := json.Unmarshal(rawYimo, &yimoDetail); err != nil {
		t.Fatalf("decode Yimo detail: %v", err)
	}
	if len(yimoDetail.Questions) != 0 || yimoDetail.WorkSummary.ForMe {
		t.Fatalf("Yimo must NOT be asked to answer an env failure; questions=%+v ws=%+v", yimoDetail.Questions, yimoDetail.WorkSummary)
	}
	if !strings.Contains(yimoDetail.WorkSummary.Headline, "林溪") || !strings.Contains(yimoDetail.WorkSummary.Headline, "暂时无法启动任务") {
		t.Fatalf("Yimo must see business-friendly wait copy for Linxi, got %q", yimoDetail.WorkSummary.Headline)
	}
	if yimoDetail.EnvBlock != nil && yimoDetail.EnvBlock.CanRecheck {
		t.Fatalf("Yimo must NOT have canRecheck=true on Linxi's personal device")
	}
	_, rawYimoInbox := h.call(h.cookieB, http.MethodGet, "/api/collab/inbox", nil, http.StatusOK)
	var yimoInbox struct {
		Summary map[string]int `json:"summary"`
	}
	_ = json.Unmarshal(rawYimoInbox, &yimoInbox)
	if yimoInbox.Summary["mineCount"] != 0 || yimoInbox.Summary["needsReply"] != 0 {
		t.Fatalf("Yimo inbox must have 0 personal action items on env_blocked, got %+v", yimoInbox.Summary)
	}

	// 4c. Check Suning's detail & inbox -> ZERO false review todos!
	_, rawSuningInbox := h.call(h.cookieC, http.MethodGet, "/api/collab/inbox", nil, http.StatusOK)
	var suningInbox struct {
		Summary map[string]int `json:"summary"`
	}
	_ = json.Unmarshal(rawSuningInbox, &suningInbox)
	if suningInbox.Summary["waitingReview"] != 0 || suningInbox.Summary["mineCount"] != 0 {
		t.Fatalf("Suning must NOT receive false review todo on env_blocked, got %+v", suningInbox.Summary)
	}

	// 5. Yimo cannot trigger env_recheck on Linxi's personal machine -> 403.
	h.call(h.cookieB, http.MethodPost, "/api/collab/topics/"+topicID+"/dispatch", map[string]any{
		"requestId": "recheck-yimo-forbidden",
		"intent":    "env_recheck",
		"deviceId":  "dev-linxi",
		"tool":      "codex",
	}, http.StatusForbidden)

	// 6. Linxi triggers env_recheck -> preserves Round=1 (no new budget round!), queues ONE command, idempotent!
	_, rawRecheck := h.call(h.cookieA, http.MethodPost, "/api/collab/topics/"+topicID+"/dispatch", map[string]any{
		"requestId": "recheck-linxi-1",
		"intent":    "env_recheck",
		"deviceId":  "dev-linxi",
		"tool":      "codex",
	}, http.StatusCreated)
	var recheckResp struct {
		OK         bool `json:"ok"`
		EnvRecheck bool `json:"envRecheck"`
		Run        struct {
			Round  int    `json:"round"`
			Status string `json:"status"`
		} `json:"run"`
		Command struct {
			ID       string `json:"id"`
			MetaJSON string `json:"metaJson"`
		} `json:"command"`
	}
	if err := json.Unmarshal(rawRecheck, &recheckResp); err != nil {
		t.Fatalf("decode recheck resp: %v", err)
	}
	if !recheckResp.EnvRecheck || recheckResp.Run.Round != 1 || !strings.Contains(recheckResp.Command.MetaJSON, `"envRecheck":true`) {
		t.Fatalf("expected env_recheck to preserve round=1 and set envRecheck meta, got %+v", recheckResp)
	}

	// Double-click while queued returns alreadyActive=true (no duplicate command).
	_, rawDup := h.call(h.cookieA, http.MethodPost, "/api/collab/topics/"+topicID+"/dispatch", map[string]any{
		"requestId": "recheck-linxi-2",
		"intent":    "env_recheck",
		"deviceId":  "dev-linxi",
		"tool":      "codex",
	}, http.StatusOK)
	var dupResp struct {
		AlreadyActive bool `json:"alreadyActive"`
	}
	_ = json.Unmarshal(rawDup, &dupResp)
	if !dupResp.AlreadyActive {
		t.Fatalf("duplicate env_recheck while queued must return alreadyActive=true, got %s", rawDup)
	}
}

func TestDesktopP03PositiveControlBusinessClarificationRoutesToYimo(t *testing.T) {
	h := newThreeUserHarness(t, [3]string{"伊默", "林溪", "苏宁"}, "WExam", "OtherProj")

	h.call(h.cookieA, http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{
		"deviceId": "dev-linxi",
		"name":     "林溪的电脑",
		"os":       "linux",
		"arch":     "amd64",
		"tools":    []string{"codex"},
	}, http.StatusOK)

	_, rawWR := h.call(h.cookieB, http.MethodPost, "/api/collab/work-requests", map[string]any{
		"requestId":      "wr-wexam-biz-q",
		"projectId":      h.proj.ID,
		"title":          "试考入口权限确认",
		"description":    "确认试考入口展示条件。",
		"assigneeUserId": h.userA.ID,
		"reviewerUserId": h.userC.ID,
		"signerUserId":   h.userB.ID,
	}, http.StatusCreated)
	var wr struct {
		Topic struct {
			ID string `json:"id"`
		} `json:"topic"`
	}
	_ = json.Unmarshal(rawWR, &wr)
	topicID := wr.Topic.ID

	_, rawAccept := h.call(h.cookieA, http.MethodPost, "/api/collab/topics/"+topicID+"/accept-takeover", map[string]any{
		"requestId": "at-biz-1",
		"deviceId":  "dev-linxi",
		"tool":      "codex",
	}, http.StatusCreated)
	var acceptResp struct {
		Command struct {
			ID string `json:"id"`
		} `json:"command"`
	}
	_ = json.Unmarshal(rawAccept, &acceptResp)
	if acceptResp.Command.ID != "" {
		h.call(h.cookieA, http.MethodPost, "/api/collab/commands/"+acceptResp.Command.ID+"/ack", map[string]any{
			"deviceId": "dev-linxi",
			"status":   "applied",
		}, http.StatusOK)
	}

	// Genuine business clarification question -> routes to Yimo!
	h.call(h.cookieA, http.MethodPost, "/api/collab/topics/"+topicID+"/loop-events", map[string]any{
		"eventId":    "evt-biz-q1",
		"kind":       "question",
		"deviceId":   "dev-linxi",
		"deviceName": "林溪的电脑",
		"runId":      "loop_biz_1",
		"leaseId":    "lease_biz_1",
		"round":      1,
		"attempt":    1,
		"tool":       "codex",
		"status":     "waiting_human",
		"reason":     "decision_required",
		"questionId": "q_biz_1",
		"question":   "试考入口是否仅对未通过正式考的员工显示？",
	}, http.StatusOK)

	_, rawYimo := h.call(h.cookieB, http.MethodGet, "/api/collab/topics/"+topicID, nil, http.StatusOK)
	var yimoView struct {
		WorkSummary struct {
			State           string `json:"state"`
			ForMe           bool   `json:"forMe"`
			NextActor       string `json:"nextActor"`
			ExecutionTarget *struct {
				ToolInitialized    bool   `json:"toolInitialized"`
				ModelRunning       bool   `json:"modelRunning"`
				DispatchStage      string `json:"dispatchStage"`
				DispatchStageLabel string `json:"dispatchStageLabel"`
			} `json:"executionTarget"`
		} `json:"workSummary"`
	}
	_ = json.Unmarshal(rawYimo, &yimoView)
	if yimoView.WorkSummary.State != "needs_reply" || !yimoView.WorkSummary.ForMe {
		t.Fatalf("genuine business decision must route to Yimo with forMe=true, got %+v", yimoView.WorkSummary)
	}
	if yimoView.WorkSummary.ExecutionTarget == nil ||
		!yimoView.WorkSummary.ExecutionTarget.ToolInitialized ||
		yimoView.WorkSummary.ExecutionTarget.ModelRunning ||
		yimoView.WorkSummary.ExecutionTarget.DispatchStage != "waiting_human" ||
		yimoView.WorkSummary.ExecutionTarget.DispatchStageLabel != "待确认" {
		t.Fatalf("waiting_human must expose executionTarget dispatchStage=waiting_human/待确认 & toolInitialized=true, got %+v", yimoView.WorkSummary.ExecutionTarget)
	}

	// Yimo replies cleanly -> queues ONE reply command.
	_, rawReply := h.call(h.cookieB, http.MethodPost, "/api/collab/topics/"+topicID+"/questions/q_biz_1/reply", map[string]any{
		"requestId": "rep-yimo-1",
		"reply":     "所有员工均可试考，仅提示不计成绩。",
	}, http.StatusCreated)
	var replyResp struct {
		OK      bool `json:"ok"`
		Command struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
		} `json:"command"`
	}
	_ = json.Unmarshal(rawReply, &replyResp)
	if !replyResp.OK || replyResp.Command.Kind != "reply" {
		t.Fatalf("expected clean reply command queued, got %s", rawReply)
	}
}

func TestDesktopP02SharedDutyDeviceDispatchPreservesAssigneeAndBlocksPersonalHijack(t *testing.T) {
	h := newThreeUserHarness(t, [3]string{"伊默", "林溪", "苏宁"}, "WExam", "OtherProj")

	// Register a shared project duty device (OwnerUserID == 0) AND Linxi's personal device.
	if _, err := h.store.UpsertCollabDevice(domain.CollabDevice{
		ID:          "dev-duty-mini",
		OwnerUserID: 0,
		OwnerName:   "值班机",
		Name:        "WExam 值班机",
		OS:          "darwin",
		Arch:        "arm64",
		Tools:       []string{"codex", "claude"},
		Status:      "online",
	}); err != nil {
		t.Fatalf("UpsertCollabDevice duty: %v", err)
	}
	h.call(h.cookieA, http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{
		"deviceId": "dev-linxi-mac",
		"name":     "林溪的 Mac",
		"os":       "darwin",
		"arch":     "arm64",
		"tools":    []string{"codex"},
	}, http.StatusOK)

	// Yimo creates a work request assigned to Linxi, reviewed by Suning, signed by Yimo.
	_, rawWR := h.call(h.cookieB, http.MethodPost, "/api/collab/work-requests", map[string]any{
		"requestId":      "wr-duty-1",
		"projectId":      h.proj.ID,
		"title":          "修复 WExam 列表分页",
		"description":    "修复分页切换后筛选重置问题。",
		"assigneeUserId": h.userA.ID,
		"reviewerUserId": h.userC.ID,
		"signerUserId":   h.userB.ID,
	}, http.StatusCreated)
	var wr struct {
		Topic struct {
			ID string `json:"id"`
		} `json:"topic"`
	}
	_ = json.Unmarshal(rawWR, &wr)
	topicID := wr.Topic.ID

	// Yimo MUST NOT be able to directly dispatch to Linxi's personal laptop before takeover!
	h.call(h.cookieB, http.MethodPost, "/api/collab/topics/"+topicID+"/dispatch", map[string]any{
		"requestId": "disp-hijack-personal",
		"deviceId":  "dev-linxi-mac",
		"tool":      "codex",
	}, http.StatusForbidden)

	// Yimo CAN dispatch her own work request to the authorized shared duty device while keeping Linxi as responsible colleague!
	h.call(h.cookieB, http.MethodPost, "/api/collab/topics/"+topicID+"/dispatch", map[string]any{
		"requestId": "disp-duty-1",
		"deviceId":  "dev-duty-mini",
		"tool":      "codex",
	}, http.StatusCreated)

	_, rawDet := h.call(h.cookieB, http.MethodGet, "/api/collab/topics/"+topicID, nil, http.StatusOK)
	var det struct {
		WorkSummary struct {
			State           string `json:"state"`
			StateLabel      string `json:"stateLabel"`
			AssigneeName    string `json:"assigneeName"`
			ExecutionTarget struct {
				DeviceID           string `json:"deviceId"`
				ExecutionMode      string `json:"executionMode"`
				ExecutionModeLabel string `json:"executionModeLabel"`
				DispatchStage      string `json:"dispatchStage"`
			} `json:"executionTarget"`
		} `json:"workSummary"`
	}
	if err := json.Unmarshal(rawDet, &det); err != nil {
		t.Fatalf("decode duty detail: %v", err)
	}
	if det.WorkSummary.AssigneeName != "林溪" {
		t.Fatalf("expected responsible colleague preserved as 林溪, got %q", det.WorkSummary.AssigneeName)
	}
	if det.WorkSummary.State != "queued_for_device" || det.WorkSummary.StateLabel != "已派发" {
		t.Fatalf("expected queued_for_device / 已派发, got %q / %q", det.WorkSummary.State, det.WorkSummary.StateLabel)
	}
	if det.WorkSummary.ExecutionTarget.ExecutionMode != "duty_device" || !strings.Contains(det.WorkSummary.ExecutionTarget.ExecutionModeLabel, "值班设备") {
		t.Fatalf("expected executionMode=duty_device (值班设备代跑), got %+v", det.WorkSummary.ExecutionTarget)
	}
}

func TestDesktopP0TopicListWorkSummaryEnvBlockedAndWaitingReview(t *testing.T) {
	// userB = 伊默 (initiator & signer), userA = 林溪 (executor), userC = 苏宁 (formal reviewer)
	h := newThreeUserHarness(t, [3]string{"伊默", "林溪", "苏宁"}, "WExam", "OtherProj")

	h.call(h.cookieA, http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{
		"deviceId": "dev-linxi",
		"name":     "林溪的电脑",
		"os":       "darwin",
		"arch":     "arm64",
		"tools":    []string{"codex"},
	}, http.StatusOK)

	findTopic := func(cookie *http.Cookie, id string) domain.CollabTopic {
		t.Helper()
		_, raw := h.call(cookie, http.MethodGet, "/api/collab/topics?projectId="+h.proj.ID, nil, http.StatusOK)
		var list []domain.CollabTopic
		if err := json.Unmarshal(raw, &list); err != nil {
			t.Fatalf("decode topic list: %v (%s)", err, raw)
		}
		for _, item := range list {
			if item.ID == id {
				return item
			}
		}
		t.Fatalf("topic %s not found in GET /api/collab/topics", id)
		return domain.CollabTopic{}
	}

	// --- Scenario A: env_blocked topic returned by GET /api/collab/topics ---
	_, rawEnvWR := h.call(h.cookieB, http.MethodPost, "/api/collab/work-requests", map[string]any{
		"requestId":      "wr-list-env-blocked",
		"projectId":      h.proj.ID,
		"title":          "试考提示统一改造",
		"description":    "统一不计成绩提示。",
		"assigneeUserId": h.userA.ID,
		"reviewerUserId": h.userC.ID,
		"signerUserId":   h.userB.ID,
	}, http.StatusCreated)
	var envWR struct {
		Topic struct {
			ID string `json:"id"`
		} `json:"topic"`
	}
	_ = json.Unmarshal(rawEnvWR, &envWR)
	envTopicID := envWR.Topic.ID

	h.call(h.cookieA, http.MethodPost, "/api/collab/topics/"+envTopicID+"/accept-takeover", map[string]any{
		"requestId": "at-list-env-1",
		"deviceId":  "dev-linxi",
		"tool":      "codex",
	}, http.StatusCreated)

	h.call(h.cookieA, http.MethodPost, "/api/collab/topics/"+envTopicID+"/loop-events", map[string]any{
		"eventId":        "evt-list-rofs-1",
		"kind":           "env_blocked",
		"deviceId":       "dev-linxi",
		"deviceName":     "林溪的电脑",
		"runId":          "loop_list_rofs_1",
		"leaseId":        "lease_list_rofs_1",
		"round":          1,
		"attempt":        1,
		"tool":           "codex",
		"source":         "loop",
		"status":         "env_blocked",
		"reason":         "tool_init_failed",
		"failureKind":    "tool_init_failed",
		"errorClass":     "state_db_unwritable",
		"summary":        "执行工具 codex 初始化失败：状态库不可写",
		"error":          "执行工具 codex 初始化失败：状态库不可写",
		"diagnostic":     "Read-only file system (os error 30)",
		"executionStage": "env_blocked",
	}, http.StatusOK)

	linxiEnv := findTopic(h.cookieA, envTopicID)
	if linxiEnv.WorkSummary == nil || linxiEnv.WorkSummary.State != "env_blocked" || !linxiEnv.WorkSummary.ForMe {
		t.Fatalf("Linxi list item must report env_blocked with forMe=true, got %+v", linxiEnv.WorkSummary)
	}
	if linxiEnv.WorkSummary.PrimaryAction != "重新检查并继续" || linxiEnv.WorkSummary.NextActor != "林溪" {
		t.Fatalf("Linxi list item must include primaryAction=重新检查并继续 and nextActor=林溪, got %+v", linxiEnv.WorkSummary)
	}
	if linxiEnv.WorkSummary.EnvBlock == nil || !linxiEnv.WorkSummary.EnvBlock.CanRecheck || linxiEnv.EnvBlock == nil {
		t.Fatalf("Linxi list item must include envBlock with canRecheck=true, got ws=%+v top=%+v", linxiEnv.WorkSummary.EnvBlock, linxiEnv.EnvBlock)
	}

	yimoEnv := findTopic(h.cookieB, envTopicID)
	if yimoEnv.WorkSummary == nil || yimoEnv.WorkSummary.State != "env_blocked" || yimoEnv.WorkSummary.ForMe {
		t.Fatalf("Yimo list item must report env_blocked with forMe=false, got %+v", yimoEnv.WorkSummary)
	}
	if !strings.Contains(yimoEnv.WorkSummary.Headline, "林溪") || (yimoEnv.WorkSummary.EnvBlock != nil && yimoEnv.WorkSummary.EnvBlock.CanRecheck) {
		t.Fatalf("Yimo list item must show non-technical wait copy for 林溪 and canRecheck=false, got %+v", yimoEnv.WorkSummary)
	}

	suningEnv := findTopic(h.cookieC, envTopicID)
	if suningEnv.WorkSummary == nil || suningEnv.WorkSummary.State != "env_blocked" || suningEnv.WorkSummary.ForMe {
		t.Fatalf("Suning list item must report env_blocked with forMe=false (never waiting_review), got %+v", suningEnv.WorkSummary)
	}
	if suningEnv.WorkSummary.NextActor != "林溪" {
		t.Fatalf("Suning list item must attribute env_blocked to 林溪, got %q", suningEnv.WorkSummary.NextActor)
	}

	// --- Scenario B: delivered V1 awaiting review with EMPTY executorDeviceId ---
	_, rawRevWR := h.call(h.cookieB, http.MethodPost, "/api/collab/work-requests", map[string]any{
		"requestId":      "wr-list-v1-no-device",
		"projectId":      h.proj.ID,
		"title":          "成绩导出 CSV 补齐考生编号",
		"description":    "导出明细新增考生编号列。",
		"assigneeUserId": h.userA.ID,
		"reviewerUserId": h.userC.ID,
		"signerUserId":   h.userB.ID,
	}, http.StatusCreated)
	var revWR struct {
		Topic struct {
			ID string `json:"id"`
		} `json:"topic"`
	}
	_ = json.Unmarshal(rawRevWR, &revWR)
	revTopicID := revWR.Topic.ID

	// Register V1 delivery candidate directly without claiming a device (executorDeviceId stays empty!).
	_, rawCand := h.call(h.cookieA, http.MethodPost, "/api/collab/topics/"+revTopicID+"/candidates", map[string]any{
		"versionLabel":       "V1",
		"commitOrRef":        "abc1234",
		"targetEnv":          "local_sample",
		"verificationStatus": "passed",
		"evidenceSummary":    "V1 本地样例验证通过",
	}, http.StatusCreated)
	var cand struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rawCand, &cand)
	if cand.ID == "" {
		t.Fatalf("expected created V1 candidate id, got %s", rawCand)
	}

	suningRev := findTopic(h.cookieC, revTopicID)
	if suningRev.ExecutorDeviceID != "" {
		t.Fatalf("precondition: expected empty executorDeviceId, got %q", suningRev.ExecutorDeviceID)
	}
	if suningRev.WorkSummary == nil || suningRev.WorkSummary.State != "waiting_review" || !suningRev.WorkSummary.ForMe {
		t.Fatalf("Suning must see waiting_review with forMe=true even when executorDeviceId is empty, got %+v", suningRev.WorkSummary)
	}
	if !suningRev.HasCandidate || !suningRev.WorkSummary.HasCandidate || suningRev.WorkSummary.VersionLabel != "V1" || suningRev.WorkSummary.NextActor != "苏宁" {
		t.Fatalf("Suning list item must carry V1 candidate + nextActor=苏宁, got hasCand=%v ws=%+v", suningRev.HasCandidate, suningRev.WorkSummary)
	}

	yimoRev := findTopic(h.cookieB, revTopicID)
	if yimoRev.WorkSummary == nil || yimoRev.WorkSummary.State != "waiting_review" || yimoRev.WorkSummary.ForMe || yimoRev.WorkSummary.NextActor != "苏宁" {
		t.Fatalf("Yimo must see waiting_review / nextActor=苏宁 / forMe=false (never waiting_takeover), got %+v", yimoRev.WorkSummary)
	}
	linxiRev := findTopic(h.cookieA, revTopicID)
	if linxiRev.WorkSummary == nil || linxiRev.WorkSummary.State != "waiting_review" || linxiRev.WorkSummary.ForMe || linxiRev.WorkSummary.NextActor != "苏宁" {
		t.Fatalf("Linxi must see waiting_review / nextActor=苏宁 / forMe=false (never takeover), got %+v", linxiRev.WorkSummary)
	}

	// Approve formal review -> transitions cleanly to waiting_signoff for Yimo!
	h.call(h.cookieC, http.MethodPost, "/api/collab/topics/"+revTopicID+"/reviews", map[string]any{
		"requestId":   "rev-list-approve-1",
		"candidateId": cand.ID,
		"decision":    "approved",
		"note":        "预览核对无误，放行给业务签收",
	}, http.StatusCreated)

	yimoSign := findTopic(h.cookieB, revTopicID)
	if yimoSign.WorkSummary == nil || yimoSign.WorkSummary.State != "waiting_signoff" || !yimoSign.WorkSummary.ForMe || yimoSign.WorkSummary.NextActor != "伊默" {
		t.Fatalf("Yimo must see waiting_signoff with forMe=true after review approval, got %+v", yimoSign.WorkSummary)
	}
	linxiSign := findTopic(h.cookieA, revTopicID)
	if linxiSign.WorkSummary == nil || linxiSign.WorkSummary.State != "waiting_signoff" || linxiSign.WorkSummary.ForMe || linxiSign.WorkSummary.NextActor != "伊默" {
		t.Fatalf("Linxi must see waiting_signoff with forMe=false and nextActor=伊默, got %+v", linxiSign.WorkSummary)
	}
}

func TestDesktopP0ReturnedCandidateStatusCopy(t *testing.T) {
	// userB = 伊默 (initiator & signer), userA = 林溪 (executor), userC = 苏宁 (reviewer)
	h := newThreeUserHarness(t, [3]string{"伊默", "林溪", "苏宁"}, "WExam", "OtherProj")

	h.call(h.cookieA, http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{
		"deviceId": "dev-linxi-ret",
		"name":     "林溪的电脑",
		"os":       "darwin",
		"arch":     "arm64",
		"tools":    []string{"codex"},
	}, http.StatusOK)

	fetchSummary := func(cookie *http.Cookie, topicID string) CollabWorkSummary {
		t.Helper()
		_, raw := h.call(cookie, http.MethodGet, "/api/collab/topics/"+topicID, nil, http.StatusOK)
		var det struct {
			WorkSummary CollabWorkSummary `json:"workSummary"`
		}
		if err := json.Unmarshal(raw, &det); err != nil {
			t.Fatalf("decode topic detail %s: %v (%s)", topicID, err, raw)
		}
		return det.WorkSummary
	}

	// --- State 1: Returned with NO designated executor AND NO executor device -> 已退回 · 待指派执行人 ---
	_, rawNoExecTopic := h.call(h.cookieB, http.MethodPost, "/api/collab/topics", map[string]any{
		"projectId":   h.proj.ID,
		"title":       "无执行人退回文案校验",
		"docMarkdown": "验证未指派执行人且无执行设备时退回后的状态文案。",
	}, http.StatusCreated)
	var noExecTopic struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rawNoExecTopic, &noExecTopic)
	if noExecTopic.ID == "" {
		t.Fatalf("expected created topic id, got %s", rawNoExecTopic)
	}
	_, rawNoExecCand := h.call(h.cookieB, http.MethodPost, "/api/collab/topics/"+noExecTopic.ID+"/candidates", map[string]any{
		"versionLabel":       "V1",
		"commitOrRef":        "1111111",
		"targetEnv":          "local_sample",
		"verificationStatus": "passed",
		"evidenceSummary":    "V1 已提交",
	}, http.StatusCreated)
	var noExecCand struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rawNoExecCand, &noExecCand)

	// Return V1 via follow-up (creates an unclaimed queued command, still NO assignee and NO device!).
	h.call(h.cookieB, http.MethodPost, "/api/collab/topics/"+noExecTopic.ID+"/follow-up", map[string]any{
		"requestId":   "ret-no-exec-1",
		"candidateId": noExecCand.ID,
		"feedback":    "按钮颜色需调整，请重新修改",
	}, http.StatusCreated)

	wsNoExec := fetchSummary(h.cookieB, noExecTopic.ID)
	if wsNoExec.State != "returned" || wsNoExec.StateLabel != "已退回 · 待指派执行人" {
		t.Fatalf("expected State=returned StateLabel=已退回 · 待指派执行人 when no assignee and no device, got state=%q label=%q headline=%q", wsNoExec.State, wsNoExec.StateLabel, wsNoExec.Headline)
	}
	if strings.Contains(wsNoExec.Headline, "正在重做") {
		t.Fatalf("headline must not falsely claim 正在重做 when no executor assigned: %q", wsNoExec.Headline)
	}

	// --- State 2 & State 3: Returned with designated executor (unclaimed queued -> claimed -> running) ---
	_, rawWR := h.call(h.cookieB, http.MethodPost, "/api/collab/work-requests", map[string]any{
		"requestId":      "wr-ret-states-1",
		"projectId":      h.proj.ID,
		"title":          "有执行人退回状态细化",
		"description":    "区分待执行人接手与正在重做。",
		"assigneeUserId": h.userA.ID,
		"reviewerUserId": h.userC.ID,
		"signerUserId":   h.userB.ID,
	}, http.StatusCreated)
	var wr struct {
		Topic struct {
			ID string `json:"id"`
		} `json:"topic"`
	}
	_ = json.Unmarshal(rawWR, &wr)
	execTopicID := wr.Topic.ID

	_, rawExecCand := h.call(h.cookieA, http.MethodPost, "/api/collab/topics/"+execTopicID+"/candidates", map[string]any{
		"versionLabel":       "V1",
		"commitOrRef":        "2222222",
		"targetEnv":          "local_sample",
		"verificationStatus": "passed",
		"evidenceSummary":    "V1 本地样例通过",
	}, http.StatusCreated)
	var execCand struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rawExecCand, &execCand)

	// Return V1 -> queues an unclaimed continue command (NO device has claimed it and NO run is running/verifying).
	h.call(h.cookieC, http.MethodPost, "/api/collab/topics/"+execTopicID+"/follow-up", map[string]any{
		"requestId":   "ret-queued-1",
		"candidateId": execCand.ID,
		"feedback":    "导出表头缺少考生编号，请补齐",
	}, http.StatusCreated)

	wsQueued := fetchSummary(h.cookieB, execTopicID)
	if wsQueued.State != "returned" || wsQueued.StateLabel != "已退回 · 待执行人接手" {
		t.Fatalf("expected State=returned StateLabel=已退回 · 待执行人接手 for unclaimed queued command, got state=%q label=%q headline=%q", wsQueued.State, wsQueued.StateLabel, wsQueued.Headline)
	}
	if strings.Contains(wsQueued.Headline, "正在重做") {
		t.Fatalf("headline must not falsely claim 正在重做 when command is still unclaimed queued: %q", wsQueued.Headline)
	}

	// Even if a queued_for_device run exists (not yet running/verifying), still 待执行人接手!
	if _, err := h.store.CreateCollabDispatchRun(domain.CollabDispatchRun{
		ID:           "run_ret_queued_1",
		TopicID:      execTopicID,
		Round:        2,
		Attempt:      1,
		Status:       "queued_for_device",
		TargetDevice: "dev-linxi-ret",
		BuilderModel: "codex",
		CreatedBy:    "苏宁",
	}); err != nil {
		t.Fatalf("CreateCollabDispatchRun queued_for_device: %v", err)
	}
	wsQueuedRun := fetchSummary(h.cookieB, execTopicID)
	if wsQueuedRun.State != "returned" || wsQueuedRun.StateLabel != "已退回 · 待执行人接手" {
		t.Fatalf("queued_for_device run must still show 已退回 · 待执行人接手, got state=%q label=%q", wsQueuedRun.State, wsQueuedRun.StateLabel)
	}

	// State 3a: Once executor device claims the queued command -> 已退回 · 正在重做!
	pendingCmds, err := h.store.ListPendingCollabCommandsForTopics([]string{execTopicID})
	if err != nil || len(pendingCmds) == 0 {
		t.Fatalf("expected pending queued command for %s, got err=%v cmds=%+v", execTopicID, err, pendingCmds)
	}
	claimedCmd := pendingCmds[0]
	claimedCmd.Status = "claimed"
	claimedCmd.ClaimedByDeviceID = "dev-linxi-ret"
	if _, err := h.store.UpdateCollabCommand(claimedCmd); err != nil {
		t.Fatalf("UpdateCollabCommand claimed: %v", err)
	}
	wsClaimed := fetchSummary(h.cookieB, execTopicID)
	if wsClaimed.State != "returned" || wsClaimed.StateLabel != "已退回 · 正在重做" {
		t.Fatalf("claimed rework command must show 已退回 · 正在重做, got state=%q label=%q headline=%q", wsClaimed.State, wsClaimed.StateLabel, wsClaimed.Headline)
	}

	// State 3b: Once command is applied and run is actively running/verifying -> 已退回 · 正在重做!
	claimedCmd.Status = "applied"
	if _, err := h.store.UpdateCollabCommand(claimedCmd); err != nil {
		t.Fatalf("UpdateCollabCommand applied: %v", err)
	}
	if _, err := h.store.CreateCollabDispatchRun(domain.CollabDispatchRun{
		ID:           "run_ret_running_1",
		TopicID:      execTopicID,
		Round:        2,
		Attempt:      2,
		Status:       "running",
		TargetDevice: "dev-linxi-ret",
		BuilderModel: "codex",
		CreatedBy:    "林溪",
	}); err != nil {
		t.Fatalf("CreateCollabDispatchRun running: %v", err)
	}
	wsRunning := fetchSummary(h.cookieB, execTopicID)
	if wsRunning.State != "returned" || wsRunning.StateLabel != "已退回 · 正在重做" {
		t.Fatalf("running rework loop must show 已退回 · 正在重做, got state=%q label=%q headline=%q", wsRunning.State, wsRunning.StateLabel, wsRunning.Headline)
	}
}
