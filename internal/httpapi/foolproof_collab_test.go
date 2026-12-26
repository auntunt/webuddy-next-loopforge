package httpapi

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func buildTestTarGz(t *testing.T, files map[string]string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o644,
			Size: int64(len(body)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func TestFoolproofCollabPrivacyKnowledgeAndCheckpoints(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "test-secret-foolproof-2026-abcdef0123456789")
	t.Setenv("WEBUDDY_TAKEOVER_SNAPSHOT_DIR", filepath.Join(tmp, "snaps"))
	defaultTenantStore.resetForTest(tmp)
	defaultGovStore.resetForTest(tmp)
	defaultSharedKBStore.resetForTest(tmp)

	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	alice, err := s.CreateLocalAccount("alice_fp", "pass-123456", true)
	if err != nil {
		t.Fatal(err)
	}
	alice.ChineseName = "Alice"
	_ = s.PutUser(alice)

	bob, err := s.CreateLocalAccount("bob_fp", "pass-123456", false)
	if err != nil {
		t.Fatal(err)
	}
	bob.ChineseName = "Bob"
	_ = s.PutUser(bob)

	proj := domain.Project{
		ID:      "proj_fp",
		Key:     "FP",
		Name:    "Foolproof Project",
		OwnerID: alice.ID,
		Members: []domain.ProjectMember{
			{UserID: alice.ID, Role: "maintainer"},
			{UserID: bob.ID, Role: "member"},
		},
	}
	if err := s.PutProject(proj); err != nil {
		t.Fatal(err)
	}
	defaultTenantStore.ensureLoaded()
	defaultTenantStore.mu.Lock()
	if def, exists := defaultTenantStore.state.Tenants[DefaultTenantID]; exists {
		def.Members = append(def.Members,
			TenantMember{UserID: alice.ID, Role: "owner"},
			TenantMember{UserID: bob.ID, Role: "member"},
		)
		defaultTenantStore.state.Tenants[DefaultTenantID] = def
		defaultTenantStore.state.UserActiveTenant[alice.ID] = DefaultTenantID
		defaultTenantStore.state.UserActiveTenant[bob.ID] = DefaultTenantID
	}
	defaultTenantStore.mu.Unlock()

	h := New(s, engine.New(s, runtime.NewManager(filepath.Join(tmp, "ws"))), tracker.NewService(), "", "")

	doJSON := func(method, path string, u domain.User, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req = authedRequest(t, req, u)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. Private cross-device sync MUST NOT leak into team views (both /workspace-sessions and /hub/sessions).
	r1 := doJSON(http.MethodPost, "/api/v1/workspace-sessions/sync", alice, map[string]any{
		"deviceId":   "dev-a-mac",
		"projectId":  proj.ID,
		"repoName":   "demo",
		"branch":     "feat/private",
		"title":      "A 的私人草稿会话",
		"keyWork":    true, // Even keyWork=true must stay private unless visibility is explicitly project/team!
		"visibility": "private",
		"dirty":      true,
	})
	if r1.Code != http.StatusOK {
		t.Fatalf("sync private failed: %d %s", r1.Code, r1.Body.String())
	}

	rawTeamWS := doJSON(http.MethodGet, "/api/v1/workspace-sessions?scope=team&projectId="+proj.ID, bob, nil)
	if strings.Contains(rawTeamWS.Body.String(), "A 的私人草稿会话") {
		t.Fatalf("private workspace sync leaked into /api/v1/workspace-sessions?scope=team: %s", rawTeamWS.Body.String())
	}
	rawTeamHub := doJSON(http.MethodGet, "/api/v1/hub/sessions?scope=team&projectId="+proj.ID, bob, nil)
	if strings.Contains(rawTeamHub.Body.String(), "A 的私人草稿会话") {
		t.Fatalf("private workspace sync leaked into /api/v1/hub/sessions?scope=team: %s", rawTeamHub.Body.String())
	}

	// Owner Alice sees her own private draft.
	rawMine := doJSON(http.MethodGet, "/api/v1/workspace-sessions?scope=mine&projectId="+proj.ID, alice, nil)
	if !strings.Contains(rawMine.Body.String(), "A 的私人草稿会话") {
		t.Fatalf("owner could not see own private draft: %s", rawMine.Body.String())
	}

	// Explicitly shared record IS visible to Bob.
	doJSON(http.MethodPost, "/api/v1/workspace-sessions/sync", alice, map[string]any{
		"deviceId":   "dev-a-mac",
		"projectId":  proj.ID,
		"repoName":   "demo",
		"branch":     "feat/shared",
		"title":      "A 主动共享的进度",
		"visibility": "project",
	})
	rawTeamShared := doJSON(http.MethodGet, "/api/v1/hub/sessions?scope=team&projectId="+proj.ID, bob, nil)
	if !strings.Contains(rawTeamShared.Body.String(), "A 主动共享的进度") {
		t.Fatalf("explicitly shared session missing from teammate team list: %s", rawTeamShared.Body.String())
	}

	// 2. Unified knowledge publish & revoke: Hub archive removes entry from effective-knowledge immediately.
	rawRule := doJSON(http.MethodPost, "/api/v1/hub/knowledge/rules", alice, map[string]any{
		"action":    "create",
		"projectId": proj.ID,
		"title":     "金额统一用 Decimal",
		"rule":      "禁止使用 float64 计算金额",
	})
	if rawRule.Code != http.StatusCreated {
		t.Fatalf("create rule failed: %d %s", rawRule.Code, rawRule.Body.String())
	}
	var created struct {
		Atom domain.TasteAtom `json:"atom"`
	}
	if err := json.Unmarshal(rawRule.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	pubRec := doJSON(http.MethodPost, "/api/v1/hub/knowledge/rules", alice, map[string]any{
		"action":    "publish",
		"id":        created.Atom.ID,
		"projectId": proj.ID,
		"mandatory": true,
	})
	if pubRec.Code != http.StatusOK {
		t.Fatalf("publish rule failed: %d %s", pubRec.Code, pubRec.Body.String())
	}

	rawEff1 := doJSON(http.MethodGet, "/api/v1/projects/"+proj.ID+"/effective-knowledge", bob, nil)
	if rawEff1.Code != http.StatusOK || !strings.Contains(rawEff1.Body.String(), "金额统一用 Decimal") {
		t.Fatalf("published mandatory rule missing from effective-knowledge: %d %s", rawEff1.Code, rawEff1.Body.String())
	}

	archRec := doJSON(http.MethodPost, "/api/v1/hub/knowledge/rules", alice, map[string]any{
		"action": "archive",
		"id":     created.Atom.ID,
	})
	if archRec.Code != http.StatusOK {
		t.Fatalf("archive rule failed: %d %s", archRec.Code, archRec.Body.String())
	}
	rawEff2 := doJSON(http.MethodGet, "/api/v1/projects/"+proj.ID+"/effective-knowledge", bob, nil)
	if strings.Contains(rawEff2.Body.String(), "金额统一用 Decimal") {
		t.Fatalf("archived rule still returned by effective-knowledge: %s", rawEff2.Body.String())
	}

	// 3. Project WorkspaceSpec baseline snapshot upload & download (for no-remote repos).
	arch, archSHA := buildTestTarGz(t, map[string]string{"README.md": "# No Remote Baseline\n"})
	putSpec := doJSON(http.MethodPut, "/api/v1/projects/"+proj.ID+"/workspace-spec", alice, map[string]any{
		"baseBranch":             "main",
		"baselineTreeSha":        "1111111111111111111111111111111111111111",
		"baselineSnapshotSha256": archSHA,
		"baselineSnapshotBase64": base64.StdEncoding.EncodeToString(arch),
	})
	if putSpec.Code != http.StatusOK {
		t.Fatalf("put workspace spec failed: %d %s", putSpec.Code, putSpec.Body.String())
	}

	rawSpec := doJSON(http.MethodGet, "/api/v1/projects/"+proj.ID+"/workspace-spec", bob, nil)
	var specResp struct {
		Spec domain.ProjectWorkspaceSpec `json:"spec"`
	}
	if err := json.Unmarshal(rawSpec.Body.Bytes(), &specResp); err != nil {
		t.Fatal(err)
	}
	if !specResp.Spec.HasBaselineSnapshot || !specResp.Spec.CodeSourceReady {
		t.Fatalf("expected baseline snapshot to mark codeSourceReady=true, got %+v", specResp.Spec)
	}
	dlSnap := doJSON(http.MethodGet, "/api/v1/projects/"+proj.ID+"/workspace-spec/snapshot", bob, nil)
	if dlSnap.Code != http.StatusOK || !bytes.Equal(dlSnap.Body.Bytes(), arch) {
		t.Fatalf("baseline snapshot download failed: status=%d len=%d", dlSnap.Code, dlSnap.Body.Len())
	}

	// 4. WorkCheckpoint handoff bundle + /api/v1/hub/my-work aggregation.
	cpArch, cpSHA := buildTestTarGz(t, map[string]string{"order.go": "package order // Decimal fix\n"})
	cpRec := doJSON(http.MethodPost, "/api/v1/checkpoints", alice, map[string]any{
		"projectId":             proj.ID,
		"collabMode":            "handoff",
		"targetUserId":          bob.ID,
		"goal":                  "修复订单金额精度",
		"completed":             []string{"改用 Decimal"},
		"decisions":             []string{"保持字段兼容"},
		"remaining":             []string{"补充退款测试"},
		"treeSha":               "2222222222222222222222222222222222222222",
		"snapshotArchiveSha256": cpSHA,
		"snapshotArchiveBase64": base64.StdEncoding.EncodeToString(cpArch),
	})
	if cpRec.Code != http.StatusCreated {
		t.Fatalf("create checkpoint failed: %d %s", cpRec.Code, cpRec.Body.String())
	}
	// Negative test: handoff without code snapshot/commit MUST be rejected with 400!
	badHandoff := doJSON(http.MethodPost, "/api/v1/checkpoints", alice, map[string]any{
		"projectId":  proj.ID,
		"collabMode": "handoff",
		"goal":       "无代码交接应被拒绝",
	})
	if badHandoff.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for codeless handoff checkpoint, got %d %s", badHandoff.Code, badHandoff.Body.String())
	}
	var cpResp struct {
		Checkpoint domain.WorkCheckpoint `json:"checkpoint"`
		DeepLink   string                `json:"deepLink"`
	}
	if err := json.Unmarshal(cpRec.Body.Bytes(), &cpResp); err != nil {
		t.Fatal(err)
	}
	if cpResp.DeepLink != "webuddy://continue?checkpointId="+cpResp.Checkpoint.ID {
		t.Fatalf("unexpected deepLink: %q", cpResp.DeepLink)
	}
	rawMyWork := doJSON(http.MethodGet, "/api/v1/hub/my-work", bob, nil)
	if rawMyWork.Code != http.StatusOK || !strings.Contains(rawMyWork.Body.String(), "修复订单金额精度") {
		t.Fatalf("expected Bob my-work to list pending handoff: %d %s", rawMyWork.Code, rawMyWork.Body.String())
	}

	// Private checkpoint visibility isolation.
	privRec := doJSON(http.MethodPost, "/api/v1/checkpoints", alice, map[string]any{
		"projectId":  proj.ID,
		"collabMode": "watch",
		"goal":       "A 仅自己可见的检查点",
		"visibility": "private",
	})
	var privResp struct {
		Checkpoint domain.WorkCheckpoint `json:"checkpoint"`
	}
	_ = json.Unmarshal(privRec.Body.Bytes(), &privResp)
	denyRec := doJSON(http.MethodGet, "/api/v1/checkpoints/"+privResp.Checkpoint.ID, bob, nil)
	if denyRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for private checkpoint read by teammate, got %d", denyRec.Code)
	}
}

func TestEffectiveKnowledgeFailsClosedOnCorruptStore(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "test-secret-foolproof-corrupt-0123456789abcdef")
	defaultTenantStore.resetForTest(tmp)
	defaultGovStore.resetForTest(tmp)
	defaultSharedKBStore.resetForTest(tmp)

	// Corrupt the shared KB JSON file before loading.
	corruptPath := filepath.Join(tmp, ".webuddy-shared-kb.json")
	if err := os.WriteFile(corruptPath, []byte("{not-valid-json"), 0o600); err != nil {
		t.Fatal(err)
	}

	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	alice, err := s.CreateLocalAccount("alice_corrupt", "pass-123456", true)
	if err != nil {
		t.Fatal(err)
	}
	proj := domain.Project{
		ID:      "proj_corrupt",
		Key:     "CRP",
		Name:    "Corrupt Store Test",
		OwnerID: alice.ID,
		Members: []domain.ProjectMember{{UserID: alice.ID, Role: "maintainer"}},
	}
	if err := s.PutProject(proj); err != nil {
		t.Fatal(err)
	}

	defaultTenantStore.ensureLoaded()
	defaultTenantStore.mu.Lock()
	if def, exists := defaultTenantStore.state.Tenants[DefaultTenantID]; exists {
		def.Members = append(def.Members, TenantMember{UserID: alice.ID, Role: "owner"})
		defaultTenantStore.state.Tenants[DefaultTenantID] = def
		defaultTenantStore.state.UserActiveTenant[alice.ID] = DefaultTenantID
	}
	defaultTenantStore.mu.Unlock()

	srv := New(s, engine.New(s, runtime.NewManager(filepath.Join(tmp, "ws"))), tracker.NewService(), "", "")
	req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/"+proj.ID+"/effective-knowledge", nil)
	req = authedRequest(t, req, alice)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on corrupted shared KB store, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestRepublishTasteAtomRollbackPreservesPreviousActive(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "false")
	defaultTenantStore.resetForTest(tmp)
	defaultGovStore.resetForTest(tmp)
	defaultSharedKBStore.resetForTest(tmp)

	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	proj := domain.Project{ID: "proj_rb", Key: "RB", Name: "Rollback Test"}
	if err := s.PutProject(proj); err != nil {
		t.Fatal(err)
	}
	atom, err := s.UpsertTasteAtom(domain.TasteAtom{
		TenantID:   DefaultTenantID,
		ProjectID:  proj.ID,
		Dimension:  "architecture",
		Title:      "金额统一用分",
		Rule:       "所有金额字段必须使用整型分",
		Confidence: 0.9,
		Status:     "approved",
	})
	if err != nil {
		t.Fatal(err)
	}
	d := &deps{repo: s}
	published, kbV1, ruleID, err := d.publishTasteKnowledgeAtom(atom, proj.ID, DefaultTenantID, "project", "Alice", true, true)
	if err != nil {
		t.Fatalf("initial publish failed: %v", err)
	}
	if kbV1.Revoked || ruleID == "" {
		t.Fatalf("expected active KB and rule after initial publish, got revoked=%v ruleID=%q", kbV1.Revoked, ruleID)
	}

	// Simulate DB failure during UpsertTasteAtom by closing DB? No, that also blocks PutRule.
	// Instead, test restoreOrDeleteOnRollback directly plus PutRule rollback when rules table is dropped.
	// 1. Update rule and trigger UpsertTasteAtom failure by renaming taste_atoms table.
	if err := s.DB.Exec("ALTER TABLE taste_atoms RENAME TO taste_atoms_backup").Error; err != nil {
		t.Fatalf("rename taste_atoms failed: %v", err)
	}
	publishedV2 := published
	publishedV2.Rule = "新版规则（应被回滚）"
	if _, _, _, err := d.publishTasteKnowledgeAtom(publishedV2, proj.ID, DefaultTenantID, "project", "Alice", true, true); err == nil {
		t.Fatalf("expected republish error when taste_atoms table unavailable")
	}

	// Verify previously active SharedKB item and RuleDefinition are PRESERVED (not revoked/deleted!).
	gotKB, ok := defaultSharedKBStore.get(DefaultTenantID, kbV1.ID)
	if !ok || gotKB.Revoked {
		t.Fatalf("expected previous SharedKB item preserved and not revoked, ok=%v revoked=%v", ok, gotKB.Revoked)
	}
	if !strings.Contains(gotKB.Summary, "所有金额字段必须使用整型分") {
		t.Fatalf("expected previous SharedKB summary preserved, got %q", gotKB.Summary)
	}
	gotRule, ok := s.Rule(ruleID)
	if !ok {
		t.Fatalf("expected previous RuleDefinition preserved after failed republish")
	}
	if gotRule.Content != "所有金额字段必须使用整型分" {
		t.Fatalf("expected previous RuleDefinition content preserved, got %q", gotRule.Content)
	}
	// Restore table for clean teardown.
	_ = s.DB.Exec("ALTER TABLE taste_atoms_backup RENAME TO taste_atoms").Error
}

