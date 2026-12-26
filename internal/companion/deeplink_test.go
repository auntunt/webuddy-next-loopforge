package companion

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseDeepLink(t *testing.T) {
	act, err := ParseDeepLink("webuddy://eject?ticketId=ISS-12&projectId=proj_1&reviewId=rev_9&branch=feat%2Ffix-1&baseBranch=main&tool=cursor&line=42&file=internal%2Fapp.go")
	if err != nil {
		t.Fatalf("ParseDeepLink failed: %v", err)
	}
	if act.Action != "eject" {
		t.Fatalf("expected action eject, got %q", act.Action)
	}
	if act.TicketID != "ISS-12" || act.ProjectID != "proj_1" || act.ReviewID != "rev_9" {
		t.Fatalf("unexpected IDs: %+v", act)
	}
	if act.Branch != "feat/fix-1" || act.BaseBranch != "main" {
		t.Fatalf("unexpected branches: %+v", act)
	}
	if act.Tool != "cursor" || act.Line != 42 || act.File != "internal/app.go" {
		t.Fatalf("unexpected editor target: %+v", act)
	}

	wakeAct, err := ParseDeepLink("webuddy://wake?path=%2Ftmp%2Fwt&tool=claude&terminal=true&prompt=fix+bug")
	if err != nil {
		t.Fatalf("ParseDeepLink wake failed: %v", err)
	}
	if wakeAct.Action != "wake" || wakeAct.Path != "/tmp/wt" || wakeAct.Tool != "claude" || !wakeAct.Terminal || wakeAct.Prompt != "fix bug" {
		t.Fatalf("unexpected wake action: %+v", wakeAct)
	}

	// Read-only topic locate link.
	topicAct, err := ParseDeepLink("webuddy://topic?topicId=ct_wexam_1&projectId=proj-wexam&server=http%3A%2F%2F127.0.0.1%3A18080")
	if err != nil {
		t.Fatalf("ParseDeepLink topic failed: %v", err)
	}
	if topicAct.Action != "topic" || !topicAct.ReadOnly || topicAct.TopicID != "ct_wexam_1" || topicAct.ProjectID != "proj-wexam" || topicAct.ServerURL != "http://127.0.0.1:18080" {
		t.Fatalf("unexpected topic action: %+v", topicAct)
	}

	// Pairing callback link: code parsed internally but NEVER serialized to JSON or left unredacted in Raw.
	pairAct, err := ParseDeepLink("webuddy://pair?code=WBP-ABCD-EFGH-2345&server=http%3A%2F%2F127.0.0.1%3A18080&topicId=ct_wexam_1")
	if err != nil {
		t.Fatalf("ParseDeepLink pair failed: %v", err)
	}
	if pairAct.Action != "pair" || !pairAct.ReadOnly || !pairAct.HasCode || pairAct.Code != "WBP-ABCD-EFGH-2345" || pairAct.TopicID != "ct_wexam_1" {
		t.Fatalf("unexpected pair action: %+v", pairAct)
	}
	if strings.Contains(pairAct.Raw, "WBP-ABCD-EFGH-2345") {
		t.Fatalf("DeepLinkAction.Raw leaked pairing code: %q", pairAct.Raw)
	}
	rawJSON, _ := json.Marshal(pairAct)
	if strings.Contains(string(rawJSON), "WBP-ABCD-EFGH-2345") {
		t.Fatalf("JSON serialization leaked pairing code: %s", string(rawJSON))
	}

	// Long-lived credential in URL MUST be rejected.
	if _, err := ParseDeepLink("webuddy://pair?token=afp_secret_long_lived&server=http://127.0.0.1:18080"); err == nil {
		t.Fatal("expected error when long-lived token is passed in webuddy:// URL")
	}
	if _, err := ParseDeepLink("webuddy://topic?projectId=proj-wexam"); err == nil {
		t.Fatal("expected error for topic deep link without topicId")
	}
	if _, err := ParseDeepLink("webuddy://pair?server=http://127.0.0.1:18080"); err == nil {
		t.Fatal("expected error for pair deep link without code")
	}
	if _, err := ParseDeepLink("https://example.com/eject"); err == nil {
		t.Fatal("expected error for non-webuddy scheme")
	}
	if _, err := ParseDeepLink("webuddy://unknown?x=1"); err == nil {
		t.Fatal("expected error for unknown action")
	}
}

