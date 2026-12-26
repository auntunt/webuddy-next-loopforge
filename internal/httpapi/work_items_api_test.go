package httpapi

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/auth"
	"agentflow/internal/domain"
)

func authedRequest(t *testing.T, req *http.Request, user domain.User) *http.Request {
	t.Helper()
	token, err := auth.NewClientFromEnv().SignUser(&auth.User{ID: user.ID, LoginName: user.LoginName, AuthTime: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: authCookieName, Value: token})
	req.Header.Set("Origin", "http://"+req.Host)
	return req
}

func buildTestTarGzBase64(t *testing.T, files map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{
			Name: name,
			Mode: 0o644,
			Size: int64(len(content)),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestWorkItemsSmartEntryLifecycleTMHVSCodeAndSSE(t *testing.T) {
	h := newADEThreeUserHarness(t, [3]string{"周悦", "林溪", "苏宁"}, "零售运营", "渠道分析")

	// Set up local repository with .webuddy/ade.yaml high_risk_paths
	repoDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repoDir, ".webuddy"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".webuddy", "ade.yaml"), []byte("version: 1\nhigh_risk_paths:\n  - \"internal/auth/**\"\n  - \"migrations/**\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.repoObj.LocalPath = repoDir
	_ = h.store.PutRepository(h.repoObj)

	// 1. Retired legacy routes must return 404 (zero legacy API compat shims)
	h.call(h.cookieA, http.MethodGet, "/api/collab/topics", nil, http.StatusNotFound)
	h.call(h.cookieA, http.MethodGet, "/api/rooms", nil, http.StatusNotFound)
	h.call(h.cookieA, http.MethodGet, "/api/spaces", nil, http.StatusNotFound)

	// 2. Smart Entry creates WorkItem + Subtasks with 0 Run/CLI execution, and supports idempotency
	_, rawSE1 := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/smart-entry", map[string]any{
		"requestId":    "se-req-1",
		"projectId":    h.proj.ID,
		"repositoryId": h.repoObj.ID,
		"prompt":       "修复登录鉴权越权 bug，需要高风险审查与预览验证",
		"subtasks": []map[string]any{
			{"title": "补充权限校验单测"},
		},
	}, http.StatusCreated)
	var seOut struct {
		WorkItem domain.WorkItem   `json:"workItem"`
		Subtasks []domain.WorkItem `json:"subtasks"`
		Run      *domain.Run       `json:"run"`
	}
	_ = json.Unmarshal(rawSE1, &seOut)
	if seOut.Run != nil || seOut.WorkItem.ActiveRunID != "" {
		t.Fatalf("smart-entry without autoDispatch must not execute AI CLI/Run, got run=%+v", seOut.Run)
	}
	if seOut.WorkItem.Kind != domain.WorkItemKindBug || len(seOut.Subtasks) != 1 || seOut.Subtasks[0].ParentID != seOut.WorkItem.ID {
		t.Fatalf("unexpected smart-entry classification/subtasks: %+v", seOut)
	}
	// Idempotent replay returns same WorkItem
	_, rawSE2 := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/smart-entry", map[string]any{
		"requestId":    "se-req-1",
		"projectId":    h.proj.ID,
		"repositoryId": h.repoObj.ID,
		"prompt":       "修复登录鉴权越权 bug，需要高风险审查与预览验证",
		"subtasks": []map[string]any{
			{"title": "补充权限校验单测"},
		},
	}, http.StatusOK)
	var seReplay struct {
		Deduplicated bool            `json:"deduplicated"`
		WorkItem     domain.WorkItem `json:"workItem"`
	}
	_ = json.Unmarshal(rawSE2, &seReplay)
	if !seReplay.Deduplicated || seReplay.WorkItem.ID != seOut.WorkItem.ID {
		t.Fatalf("expected deduplicated smart-entry, got %+v", seReplay)
	}

	wi := seOut.WorkItem

	// 3. List with backlog / focus / parentId & CanvasLayout update without ContextVersion bump
	h.call(h.cookieA, http.MethodPatch, "/api/v1/work-items/"+wi.ID, map[string]any{
		"canvasLayout": map[string]any{"x": 180, "y": 90, "width": 320, "height": 180},
		"backlogOrder": 5,
	}, http.StatusOK)
	// Regression: PATCH assignee/reviewer/signer userIds must not deadlock on SQLite MaxOpenConns=1.
	_, rawPatchRoles := h.call(h.cookieA, http.MethodPatch, "/api/v1/work-items/"+wi.ID, map[string]any{
		"assigneeUserId": h.userA.ID,
		"reviewerUserId": h.userB.ID,
		"signerUserId":   h.userC.ID,
	}, http.StatusOK)
	var patchRolesOut struct {
		WorkItem domain.WorkItem `json:"workItem"`
	}
	_ = json.Unmarshal(rawPatchRoles, &patchRolesOut)
	if patchRolesOut.WorkItem.ReviewerUserID != h.userB.ID || patchRolesOut.WorkItem.ReviewerName == "" ||
		patchRolesOut.WorkItem.SignerUserID != h.userC.ID || patchRolesOut.WorkItem.SignerName == "" {
		t.Fatalf("expected updated reviewer/signer names without deadlock, got %+v", patchRolesOut.WorkItem)
	}
	_, rawList := h.call(h.cookieA, http.MethodGet, "/api/v1/work-items?projectId="+h.proj.ID+"&view=backlog", nil, http.StatusOK)
	if !strings.Contains(string(rawList), wi.ID) {
		t.Fatalf("backlog list missing WorkItem: %s", string(rawList))
	}

	// 4. Policy update & Dispatch (with rule pinning)
	h.call(h.cookieA, http.MethodPut, "/api/v1/work-items/"+wi.ID+"/policy", map[string]any{
		"sopMode":            "attached",
		"verifyCmd":          "go test ./...",
		"requireHumanReview": true,
	}, http.StatusOK)
	_, rawDisp := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/dispatch", map[string]any{
		"executorTool": "codex",
	}, http.StatusOK)
	if !strings.Contains(string(rawDisp), "appliedRules") {
		t.Fatalf("expected appliedRules in dispatch response: %s", string(rawDisp))
	}

	// 5. OnRunSettled creates at most ONE Candidate deduplicated by RunID
	settledRun := domain.Run{
		ID:         "run-settled-ade-1",
		Status:     "succeeded",
		WorkflowID: "wf-test",
		WorkflowSnapshot: domain.WorkflowDefinition{
			ID:        "wf-test",
			Name:      "Delivery SOP",
			ProjectID: h.proj.ID,
		},
		ExecutionContext: domain.TelemetryContext{
			ProjectID:  h.proj.ID,
			WorkItemID: wi.ID,
		},
		Usage: domain.TokenUsage{TotalTokens: 12000, CostUSD: 0.25},
		Artifacts: []domain.Artifact{
			{Name: "handler.go", Path: "internal/auth/handler.go", Content: "package auth\nfunc Check() bool { return true }\n"},
		},
		UpdatedAt: time.Now().UTC(),
	}
	_ = h.store.PutRun(settledRun)
	h.engine.OnRunSettled(settledRun)
	h.engine.OnRunSettled(settledRun) // duplicate settle call MUST be idempotent!
	cands, err := h.store.ListCandidates(wi.ID)
	if err != nil || len(cands) != 1 || cands[0].RunID != settledRun.ID {
		t.Fatalf("expected exactly 1 candidate from OnRunSettled, got %d (%+v) err=%v", len(cands), cands, err)
	}

	// 6. Create explicit Candidate V2 with snapshot archive touching high_risk_paths
	snapB64 := buildTestTarGzBase64(t, map[string]string{
		"internal/auth/guard.go": "package auth\nfunc Enforce() {}\n",
		"README.md":              "# Auth Guard\n",
	})
	_, rawCand2 := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates", map[string]any{
		"commitSha":             "2222222222222222222222222222222222222222",
		"treeSha":               "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		"changedFiles":          []string{"internal/auth/guard.go", "README.md"},
		"snapshotArchiveBase64": snapB64,
		"writerKind":            "human",
		"writerId":              h.userA.LoginName,
	}, http.StatusCreated)
	var cand2Out struct {
		Candidate domain.Candidate `json:"candidate"`
	}
	_ = json.Unmarshal(rawCand2, &cand2Out)
	c2 := cand2Out.Candidate

	// 7. TMH Impact detects .webuddy/ade.yaml high_risk_paths -> generates unacknowledged blind spot
	_, rawTMH := h.call(h.cookieA, http.MethodGet, "/api/v1/work-items/"+wi.ID+"/candidates/"+c2.ID+"/tmh-impact", nil, http.StatusOK)
	if !strings.Contains(string(rawTMH), "internal/auth/guard.go") {
		t.Fatalf("expected high_risk_paths hit in TMH impact: %s", string(rawTMH))
	}

	// 8. AutoTest + Trace-Replay + Pin + ROI Ledger
	h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+c2.ID+"/autotest/run", map[string]any{
		"suite":  "smoke",
		"status": "passed",
	}, http.StatusOK)
	h.call(h.cookieA, http.MethodGet, "/api/v1/work-items/"+wi.ID+"/candidates/"+c2.ID+"/trace-replay", nil, http.StatusOK)
	h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+c2.ID+"/trace-replay/pin", map[string]any{
		"rowId":      "tr-auth-1",
		"title":      "越权拦截底线",
		"beforeText": "未校验租户",
		"afterText":  "强制校验租户返回 403",
	}, http.StatusOK)
	_, rawROI := h.call(h.cookieA, http.MethodGet, "/api/v1/work-items/"+wi.ID+"/roi", nil, http.StatusOK)
	var roi domain.WorkItemROI
	_ = json.Unmarshal(rawROI, &roi)
	if !roi.OK || roi.TokensUsed < 12000 || roi.AutoTestPassed < 1 {
		t.Fatalf("unexpected ROI projection: %+v", roi)
	}

	// 9. Read-only VS Code endpoints + 403 read_only_vscode write/terminal guard
	_, rawVS := h.call(h.cookieA, http.MethodGet, "/api/v1/work-items/"+wi.ID+"/vscode?candidateId="+c2.ID, nil, http.StatusOK)
	if !strings.Contains(string(rawVS), `"readOnly":true`) || !strings.Contains(string(rawVS), "readonly=1") {
		t.Fatalf("unexpected vscode descriptor: %s", string(rawVS))
	}
	_, rawTree := h.call(h.cookieA, http.MethodGet, "/api/v1/work-items/"+wi.ID+"/vscode/tree?candidateId="+c2.ID, nil, http.StatusOK)
	if !strings.Contains(string(rawTree), "internal/auth/guard.go") {
		t.Fatalf("expected snapshot file in vscode tree: %s", string(rawTree))
	}
	_, rawFile := h.call(h.cookieA, http.MethodGet, "/api/v1/work-items/"+wi.ID+"/vscode/file?candidateId="+c2.ID+"&path=internal/auth/guard.go", nil, http.StatusOK)
	if !strings.Contains(string(rawFile), "func Enforce()") {
		t.Fatalf("expected snapshot file content: %s", string(rawFile))
	}
	// Write/terminal attempts against read-only VS Code or readonly=1 workspace MUST return 403 read_only_vscode!
	_, rawWriteGuard := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/vscode/file", map[string]any{"content": "hack"}, http.StatusForbidden)
	if !strings.Contains(string(rawWriteGuard), "read_only_vscode") {
		t.Fatalf("expected 403 read_only_vscode on /vscode POST, got %s", string(rawWriteGuard))
	}
	_, rawRunWriteGuard := h.call(h.cookieA, http.MethodPut, "/api/runs/"+settledRun.ID+"/workspace/file?readonly=1", map[string]any{"path": "a.go", "content": "x"}, http.StatusForbidden)
	if !strings.Contains(string(rawRunWriteGuard), "read_only_vscode") {
		t.Fatalf("expected 403 read_only_vscode on /workspace/file?readonly=1, got %s", string(rawRunWriteGuard))
	}
	_, rawTermGuard := h.call(h.cookieA, http.MethodPost, "/api/runs/"+settledRun.ID+"/workspace/terminal?treeSha="+c2.TreeSHA, map[string]any{"operation": "open"}, http.StatusForbidden)
	if !strings.Contains(string(rawTermGuard), "read_only_vscode") {
		t.Fatalf("expected 403 read_only_vscode on /workspace/terminal?treeSha=..., got %s", string(rawTermGuard))
	}

	// 10. Per-tenant / project SSE isolation on /api/v1/events
	ts := httptest.NewServer(h.srv)
	defer ts.Close()

	openSSE := func(ck *http.Cookie) (*http.Response, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/v1/events", nil)
		req.AddCookie(ck)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("connect SSE failed: %v", err)
		}
		return resp, cancel
	}

	respMember, cancelMember := openSSE(h.cookieB)
	defer cancelMember()
	defer respMember.Body.Close()

	respOutsider, cancelOutsider := openSSE(h.cookieOut)
	defer cancelOutsider()
	defer respOutsider.Body.Close()

	memberLines := make(chan string, 16)
	outsiderLines := make(chan string, 16)
	scanSSE := func(r *http.Response, out chan<- string) {
		sc := bufio.NewScanner(r.Body)
		for sc.Scan() {
			out <- sc.Text()
		}
	}
	go scanSSE(respMember, memberLines)
	go scanSSE(respOutsider, outsiderLines)

	// Wait briefly for initial connected event on both streams
	time.Sleep(80 * time.Millisecond)
	defaultEventHub.publish("work_item_changed", h.proj.ID, wi.ID)

	gotMemberEvent := false
	deadline := time.After(2 * time.Second)
	for !gotMemberEvent {
		select {
		case ln := <-memberLines:
			if strings.Contains(ln, wi.ID) {
				gotMemberEvent = true
			}
		case <-deadline:
			t.Fatalf("member did not receive project work_item_changed SSE event")
		}
	}
	// Outsider must NEVER receive cross-tenant project event
	select {
	case ln := <-outsiderLines:
		if strings.Contains(ln, wi.ID) {
			t.Fatalf("cross-tenant SSE leak to outsider: %s", ln)
		}
	case <-time.After(150 * time.Millisecond):
	}
}
