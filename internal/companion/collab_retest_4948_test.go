package companion

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"agentflow/internal/domain"
)

func TestRetest4948TwoConsecutiveQuestionsAndRedaction(t *testing.T) {
	l, s, _ := loopFixture(t)
	l.svc.cfg.ServerURL = "http://127.0.0.1:9999"
	l.svc.cfg.DeviceID = "dev_a"
	var runCount atomic.Int32
	l.run = func(_ context.Context, st CollabLoopState) (string, error) {
		switch runCount.Add(1) {
		case 1:
			return "waiting_human: 空结果要保留表头吗？", nil
		case 2:
			return "waiting_human: 导出 CSV 还是 JSON？", nil
		default:
			return "done", nil
		}
	}
	var mu sync.Mutex
	var events []map[string]any
	var queued []domain.CollabCommand
	l.svc.API().http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(r.Body)
		}
		if r.URL.Path == "/api/collab/commands/claim" {
			mu.Lock()
			out := queued
			queued = nil
			mu.Unlock()
			raw, _ := json.Marshal(map[string]any{"ok": true, "commands": out})
			return jsonResp(200, string(raw)), nil
		}
		if strings.HasSuffix(r.URL.Path, "/loop-events") {
			var ev map[string]any
			if json.Unmarshal(body, &ev) == nil && ev["kind"] == "question" {
				mu.Lock()
				events = append(events, ev)
				mu.Unlock()
			}
		}
		return jsonResp(200, `{"ok":true}`), nil
	})
	if _, err := l.StartLoop(s); err != nil {
		t.Fatal(err)
	}
	p1 := loopIdle(t, l, "waiting_human")
	if p1.HumanQuestion != "空结果要保留表头吗？" {
		t.Fatalf("expected concrete Q1, got %q", p1.HumanQuestion)
	}
	mu.Lock()
	queued = []domain.CollabCommand{{ID: "c1", TopicID: "t", RequestID: "r1", Kind: "reply", TargetRound: 1, QuestionID: p1.QuestionID, PayloadMarkdown: "请保留表头"}}
	mu.Unlock()
	l.svc.PollCollabCommands(t.Context())
	p2 := loopIdle(t, l, "waiting_human")
	if p2.HumanQuestion != "导出 CSV 还是 JSON？" {
		t.Fatalf("expected concrete Q2, got %q", p2.HumanQuestion)
	}
	if p2.QuestionID == "" || p2.QuestionID == p1.QuestionID {
		t.Fatalf("expected distinct question IDs in same round, got q1=%q q2=%q", p1.QuestionID, p2.QuestionID)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) != 2 || events[0]["eventId"] == events[1]["eventId"] || events[0]["questionId"] == events[1]["questionId"] {
		t.Fatalf("expected 2 distinct question events, got %v", events)
	}
}

func TestRetest4948DynamicRuleRebuildAndClear(t *testing.T) {
	l, s, _ := loopFixture(t)
	l.svc.cfg.ServerURL = "http://127.0.0.1:9999"
	l.svc.cfg.DeviceID = "dev_c"
	s.BaseGoalPrompt = "# 协作议题：再支持定时导出\n\n## 文档正文\n每天导出"
	s.HasRules = true
	s.RuleRefs = []domain.CollabRuleRef{{ID: "r1", Version: 1, Title: "仅已核验", Content: "OLD_R1_ONLY_VERIFIED"}}
	s.RulesMarkdown = "## 本次生效的已批准规则\n- [r1@v1] 仅已核验：OLD_R1_ONLY_VERIFIED"

	var mu sync.Mutex
	var prompts []string
	var outcomePayloads []string
	l.run = func(_ context.Context, st CollabLoopState) (string, error) {
		mu.Lock()
		prompts = append(prompts, st.GoalPrompt)
		mu.Unlock()
		return "ok", nil
	}
	l.svc.API().http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(r.Body)
		}
		if strings.HasSuffix(r.URL.Path, "/loop-events") && strings.Contains(string(body), `"kind":"outcome"`) {
			mu.Lock()
			outcomePayloads = append(outcomePayloads, string(body))
			mu.Unlock()
		}
		return jsonResp(200, `{"ok":true}`), nil
	})
	if _, err := l.StartLoop(s); err != nil {
		t.Fatal(err)
	}
	loopIdle(t, l, "done")

	// Round 2: replace R1 with R2.
	_, err := l.ApplyRemoteCommand(t.Context(), domain.CollabCommand{
		ID: "c2", TopicID: "t", RequestID: "req2", Kind: "continue", TargetRound: 1, PayloadMarkdown: "按新规则重跑",
	}, commandMeta{
		HasRules:      true,
		RuleRefs:      []domain.CollabRuleRef{{ID: "r2", Version: 1, Title: "已核验且有授权", Content: "NEW_R2_VERIFIED_AUTH"}},
		RulesMarkdown: "## 本次生效的已批准规则\n- [r2@v1] 已核验且有授权：NEW_R2_VERIFIED_AUTH",
	})
	if err != nil {
		t.Fatal(err)
	}
	loopIdle(t, l, "done")

	// Round 3: revoke all rules (empty list with hasRules=true).
	_, err = l.ApplyRemoteCommand(t.Context(), domain.CollabCommand{
		ID: "c3", TopicID: "t", RequestID: "req3", Kind: "continue", TargetRound: 2, PayloadMarkdown: "全部撤销后重跑",
	}, commandMeta{HasRules: true, RuleRefs: []domain.CollabRuleRef{}, RulesMarkdown: ""})
	if err != nil {
		t.Fatal(err)
	}
	loopIdle(t, l, "done")

	mu.Lock()
	defer mu.Unlock()
	if len(prompts) != 3 {
		t.Fatalf("want 3 prompts, got %d", len(prompts))
	}
	if !strings.Contains(prompts[0], "OLD_R1_ONLY_VERIFIED") {
		t.Fatalf("round 1 missing R1: %s", prompts[0])
	}
	if strings.Contains(prompts[1], "OLD_R1_ONLY_VERIFIED") || !strings.Contains(prompts[1], "NEW_R2_VERIFIED_AUTH") {
		t.Fatalf("round 2 must swap R1 -> R2: %s", prompts[1])
	}
	if strings.Contains(prompts[2], "OLD_R1_ONLY_VERIFIED") || strings.Contains(prompts[2], "NEW_R2_VERIFIED_AUTH") {
		t.Fatalf("round 3 must clear all revoked rules: %s", prompts[2])
	}
	if len(outcomePayloads) == 3 && !strings.Contains(outcomePayloads[2], `"appliedRules":[]`) {
		t.Fatalf("round 3 outcome should emit non-nil empty appliedRules []: %s", outcomePayloads[2])
	}
}

func TestRetest4948DropRejectsWrongTargetDevice(t *testing.T) {
	l, s, _ := loopFixture(t)
	l.svc.cfg.DeviceID = "dev_a"
	h := NewServer(l.svc)
	req := httptest.NewRequest("POST", "/api/collab/topics/t/drop", strings.NewReader(`{"workspacePath":"`+s.WorkspacePath+`","targetDeviceId":"dev_c","wake":true}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "wrong_device") {
		t.Fatalf("expected 409 wrong_device, got %d %s", w.Code, w.Body.String())
	}
}