func TestDuplicateTitlePublishRollbackPreservesUnrelatedKBItem(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "false")
	defaultTenantStore.resetForTest(tmp)
	defaultGovStore.resetForTest(tmp)
	defaultSharedKBStore.resetForTest(tmp)

	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	proj := domain.Project{ID: "proj_dup", Key: "DUP", Name: "Dup Title Rollback"}
	if err := s.PutProject(proj); err != nil {
		t.Fatal(err)
	}
	// Pre-existing SharedKB item created under a different sourceRelPath but same normalized title.
	existingKB, err := defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID:        DefaultTenantID,
		Title:           "统一错误处理规范",
		Summary:         "原有规范摘要",
		Content:         "原有规范正文",
		SourceType:      "experience",
		SourceProjectID: proj.ID,
		SourceRelPath:   "manual/original",
		Scope:           "project",
		ApprovalStatus:  "approved",
		VerifiedByHuman: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	atom, err := s.UpsertTasteAtom(domain.TasteAtom{
		TenantID:   DefaultTenantID,
		ProjectID:  proj.ID,
		Dimension:  "architecture",
		Title:      "统一错误处理规范",
		Rule:       "新原子规则内容",
		Confidence: 0.9,
		Status:     "approved",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Trigger UpsertTasteAtom failure while publishing duplicate-title atom.
	if err := s.DB.Exec("ALTER TABLE taste_atoms RENAME TO taste_atoms_bak_dup").Error; err != nil {
		t.Fatal(err)
	}
	d := &deps{repo: s}
	if _, _, _, err := d.publishTasteKnowledgeAtom(atom, proj.ID, DefaultTenantID, "project", "Alice", true, true); err == nil {
		t.Fatal("expected publish failure when taste_atoms table is unavailable")
	}
	got, ok := defaultSharedKBStore.get(DefaultTenantID, existingKB.ID)
	if !ok || got.Revoked || got.Summary != "原有规范摘要" {
		t.Fatalf("expected pre-existing KB item preserved verbatim on dedupKey rollback, ok=%v got=%+v", ok, got)
	}
	_ = s.DB.Exec("ALTER TABLE taste_atoms_bak_dup RENAME TO taste_atoms").Error
}

func TestCorruptSharedKBRejectsWriteWithoutOverwriting(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	defaultSharedKBStore.resetForTest(tmp)
	kbPath := filepath.Join(tmp, ".webuddy-shared-kb.json")
	corrupt := []byte("{corrupt-json-preserve-me")
	if err := os.WriteFile(kbPath, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID: DefaultTenantID,
		Title:    "Should Fail",
		Content:  "Must not overwrite corrupt store",
	}); err == nil {
		t.Fatal("expected upsert error on corrupted shared KB file")
	}
	after, err := os.ReadFile(kbPath)
	if err != nil || string(after) != string(corrupt) {
		t.Fatalf("expected corrupt file untouched, got %q err=%v", string(after), err)
	}
}

