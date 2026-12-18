package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestCollabRetestCbd65fefP1ADeviceOwnershipAndDraftTopic(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "retest-cbd65fef-p1a-secret")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())
	t.Setenv("WEBUDDY_TEAM_KB_DIR", t.TempDir())
	t.Setenv("AGENTFLOW_MCP_V2_STORE", filepath.Join(t.TempDir(), "mcp_v2.json"))
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())

	origTenant := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenant })

	origKB := defaultSharedKBStore
	defaultSharedKBStore = &sharedKBStore{path: filepath.Join(t.TempDir(), "shared_kb.json")}
	t.Cleanup(func() { defaultSharedKBStore = origKB })

	origMCP := defaultMCPv2Store
	defaultMCPv2Store = &sharedContextStore{entries: map[string]sharedContextEntry{}}
	t.Cleanup(func() { defaultMCPv2Store = origMCP })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	srv := NewWithNotifications(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "", notification.New(store))

	reg := func(login, name string) (domain.User, *http.Cookie) {
		b, _ := json.Marshal(map[string]any{"login": login, "password": "test-password-12345", "name": name})
		req := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", bytes.NewReader(b))
		req.RemoteAddr = "10.99.0.1:12345"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("register: %d %s", w.Code, w.Body.String())
		}
		var out struct {
			User domain.User `json:"user"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		for _, ck := range w.Result().Cookies() {
			if ck.Name == authCookieName {
				return out.User, ck
			}
		}
		t.Fatalf("missing session cookie")
		return domain.User{}, nil
	}

	adminUser, ckAdmin := reg("alice_p1a", "甲")
	bobUser, ckBob := reg("bob_p1a", "乙")
	carolUser, ckCarol := reg("carol_p1a", "丙")

	_ = ckAdmin
	if err := store.PutProject(domain.Project{
		ID:      "proj-p",
		Key:     "EXP",
		Name:    "项目 P",
		OwnerID: adminUser.ID,
		Members: []domain.ProjectMember{
			{UserID: adminUser.ID, Role: "maintainer"},
			{UserID: bobUser.ID, Role: "developer"},
			{UserID: carolUser.ID, Role: "developer"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	for _, dev := range []domain.CollabDevice{
		{ID: "dev_carol", OwnerUserID: carolUser.ID, OwnerName: "丙", Name: "设备 C", OS: "darwin", Arch: "arm64", Tools: []string{"codex"}, Status: "online", LastSeenAt: now},
		{ID: "dev_unknown", OwnerUserID: 0, OwnerName: "", Name: "未归属设备", OS: "linux", Arch: "amd64", Tools: []string{"claude"}, Status: "online", LastSeenAt: now},
	} {
		if _, err := store.UpsertCollabDevice(dev); err != nil {
			t.Fatal(err)
		}
	}

	getDevices := func(ck *http.Cookie) map[string]any {
		req := httptest.NewRequest(http.MethodGet, "http://example.com/api/collab/devices", nil)
		req.AddCookie(ck)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("GET /api/collab/devices: %d %s", w.Code, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// Bob (non-admin, no personal device): ownedByMe must be false for BOTH dev_carol and dev_unknown.
	bobDevs := getDevices(ckBob)
	if int(bobDevs["ownOnlineCount"].(float64)) != 0 {
		t.Fatalf("expected Bob ownOnlineCount=0, got %v", bobDevs["ownOnlineCount"])
	}
	for _, raw := range bobDevs["devices"].([]any) {
		row := raw.(map[string]any)
		if row["role"] == "companion" && row["ownedByMe"] == true {
			t.Fatalf("expected Bob ownedByMe=false for device %v", row["id"])
		}
	}

	// Carol: ownedByMe must be true ONLY for dev_carol, NEVER for dev_unknown (OwnerUserID==0).
	carolDevs := getDevices(ckCarol)
	if int(carolDevs["ownOnlineCount"].(float64)) != 1 {
		t.Fatalf("expected Carol ownOnlineCount=1, got %v", carolDevs["ownOnlineCount"])
	}
	for _, raw := range carolDevs["devices"].([]any) {
		row := raw.(map[string]any)
		switch row["id"] {
		case "dev_carol":
			if row["ownedByMe"] != true || row["canDispatch"] != true {
				t.Fatalf("expected dev_carol ownedByMe=true & canDispatch=true for Carol, got %+v", row)
			}
		case "dev_unknown":
			if row["ownedByMe"] == true {
				t.Fatalf("unknown-owner device must NOT be marked ownedByMe=true, got %+v", row)
			}
		}
	}

	// POST /api/collab/topics with initial docMarkdown preserves carried home draft on creation.
	body, _ := json.Marshal(map[string]any{
		"title":       "本周订单导出",
		"projectId":   "proj-p",
		"docMarkdown": "请按团队规则导出本周订单，保留表头。",
	})
	req := httptest.NewRequest(http.MethodPost, "http://example.com/api/collab/topics", bytes.NewReader(body))
	req.AddCookie(ckBob)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://example.com")
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	if w.Code != 201 {
		t.Fatalf("POST /api/collab/topics: %d %s", w.Code, w.Body.String())
	}
	var created domain.CollabTopic
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.DocMarkdown != "请按团队规则导出本周订单，保留表头。" {
		t.Fatalf("expected initial docMarkdown preserved, got %q", created.DocMarkdown)
	}
}


func TestCollabRetestCbd65fefP2AQuestionOwnership(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "retest-cbd65fef-p2a-secret")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())
	t.Setenv("WEBUDDY_TEAM_KB_DIR", t.TempDir())
	t.Setenv("AGENTFLOW_MCP_V2_STORE", filepath.Join(t.TempDir(), "mcp_v2.json"))
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())

	origTenant := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenant })
	origKB := defaultSharedKBStore
	defaultSharedKBStore = &sharedKBStore{path: filepath.Join(t.TempDir(), "shared_kb.json")}
	t.Cleanup(func() { defaultSharedKBStore = origKB })
	origMCP := defaultMCPv2Store
	defaultMCPv2Store = &sharedContextStore{entries: map[string]sharedContextEntry{}}
	t.Cleanup(func() { defaultMCPv2Store = origMCP })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	srv := NewWithNotifications(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "", notification.New(store))

	regIdx := 0
	reg := func(login, name string) (domain.User, *http.Cookie) {
		regIdx++
		b, _ := json.Marshal(map[string]any{"login": login, "password": "test-password-12345", "name": name})
		req := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", bytes.NewReader(b))
		req.RemoteAddr = fmt.Sprintf("10.99.0.%d:12345", regIdx)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("register %s: %d %s", login, w.Code, w.Body.String())
		}
		var out struct {
			User domain.User `json:"user"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		for _, ck := range w.Result().Cookies() {
			if ck.Name == authCookieName {
				return out.User, ck
			}
		}
		t.Fatalf("missing cookie for %s", login)
		return domain.User{}, nil
	}

	uAlice, ckAlice := reg("alice", "甲")
	uBob, ckBob := reg("bob", "乙")
	_ = store.PutProject(domain.Project{
		ID: "proj-p", Name: "P", OwnerID: uAlice.ID, Members: []domain.ProjectMember{{UserID: uBob.ID, Role: "writer"}},
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	})
	_, _ = store.CreateCollabTopic(domain.CollabTopic{
		ID: "ct-p2a", ProjectID: "proj-p", Title: "确认归属", Status: "active",
		ActiveRound: 1, CreatedBy: uAlice.LoginName, UpdatedBy: uAlice.LoginName,
	})
	qMeta, _ := json.Marshal(domain.CollabBlockingQuestion{
		QuestionID: "q-p2a-1", Round: 1, Prompt: "导出包含周末吗？", Assignee: uAlice.LoginName, Status: "open",
	})
	_, _ = store.CreateCollabEntry(domain.CollabEntry{
		ID: "ce-q-1", TopicID: "ct-p2a", Kind: "comment", Stance: "question", AuthorKind: "ai", MetaJSON: string(qMeta),
	})

	getDetail := func(ck *http.Cookie) map[string]any {
		req := httptest.NewRequest(http.MethodGet, "http://example.com/api/collab/topics/ct-p2a", nil)
		req.AddCookie(ck)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("GET detail: %d %s", w.Code, w.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}

	dAlice := getDetail(ckAlice)
	qAlice := dAlice["questions"].([]any)[0].(map[string]any)
	if qAlice["forMe"] != true || int64(qAlice["assigneeUserId"].(float64)) != uAlice.ID {
		t.Fatalf("expected Alice forMe=true & assigneeUserId=%d, got %+v", uAlice.ID, qAlice)
	}

	dBob := getDetail(ckBob)
	qBob := dBob["questions"].([]any)[0].(map[string]any)
	if qBob["forMe"] != false || int64(qBob["assigneeUserId"].(float64)) != uAlice.ID {
		t.Fatalf("expected Bob forMe=false & assigneeUserId=%d, got %+v", uAlice.ID, qBob)
	}

	// Bob proxy-replies -> RepliedByUserID must record uBob.ID
	repBody, _ := json.Marshal(map[string]any{"reply": "包含周末", "requestId": "rep-bob-1"})
	reqRep := httptest.NewRequest(http.MethodPost, "http://example.com/api/collab/topics/ct-p2a/questions/q-p2a-1/reply", bytes.NewReader(repBody))
	reqRep.AddCookie(ckBob)
	reqRep.Header.Set("Content-Type", "application/json")
	reqRep.Header.Set("Origin", "http://example.com")
	wRep := httptest.NewRecorder()
	srv.ServeHTTP(wRep, reqRep)
	if wRep.Code != http.StatusOK && wRep.Code != http.StatusCreated {
		t.Fatalf("POST reply: %d %s", wRep.Code, wRep.Body.String())
	}
	dAfter := getDetail(ckBob)
	qAfter := dAfter["questions"].([]any)[0].(map[string]any)
	if int64(qAfter["repliedByUserId"].(float64)) != uBob.ID {
		t.Fatalf("expected repliedByUserId=%d, got %+v", uBob.ID, qAfter)
	}

	// Verify loop-events ingestion on SQLite with lookupUserIDByNameIn(tx, ...) does NOT deadlock tx pool.
	runEv, _ := store.CreateCollabDispatchRun(domain.CollabDispatchRun{
		ID: "run-p2a-ingest", TopicID: "ct-p2a", RequestID: "req-p2a-ingest", Round: 1,
		TargetDevice: "dev-alice", TargetDeviceName: "Alice Mac", Status: "running",
		CreatedBy: uAlice.LoginName, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	})
	tokReqBody, _ := json.Marshal(map[string]any{"name": "p2a-ingest-dev", "expiresInDays": 1})
	tokReq := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/tokens", bytes.NewReader(tokReqBody))
	tokReq.AddCookie(ckAlice)
	tokReq.Header.Set("Content-Type", "application/json")
	tokReq.Header.Set("Origin", "http://example.com")
	tokW := httptest.NewRecorder()
	srv.ServeHTTP(tokW, tokReq)
	var tokOut struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(tokW.Body.Bytes(), &tokOut)
	if tokOut.Token == "" {
		t.Fatalf("failed to create PAT token: %d %s", tokW.Code, tokW.Body.String())
	}

	evBody, _ := json.Marshal(map[string]any{
		"eventId":    "ev-p2a-q2",
		"runId":      runEv.ID,
		"round":      1,
		"kind":       "question",
		"status":     "waiting_human",
		"questionId": "q-p2a-2",
		"question":   "是否同时导出明细表？",
		"assignee":   uAlice.LoginName,
		"tool":       "claude",
	})
	evCh := make(chan int, 1)
	go func() {
		reqEv := httptest.NewRequest(http.MethodPost, "http://example.com/api/collab/topics/ct-p2a/loop-events", bytes.NewReader(evBody))
		reqEv.Header.Set("Authorization", "Bearer "+tokOut.Token)
		reqEv.Header.Set("Content-Type", "application/json")
		wEv := httptest.NewRecorder()
		srv.ServeHTTP(wEv, reqEv)
		evCh <- wEv.Code
	}()
	select {
	case code := <-evCh:
		if code != 200 {
			t.Fatalf("POST loop-events expected 200, got %d", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("POST loop-events timed out (SQLite transaction deadlock)")
	}
	dIngestedA := getDetail(ckAlice)
	q2Alice := dIngestedA["questions"].([]any)[1].(map[string]any)
	if q2Alice["questionId"] != "q-p2a-2" || q2Alice["forMe"] != true || int64(q2Alice["assigneeUserId"].(float64)) != uAlice.ID {
		t.Fatalf("expected Alice q-p2a-2 forMe=true & assigneeUserId=%d, got %+v", uAlice.ID, q2Alice)
	}
	dIngestedB := getDetail(ckBob)
	q2Bob := dIngestedB["questions"].([]any)[1].(map[string]any)
	if q2Bob["forMe"] != false || int64(q2Bob["assigneeUserId"].(float64)) != uAlice.ID {
		t.Fatalf("expected Bob q-p2a-2 forMe=false & assigneeUserId=%d, got %+v", uAlice.ID, q2Bob)
	}
}
