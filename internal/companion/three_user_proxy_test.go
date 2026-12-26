package companion

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCompanionThreeUserProxyRoutes(t *testing.T) {
	seen := map[string]string{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen[r.Method+" "+r.URL.Path] = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/work-items/smart-entry":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "workItem": map[string]any{"id": "wi_1"}})
		case "/api/v1/work-items/wi_1/candidates/cand_1/confirm-challenge":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "nonce": "nonce_1", "treeSha": "tree_1"})
		case "/api/v1/work-items/wi_1/candidates/cand_1/reviews":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "review": map[string]any{"id": "rev_1", "verdict": "approved"}})
		case "/api/v1/work-items/wi_1/candidates/cand_1/signoffs":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "signoff": map[string]any{"id": "sig_1", "stage": "tech_ready"}})
		case "/api/projects/proj_1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":      "proj_1",
				"name":    "Orders",
				"ownerId": 1,
				"members": []map[string]any{{"userId": 2, "role": "member"}, {"userId": 3, "role": "viewer"}},
			})
		case "/api/users":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 1, "loginName": "zhouyue", "chineseName": "周悦"},
				{"id": 2, "loginName": "linxi", "chineseName": "林溪"},
				{"id": 3, "loginName": "suning", "chineseName": "苏宁"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	home := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", home)
	cfg := DefaultConfig()
	cfg.ServerURL = upstream.URL
	cfg.APIToken = "tok_test_proxy"
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	h := NewServer(svc)

	cases := []struct {
		method string
		path   string
		body   string
		want   int
		upKey  string
	}{
		{http.MethodPost, "/api/v1/work-items/smart-entry", `{"projectId":"proj_1","input":"Need API"}`, http.StatusCreated, "POST /api/v1/work-items/smart-entry"},
		{http.MethodPost, "/api/v1/work-items/wi_1/candidates/cand_1/confirm-challenge", `{"action":"review_approve"}`, http.StatusCreated, "POST /api/v1/work-items/wi_1/candidates/cand_1/confirm-challenge"},
		{http.MethodPost, "/api/v1/work-items/wi_1/candidates/cand_1/reviews", `{"verdict":"approved","challengeNonce":"nonce_1"}`, http.StatusCreated, "POST /api/v1/work-items/wi_1/candidates/cand_1/reviews"},
		{http.MethodPost, "/api/v1/work-items/wi_1/candidates/cand_1/signoffs", `{"stage":"tech_ready","challengeNonce":"nonce_1"}`, http.StatusCreated, "POST /api/v1/work-items/wi_1/candidates/cand_1/signoffs"},
		{http.MethodGet, "/api/v1/projects/proj_1/members", "", http.StatusOK, "GET /api/projects/proj_1"},
	}

	for _, tc := range cases {
		var bodyBuf *bytes.Reader
		if tc.body != "" {
			bodyBuf = bytes.NewReader([]byte(tc.body))
		} else {
			bodyBuf = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(tc.method, tc.path, bodyBuf)
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("%s %s: status=%d want=%d body=%s", tc.method, tc.path, rec.Code, tc.want, rec.Body.String())
		}
		if seen[tc.upKey] != "Bearer tok_test_proxy" {
			t.Fatalf("%s did not forward bearer token to %s (got %q)", tc.path, tc.upKey, seen[tc.upKey])
		}
	}
}
