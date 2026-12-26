package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestCloudHubDevicesUsageSessionsKnowledgeAndSharedKeys(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "test-secret-cloud-hub-2026-abcdef0123456789")
	defaultTenantStore.resetForTest(tmp)
	defaultGovStore.resetForTest(tmp)
	defaultSharedKBStore.resetForTest(tmp)

	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	owner, err := s.CreateLocalAccount("alice", "pass-123456", true)
	if err != nil {
		t.Fatal(err)
	}
	owner.ChineseName = "Alice"
	_ = s.PutUser(owner)

	teammate, err := s.CreateLocalAccount("bob", "pass-123456", false)
	if err != nil {
		t.Fatal(err)
	}
	teammate.ChineseName = "Bob"
	_ = s.PutUser(teammate)

	outsider, err := s.CreateLocalAccount("charlie", "pass-123456", false)
	if err != nil {
		t.Fatal(err)
	}
	outsider.ChineseName = "Charlie"
	_ = s.PutUser(outsider)

	proj := domain.Project{
		ID:      "proj_hub",
		Key:     "HUB",
		Name:    "Cloud Hub Test",
		OwnerID: owner.ID,
		Members: []domain.ProjectMember{
			{UserID: owner.ID, Role: "maintainer"},
			{UserID: teammate.ID, Role: "member"},
		},
	}
	if err := s.PutProject(proj); err != nil {
		t.Fatal(err)
	}
	defaultTenantStore.ensureLoaded()
	defaultTenantStore.mu.Lock()
	if def, exists := defaultTenantStore.state.Tenants[DefaultTenantID]; exists {
		def.Members = append(def.Members,
			TenantMember{UserID: owner.ID, Role: "owner"},
			TenantMember{UserID: teammate.ID, Role: "member"},
			TenantMember{UserID: outsider.ID, Role: "member"},
		)
		defaultTenantStore.state.Tenants[DefaultTenantID] = def
		defaultTenantStore.state.UserActiveTenant[owner.ID] = DefaultTenantID
		defaultTenantStore.state.UserActiveTenant[teammate.ID] = DefaultTenantID
		defaultTenantStore.state.UserActiveTenant[outsider.ID] = DefaultTenantID
	}
	defaultTenantStore.mu.Unlock()

	h := New(s, engine.New(s, runtime.NewManager(filepath.Join(tmp, "ws"))), tracker.NewService(), "", "")

	doJSON := func(method, path string, u domain.User, headers map[string]string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		req = authedRequest(t, req, u)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. Device heartbeat -> online -> rename -> revoke -> fail-closed
	hb := doJSON(http.MethodPost, "/api/v1/hub/devices/heartbeat", owner, nil, map[string]any{
		"deviceId":        "dev_mac_01",
		"deviceName":      "Alice MacBook",
		"deviceOs":        "darwin/arm64",
		"clientVersion":   "v0.2.0",
		"cliTools":        []string{"claude", "codex"},
		"activeWorktrees": 3,
		"activeSessions":  2,
	})
	if hb.Code != http.StatusOK {
		t.Fatalf("heartbeat failed: %d %s", hb.Code, hb.Body.String())
	}

	pairRec := doJSON(http.MethodPost, "/api/v1/hub/devices/pair-code", owner, nil, map[string]any{"label": "Second laptop"})
	if pairRec.Code != http.StatusCreated || !strings.Contains(pairRec.Body.String(), "WBP-") {
		t.Fatalf("pair-code failed: %d %s", pairRec.Code, pairRec.Body.String())
	}

	renRec := doJSON(http.MethodPatch, "/api/v1/hub/devices/dev_mac_01", owner, nil, map[string]any{"deviceName": "Alice Studio"})
	if renRec.Code != http.StatusOK || !strings.Contains(renRec.Body.String(), "Alice Studio") {
		t.Fatalf("rename device failed: %d %s", renRec.Code, renRec.Body.String())
	}

	// 2. Shared API Key Vault: team, selected_members, private
	const teamRawSecret = "sk-ant-TEAMSECRET9988776655"
	const bobRawSecret = "sk-proj-BOBONLY1122334455"
	const privRawSecret = "sk-priv-ALICEONLY5544332211"

	mkKey := func(payload map[string]any) string {
		rec := doJSON(http.MethodPost, "/api/v1/hub/keys", owner, nil, payload)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create key failed: %d %s", rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), teamRawSecret) || strings.Contains(rec.Body.String(), bobRawSecret) || strings.Contains(rec.Body.String(), privRawSecret) {
			t.Fatalf("raw secret leaked in create key response: %s", rec.Body.String())
		}
		var out struct {
			Key domain.SharedAPIKeyView `json:"key"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Key.ID
	}

	teamKeyID := mkKey(map[string]any{
		"label":           "Team Claude",
		"provider":        "anthropic",
		"secret":          teamRawSecret,
		"allowedModels":   []string{"claude-sonnet-4"},
		"shareScope":      "team",
		"dailyTokenLimit": 50000,
	})
	_ = mkKey(map[string]any{
		"label":         "Bob OpenAI",
		"provider":      "openai",
		"secret":        bobRawSecret,
		"shareScope":    "selected_members",
		"sharedUserIds": []int64{teammate.ID},
	})
	_ = mkKey(map[string]any{
		"label":      "Alice Private",
		"provider":   "google",
		"secret":     privRawSecret,
		"shareScope": "private",
	})

	// Bob sees Team Claude + Bob OpenAI (masked), NEVER Alice Private, NEVER raw secret
	bobKeys := doJSON(http.MethodGet, "/api/v1/hub/keys", teammate, nil, nil)
	if bobKeys.Code != http.StatusOK {
		t.Fatalf("bob list keys failed: %d %s", bobKeys.Code, bobKeys.Body.String())
	}
	if strings.Contains(bobKeys.Body.String(), teamRawSecret) || strings.Contains(bobKeys.Body.String(), bobRawSecret) || strings.Contains(bobKeys.Body.String(), "Alice Private") {
		t.Fatalf("bob keys visibility/redaction violated: %s", bobKeys.Body.String())
	}
	if !strings.Contains(bobKeys.Body.String(), "Team Claude") || !strings.Contains(bobKeys.Body.String(), "Bob OpenAI") {
		t.Fatalf("bob missing expected shared keys: %s", bobKeys.Body.String())
	}

	// Charlie sees only Team Claude, NOT Bob OpenAI or Alice Private
	charlieKeys := doJSON(http.MethodGet, "/api/v1/hub/keys", outsider, nil, nil)
	if strings.Contains(charlieKeys.Body.String(), "Bob OpenAI") || strings.Contains(charlieKeys.Body.String(), "Alice Private") {
		t.Fatalf("charlie should not see Bob-only or private key: %s", charlieKeys.Body.String())
	}

	// Non-owner cannot modify or revoke Alice's key
	if rec := doJSON(http.MethodPatch, "/api/v1/hub/keys/"+teamKeyID, teammate, nil, map[string]any{"status": "paused"}); rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner PATCH key expected 403, got %d", rec.Code)
	}
	if rec := doJSON(http.MethodDelete, "/api/v1/hub/keys/"+teamKeyID, teammate, nil, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner DELETE key expected 403, got %d", rec.Code)
	}

	// Runtime keys: owner's active device gets decrypted personal key; Bob gets managed metadata (NO plaintext)
	ownerRT := doJSON(http.MethodGet, "/api/v1/hub/devices/runtime-keys", owner, map[string]string{"X-Webuddy-Device-ID": "dev_mac_01"}, nil)
	if ownerRT.Code != http.StatusOK || !strings.Contains(ownerRT.Body.String(), teamRawSecret) || ownerRT.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("owner runtime-keys failed: code=%d cc=%q body=%s", ownerRT.Code, ownerRT.Header().Get("Cache-Control"), ownerRT.Body.String())
	}
	bobRT := doJSON(http.MethodGet, "/api/v1/hub/devices/runtime-keys", teammate, nil, nil)
	if bobRT.Code != http.StatusOK || strings.Contains(bobRT.Body.String(), teamRawSecret) || !strings.Contains(bobRT.Body.String(), `"borrowMode":"managed"`) {
		t.Fatalf("bob runtime-keys leaked secret or missing managed mode: code=%d body=%s", bobRT.Code, bobRT.Body.String())
	}

	// 3. Usage report (idempotent + shared key quota)
	rep := doJSON(http.MethodPost, "/api/v1/hub/usage/report", teammate, nil, map[string]any{
		"deviceId":   "dev_bob_01",
		"deviceName": "Bob Laptop",
		"events": []map[string]any{
			{"id": "ev_1", "model": "claude-sonnet-4", "provider": "anthropic", "keyId": teamKeyID, "inputTokens": 12000, "outputTokens": 3000, "cachedTokens": 4000, "title": "Feature A"},
			{"id": "ev_1", "model": "claude-sonnet-4", "provider": "anthropic", "keyId": teamKeyID, "inputTokens": 12000, "outputTokens": 3000, "title": "Feature A dup"},
		},
	})
	if rep.Code != http.StatusOK {
		t.Fatalf("usage report failed: %d %s", rep.Code, rep.Body.String())
	}
	var repOut struct {
		Recorded int `json:"recorded"`
		Skipped  int `json:"skipped"`
	}
	_ = json.Unmarshal(rep.Body.Bytes(), &repOut)
	if repOut.Recorded != 1 || repOut.Skipped != 1 {
		t.Fatalf("expected recorded=1 skipped=1, got %+v", repOut)
	}

	// Exceeding daily limit returns 429
	over := doJSON(http.MethodPost, "/api/v1/hub/usage/report", teammate, nil, map[string]any{
		"events": []map[string]any{
			{"id": "ev_over", "model": "claude-sonnet-4", "keyId": teamKeyID, "inputTokens": 40000, "outputTokens": 1000},
		},
	})
	if over.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 when exceeding shared key daily limit, got %d %s", over.Code, over.Body.String())
	}

	// 4. Quick dispatch & knowledge rule create + publish
	disp := doJSON(http.MethodPost, "/api/v1/hub/sessions/quick-dispatch", owner, nil, map[string]any{
		"projectId": proj.ID,
		"prompt":    "检查登录页响应速度并反馈报告",
	})
	if disp.Code != http.StatusCreated {
		t.Fatalf("quick-dispatch failed: %d %s", disp.Code, disp.Body.String())
	}
	sessList := doJSON(http.MethodGet, "/api/v1/hub/sessions?scope=team", owner, nil, nil)
	if sessList.Code != http.StatusOK || !strings.Contains(sessList.Body.String(), "检查登录页响应速度") {
		t.Fatalf("hub sessions missing dispatched item: %d %s", sessList.Code, sessList.Body.String())
	}

	ruleCreate := doJSON(http.MethodPost, "/api/v1/hub/knowledge/rules", owner, nil, map[string]any{
		"action":    "create",
		"projectId": proj.ID,
		"dimension": "safety",
		"title":     "禁止明文下发团队 Key",
		"rule":      "非归属成员仅允许使用托管模式，不得导出明文 API Key",
	})
	if ruleCreate.Code != http.StatusCreated {
		t.Fatalf("create rule failed: %d %s", ruleCreate.Code, ruleCreate.Body.String())
	}
	var rc struct {
		Atom domain.TasteAtom `json:"atom"`
	}
	_ = json.Unmarshal(ruleCreate.Body.Bytes(), &rc)
	if rec := doJSON(http.MethodPost, "/api/v1/hub/knowledge/rules", owner, nil, map[string]any{"action": "publish", "id": rc.Atom.ID}); rec.Code != http.StatusOK {
		t.Fatalf("publish rule failed: %d %s", rec.Code, rec.Body.String())
	}
	kb := doJSON(http.MethodGet, "/api/v1/hub/knowledge?q=明文", owner, nil, nil)
	if kb.Code != http.StatusOK || !strings.Contains(kb.Body.String(), "禁止明文下发团队 Key") {
		t.Fatalf("knowledge search missing published rule: %d %s", kb.Code, kb.Body.String())
	}

	// 5. Revoke device -> fail-closed 403 on heartbeat and runtime-keys
	if rec := doJSON(http.MethodDelete, "/api/v1/hub/devices/dev_mac_01", owner, nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("revoke device failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(http.MethodPost, "/api/v1/hub/devices/heartbeat", owner, nil, map[string]any{"deviceId": "dev_mac_01"}); rec.Code != http.StatusForbidden {
		t.Fatalf("revoked device heartbeat expected 403, got %d", rec.Code)
	}
	if rec := doJSON(http.MethodGet, "/api/v1/hub/devices/runtime-keys", owner, map[string]string{"X-Webuddy-Device-ID": "dev_mac_01"}, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("revoked device runtime-keys expected 403, got %d", rec.Code)
	}
}
