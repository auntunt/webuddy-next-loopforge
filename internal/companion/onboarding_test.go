package companion

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestOnboardingBlankTokenRejectedUnconfiguredAndPreservedWhenConnected(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())

	const validToken = "afp_existing_valid_session_tok"
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/onboarding/session" && r.Header.Get("Authorization") == "Bearer "+validToken {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":       true,
				"verified": true,
				"user":     map[string]any{"id": 11, "loginName": "yimo", "chineseName": "伊默"},
				"team":     map[string]any{"id": "team-1", "name": "WExam 协作组"},
				"projects": []map[string]any{{"id": "proj-wexam", "key": "WEXAM", "name": "WExam", "runnable": true}},
			})
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "code": "unauthorized", "error": "unauthorized"})
	}))
	defer remote.Close()

	cfg := DefaultConfig()
	cfg.ServerURL = remote.URL
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	h := NewServer(svc)

	// P0-1 BEFORE -> AFTER: Unconfigured client submitting blank apiToken or requireAuth=true MUST be rejected!
	body := localRequest(t, h, http.MethodPut, "/api/config", `{"serverUrl":"`+remote.URL+`","apiToken":""}`, http.StatusBadRequest)
	if !strings.Contains(body, "credential_required") {
		t.Fatalf("expected credential_required, got %s", body)
	}
	if svc.Config().HasAPIToken() {
		t.Fatal("unconfigured client must remain unconfigured after blank submit")
	}

	body2 := localRequest(t, h, http.MethodPut, "/api/config", `{"serverUrl":"`+remote.URL+`","requireAuth":true}`, http.StatusBadRequest)
	if !strings.Contains(body2, "credential_required") {
		t.Fatalf("expected credential_required for requireAuth=true without token, got %s", body2)
	}

	// Unconfigured client submitting blank invite code to /api/onboarding/join MUST be rejected!
	blankJoin := localRequest(t, h, http.MethodPost, "/api/onboarding/join", `{"serverUrl":"`+remote.URL+`","inviteCode":"   "}`, http.StatusBadRequest)
	if !strings.Contains(blankJoin, "invite_code_required") {
		t.Fatalf("expected invite_code_required, got %s", blankJoin)
	}

	// Now connect with a valid token (verified against remote).
	okSave := localRequest(t, h, http.MethodPut, "/api/config", `{"serverUrl":"`+remote.URL+`","apiToken":"`+validToken+`"}`, http.StatusOK)
	if !strings.Contains(okSave, `"verified":true`) || !svc.Config().HasAPIToken() {
		t.Fatalf("expected verified save, got %s", okSave)
	}

	// Already connected client submitting blank apiToken with another setting MUST preserve existing valid session!
	preserve := localRequest(t, h, http.MethodPut, "/api/config", `{"serverUrl":"`+remote.URL+`","apiToken":"","repoPaths":{"repo-wexam":"/tmp/wexam"}}`, http.StatusOK)
	if !strings.Contains(preserve, `"tokenConfigured":true`) {
		t.Fatalf("expected tokenConfigured=true after blank token save on connected client, got %s", preserve)
	}
	if svc.Config().APIToken != validToken {
		t.Fatalf("expected existing valid APIToken preserved, got %q", svc.Config().APIToken)
	}
}

