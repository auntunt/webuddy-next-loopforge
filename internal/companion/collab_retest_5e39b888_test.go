package companion

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestRetest5e39b888GuardedLoopCancelPreventsStaleAndCrossRoundCancel(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	l, s, _ := loopFixture(t)
	defer l.svc.PTYs.CloseAll()

	var runCount atomic.Int32
	l.run = func(_ context.Context, st CollabLoopState) (string, error) {
		n := runCount.Add(1)
		switch n {
		case 1:
			return "waiting_human: 空表时需要保留表头吗？", nil
		case 2:
			return "waiting_human: 导出 CSV 还是 JSON？", nil
		case 3:
			return "waiting_human: 编号倒序是否保留前导零？", nil
		default:
			return "done", nil
		}
	}
	l.svc.API().http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return jsonResp(200, `{"ok":true}`), nil
	})

	s.TopicTitle = "导出客户订单"
	s.ProjectID = "proj-p"
	s.ProjectName = "intel-system"
	s.Round = 1
	if _, err := l.StartLoop(s); err != nil {
		t.Fatal(err)
	}
	_ = loopIdle(t, l, "waiting_human")

	ts := httptest.NewServer(NewServer(l.svc))
	defer ts.Close()

	type listedLoop struct {
		ID            string `json:"id"`
		TopicID       string `json:"topicId"`
		TopicTitle    string `json:"topicTitle"`
		ProjectName   string `json:"projectName"`
		Status        string `json:"status"`
		Round         int    `json:"round"`
		QuestionID    string `json:"questionId"`
		HumanQuestion string `json:"humanQuestion"`
		StateVersion  int64  `json:"stateVersion"`
		GuardToken    string `json:"guardToken"`
	}
	fetchLoops := func() []listedLoop {
		resp, err := http.Get(ts.URL + "/api/v1/loops")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var body struct {
			OK    bool         `json:"ok"`
			Loops []listedLoop `json:"loops"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return body.Loops
	}
	postCancel := func(payload map[string]any) (int, map[string]any) {
		raw, _ := json.Marshal(payload)
		resp, err := http.Post(ts.URL+"/api/v1/work-items/"+s.TopicID+"/loop/cancel", "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var body map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&body)
		return resp.StatusCode, body
	}

	first := fetchLoops()
	if len(first) != 1 || first[0].TopicTitle != "导出客户订单" || first[0].ProjectName != "intel-system" || first[0].GuardToken == "" || first[0].StateVersion <= 0 {
		t.Fatalf("expected title/project/guard in /api/v1/loops, got %+v", first)
	}
	rawResp, _ := http.Get(ts.URL + "/api/v1/loops")
	var rawMap map[string]any
	_ = json.NewDecoder(rawResp.Body).Decode(&rawMap)
	rawResp.Body.Close()
	rawBytes, _ := json.Marshal(rawMap)
	if strings.Contains(string(rawBytes), "goalPrompt") || strings.Contains(string(rawBytes), "leaseId") {
		t.Fatalf("expected sensitive fields omitted: %s", string(rawBytes))
	}

	// 1. Empty guard and bare expectedLoopId must be rejected without cancelling.
	if code, body := postCancel(map[string]any{}); code != http.StatusConflict || body["outcome"] != "guard_required" {
		t.Fatalf("expected 409 guard_required for {}, got %d %+v", code, body)
	}
	if code, body := postCancel(map[string]any{"expectedLoopId": first[0].ID}); code != http.StatusConflict || body["outcome"] != "guard_required" {
		t.Fatalf("expected 409 guard_required for bare loopId, got %d %+v", code, body)
	}
	if st := l.Get(s.TopicID); st.Status != "waiting_human" {
		t.Fatalf("loop should still be waiting_human, got %s", st.Status)
	}

	// 2. Advance to same-round 2nd question (same topicId, loop.id, round=1, status=waiting_human).
	if _, err := l.ApplyRemoteCommand(t.Context(), domain.CollabCommand{
		ID:              "cmd_q1",
		RequestID:       "req_q1",
		TopicID:         s.TopicID,
		Kind:            "reply",
		QuestionID:      first[0].QuestionID,
		TargetRound:     1,
		PayloadMarkdown: "请保留表头",
	}, commandMeta{}); err != nil {
		t.Fatal(err)
	}
	_ = loopIdle(t, l, "waiting_human")
	second := fetchLoops()
	if len(second) != 1 || second[0].ID != first[0].ID || second[0].Round != first[0].Round || second[0].Status != first[0].Status {
		t.Fatalf("expected same id/round/status on same-round 2nd question: first=%+v second=%+v", first[0], second[0])
	}
	if second[0].GuardToken == first[0].GuardToken || second[0].StateVersion <= first[0].StateVersion {
		t.Fatalf("expected guardToken & stateVersion to advance on 2nd question: first=%+v second=%+v", first[0], second[0])
	}
	if code, body := postCancel(map[string]any{
		"expectedGuard":        first[0].GuardToken,
		"expectedStateVersion": first[0].StateVersion,
		"expectedLoopId":       first[0].ID,
		"expectedRound":        first[0].Round,
		"expectedStatus":       first[0].Status,
		"expectedQuestionId":   first[0].QuestionID,
	}); code != http.StatusConflict || body["outcome"] != "stale_state" {
		t.Fatalf("expected 409 stale_state for 1st-question guard, got %d %+v", code, body)
	}
	if st := l.Get(s.TopicID); st.Status != "waiting_human" || !strings.Contains(st.HumanQuestion, "CSV 还是 JSON") {
		t.Fatalf("2nd question must remain untouched, got %+v", st)
	}

	// 3. Cross-round advance: stale 2nd guard cannot cancel round 2.
	if _, err := l.ApplyRemoteCommand(t.Context(), domain.CollabCommand{
		ID:              "cmd_r2",
		RequestID:       "req_r2",
		TopicID:         s.TopicID,
		Kind:            "continue",
		TargetRound:     1,
		PayloadMarkdown: "请按编号倒序",
	}, commandMeta{}); err != nil {
		t.Fatal(err)
	}
	_ = loopIdle(t, l, "waiting_human")
	third := fetchLoops()
	if len(third) != 1 || third[0].Round != 2 {
		t.Fatalf("expected round 2 waiting_human, got %+v", third)
	}
	if code, body := postCancel(map[string]any{
		"expectedGuard":        second[0].GuardToken,
		"expectedStateVersion": second[0].StateVersion,
		"expectedLoopId":       second[0].ID,
	}); code != http.StatusConflict || body["outcome"] != "stale_state" {
		t.Fatalf("expected 409 stale_state across rounds, got %d %+v", code, body)
	}

	// 4. Deliver done -> stale guard returns already_done and keeps done state.
	if _, err := l.ApplyRemoteCommand(t.Context(), domain.CollabCommand{
		ID:              "cmd_q3",
		RequestID:       "req_q3",
		TopicID:         s.TopicID,
		Kind:            "reply",
		QuestionID:      third[0].QuestionID,
		TargetRound:     2,
		PayloadMarkdown: "不保留",
	}, commandMeta{}); err != nil {
		t.Fatal(err)
	}
	_ = loopIdle(t, l, "done")
	if code, body := postCancel(map[string]any{
		"expectedGuard":        third[0].GuardToken,
		"expectedStateVersion": third[0].StateVersion,
		"expectedLoopId":       third[0].ID,
	}); code != http.StatusConflict || body["outcome"] != "already_done" {
		t.Fatalf("expected 409 already_done after completion, got %d %+v", code, body)
	}
	if st := l.Get(s.TopicID); st.Status != "done" {
		t.Fatalf("expected done preserved, got %s", st.Status)
	}
}

func TestRetest5e39b888ConcurrentDoubleCancelEmitsSingleCancel(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	l, s, _ := loopFixture(t)
	defer l.svc.PTYs.CloseAll()

	var cancelEvents atomic.Int32
	l.run = func(_ context.Context, st CollabLoopState) (string, error) {
		return "waiting_human: 需要确认吗？", nil
	}
	l.svc.API().http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/entries") && r.Body != nil {
			var entry struct {
				MetaJSON string `json:"metaJson"`
			}
			var m map[string]any
			if json.NewDecoder(r.Body).Decode(&entry) == nil && entry.MetaJSON != "" && json.Unmarshal([]byte(entry.MetaJSON), &m) == nil && m["status"] == "cancelled" {
				cancelEvents.Add(1)
			}
		}
		return jsonResp(200, `{"ok":true}`), nil
	})

	if _, err := l.StartLoop(s); err != nil {
		t.Fatal(err)
	}
	st := loopIdle(t, l, "waiting_human")
	ts := httptest.NewServer(NewServer(l.svc))
	defer ts.Close()

	payload, _ := json.Marshal(map[string]any{
		"expectedGuard":        st.GuardToken,
		"expectedStateVersion": st.StateVersion,
		"expectedLoopId":       st.ID,
		"expectedRound":        st.Round,
		"expectedStatus":       st.Status,
	})
	var wg sync.WaitGroup
	codes := make([]int, 2)
	outcomes := make([]string, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			resp, err := http.Post(ts.URL+"/api/v1/work-items/"+s.TopicID+"/loop/cancel", "application/json", bytes.NewReader(payload))
			if err != nil {
				t.Error(err)
				return
			}
			defer resp.Body.Close()
			var body map[string]any
			_ = json.NewDecoder(resp.Body).Decode(&body)
			codes[idx] = resp.StatusCode
			outcomes[idx], _ = body["outcome"].(string)
		}(i)
	}
	wg.Wait()

	okCount := 0
	alreadyCount := 0
	for i := 0; i < 2; i++ {
		if codes[i] == http.StatusOK && outcomes[i] == "cancelled" {
			okCount++
		} else if codes[i] == http.StatusConflict && outcomes[i] == "already_cancelled" {
			alreadyCount++
		} else {
			t.Fatalf("unexpected concurrent cancel outcome #%d: code=%d outcome=%q", i, codes[i], outcomes[i])
		}
	}
	if okCount != 1 || alreadyCount != 1 {
		t.Fatalf("expected 1 cancelled + 1 already_cancelled, got %d/%d", okCount, alreadyCount)
	}
	if cancelEvents.Load() != 1 {
		t.Fatalf("expected 1 cancelled outbox event, got %d", cancelEvents.Load())
	}
}

func TestRetest5e39b888ApplyRemoteCommandRejectsCancelledWithSentinel(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	l, s, _ := loopFixture(t)
	defer l.svc.PTYs.CloseAll()

	l.run = func(_ context.Context, _ CollabLoopState) (string, error) {
		return "waiting_human: 需要确认吗？", nil
	}
	l.svc.API().http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/api/v1/work-items/") {
			return jsonResp(200, `{"workItem":{"id":"`+s.TopicID+`","key":"demo","projectId":"project","title":"导出任务","status":"active"}}`), nil
		}
		return jsonResp(200, `{"ok":true}`), nil
	})

	if _, err := l.StartLoop(s); err != nil {
		t.Fatal(err)
	}
	st := loopIdle(t, l, "waiting_human")
	if _, outcome, err := l.CancelLoopGuarded(t.Context(), s.TopicID, CancelLoopGuard{
		ExpectedGuard:        st.GuardToken,
		ExpectedStateVersion: st.StateVersion,
		ExpectedLoopID:       st.ID,
	}); err != nil || outcome != CancelOutcomeCancelled {
		t.Fatalf("CancelLoopGuarded: outcome=%s err=%v", outcome, err)
	}
	if _, err := l.ApplyRemoteCommand(t.Context(), domain.CollabCommand{
		ID:              "cmd_late_reply",
		RequestID:       "req_late_reply",
		TopicID:         s.TopicID,
		Kind:            "reply",
		QuestionID:      st.QuestionID,
		TargetRound:     st.Round,
		PayloadMarkdown: "保留表头",
	}, commandMeta{}); err == nil || !strings.Contains(err.Error(), "loop_cancelled") {
		t.Fatalf("expected loop_cancelled error, got %v", err)
	}
}

func TestRetest5e39b888CompanionSkipsRevokedKBAndSurfacesNonDestructiveStaleHint(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	repoDir := initTempGitRepo(t)
	cfg := DefaultConfig()
	cfg.ServerURL = "http://127.0.0.1:9999"
	cfg.APIToken = "test-tok"
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.PTYs.CloseAll()

	revokedSecretTitle := "REVOKED-SECRET-TITLE-99"
	revokedSecretBody := "仅已核验的记录可以导出 SECRET-BODY-88"
	ruleRevoked := false
	projStatus := 200
	svc.API().http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/rules":
			return jsonResp(200, `{"ok":true,"rules":[{"id":"r_tz","projectId":"proj_p","name":"TZ-Time-48","content":"UTC timestamps","enabled":true,"updatedAt":"2026-12-17T10:00:00Z"}]}`), nil
		case "/api/webuddy/kb/shared":
			return jsonResp(200, `{"ok":true,"items":[{"id":"kb_exp","title":"EXPIRED-SHOULD-DROP","content":"expired body","expiresAt":"`+time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)+`"}]}`), nil
		case "/api/webuddy/kb/project-knowledge":
			if projStatus != 200 {
				return jsonResp(projStatus, `{"error":"temporary 503"}`), nil
			}
			if ruleRevoked {
				return jsonResp(200, `{"ok":true,"items":[{"id":"kb_old","title":"`+revokedSecretTitle+`","content":"`+revokedSecretBody+`","sourceType":"experience","revoked":true,"approvalStatus":"revoked"}]}`), nil
			}
			return jsonResp(200, `{"ok":true,"items":[{"id":"kb_old","title":"`+revokedSecretTitle+`","content":"`+revokedSecretBody+`","sourceType":"experience","approvalStatus":"approved"}]}`), nil
		default:
			return jsonResp(200, `{"ok":true,"items":[]}`), nil
		}
	})

	wt, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		RepoPath:  repoDir,
		Branch:    "wt-stale-hint",
		ProjectID: "proj_p",
	})
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(NewServer(svc))
	defer ts.Close()

	// Write kb_old + r_tz initially while kb_old is active.
	matBody, _ := json.Marshal(map[string]any{
		"worktreeId":    wt.ID,
		"projectId":     "proj_p",
		"selectedKeys":  []string{"project_kb:kb_old", "rule:r_tz"},
		"verifyCatalog": true,
	})
	mResp, err := http.Post(ts.URL+"/api/context/materialize", "application/json", bytes.NewReader(matBody))
	if err != nil {
		t.Fatal(err)
	}
	if mResp.StatusCode != http.StatusOK {
		var raw map[string]any
		_ = json.NewDecoder(mResp.Body).Decode(&raw)
		mResp.Body.Close()
		t.Fatalf("initial materialize failed: %d %+v", mResp.StatusCode, raw)
	}
	mResp.Body.Close()
	ctxPath := filepath.Join(wt.Path, ".webuddy", "context.md")
	beforeBytes, err := os.ReadFile(ctxPath)
	if err != nil {
		t.Fatal(err)
	}

	// Revoke kb_old upstream; even if project-knowledge still serialized a revoked item,
	// Companion knowledgeSnippets must filter it out, context.md stays untouched,
	// and GET /api/kb?worktreeId=... returns non-destructive stale hint without leaking title/body.
	ruleRevoked = true
	kbResp, err := http.Get(ts.URL + "/api/kb?projectId=proj_p&worktreeId=" + wt.ID)
	if err != nil {
		t.Fatal(err)
	}
	var kbBody struct {
		OK           bool                `json:"ok"`
		Snippets     []ContextSnippet    `json:"snippets"`
		ContextStale *ContextStaleStatus `json:"contextStale"`
	}
	_ = json.NewDecoder(kbResp.Body).Decode(&kbBody)
	rawKB, _ := json.Marshal(kbBody)
	kbResp.Body.Close()
	if strings.Contains(string(rawKB), revokedSecretTitle) || strings.Contains(string(rawKB), revokedSecretBody) || strings.Contains(string(rawKB), "EXPIRED-SHOULD-DROP") {
		t.Fatalf("revoked or expired text leaked in /api/kb response: %s", string(rawKB))
	}
	if kbBody.ContextStale == nil || !kbBody.ContextStale.HasStale || kbBody.ContextStale.StaleCount != 1 {
		t.Fatalf("expected non-destructive contextStale count=1, got %+v", kbBody.ContextStale)
	}
	afterBytes, _ := os.ReadFile(ctxPath)
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Fatalf(".webuddy/context.md must not be auto-rewritten when upstream rule is revoked")
	}

	// Transient 503 on project_kb must NOT mark kb_old as stale.
	projStatus = 503
	kbTransient, err := http.Get(ts.URL + "/api/kb?projectId=proj_p&worktreeId=" + wt.ID)
	if err != nil {
		t.Fatal(err)
	}
	var kbTransBody struct {
		ContextStale *ContextStaleStatus `json:"contextStale"`
	}
	_ = json.NewDecoder(kbTransient.Body).Decode(&kbTransBody)
	kbTransient.Body.Close()
	if kbTransBody.ContextStale != nil && kbTransBody.ContextStale.HasStale {
		t.Fatalf("transient 503 must not flag stale context file: %+v", kbTransBody.ContextStale)
	}
}