func TestRevokeTasteAtomIdempotentAndRollsBackOnDBError(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "false")
	defaultTenantStore.resetForTest(tmp)
	defaultGovStore.resetForTest(tmp)
	defaultSharedKBStore.resetForTest(tmp)

	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	proj := domain.Project{ID: "proj_rev", Key: "REV", Name: "Revoke Test"}
	_ = s.PutProject(proj)
	atom, err := s.UpsertTasteAtom(domain.TasteAtom{
		TenantID:   DefaultTenantID,
		ProjectID:  proj.ID,
		Dimension:  "security",
		Title:      "禁止明文日志",
		Rule:       "禁止在日志打印密码和 token",
		Confidence: 0.95,
		Status:     "approved",
	})
	if err != nil {
		t.Fatal(err)
	}
	d := &deps{repo: s}
	pub, kb, ruleID, err := d.publishTasteKnowledgeAtom(atom, proj.ID, DefaultTenantID, "project", "Alice", true, true)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate DB failure during revoke: SharedKB MUST be rolled back to active!
	if err := s.DB.Exec("ALTER TABLE taste_atoms RENAME TO taste_atoms_bak_rev").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := d.revokeTasteKnowledgeAtom(pub, "Alice", "test_fail"); err == nil {
		t.Fatal("expected revoke failure when DB table missing")
	}
	gotKB, ok := defaultSharedKBStore.get(DefaultTenantID, kb.ID)
	if !ok || gotKB.Revoked {
		t.Fatalf("expected SharedKB rolled back to active on revoke DB failure, ok=%v revoked=%v", ok, gotKB.Revoked)
	}
	if err := s.DB.Exec("ALTER TABLE taste_atoms_bak_rev RENAME TO taste_atoms").Error; err != nil {
		t.Fatal(err)
	}

	// Succeeds cleanly and is idempotent on retry (even when rule is already deleted).
	rev1, err := d.revokeTasteKnowledgeAtom(pub, "Alice", "obsolete")
	if err != nil || rev1.Status != "archived" {
		t.Fatalf("first revoke failed: rev=%+v err=%v", rev1, err)
	}
	if _, ok := s.Rule(ruleID); ok {
		t.Fatalf("expected rule %s deleted on revoke", ruleID)
	}
	rev2, err := d.revokeTasteKnowledgeAtom(rev1, "Alice", "obsolete")
	if err != nil || rev2.Status != "archived" {
		t.Fatalf("second idempotent revoke failed: rev=%+v err=%v", rev2, err)
	}
}

