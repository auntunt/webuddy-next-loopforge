package companion

import (
	"bytes"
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
			QuestionID    string `json:"questionId"`
			HumanQuestion string `json:"humanQuestion"`
			StateVersion  int64  `json:"stateVersion"`
			GuardToken    string `json:"guardToken"`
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

	// Cancel waiting_human loop via HTTP using its live guardToken/stateVersion -> removes it from pending list & WaitingHumanCount drops to 0.
	guardBody, _ := json.Marshal(map[string]any{
		"expectedGuard":        listed.Loops[0].GuardToken,
		"expectedStateVersion": listed.Loops[0].StateVersion,
		"expectedLoopId":       listed.Loops[0].ID,
		"expectedRound":        listed.Loops[0].Round,
		"expectedStatus":       listed.Loops[0].Status,
		"expectedQuestionId":   listed.Loops[0].QuestionID,
	})
	cResp, err := http.Post(ts.URL+"/api/collab/topics/"+s.TopicID+"/loop/cancel", "application/json", bytes.NewReader(guardBody))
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

func TestRetestB4a45c57ContextSelectionUnavailableRedactionAndSplit(t *testing.T) {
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

	rulesStatus := 200
	svc.API().http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/api/rules" {
			if rulesStatus != 200 {
				return jsonResp(rulesStatus, `{"error":"upstream 500"}`), nil
			}
			return jsonResp(200, `{"ok":true,"rules":[]}`), nil
		}
		return jsonResp(200, `{"ok":true,"items":[]}`), nil
	})

	wt, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		RepoPath:  repoDir,
		Branch:    "wt-redact",
		ProjectID: "proj_redact",
		Title:     "Redact",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := UpsertTasteAtom(TasteAtom{
		ID:         "t_local",
		Dimension:  "coding_taste",
		SourceTool: "manual",
		Status:     "dismissed",
		Title:      "本地已忽略条目",
		Rule:       "LOCAL-DISMISSED-RULE",
	}); err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(NewServer(svc))
	defer ts.Close()

	postRaw := func(req MaterializeContextRequest) (int, []byte) {
		raw, _ := json.Marshal(req)
		resp, err := http.Post(ts.URL+"/api/context/materialize", "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		return resp.StatusCode, buf.Bytes()
	}

	// 1. Revoked remote rule must NOT leak SECRET-TITLE-888 / SECRET-BODY-999 and must serialize empty slice as [].
	code, body := postRaw(MaterializeContextRequest{
		WorktreeID:    wt.ID,
		ProjectID:     "proj_redact",
		SelectedKeys:  []string{"rule:r_secret"},
		VerifyCatalog: true,
		Snippets: []ContextSnippet{
			{ID: "r_secret", Source: "rule", Title: "SECRET-TITLE-888", Content: "SECRET-BODY-999"},
		},
	})
	bodyStr := string(body)
	if code != http.StatusConflict {
		t.Fatalf("expected 409 for revoked remote rule, got %d body=%s", code, bodyStr)
	}
	if strings.Contains(bodyStr, "SECRET-TITLE-888") || strings.Contains(bodyStr, "SECRET-BODY-999") {
		t.Fatalf("revoked remote title/body leaked in 409 response: %s", bodyStr)
	}
	if !strings.Contains(bodyStr, `"confirmedMissingKeys":["rule:r_secret"]`) || !strings.Contains(bodyStr, `"transientUnavailableKeys":[]`) {
		t.Fatalf("expected split keys with non-null JSON arrays, got: %s", bodyStr)
	}
	var revokedOut struct {
		Code         string   `json:"code"`
		MissingTitle []string `json:"missingTitles"`
		FileModified bool     `json:"fileModified"`
	}
	if err := json.Unmarshal(body, &revokedOut); err != nil {
		t.Fatal(err)
	}
	if revokedOut.Code != "context_selection_unavailable" || revokedOut.FileModified || len(revokedOut.MissingTitle) != 1 || revokedOut.MissingTitle[0] != "rule:r_secret" {
		t.Fatalf("unexpected revoked response payload: %+v", revokedOut)
	}

	// 2. Upstream 500 -> transientUnavailableKeys contains rule:r_temp, confirmedMissingKeys is empty [].
	rulesStatus = 500
	code, body = postRaw(MaterializeContextRequest{
		WorktreeID:    wt.ID,
		ProjectID:     "proj_redact",
		SelectedKeys:  []string{"rule:r_temp"},
		VerifyCatalog: true,
		Snippets:      []ContextSnippet{{ID: "r_temp", Source: "rule", Title: "Temp", Content: "Temp"}},
	})
	bodyStr = string(body)
	if code != http.StatusConflict {
		t.Fatalf("expected 409 for transient outage, got %d body=%s", code, bodyStr)
	}
	if !strings.Contains(bodyStr, `"confirmedMissingKeys":[]`) || !strings.Contains(bodyStr, `"transientUnavailableKeys":["rule:r_temp"]`) {
		t.Fatalf("expected transientUnavailableKeys split, got: %s", bodyStr)
	}

	// 3. Dismissed local taste keeps its safe local title in missingTitles.
	rulesStatus = 200
	code, body = postRaw(MaterializeContextRequest{
		WorktreeID:    wt.ID,
		ProjectID:     "proj_redact",
		SelectedKeys:  []string{"taste:t_local"},
		VerifyCatalog: true,
		Snippets:      []ContextSnippet{{ID: "t_local", Source: "taste", Title: "本地已忽略条目", Content: "LOCAL-DISMISSED-RULE"}},
	})
	if code != http.StatusConflict {
		t.Fatalf("expected 409 for dismissed taste, got %d body=%s", code, string(body))
	}
	var tasteOut struct {
		ConfirmedMissingKeys []string `json:"confirmedMissingKeys"`
		MissingTitles        []string `json:"missingTitles"`
	}
	if err := json.Unmarshal(body, &tasteOut); err != nil {
		t.Fatal(err)
	}
	if len(tasteOut.ConfirmedMissingKeys) != 1 || tasteOut.ConfirmedMissingKeys[0] != "taste:t_local" || len(tasteOut.MissingTitles) != 1 || tasteOut.MissingTitles[0] != "本地已忽略条目" {
		t.Fatalf("expected local taste title preserved, got %+v", tasteOut)
	}
}