func TestDeepLinkReadOnlyTopicAndPairingDoNotSpawnWorktreeOrPTY(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())

	const secretToken = "afp_verified_yimo_token_999"
	const pairCode = "WBP-YIMO-PAIR-2026"

	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "POST /api/onboarding/exchange":
			var body struct {
				Code string `json:"code"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Code != pairCode {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "code": "invite_invalid", "error": "邀请码无效"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":           true,
				"sessionToken": secretToken,
				"kind":         "pair",
				"user":         map[string]any{"id": 11, "loginName": "yimo", "chineseName": "伊默"},
				"team":         map[string]any{"id": "tenant-wexam", "name": "WExam 协作组"},
				"projects":     []map[string]any{{"id": "proj-wexam", "key": "WEXAM", "name": "WExam", "runnable": true}},
			})
		case "GET /api/onboarding/session":
			if r.Header.Get("Authorization") != "Bearer "+secretToken {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "code": "unauthorized"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":       true,
				"verified": true,
				"user":     map[string]any{"id": 11, "loginName": "yimo", "chineseName": "伊默"},
				"team":     map[string]any{"id": "tenant-wexam", "name": "WExam 协作组"},
				"projects": []map[string]any{{"id": "proj-wexam", "key": "WEXAM", "name": "WExam", "runnable": true}},
			})
		case "GET /api/v1/work-items/ct_wexam_1":
			if r.Header.Get("Authorization") != "Bearer "+secretToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"workItem": map[string]any{"id": "ct_wexam_1", "projectId": "proj-wexam", "title": "统一试考提示"},
			})
		case "GET /api/v1/work-items/ct_secret_other":
			if r.Header.Get("Authorization") != "Bearer "+secretToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"workItem": map[string]any{"id": "ct_secret_other", "projectId": "proj-other", "title": "未授权项目议题"},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer remote.Close()

	cfg := DefaultConfig()
	cfg.ServerURL = remote.URL
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Before pairing: read-only topic deep link returns requiresPairing=true, located=false, ZERO worktrees/PTYs!
	unpairedRes, err := DispatchDeepLink(context.Background(), svc, "webuddy://topic?topicId=ct_wexam_1&projectId=proj-wexam", false)
	if err != nil {
		t.Fatalf("unpaired topic deeplink should stash cleanly, got err=%v", err)
	}
	if unpairedRes.Action != "topic" || !unpairedRes.ReadOnly || !unpairedRes.RequiresPairing || unpairedRes.Located || unpairedRes.Verified {
		t.Fatalf("unexpected unpaired topic result: %+v", unpairedRes)
	}
	if len(svc.Worktrees.List(context.Background(), nil)) != 0 || len(svc.PTYs.List()) != 0 {
		t.Fatalf("read-only topic deep link MUST NOT create worktrees or PTYs")
	}

	// 2. Pairing callback: webuddy://pair exchanges short-lived code, verifies user/team/WExam, verifies attached topicId.
	pairRes, err := DispatchDeepLink(context.Background(), svc, "webuddy://pair?code="+pairCode+"&server="+remote.URL+"&topicId=ct_wexam_1&projectId=proj-wexam", false)
	if err != nil {
		t.Fatalf("pair deeplink failed: %v", err)
	}
	if pairRes.Action != "pair" || !pairRes.Paired || !pairRes.Verified || pairRes.TopicID != "ct_wexam_1" || pairRes.User == nil || pairRes.User.ChineseName != "伊默" {
		t.Fatalf("unexpected pair result: %+v", pairRes)
	}
	pairJSON, _ := json.Marshal(pairRes)
	if strings.Contains(string(pairJSON), secretToken) || strings.Contains(string(pairJSON), pairCode) {
		t.Fatalf("pair result leaked credentials: %s", string(pairJSON))
	}
	if len(svc.Worktrees.List(context.Background(), nil)) != 0 || len(svc.PTYs.List()) != 0 {
		t.Fatalf("pairing deep link MUST NOT create worktrees or PTYs")
	}

	// 3. After pairing: read-only topic link verifies membership and returns verified=true, located=false (UI marks located).
	okRes, err := DispatchDeepLink(context.Background(), svc, "webuddy://topic?topicId=ct_wexam_1&projectId=proj-wexam", false)
	if err != nil {
		t.Fatalf("verified topic deeplink failed: %v", err)
	}
	if !okRes.ReadOnly || !okRes.Verified || okRes.Located || okRes.TopicID != "ct_wexam_1" || okRes.ProjectID != "proj-wexam" {
		t.Fatalf("unexpected verified topic result: %+v", okRes)
	}
	if len(svc.Worktrees.List(context.Background(), nil)) != 0 || len(svc.PTYs.List()) != 0 {
		t.Fatalf("read-only topic deep link MUST NOT create worktrees or PTYs")
	}

	// 4. Project membership guard: topic in unauthorized project MUST be rejected!
	if _, err := DispatchDeepLink(context.Background(), svc, "webuddy://topic?topicId=ct_secret_other", false); err == nil {
		t.Fatal("expected forbidden error for topic outside user's accessible projects")
	}

	// 5. Project mismatch guard: topic in proj-wexam opened with projectId=proj-other MUST be rejected!
	if _, err := DispatchDeepLink(context.Background(), svc, "webuddy://topic?topicId=ct_wexam_1&projectId=proj-other", false); err == nil {
		t.Fatal("expected project mismatch error")
	}
}