func TestDistinctTasteAtomsSameTitleIndependentAndEmptyStoreRejected(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "test-secret-distinct-taste-0123456789abcdef01")
	defaultTenantStore.resetForTest(tmp)
	defaultGovStore.resetForTest(tmp)
	defaultSharedKBStore.resetForTest(tmp)

	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	alice, _ := s.CreateLocalAccount("alice_dt", "pass-123456", true)
	alice.ChineseName = "Alice"
	_ = s.PutUser(alice)
	proj := domain.Project{
		ID:      "proj_dt",
		Key:     "DT",
		Name:    "Distinct Taste Test",
		OwnerID: alice.ID,
		Members: []domain.ProjectMember{{UserID: alice.ID, Role: "maintainer"}},
	}
	_ = s.PutProject(proj)
	defaultTenantStore.ensureLoaded()
	defaultTenantStore.mu.Lock()
	if def, exists := defaultTenantStore.state.Tenants[DefaultTenantID]; exists {
		def.Members = append(def.Members, TenantMember{UserID: alice.ID, Role: "owner"})
		defaultTenantStore.state.Tenants[DefaultTenantID] = def
		defaultTenantStore.state.UserActiveTenant[alice.ID] = DefaultTenantID
	}
	defaultTenantStore.mu.Unlock()

	h := New(s, engine.New(s, runtime.NewManager(filepath.Join(tmp, "ws"))), tracker.NewService(), "", "")
	doJSON := func(method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req = authedRequest(t, req, alice)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. Two distinct atoms with the SAME normalized title in one project.
	a1, err := s.UpsertTasteAtom(domain.TasteAtom{
		TenantID: DefaultTenantID, ProjectID: proj.ID, Dimension: "architecture",
		Title: "统一日志规范", Rule: "规则 A：请求入口必须记录 traceId", Confidence: 0.9, Status: "approved",
	})
	if err != nil {
		t.Fatal(err)
	}
	a2, err := s.UpsertTasteAtom(domain.TasteAtom{
		TenantID: DefaultTenantID, ProjectID: proj.ID, Dimension: "security",
		Title: "统一日志规范", Rule: "规则 B：禁止在日志中打印手机号", Confidence: 0.9, Status: "approved",
	})
	if err != nil {
		t.Fatal(err)
	}
	d := &deps{repo: s}
	pub1, kb1, rule1, err := d.publishTasteKnowledgeAtom(a1, proj.ID, DefaultTenantID, "project", "Alice", true, true)
	if err != nil {
		t.Fatal(err)
	}
	pub2, kb2, rule2, err := d.publishTasteKnowledgeAtom(a2, proj.ID, DefaultTenantID, "project", "Alice", true, true)
	if err != nil {
		t.Fatal(err)
	}
	if kb1.ID == kb2.ID {
		t.Fatalf("distinct taste atoms with same title MUST NOT share KB ID: %s", kb1.ID)
	}

	// 2. Reject transitioning published atom to dismissed via POST /api/v1/taste/atoms.
	bad := doJSON(http.MethodPost, "/api/v1/taste/atoms", map[string]any{
		"projectId": proj.ID,
		"atoms":     []map[string]any{{"id": pub1.ID, "title": pub1.Title, "rule": pub1.Rule, "status": "dismissed"}},
	})
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 dismissing published atom via /atoms, got %d %s", bad.Code, bad.Body.String())
	}

	// 3. Archive Atom 1 via POST /api/v1/taste/atoms -> revokes Atom 1 + KB1 + Rule1, leaves Atom 2 + KB2 + Rule2 ACTIVE!
	arch := doJSON(http.MethodPost, "/api/v1/taste/atoms", map[string]any{
		"projectId": proj.ID,
		"atoms":     []map[string]any{{"id": pub1.ID, "title": pub1.Title, "rule": pub1.Rule, "status": "archived"}},
	})
	if arch.Code != http.StatusOK {
		t.Fatalf("archive via /atoms failed: %d %s", arch.Code, arch.Body.String())
	}
	if _, ok := s.Rule(rule1); ok {
		t.Fatalf("expected rule1 %s deleted after archiving atom1", rule1)
	}
	if _, ok := s.Rule(rule2); !ok {
		t.Fatalf("expected rule2 %s still active after archiving atom1", rule2)
	}
	eff := doJSON(http.MethodGet, "/api/v1/projects/"+proj.ID+"/effective-knowledge", nil)
	if eff.Code != http.StatusOK {
		t.Fatalf("effective-knowledge failed: %d %s", eff.Code, eff.Body.String())
	}
	if strings.Contains(eff.Body.String(), "traceId") {
		t.Fatalf("archived atom1 leaked into effective-knowledge: %s", eff.Body.String())
	}
	if !strings.Contains(eff.Body.String(), "手机号") {
		t.Fatalf("unrelated atom2 (%s) wrongly suppressed after archiving atom1: %s", pub2.ID, eff.Body.String())
	}

	// 4. Existing 0-byte / whitespace-only .webuddy-shared-kb.json MUST fail closed without overwriting.
	defaultSharedKBStore.resetForTest(tmp)
	kbPath := filepath.Join(tmp, ".webuddy-shared-kb.json")
	if err := os.WriteFile(kbPath, []byte("   \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	effEmpty := doJSON(http.MethodGet, "/api/v1/projects/"+proj.ID+"/effective-knowledge", nil)
	if effEmpty.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on whitespace-only shared KB store, got %d %s", effEmpty.Code, effEmpty.Body.String())
	}
	if _, err := defaultSharedKBStore.upsert(SharedKnowledgeItem{TenantID: DefaultTenantID, Title: "x", Content: "y"}); err == nil {
		t.Fatal("expected upsert error on whitespace-only shared KB store")
	}
	after, _ := os.ReadFile(kbPath)
	if string(after) != "   \n" {
		t.Fatalf("expected whitespace-only store untouched, got %q", string(after))
	}
}

