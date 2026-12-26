package companion

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCollabRetestCbd65fefWaitingLoopAssigneeEnrichment(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	l, s, _ := loopFixture(t)
	defer l.svc.PTYs.CloseAll()

	l.run = func(_ context.Context, st CollabLoopState) (string, error) {
		return "waiting_human: 请确认是否导出明细表", nil
	}

	var mode atomic.Int32 // 0 = forMe true (Alice), 1 = forMe false (Bob), 2 = server unreachable
	l.svc.API().http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/auth/current" {
			if mode.Load() == 2 {
				return nil, errors.New("connection refused")
			}
			return jsonResp(200, `{"id":101,"loginName":"alice"}`), nil
		}
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/api/v1/work-items/") {
			switch mode.Load() {
			case 0:
				return jsonResp(200, `{
					"workItem": {"id":"`+s.TopicID+`","title":"明细导出","assigneeName":"alice","assigneeUserId":101}
				}`), nil
			case 1:
				return jsonResp(200, `{
					"workItem": {"id":"`+s.TopicID+`","title":"明细导出","assigneeName":"bob","assigneeUserId":102}
				}`), nil
			default:
				return nil, errors.New("connection refused")
			}
		}
		return jsonResp(200, `{"ok":true}`), nil
	})

	s.Round = 1
	if _, err := l.StartLoop(s); err != nil {
		t.Fatal(err)
	}
	_ = loopIdle(t, l, "waiting_human")

	ts := httptest.NewServer(NewServer(l.svc))
	defer ts.Close()

	getLoops := func() []map[string]any {
		resp, err := http.Get(ts.URL + "/api/v1/loops")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("GET /api/v1/loops status=%d", resp.StatusCode)
		}
		var out struct {
			Loops []map[string]any `json:"loops"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out.Loops
	}

	// 1. forMe = true (owner/assignee)
	loops1 := getLoops()
	if len(loops1) != 1 || loops1[0]["assignee"] != "alice" || int(loops1[0]["assigneeUserId"].(float64)) != 101 || loops1[0]["forMe"] != true {
		t.Fatalf("expected assignee=alice, assigneeUserId=101, forMe=true, got %+v", loops1)
	}

	// 2. Reset ForMe/Assignee and verify forMe = false (collaborator)
	l.mu.Lock()
	for i := range l.states {
		l.states[i].Assignee, l.states[i].AssigneeUserID, l.states[i].ForMe = "", 0, nil
	}
	l.mu.Unlock()
	mode.Store(1)
	loops2 := getLoops()
	if len(loops2) != 1 || loops2[0]["assignee"] != "bob" || int(loops2[0]["assigneeUserId"].(float64)) != 102 || loops2[0]["forMe"] != false {
		t.Fatalf("expected assignee=bob, assigneeUserId=102, forMe=false, got %+v", loops2)
	}

	// 3. Server unreachable -> leaves forMe unset cleanly without erroring
	l.mu.Lock()
	for i := range l.states {
		l.states[i].Assignee, l.states[i].AssigneeUserID, l.states[i].ForMe = "", 0, nil
	}
	l.mu.Unlock()
	mode.Store(2)
	loops3 := getLoops()
	if len(loops3) != 1 {
		t.Fatalf("expected 1 loop when unreachable, got %+v", loops3)
	}
	if _, hasForMe := loops3[0]["forMe"]; hasForMe {
		t.Fatalf("expected forMe omitted when server unreachable, got %+v", loops3[0])
	}
}
