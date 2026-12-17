package companion

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRetestB4a45c57ListPendingLoopsAndCancelWaiting(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	l, s, _ := loopFixture(t)
	defer l.svc.PTYs.CloseAll()

	var runCount atomic.Int32
	l.run = func(_ context.Context, st CollabLoopState) (string, error) {
		if runCount.Add(1) == 1 {
			return "waiting_human: 空表时需要保留表头吗？", nil
		}
		return "done", nil
	}
	l.svc.API().http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return jsonResp(200, `{"ok":true}`), nil
	})

	if _, err := l.StartLoop(s); err != nil {
		t.Fatal(err)
	}
	st := loopIdle(t, l, "waiting_human")

	ts := httptest.NewServer(NewServer(l.svc))
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/collab/loops")
	if err != nil {
		t.Fatal(err)
	}
	var listed struct {
		OK    bool `json:"ok"`
		Loops []struct {
			ID            string `json:"id"`
			TopicID       string `json:"topicId"`
			Status        string `json:"status"`
			Round         int    `json:"round"`
			HumanQuestion string `json:"humanQuestion"`
		} `json:"loops"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&listed); err != nil {
		resp.Body.Close()
		t.Fatal(err)
	}
	resp.Body.Close()
	if !listed.OK || len(listed.Loops) != 1 || listed.Loops[0].ID != st.ID || listed.Loops[0].Status != "waiting_human" {
		t.Fatalf("unexpected pending loops response: %+v", listed)
	}

	// Ensure sensitive internal fields (goalPrompt, leaseId) are omitted from the list endpoint.
	rawResp, _ := http.Get(ts.URL + "/api/collab/loops")
	var rawMap map[string]any
	_ = json.NewDecoder(rawResp.Body).Decode(&rawMap)
	rawResp.Body.Close()
	rawBytes, _ := json.Marshal(rawMap)
	if strings.Contains(string(rawBytes), "goalPrompt") || strings.Contains(string(rawBytes), "leaseId") {
		t.Fatalf("expected goalPrompt/leaseId omitted from /api/collab/loops: %s", string(rawBytes))
	}

	// Cancel waiting_human loop via HTTP -> removes it from pending list & WaitingHumanCount drops to 0.
	cResp, err := http.Post(ts.URL+"/api/collab/topics/"+s.TopicID+"/loop/cancel", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	cResp.Body.Close()
	if cResp.StatusCode != http.StatusOK {
		t.Fatalf("cancel waiting_human returned %d", cResp.StatusCode)
	}
	if l.WaitingHumanCount() != 0 || l.NeedsSyncPoll() || len(l.ListPending()) != 0 {
		t.Fatalf("expected waiting_human loop cleared after cancel, waiting=%d poll=%v pending=%d", l.WaitingHumanCount(), l.NeedsSyncPoll(), len(l.ListPending()))
	}
}