func TestCheckpointHandoffUpdatesWorkItemAtomically(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "test-secret-cp-tx-handoff-0123456789abcdef")
	t.Setenv("WEBUDDY_TAKEOVER_SNAPSHOT_DIR", filepath.Join(tmp, "snaps"))
	defaultTenantStore.resetForTest(tmp)
	defaultGovStore.resetForTest(tmp)
	defaultSharedKBStore.resetForTest(tmp)

	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	alice, _ := s.CreateLocalAccount("alice_tx", "pass-123456", true)
	alice.ChineseName = "Alice"
	_ = s.PutUser(alice)
	bob, _ := s.CreateLocalAccount("bob_tx", "pass-123456", false)
	bob.ChineseName = "Bob"
	_ = s.PutUser(bob)
	proj := domain.Project{
		ID:      "proj_tx",
		Key:     "TX",
		Name:    "Tx Handoff Test",
		OwnerID: alice.ID,
		Members: []domain.ProjectMember{{UserID: alice.ID, Role: "maintainer"}, {UserID: bob.ID, Role: "member"}},
	}
	_ = s.PutProject(proj)
	defaultTenantStore.ensureLoaded()
	defaultTenantStore.mu.Lock()
	if def, exists := defaultTenantStore.state.Tenants[DefaultTenantID]; exists {
		def.Members = append(def.Members,
			TenantMember{UserID: alice.ID, Role: "owner"},
			TenantMember{UserID: bob.ID, Role: "member"},
		)
		defaultTenantStore.state.Tenants[DefaultTenantID] = def
		defaultTenantStore.state.UserActiveTenant[alice.ID] = DefaultTenantID
		defaultTenantStore.state.UserActiveTenant[bob.ID] = DefaultTenantID
	}
	defaultTenantStore.mu.Unlock()

	wi, err := s.CreateWorkItem(domain.WorkItem{
		ID:             "wi_tx_1",
		ProjectID:      proj.ID,
		Title:          "交接原子性测试",
		Status:         domain.WorkItemStatusActive,
		AssigneeUserID: alice.ID,
		AssigneeName:   "Alice",
	})
	if err != nil {
		t.Fatal(err)
	}

	h := New(s, engine.New(s, runtime.NewManager(filepath.Join(tmp, "ws"))), tracker.NewService(), "", "")
	cpArch, cpSHA := buildTestTarGz(t, map[string]string{"tx.txt": "ok\n"})
	var buf bytes.Buffer
	_ = json.NewEncoder(&buf).Encode(map[string]any{
		"projectId":             proj.ID,
		"workItemId":            wi.ID,
		"collabMode":            "handoff",
		"targetUserId":          bob.ID,
		"goal":                  "交给 Bob",
		"remaining":             []string{"复核并提交"},
		"treeSha":               strings.Repeat("c", 40),
		"snapshotArchiveSha256": cpSHA,
		"snapshotArchiveBase64": base64.StdEncoding.EncodeToString(cpArch),
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/checkpoints", &buf)
	req.Header.Set("Content-Type", "application/json")
	req = authedRequest(t, req, alice)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d %s", rec.Code, rec.Body.String())
	}
	gotWI, found, err := s.GetWorkItem(wi.ID)
	if err != nil || !found || gotWI.AssigneeUserID != bob.ID {
		t.Fatalf("expected WorkItem assignee updated to Bob (%d), got %+v err=%v", bob.ID, gotWI, err)
	}
	entries, err := s.ListWorkItemEntries(wi.ID)
	if err != nil || len(entries) != 1 || entries[0].Kind != domain.WorkItemEntryKindHandoff {
		t.Fatalf("expected 1 handoff timeline entry, got %+v err=%v", entries, err)
	}
}