func TestOnboardingInviteJoinRequiresReadBackAndHandlesErrors(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())

	const sessionTok = "afp_yimo_desktop_session_abc"
	var used atomic.Bool
	var failReadBack atomic.Bool

	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "POST /api/onboarding/exchange":
			var body struct {
				Code string `json:"code"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			switch body.Code {
			case "WB-EXPIRED":
				w.WriteHeader(http.StatusGone)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "code": "invite_expired", "error": "该邀请码已过期"})
			case "WB-REVOKED":
				w.WriteHeader(http.StatusGone)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "code": "invite_revoked", "error": "该邀请码已取消"})
			case "WB-VALID-YIMO":
				if failReadBack.Load() {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"ok":           true,
						"sessionToken": "afp_unverified_tok",
					})
					return
				}
				if used.Swap(true) {
					w.WriteHeader(http.StatusConflict)
					_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "code": "invite_already_used", "error": "该邀请码已被使用"})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":           true,
					"sessionToken": sessionTok,
					"kind":         "invite",
					"user":         map[string]any{"id": 11, "loginName": "yimo", "chineseName": "伊默"},
					"team":         map[string]any{"id": "team-wexam", "name": "WExam 协作组"},
					"projects":     []map[string]any{{"id": "proj-wexam", "key": "WEXAM", "name": "WExam", "runnable": true, "hasRepository": true, "onlineRunners": 1}},
				})
			default:
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "code": "invite_invalid", "error": "邀请码无效"})
			}
		case "GET /api/onboarding/session":
			if failReadBack.Load() {
				w.WriteHeader(http.StatusOK)
				// Missing team & guest user -> MUST NOT be accepted as joined!
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "verified": false, "user": map[string]any{"isGuest": true}})
				return
			}
			if r.Header.Get("Authorization") != "Bearer "+sessionTok {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":       true,
				"verified": true,
				"user":     map[string]any{"id": 11, "loginName": "yimo", "chineseName": "伊默"},
				"team":     map[string]any{"id": "team-wexam", "name": "WExam 协作组", "role": "member", "memberCount": 3},
				"projects": []map[string]any{{"id": "proj-wexam", "key": "WEXAM", "name": "WExam", "runnable": true, "hasRepository": true, "onlineRunners": 1}},
				"devices":  map[string]any{"onlineCount": 1, "dutyOnlineCount": 1},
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
	h := NewServer(svc)

	// 1. Expired, revoked, invalid, and unreachable server return structured errors without modifying config.
	if out := localRequest(t, h, http.MethodPost, "/api/onboarding/join", `{"serverUrl":"`+remote.URL+`","inviteCode":"WB-EXPIRED"}`, http.StatusGone); !strings.Contains(out, "invite_expired") {
		t.Fatalf("expected invite_expired, got %s", out)
	}
	if out := localRequest(t, h, http.MethodPost, "/api/onboarding/join", `{"serverUrl":"`+remote.URL+`","inviteCode":"WB-REVOKED"}`, http.StatusGone); !strings.Contains(out, "invite_revoked") {
		t.Fatalf("expected invite_revoked, got %s", out)
	}
	if out := localRequest(t, h, http.MethodPost, "/api/onboarding/join", `{"serverUrl":"http://127.0.0.1:1","inviteCode":"WB-VALID-YIMO"}`, http.StatusBadGateway); !strings.Contains(out, "server_unreachable") {
		t.Fatalf("expected server_unreachable, got %s", out)
	}
	if svc.Config().HasAPIToken() {
		t.Fatal("failed joins must never save a token")
	}

	// 2. Exchange returns token, but server read-back fails verification -> MUST NOT save token or report joined!
	failReadBack.Store(true)
	if out := localRequest(t, h, http.MethodPost, "/api/onboarding/join", `{"serverUrl":"`+remote.URL+`","inviteCode":"WB-VALID-YIMO"}`, http.StatusUnauthorized); !strings.Contains(out, "verification_incomplete") {
		t.Fatalf("expected verification_incomplete when read-back fails, got %s", out)
	}
	if svc.Config().HasAPIToken() {
		t.Fatal("unverified read-back must never persist token")
	}
	failReadBack.Store(false)

	// 3. Valid join with full read-back succeeds, separates teamConnected / deviceOnline / runnableProjectCount, and NEVER leaks sessionToken.
	joinedBody := localRequest(t, h, http.MethodPost, "/api/onboarding/join", `{"serverUrl":"`+remote.URL+`","inviteCode":"WB-VALID-YIMO"}`, http.StatusOK)
	if strings.Contains(joinedBody, sessionTok) {
		t.Fatalf("companion join response must never leak raw sessionToken: %s", joinedBody)
	}
	var joined OnboardingJoinResult
	if err := json.Unmarshal([]byte(joinedBody), &joined); err != nil {
		t.Fatal(err)
	}
	if !joined.Joined || joined.User == nil || joined.User.ChineseName != "伊默" || joined.Team == nil || joined.Team.Name != "WExam 协作组" {
		t.Fatalf("unexpected join result: %+v", joined)
	}
	if len(joined.Projects) != 1 || joined.Projects[0].Name != "WExam" || !joined.Projects[0].Runnable {
		t.Fatalf("expected WExam project runnable, got %+v", joined.Projects)
	}
	if !joined.Status.TeamConnected || !joined.Status.DeviceOnline || joined.Status.RunnableProjectCount != 1 || joined.Status.LocalExecutionEnabled {
		t.Fatalf("expected teamConnected=true deviceOnline=true runnableProjectCount=1 localExecutionEnabled=false, got %+v", joined.Status)
	}

	// 4. Duplicate reuse returns 409 invite_already_used while keeping the previously saved valid session intact.
	if dup := localRequest(t, h, http.MethodPost, "/api/onboarding/join", `{"serverUrl":"`+remote.URL+`","inviteCode":"WB-VALID-YIMO"}`, http.StatusConflict); !strings.Contains(dup, "invite_already_used") {
		t.Fatalf("expected invite_already_used, got %s", dup)
	}
	if svc.Config().APIToken != sessionTok {
		t.Fatal("reused invite error must preserve existing valid session")
	}

	// 5. GET /api/onboarding/status reflects live separated states.
	stBody := localRequest(t, h, http.MethodGet, "/api/onboarding/status", "", http.StatusOK)
	var st OnboardingStatus
	if err := json.Unmarshal([]byte(stBody), &st); err != nil {
		t.Fatal(err)
	}
	if !st.TeamConnected || !st.DeviceOnline || st.RunnableProjectCount != 1 || st.Team == nil || st.Team.Name != "WExam 协作组" {
		t.Fatalf("unexpected onboarding status: %+v", st)
	}
}
