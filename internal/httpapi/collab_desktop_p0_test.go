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