func TestTasteScopeRuleInjectiveAndDirectKBConfirmBlocked(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "test-secret-r5-taste-invariants-0123456789")
	defaultTenantStore.resetForTest(tmp)
	defaultGovStore.resetForTest(tmp)
	defaultSharedKBStore.resetForTest(tmp)

	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	alice, _ := s.CreateLocalAccount("alice_r5", "pass-123456", true)
	alice.ChineseName = "Alice"
	_ = s.PutUser(alice)
	p1 := domain.Project{ID: "proj_r5_a", Key: "R5A", Name: "R5 A", OwnerID: alice.ID, Members: []domain.ProjectMember{{UserID: alice.ID, Role: "maintainer"}}}
	p2 := domain.Project{ID: "proj_r5_b", Key: "R5B", Name: "R5 B", OwnerID: alice.ID, Members: []domain.ProjectMember{{UserID: alice.ID, Role: "maintainer"}}}
	_ = s.PutProject(p1)
	_ = s.PutProject(p2)
	defaultTenantStore.ensureLoaded()
	defaultTenantStore.mu.Lock()
	if def, exists := defaultTenantStore.state.Tenants[DefaultTenantID]; exists {
		def.Members = append(def.Members, TenantMember{UserID: alice.ID, Role: "owner"})
		defaultTenantStore.state.Tenants[DefaultTenantID] = def
		defaultTenantStore.state.UserActiveTenant[alice.ID] = DefaultTenantID
	}
	defaultTenantStore.mu.Unlock()

	h := New(s, engine.New(s, runtime.NewManager(filepath.Join(tmp, "ws"))), tracker.NewService(), "", "")
	doJSON := func(method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req = authedRequest(t, req, alice)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. Explicit atom IDs "ta_collision" vs "collision" MUST produce distinct RuleIDs.
	a1, _ := s.UpsertTasteAtom(domain.TasteAtom{
		ID: "ta_collision", TenantID: DefaultTenantID, ProjectID: p1.ID,
		Dimension: "architecture", Title: "规则一", Rule: "必须校验 ta_collision", Confidence: 0.9, Status: "approved",
	})
	a2, _ := s.UpsertTasteAtom(domain.TasteAtom{
		ID: "collision", TenantID: DefaultTenantID, ProjectID: p1.ID,
		Dimension: "architecture", Title: "规则二", Rule: "必须校验 collision", Confidence: 0.9, Status: "approved",
	})
	d := &deps{repo: s}
	pub1, kb1, r1, err := d.publishTasteKnowledgeAtom(a1, p1.ID, DefaultTenantID, "project", "Alice", true, true)
	if err != nil {
		t.Fatal(err)
	}
	_, _, r2, err := d.publishTasteKnowledgeAtom(a2, p1.ID, DefaultTenantID, "project", "Alice", true, true)
	if err != nil {
		t.Fatal(err)
	}
	if r1 == r2 {
		t.Fatalf("expected distinct RuleIDs for ta_collision vs collision, both got %q", r1)
	}

	// 2. Generic /atoms rejects modifying Title/Rule of a published atom and rejects cross-project move.
	modRec := doJSON(http.MethodPost, "/api/v1/taste/atoms", map[string]any{
		"projectId": p1.ID,
		"atoms":     []map[string]any{{"id": pub1.ID, "title": "篡改标题", "rule": "篡改规则", "status": "candidate"}},
	})
	if modRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 mutating published atom content via /atoms, got %d %s", modRec.Code, modRec.Body.String())
	}
	movePubRec := doJSON(http.MethodPost, "/api/v1/taste/publish", map[string]any{
		"atomId": pub1.ID, "projectId": p2.ID, "scope": "project",
	})
	if movePubRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 cross-project republish, got %d %s", movePubRec.Code, movePubRec.Body.String())
	}

	// 3. Archiving pub1 deletes r1 while leaving r2 active; direct KB confirm MUST be rejected.
	if _, err := d.revokeTasteKnowledgeAtom(pub1, "Alice", "retire"); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Rule(r1); ok {
		t.Fatalf("expected r1 %s deleted", r1)
	}
	if _, ok := s.Rule(r2); !ok {
		t.Fatalf("expected r2 %s preserved", r2)
	}
	confirmRec := doJSON(http.MethodPost, "/api/webuddy/kb/shared/"+kb1.ID+"/confirm", map[string]any{})
	if confirmRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 direct confirm on taste-managed KB item, got %d %s", confirmRec.Code, confirmRec.Body.String())
	}

	// 4. Candidate frequency-bump against a published atom preserves Confidence verbatim.
	bumped, err := s.UpsertTasteAtom(domain.TasteAtom{
		ID: a2.ID, TenantID: DefaultTenantID, ProjectID: p1.ID,
		Dimension: a2.Dimension, Title: a2.Title, Rule: a2.Rule, Confidence: 0.12, Status: "candidate",
	})
	if err != nil {
		t.Fatal(err)
	}
	if bumped.Confidence != 0.9 {
		t.Fatalf("expected published confidence preserved (0.9), got %v", bumped.Confidence)
	}

	// 5. Max-length 96-char TasteAtom ID produces 112-char injective RuleID within rules.id VARCHAR(128).
	maxAtomID := "ta_" + strings.Repeat("x", 93)
	if len(maxAtomID) != 96 {
		t.Fatalf("expected 96-char atom id, got %d", len(maxAtomID))
	}
	aMax, err := s.UpsertTasteAtom(domain.TasteAtom{
		ID: maxAtomID, TenantID: DefaultTenantID, ProjectID: p1.ID,
		Dimension: "security", Title: "超长ID规范", Rule: "校验 96 位原子 ID", Confidence: 0.88, Status: "approved",
	})
	if err != nil {
		t.Fatal(err)
	}
	pubMax, _, rMax, err := d.publishTasteKnowledgeAtom(aMax, p1.ID, DefaultTenantID, "project", "Alice", true, true)
	if err != nil {
		t.Fatalf("publish 96-char atom failed: %v", err)
	}
	if len(rMax) != 112 || len(rMax) > 128 {
		t.Fatalf("unexpected rule id length: %d (%s)", len(rMax), rMax)
	}
	if _, err := d.revokeTasteKnowledgeAtom(pubMax, "Alice", "cleanup"); err != nil {
		t.Fatalf("revoke 96-char atom failed: %v", err)
	}
}

