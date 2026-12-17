package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestCollabRetest24265a7cRegressions(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "retest-24265a7c-unit-secret")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())
	t.Setenv("WEBUDDY_TEAM_KB_DIR", t.TempDir())
	t.Setenv("AGENTFLOW_MCP_V2_STORE", filepath.Join(t.TempDir(), "mcp_v2.json"))
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())

	origTenant := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenant })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	srv := New(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "")

	regIdx := 0
	register := func(login, name string) (domain.User, *http.Cookie) {
		regIdx++
		body, _ := json.Marshal(map[string]any{"login": login, "password": "test-password-12345", "name": name})
		req := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", bytes.NewReader(body))
		req.RemoteAddr = fmt.Sprintf("10.97.0.%d:12345", regIdx)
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
		t.Fatalf("missing auth cookie for %s", login)
		return out.User, nil
	}
	callRaw := func(ck *http.Cookie, method, p string, payload any) (int, map[string]any, string) {
		var rdr *bytes.Reader
		if payload != nil {
			b, _ := json.Marshal(payload)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, "http://example.com"+p, rdr)
		req.Header.Set("Origin", "http://example.com")
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if ck != nil {
			req.AddCookie(ck)
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out, w.Body.String()
	}
	mustCall := func(tb testing.TB, ck *http.Cookie, method, p string, payload any, want int) map[string]any {
		tb.Helper()
		code, out, raw := callRaw(ck, method, p, payload)
		if code != want {
			tb.Fatalf("%s %s: got %d want %d body=%s", method, p, code, want, raw)
		}
		return out
	}

	alice, ckAlice := register("alice-242", "甲")
	bob, ckBob := register("bob-242", "乙")
	tid := defaultTenantStore.activeTenantForUser(alice.ID, true)
	_ = defaultTenantStore.upsertMember(tid, alice.ID, "owner")
	_ = defaultTenantStore.upsertMember(tid, bob.ID, "member")
	defaultTenantStore.mu.Lock()
	defaultTenantStore.state.UserActiveTenant[alice.ID] = tid
	defaultTenantStore.state.UserActiveTenant[bob.ID] = tid
	defaultTenantStore.mu.Unlock()
	if err := store.PutProject(domain.Project{
		ID: "proj-p", Key: "EXP", Name: "导出项目", OwnerID: alice.ID, DefaultRepositoryID: "repo-p",
		Members: []domain.ProjectMember{{UserID: bob.ID, Role: "writer"}},
	}); err != nil {
		t.Fatalf("PutProject: %v", err)
	}
	mustCall(t, ckAlice, http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{
		"deviceId": "dev_a", "name": "A", "tools": []string{"claude", "codex"},
	}, 200)

	setupAcceptedV1 := func(tb testing.TB, tag string) (string, domain.CollabTopic) {
		tb.Helper()
		top := mustCall(tb, ckBob, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": tag, "projectId": "proj-p", "docMarkdown": "请导出 result.csv",
		}, 201)
		id := top["id"].(string)
		mustCall(tb, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
			"requestId": "disp-" + tag, "tool": "codex", "deviceId": "dev_a",
		}, 201)
		cr := mustCall(tb, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/candidates", map[string]any{
			"requestId": "cand-" + tag, "commitOrRef": "abc1234", "targetEnv": "local_sample",
			"verificationStatus": "passed", "evidenceSummary": "V1 已完成",
		}, 201)
		cid := cr["id"].(string)
		if run, ok, _ := store.LatestCollabDispatchRun(id); ok {
			run.Status = "done"
			run.Verdict = "done"
			_, _ = store.UpdateCollabDispatchRun(run)
		}
		if cmds, err := store.ListCollabCommands(id, 20); err == nil {
			for _, cm := range cmds {
				if cm.Status == "queued" || cm.Status == "claimed" {
					_ = store.DB.Model(&domain.CollabCommand{}).Where("id = ?", cm.ID).Update("status", "applied").Error
				}
			}
		}
		mustCall(tb, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/accept", map[string]any{
			"requestId": "acc-" + tag, "candidateId": cid, "stage": "business_accepted",
		}, 201)
		fresh, ok, err := store.GetCollabTopic(id)
		if err != nil || !ok {
			tb.Fatalf("GetCollabTopic: ok=%v err=%v", ok, err)
		}
		return id, fresh
	}

	reopenEntries := func(tb testing.TB, id string) []map[string]any {
		tb.Helper()
		entries, err := store.ListCollabEntries(id)
		if err != nil {
			tb.Fatalf("ListCollabEntries: %v", err)
		}
		var out []map[string]any
		for _, e := range entries {
			if e.Summary == "新开一轮修改要求" {
				var meta map[string]any
				_ = json.Unmarshal([]byte(e.MetaJSON), &meta)
				out = append(out, map[string]any{"body": e.BodyMarkdown, "round": int(meta["round"].(float64))})
			}
		}
		return out
	}

	t.Run("P0_1_SecondExplicitReopenRejectedWithoutOrphanEntryAndReplayStays200", func(t *testing.T) {
		id, settled := setupAcceptedV1(t, "本周数据交办-active")
		// Alice reopens V1 -> round 2 with requestId "reopen-a".
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
			"requestId":              "reopen-a",
			"tool":                   "codex",
			"deviceId":               "dev_a",
			"intent":                 "new_round",
			"reopenReason":           "保留两位小数。",
			"expectedUpdatedAt":      settled.UpdatedAt,
			"expectedContextVersion": settled.ContextVersion,
			"expectedRound":          1,
		}, 201)
		afterAlice, _, _ := store.GetCollabTopic(id)
		if afterAlice.ActiveRound != 2 || afterAlice.Status != "active" {
			t.Fatalf("expected round 2 active, got %+v", afterAlice)
		}
		cvAfterAlice := afterAlice.ContextVersion

		// Same requestId replay (network retry) returns 200 replay:true without duplicating entry or round.
		rep := mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
			"requestId":    "reopen-a",
			"tool":         "codex",
			"deviceId":     "dev_a",
			"intent":       "new_round",
			"reopenReason": "保留两位小数。",
		}, 200)
		if rep["replay"] != true {
			t.Fatalf("expected replay=true, got %v", rep)
		}

		// Bob tries explicit reopen with stale expectedRound=1 -> 409 topic_conflict or round_conflict, 0 orphan entries.
		c1, b1, r1 := callRaw(ckBob, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
			"requestId":              "reopen-b-stale",
			"tool":                   "codex",
			"deviceId":               "dev_a",
			"intent":                 "new_round",
			"reopenReason":           "需要增加空表测试。",
			"expectedUpdatedAt":      afterAlice.UpdatedAt,
			"expectedContextVersion": cvAfterAlice,
			"expectedRound":          1,
		})
		if c1 != 409 || b1["code"] != "round_conflict" {
			t.Fatalf("expected 409 round_conflict, got %d %s", c1, r1)
		}

		// Bob tries explicit reopen WITHOUT expectedRound (legacy/stale tab adopting peer CV) while round 2 is active
		// -> MUST return 409 run_already_active and MUST NOT persist a round-3 orphan entry or bump ContextVersion.
		c2, b2, r2 := callRaw(ckBob, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
			"requestId":              "reopen-b-noround",
			"tool":                   "codex",
			"deviceId":               "dev_a",
			"intent":                 "new_round",
			"reopenReason":           "改为仅交付 JSON。需要增加空表测试。",
			"expectedUpdatedAt":      afterAlice.UpdatedAt,
			"expectedContextVersion": cvAfterAlice,
		})
		if c2 != 409 || b2["code"] != "run_already_active" || b2["alreadyActive"] != true {
			t.Fatalf("expected 409 run_already_active with alreadyActive=true, got %d %s", c2, r2)
		}

		// Same check while round 2 has a pending continue command / is running.
		if run, ok, _ := store.LatestCollabDispatchRun(id); ok {
			run.Status = "running"
			_, _ = store.UpdateCollabDispatchRun(run)
		}
		c3, b3, r3 := callRaw(ckBob, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
			"requestId":    "reopen-b-running",
			"tool":         "codex",
			"deviceId":     "dev_a",
			"intent":       "new_round",
			"reopenReason": "运行中重复重开",
		})
		if c3 != 409 || b3["code"] != "run_already_active" {
			t.Fatalf("expected 409 run_already_active while running, got %d %s", c3, r3)
		}

		finalTopic, _, _ := store.GetCollabTopic(id)
		if finalTopic.ContextVersion != cvAfterAlice || finalTopic.ActiveRound != 2 {
			t.Fatalf("rejected reopens mutated topic: cv %d->%d round=%d", cvAfterAlice, finalTopic.ContextVersion, finalTopic.ActiveRound)
		}
		gotEntries := reopenEntries(t, id)
		if len(gotEntries) != 1 || gotEntries[0]["body"] != "保留两位小数。" || gotEntries[0]["round"] != 2 {
			t.Fatalf("expected exactly 1 reopen entry for round 2, got %+v", gotEntries)
		}
		cmds, _ := store.ListCollabCommands(id, 50)
		startCmds := 0
		for _, cm := range cmds {
			if cm.Kind == "start" {
				startCmds++
			}
		}
		if startCmds != 2 {
			t.Fatalf("expected 2 total start commands (r1+r2), got %d", startCmds)
		}
	})

	t.Run("P0_1_ConcurrentExplicitReopensAllowExactlyOneAndZeroOrphans", func(t *testing.T) {
		id, settled := setupAcceptedV1(t, "本周数据交办-race")
		var wg sync.WaitGroup
		codes := make([]int, 2)
		callers := []struct {
			ck     *http.Cookie
			reqID  string
			reason string
		}{
			{ckAlice, "race-a", "甲的新一轮"},
			{ckBob, "race-b", "乙的新一轮"},
		}
		for i, item := range callers {
			wg.Add(1)
			go func(idx int, ck *http.Cookie, reqID, reason string) {
				defer wg.Done()
				codes[idx], _, _ = callRaw(ck, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
					"requestId":              reqID,
					"tool":                   "codex",
					"deviceId":               "dev_a",
					"intent":                 "new_round",
					"reopenReason":           reason,
					"expectedUpdatedAt":      settled.UpdatedAt,
					"expectedContextVersion": settled.ContextVersion,
					"expectedRound":          1,
				})
			}(i, item.ck, item.reqID, item.reason)
		}
		wg.Wait()
		okCount, conflictCount := 0, 0
		for _, c := range codes {
			if c == 201 {
				okCount++
			} else if c == 409 {
				conflictCount++
			}
		}
		if okCount != 1 || conflictCount != 1 {
			t.Fatalf("expected one 201 and one 409, got codes=%v", codes)
		}
		gotEntries := reopenEntries(t, id)
		if len(gotEntries) != 1 || gotEntries[0]["round"] != 2 {
			t.Fatalf("expected 1 reopen entry for round 2, got %+v", gotEntries)
		}
	})

	t.Run("P0_1_StaleVersionAfterPeerEditReturns409AndOwnPutVersionSucceeds", func(t *testing.T) {
		id, settled := setupAcceptedV1(t, "本周数据交办-edit")
		// Peer edits title & criteria while Bob holds the confirm dialog.
		edited := mustCall(t, ckAlice, http.MethodPut, "/api/collab/topics/"+id, map[string]any{
			"title":                  "改为月度数据交办",
			"acceptanceCriteria":     "改为按上海时区汇总",
			"expectedContextVersion": settled.ContextVersion,
			"expectedUpdatedAt":      settled.UpdatedAt,
		}, 200)
		// Bob submits with frozen pre-edit snapshot -> 409 topic_conflict, 0 orphan entries.
		c1, b1, r1 := callRaw(ckBob, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
			"requestId":              "reopen-b-oldver",
			"tool":                   "codex",
			"deviceId":               "dev_a",
			"intent":                 "new_round",
			"reopenReason":           "需要增加空表测试。",
			"expectedUpdatedAt":      settled.UpdatedAt,
			"expectedContextVersion": settled.ContextVersion,
			"expectedRound":          1,
		})
		if c1 != 409 || b1["code"] != "topic_conflict" {
			t.Fatalf("expected 409 topic_conflict, got %d %s", c1, r1)
		}
		if got := reopenEntries(t, id); len(got) != 0 {
			t.Fatalf("expected 0 reopen entries after 409 topic_conflict, got %+v", got)
		}

		// After reviewing and saving own PUT edit, using the PUT's returned version + expectedRound=1 succeeds.
		ownSaved := mustCall(t, ckBob, http.MethodPut, "/api/collab/topics/"+id, map[string]any{
			"docMarkdown":            "请导出 result.csv。补充核对说明。",
			"expectedContextVersion": int(edited["contextVersion"].(float64)),
			"expectedUpdatedAt":      edited["updatedAt"],
		}, 200)
		mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
			"requestId":              "reopen-b-after-own-save",
			"tool":                   "codex",
			"deviceId":               "dev_a",
			"intent":                 "new_round",
			"reopenReason":           "需要增加空表测试。",
			"expectedUpdatedAt":      ownSaved["updatedAt"],
			"expectedContextVersion": int(ownSaved["contextVersion"].(float64)),
			"expectedRound":          1,
		}, 201)
		got := reopenEntries(t, id)
		if len(got) != 1 || got[0]["round"] != 2 {
			t.Fatalf("expected 1 reopen entry for round 2 after valid reopen, got %+v", got)
		}
	})
}
