package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandleDeepLinkBuffersColdStartAndRedactsCredentials(t *testing.T) {
	const rawPairCode = "WBP-COLD-START-9988"
	const rawSecretTok = "afp_must_never_leak_to_ui"

	bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/health":
			_ = json.NewEncoder(w).Encode(map[string]any{"service": "webuddy-companion", "ok": true})
		case "/api/deeplink":
			var body struct {
				URL string `json:"url"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if strings.Contains(body.URL, "webuddy://topic") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"action":          "topic",
					"readOnly":        true,
					"topicId":         "ct_wexam_1",
					"projectId":       "proj-wexam",
					"requiresPairing": true,
					"located":         false,
					"message":         "请先加入团队",
				})
				return
			}
			if strings.Contains(strings.ToLower(body.URL), "expired") {
				w.WriteHeader(http.StatusGone)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":    false,
					"code":  "invite_expired",
					"error": "该邀请码已过期",
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"action":       "pair",
				"readOnly":     true,
				"paired":       true,
				"topicId":      "ct_wexam_1",
				"verified":     true,
				"sessionToken": rawSecretTok, // Defensive check: desktop bridge strips any secret key.
				"code":         rawPairCode,  // Defensive check: desktop bridge strips raw WB-/WBP- code.
				"message":      "已加入团队",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer bridge.Close()

	app := NewApp()
	app.bridgeURL = bridge.URL

	// 1. Cold-start read-only topic deep link arrives before frontend is ready -> buffered, never dropped!
	if err := app.HandleDeepLink("webuddy://topic?topicId=ct_wexam_1&projectId=proj-wexam"); err != nil {
		t.Fatalf("HandleDeepLink topic failed: %v", err)
	}
	// 2. Cold-start pairing callback with defensive credential keys -> buffered AND redacted!
	if err := app.HandleDeepLink("webuddy://pair?code=" + rawPairCode + "&server=http://127.0.0.1:18080&topicId=ct_wexam_1"); err != nil {
		t.Fatalf("HandleDeepLink pair failed: %v", err)
	}
	// 3. Cold-start expired pairing callback -> returns error AND buffers structured retryable payload!
	if err := app.HandleDeepLink("webuddy://pair?code=WBP-EXPIRED-0001&server=http://127.0.0.1:18080"); err == nil {
		t.Fatal("expected error for expired pairing link")
	}

	drained := app.ConsumePendingDeepLinks()
	if len(drained) != 3 {
		t.Fatalf("expected 3 buffered cold-start deep links, got %d: %+v", len(drained), drained)
	}
	if drained[0]["action"] != "topic" || drained[0]["topicId"] != "ct_wexam_1" || drained[0]["requiresPairing"] != true {
		t.Fatalf("unexpected first buffered event: %+v", drained[0])
	}
	rawJSON, _ := json.Marshal(drained)
	if strings.Contains(string(rawJSON), rawPairCode) || strings.Contains(string(rawJSON), rawSecretTok) {
		t.Fatalf("buffered deep-link events leaked credentials: %s", string(rawJSON))
	}
	if drained[2]["ok"] != false || drained[2]["code"] != "invite_expired" || drained[2]["action"] != "pair" {
		t.Fatalf("unexpected error deep-link payload: %+v", drained[2])
	}

	// Consuming again returns empty slice (each deep link delivered ONCE!).
	if again := app.ConsumePendingDeepLinks(); len(again) != 0 {
		t.Fatalf("expected empty queue after consume, got %+v", again)
	}
}