func TestCheckpointValidationRejectsBadWorkItemAndCleansSnapshotDir(t *testing.T) {
	tmp := t.TempDir()
	snapRoot := filepath.Join(tmp, "snaps")
	t.Setenv("HOME", tmp)
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "test-secret-r5-cp-cleanup-0123456789abcdef")
	t.Setenv("WEBUDDY_TAKEOVER_SNAPSHOT_DIR", snapRoot)
	defaultTenantStore.resetForTest(tmp)
	defaultGovStore.resetForTest(tmp)
	defaultSharedKBStore.resetForTest(tmp)

	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	alice, _ := s.CreateLocalAccount("alice_r5cp", "pass-123456", true)
	p1 := domain.Project{ID: "proj_r5cp_1", Key: "C1", Name: "CP 1", OwnerID: alice.ID, Members: []domain.ProjectMember{{UserID: alice.ID, Role: "maintainer"}}}
	p2 := domain.Project{ID: "proj_r5cp_2", Key: "C2", Name: "CP 2", OwnerID: alice.ID, Members: []domain.ProjectMember{{UserID: alice.ID, Role: "maintainer"}}}
	_ = s.PutProject(p1)
	_ = s.PutProject(p2)
	wi2, _ := s.CreateWorkItem(domain.WorkItem{ID: "wi_other_proj", ProjectID: p2.ID, Title: "Other Proj WI", Status: domain.WorkItemStatusActive})
	defaultTenantStore.ensureLoaded()
	defaultTenantStore.mu.Lock()
	if def, exists := defaultTenantStore.state.Tenants[DefaultTenantID]; exists {
		def.Members = append(def.Members, TenantMember{UserID: alice.ID, Role: "owner"})
		defaultTenantStore.state.Tenants[DefaultTenantID] = def
		defaultTenantStore.state.UserActiveTenant[alice.ID] = DefaultTenantID
	}
	defaultTenantStore.mu.Unlock()

	h := New(s, engine.New(s, runtime.NewManager(filepath.Join(tmp, "ws"))), tracker.NewService(), "", "")
	doPost := func(payload map[string]any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		_ = json.NewEncoder(&buf).Encode(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/checkpoints", &buf)
		req.Header.Set("Content-Type", "application/json")
		req = authedRequest(t, req, alice)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	cpArch, cpSHA := buildTestTarGz(t, map[string]string{"f.txt": "hi\n"})
	basePayload := map[string]any{
		"projectId":             p1.ID,
		"collabMode":            "handoff",
		"goal":                  "test",
		"treeSha":               strings.Repeat("d", 40),
		"snapshotArchiveSha256": cpSHA,
		"snapshotArchiveBase64": base64.StdEncoding.EncodeToString(cpArch),
	}

	// Non-existent workItemId -> 404.
	plMissing := map[string]any{}
	for k, v := range basePayload {
		plMissing[k] = v
	}
	plMissing["workItemId"] = "wi_does_not_exist"
	if rec := doPost(plMissing); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing workItemId, got %d %s", rec.Code, rec.Body.String())
	}

	// Mismatched project workItemId -> 400.
	plMismatch := map[string]any{}
	for k, v := range basePayload {
		plMismatch[k] = v
	}
	plMismatch["workItemId"] = wi2.ID
	if rec := doPost(plMismatch); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for workItem project mismatch, got %d %s", rec.Code, rec.Body.String())
	}

	// Invalid recipient -> 400.
	plBadUser := map[string]any{}
	for k, v := range basePayload {
		plBadUser[k] = v
	}
	plBadUser["targetUserName"] = "Ghost"
	if rec := doPost(plBadUser); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid recipient, got %d %s", rec.Code, rec.Body.String())
	}

	// Confirm ZERO leaked snapshot directories on disk under _checkpoints.
	entries, err := os.ReadDir(filepath.Join(snapRoot, "_checkpoints"))
	if err == nil && len(entries) > 0 {
		t.Fatalf("expected 0 leaked snapshot dirs after rejected checkpoint requests, found %d", len(entries))
	}
}

func TestCheckpointRecipientResolutionAndAssignedReadyFilter(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "test-secret-cp-assign-0123456789abcdef012345")
	t.Setenv("WEBUDDY_TAKEOVER_SNAPSHOT_DIR", filepath.Join(tmp, "snaps"))
	defaultTenantStore.resetForTest(tmp)
	defaultGovStore.resetForTest(tmp)
	defaultSharedKBStore.resetForTest(tmp)

	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	alice, _ := s.CreateLocalAccount("alice_cp", "pass-123456", true)
	alice.ChineseName = "Alice"
	_ = s.PutUser(alice)
	bob, _ := s.CreateLocalAccount("bob_cp", "pass-123456", false)
	bob.ChineseName = "Bob"
	_ = s.PutUser(bob)

	proj := domain.Project{
		ID:      "proj_cp_filter",
		Key:     "CPF",
		Name:    "Checkpoint Filter Test",
		OwnerID: alice.ID,
		Members: []domain.ProjectMember{{UserID: alice.ID, Role: "maintainer"}, {UserID: bob.ID, Role: "member"}},
	}
	_ = s.PutProject(proj)
	defaultTenantStore.ensureLoaded()
	defaultTenantStore.mu.Lock()
	if def, exists := defaultTenantStore.state.Tenants[DefaultTenantID]; exists {
		def.Members = append(def.Members,
			TenantMember{UserID: alice.ID, Role: "owner"},
			TenantMember{UserID: bob.ID, Role: "member"},
		)
		defaultTenantStore.state.Tenants[DefaultTenantID] = def
		defaultTenantStore.state.UserActiveTenant[alice.ID] = DefaultTenantID
		defaultTenantStore.state.UserActiveTenant[bob.ID] = DefaultTenantID
	}
	defaultTenantStore.mu.Unlock()

	h := New(s, engine.New(s, runtime.NewManager(filepath.Join(tmp, "ws"))), tracker.NewService(), "", "")
	doJSON := func(method, path string, u domain.User, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req = authedRequest(t, req, u)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	cpArch, cpSHA := buildTestTarGz(t, map[string]string{"a.txt": "hello\n"})
	// Unknown targetUserName MUST return 400.
	bad := doJSON(http.MethodPost, "/api/v1/checkpoints", alice, map[string]any{
		"projectId":             proj.ID,
		"collabMode":            "handoff",
		"targetUserName":        "NonExistentPerson",
		"goal":                  "bad assignee",
		"treeSha":               strings.Repeat("a", 40),
		"snapshotArchiveSha256": cpSHA,
		"snapshotArchiveBase64": base64.StdEncoding.EncodeToString(cpArch),
	})
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown targetUserName, got %d %s", bad.Code, bad.Body.String())
	}

	// Valid unique targetUserName resolves to Bob's numeric ID.
	okRec := doJSON(http.MethodPost, "/api/v1/checkpoints", alice, map[string]any{
		"projectId":             proj.ID,
		"collabMode":            "handoff",
		"targetUserName":        "Bob",
		"goal":                  "给 Bob 的交接",
		"treeSha":               strings.Repeat("b", 40),
		"snapshotArchiveSha256": cpSHA,
		"snapshotArchiveBase64": base64.StdEncoding.EncodeToString(cpArch),
	})
	if okRec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for valid recipient name, got %d %s", okRec.Code, okRec.Body.String())
	}
	var resp struct {
		Checkpoint domain.WorkCheckpoint `json:"checkpoint"`
	}
	_ = json.Unmarshal(okRec.Body.Bytes(), &resp)
	if resp.Checkpoint.TargetUserID != bob.ID {
		t.Fatalf("expected resolved TargetUserID=%d, got %d", bob.ID, resp.Checkpoint.TargetUserID)
	}

	// Bob sees it in assigned_to_me while ready.
	list1 := doJSON(http.MethodGet, "/api/v1/checkpoints?scope=assigned_to_me", bob, nil)
	if list1.Code != http.StatusOK || !strings.Contains(list1.Body.String(), resp.Checkpoint.ID) {
		t.Fatalf("expected Bob assigned_to_me to include ready checkpoint: %d %s", list1.Code, list1.Body.String())
	}
	// Accept it -> MUST disappear from default assigned_to_me (status=ready filter).
	acc := doJSON(http.MethodPost, "/api/v1/checkpoints/"+resp.Checkpoint.ID+"/accept", bob, map[string]any{})
	if acc.Code != http.StatusOK {
		t.Fatalf("accept failed: %d %s", acc.Code, acc.Body.String())
	}
	list2 := doJSON(http.MethodGet, "/api/v1/checkpoints?scope=assigned_to_me", bob, nil)
	if strings.Contains(list2.Body.String(), resp.Checkpoint.ID) {
		t.Fatalf("expected accepted checkpoint excluded from assigned_to_me: %s", list2.Body.String())
	}
}
