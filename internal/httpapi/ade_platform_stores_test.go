package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"agentflow/internal/auth"
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func isolateADEStores(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("AGENTFLOW_LEGACY_JSON_FALLBACK", "")
	t.Setenv("WEBUDDY_DATA_DIR", dir)
	t.Setenv("AGENTFLOW_MCP_V2_STORE", filepath.Join(dir, "mcp_v2.json"))
	t.Setenv("AGENTFLOW_AUTOTEST_DIR", filepath.Join(dir, "autotest"))

	tenant, gov, ram, mcp := defaultTenantStore, defaultGovStore, defaultGovernanceStore, defaultMCPv2Store
	heal, takeover, auto, kb := defaultSelfHealStore, defaultTakeoverStore, defaultAutoTestStore, defaultSharedKBStore
	t.Cleanup(func() {
		BindADEPlatformStateRepo(nil)
		defaultTenantStore, defaultGovStore, defaultGovernanceStore, defaultMCPv2Store = tenant, gov, ram, mcp
		defaultSelfHealStore, defaultTakeoverStore, defaultAutoTestStore, defaultSharedKBStore = heal, takeover, auto, kb
	})
	defaultTenantStore = &tenantStore{}
	defaultGovStore = &governanceStore{}
	defaultGovernanceStore = &ramGovernanceStore{path: filepath.Join(dir, "webuddy-governance.json")}
	defaultMCPv2Store = &sharedContextStore{}
	defaultSelfHealStore = &selfHealStore{path: filepath.Join(dir, "selfheal-incidents.json")}
	defaultTakeoverStore = &takeoverSnapshotStore{baseDir: filepath.Join(dir, "takeover")}
	defaultAutoTestStore = &autoTestStore{}
	defaultSharedKBStore = &sharedKBStore{}
	resetFileBackedStoresForTest(dir)
	return dir
}

func openADEStore(t *testing.T, path string) *repo.Store {
	t.Helper()
	db, err := repo.OpenTestFile(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

func assertNoADEJSON(t *testing.T, dir string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && filepath.Ext(path) == ".json" {
			t.Errorf("unexpected JSON write: %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func exportAndApplyManualLegacyTSV(db *repo.Store) error {
	var buf bytes.Buffer
	if err := ExportValidatedLegacyADEPlatformStatesTSV(&buf); err != nil {
		return err
	}
	for _, line := range strings.Split(buf.String(), "\n") {
		if line == "" {
			continue
		}
		ns, payload, ok := strings.Cut(line, "\t")
		if !ok {
			return fmt.Errorf("invalid TSV row: %q", line)
		}
		// Simulate MySQL manual `LOAD DATA LOCAL INFILE ... IGNORE INTO TABLE ade_platform_states`.
		if err := db.DB.Exec(
			`INSERT INTO ade_platform_states (namespace, payload, updated_at) SELECT ?, ?, CURRENT_TIMESTAMP WHERE NOT EXISTS (SELECT 1 FROM ade_platform_states WHERE namespace = ?)`,
			ns, payload, ns,
		).Error; err != nil {
			return err
		}
	}
	return nil
}

func checkADEError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func addDefaultTeamForTest(t *testing.T, owner int64, members ...int64) {
	t.Helper()
	checkADEError(t, defaultTenantStore.mutateTenantState(func(state *tenantStateSnapshot) error {
		team := state.Tenants[DefaultTenantID]
		team.Members = append(team.Members, TenantMember{UserID: owner, Role: "owner"})
		state.UserActiveTenant[owner] = DefaultTenantID
		for _, id := range members {
			team.Members = append(team.Members, TenantMember{UserID: id, Role: "member"})
			state.UserActiveTenant[id] = DefaultTenantID
		}
		state.Tenants[DefaultTenantID] = team
		return nil
	}))
}

type adeStoreRecords struct {
	Tenant   string
	Policy   PlatformPolicy
	User     UserRBACRecord
	Share    ResourceShare
	Context  sharedContextEntry
	Token    tokenScopePolicy
	Incident SelfHealIncident
	Snapshot storedTakeoverSnapshot
	Case     AutoTestCase
	Item     SharedKnowledgeItem
}

func adeRecords() adeStoreRecords {
	now := time.Now().UTC()
	return adeStoreRecords{
		Tenant:   "team",
		Policy:   PlatformPolicy{DefaultUserRole: "viewer", UpdatedBy: "owner"},
		User:     UserRBACRecord{Role: "member", Disabled: true, Note: "rbac"},
		Share:    ResourceShare{ID: "share", SourceTenantID: "team", TargetTenantIDs: []string{"other"}},
		Context:  sharedContextEntry{ProjectID: "project", Key: "key", Content: "context"},
		Token:    tokenScopePolicy{ProjectIDs: []string{"project"}, Scopes: []string{"context:read"}},
		Incident: SelfHealIncident{ID: "incident", Symptom: "branch mismatch"},
		Snapshot: storedTakeoverSnapshot{
			Manifest: domain.CandidateFreezeManifest{TopicID: "topic", CandidateID: "candidate", ChangedFiles: []string{"main.go"}},
			PRStatus: &domain.CandidatePRDeliveryStatus{PRNumber: 17}, LastVerifiedAt: &now,
			SnapshotArchivePath: "snapshot.tar.gz", GitBundlePath: "repo.bundle", BaselinePatchPath: "base.patch",
		},
		Case: AutoTestCase{ID: "case", Title: "checkout", UpdatedAt: now},
		Item: SharedKnowledgeItem{ID: "item", TenantID: "team", Content: "知识库 📚"},
	}
}

func writeADERecords(t *testing.T) adeStoreRecords {
	t.Helper()
	r := adeRecords()
	checkADEError(t, defaultTenantStore.bindProjectTenant("project", r.Tenant))
	checkADEError(t, defaultGovStore.savePolicy(r.Policy))
	checkADEError(t, defaultGovStore.setUserRecord(42, r.User))
	err := defaultGovernanceStore.mutate(func(snap *governanceSnapshot) error {
		snap.Shares = append(snap.Shares, r.Share)
		return nil
	})
	checkADEError(t, err)

	r.Context, err = defaultMCPv2Store.saveContext("project", "key", r.Context.Content, []string{"tag"}, 0, "owner", "cli")
	checkADEError(t, err)
	_, err = defaultMCPv2Store.setTokenPolicy("token", r.Token.ProjectIDs, r.Token.Scopes)
	checkADEError(t, err)
	r.Incident = defaultSelfHealStore.Record(r.Incident)
	checkADEError(t, defaultTakeoverStore.put(&r.Snapshot))
	checkADEError(t, defaultAutoTestStore.putCase(r.Case))
	r.Item, err = defaultSharedKBStore.upsert(r.Item)
	checkADEError(t, err)
	return r
}

func assertADERecords(t *testing.T, want adeStoreRecords) {
	t.Helper()
	if _, ok := defaultTenantStore.getTenant(DefaultTenantID); !ok {
		t.Error("missing default tenant")
	}
	user, _ := defaultGovStore.getUserRecord(42)
	shares, _ := defaultGovernanceStore.listSharesForTenant("team")
	entries, _ := defaultMCPv2Store.getContext("project", "key", "")
	incidents := defaultSelfHealStore.List()
	snap, _ := defaultTakeoverStore.get("topic", "candidate")
	tc, _ := defaultAutoTestStore.getCase("case")
	item, _ := defaultSharedKBStore.get("team", "item")
	for _, c := range []struct {
		name      string
		got, want any
	}{
		{"tenants", defaultTenantStore.projectTenant("project"), want.Tenant},
		{"platform_policy", defaultGovStore.getPolicy(), want.Policy},
		{"user_rbac", user, want.User},
		{"ram_governance", shares, []ResourceShare{want.Share}},
		{"mcp_v2 entries", entries, []sharedContextEntry{want.Context}},
		{"mcp_v2 policies", defaultMCPv2Store.getTokenPolicy("token"), want.Token},
		{"selfheal_incidents", incidents, []SelfHealIncident{want.Incident}},
		{"takeover", snap, &want.Snapshot},
		{"autotest", tc, want.Case},
		{"shared_kb", item, want.Item},
	} {
		if !reflect.DeepEqual(c.got, c.want) {
			t.Errorf("%s: got %+v, want %+v", c.name, c.got, c.want)
		}
	}
}

func TestADEPlatformStoresPersistAcrossRestartWithoutJSONWrites(t *testing.T) {
	dir := isolateADEStores(t)
	path := filepath.Join(t.TempDir(), "platform.db")
	db := openADEStore(t, path)
	BindADEPlatformStateRepo(db)
	want := writeADERecords(t)
	assertNoADEJSON(t, dir)
	db.Close()
	BindADEPlatformStateRepo(nil)
	BindADEPlatformStateRepo(openADEStore(t, path))
	assertADERecords(t, want)
	assertNoADEJSON(t, dir)
}

func TestADEPlatformStoresOneTimeLegacyImport(t *testing.T) {
	dir := isolateADEStores(t)
	r := adeRecords()
	files := []struct {
		ns, path string
		value    any
	}{
		{"tenants", ".webuddy-tenants.json", tenantStateSnapshot{ProjectTenants: map[string]string{"project": r.Tenant}}},
		{"platform_policy", ".webuddy-platform-policy.json", r.Policy},
		{"user_rbac", ".webuddy-user-rbac.json", map[int64]UserRBACRecord{42: r.User}},
		{"ram_governance", "webuddy-governance.json", governanceSnapshot{Shares: []ResourceShare{r.Share}}},
		{"mcp_v2", "mcp_v2.json", map[string]any{"entries": map[string]sharedContextEntry{"project|key": r.Context}, "tokenPolicies": map[string]tokenScopePolicy{"token": r.Token}}},
		{"selfheal_incidents", "selfheal-incidents.json", []SelfHealIncident{r.Incident}},
		{"takeover_manifest:topic|candidate", "takeover/topic/candidate/manifest.json", r.Snapshot},
		{"autotest", "autotest/store.json", autoTestStoreData{Cases: []AutoTestCase{r.Case}}},
		{"shared_kb", ".webuddy-shared-kb.json", []SharedKnowledgeItem{r.Item}},
	}
	for _, f := range files {
		path := filepath.Join(dir, f.path)
		raw, err := json.Marshal(f.value)
		checkADEError(t, err)
		checkADEError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		checkADEError(t, os.WriteFile(path, raw, 0o600))
	}
	db := openADEStore(t, filepath.Join(t.TempDir(), "platform.db"))
	BindADEPlatformStateRepo(db)
	assertADERecords(t, r)
	assertMissing := func() {
		t.Helper()
		for _, f := range files {
			if _, found, err := db.PlatformState.Load(f.ns); err != nil || found {
				t.Fatalf("%s was persisted before import: found=%v err=%v", f.ns, found, err)
			}
		}
	}
	assertMissing()
	if got := defaultTenantStore.activeTenantForUser(999, false); got != "" {
		t.Fatalf("read created tenant %q", got)
	}
	assertMissing()
	tenants := filepath.Join(dir, files[0].path)
	for _, bad := range []string{`"wrong type"`, "null", "[]", "  ", `{"tenants":123}`, `{"wrong":true}`, "{}{}"} {
		checkADEError(t, os.WriteFile(tenants, []byte(bad), 0600))
		if defaultTenantStore.projectTenant("project") != tenantStateUnavailableID || defaultTenantStore.bindProjectTenant("other", "t") == nil {
			t.Fatalf("accepted invalid legacy state: %q", bad)
		}
		if err := ExportValidatedLegacyADEPlatformStatesTSV(&bytes.Buffer{}); err == nil {
			t.Fatalf("TSV export accepted %q", bad)
		}
		assertMissing()
	}
	fixed, err := json.Marshal(files[0].value)
	checkADEError(t, err)
	checkADEError(t, os.WriteFile(tenants, fixed, 0600))
	assertADERecords(t, r)
	assertMissing()
	if err := VerifyLegacyADEPlatformStatesImported(db); err == nil {
		t.Fatal("expected VerifyLegacyADEPlatformStatesImported to fail before manual SQL migration")
	}
	// Runtime writes must NOT implicitly migrate valid local legacy files into SQL before operator migration.
	if err := defaultTenantStore.bindProjectTenant("unmigrated-proj", "team"); err == nil {
		t.Fatal("expected runtime write to refuse implicit migration of unmigrated legacy snapshot")
	}
	assertMissing()
	checkADEError(t, exportAndApplyManualLegacyTSV(db))
	checkADEError(t, VerifyLegacyADEPlatformStatesImported(db))
	for _, f := range files {
		raw, found, err := db.PlatformState.Load(f.ns)
		checkADEError(t, err)
		want, err := json.Marshal(f.value)
		checkADEError(t, err)
		if !found || !bytes.Equal(raw, want) {
			t.Errorf("wrong imported payload for %s: %s", f.ns, raw)
		}
	}
	// Re-applying LOAD DATA ... IGNORE is idempotent (existing SQL rows are never overwritten),
	// AND VerifyLegacyADEPlatformStatesImported MUST fail if a local legacy file conflicts with
	// a pre-existing SQL row so operators never cut over onto divergent/empty SQL state.
	checkADEError(t, os.WriteFile(tenants, []byte(`{"projectTenants":{"project":"different"}}`), 0o600))
	checkADEError(t, exportAndApplyManualLegacyTSV(db))
	if err := VerifyLegacyADEPlatformStatesImported(db); err == nil {
		t.Fatal("expected VerifyLegacyADEPlatformStatesImported to reject divergence between local legacy snapshot and pre-existing SQL row")
	}
	for _, f := range files {
		checkADEError(t, os.Remove(filepath.Join(dir, f.path)))
	}
	checkADEError(t, os.RemoveAll(filepath.Join(dir, "takeover")))
	// Once local legacy files are archived/removed after matching cutover, live SQL rows validate cleanly.
	checkADEError(t, VerifyLegacyADEPlatformStatesImported(db))
	BindADEPlatformStateRepo(db)
	assertADERecords(t, r)
}

func TestADEPlatformStoresBindNilClearsState(t *testing.T) {
	dir := isolateADEStores(t)
	db := openADEStore(t, filepath.Join(t.TempDir(), "platform.db"))
	BindADEPlatformStateRepo(db)
	writeADERecords(t)
	BindADEPlatformStateRepo(nil)
	if adePlatformStateRepo() != nil || defaultTenantStore.loaded.Load() || defaultGovStore.loaded ||
		defaultGovernanceStore.loaded.Load() || defaultMCPv2Store.loaded || defaultSelfHealStore.ready ||
		len(defaultTakeoverStore.records) != 0 || defaultAutoTestStore.loaded || defaultSharedKBStore.loaded {
		t.Fatal("binding or cache survived unbind")
	}
	if defaultTenantStore.projectTenant("project") != DefaultTenantID || len(defaultSelfHealStore.List()) != 0 {
		t.Fatal("SQL records leaked into memory-only stores")
	}
	want := writeADERecords(t)
	assertADERecords(t, want)
	assertNoADEJSON(t, dir)
}

func TestADEPlatformStoresTakeoverLongKeyAndCopy(t *testing.T) {
	dir := isolateADEStores(t)
	db := openADEStore(t, filepath.Join(t.TempDir(), "platform.db"))
	BindADEPlatformStateRepo(db)
	rec := adeRecords().Snapshot
	topic := strings.Repeat("topic", 50)
	rec.Manifest.TopicID = topic
	rec.Manifest.ProjectID = "team"
	checkADEError(t, defaultTakeoverStore.put(&rec))
	rec.PRStatus.PRNumber = 0
	check := func() *storedTakeoverSnapshot {
		t.Helper()
		got, ok := defaultTakeoverStore.get(topic, "candidate")
		if !ok || got.PRStatus.PRNumber != 17 || got.LastVerifiedAt.IsZero() || got.Manifest.ChangedFiles[0] != "main.go" {
			t.Fatalf("missing or aliased snapshot: %+v", got)
		}
		return got
	}
	other := &takeoverSnapshotStore{baseDir: defaultTakeoverStore.rootDir()}
	if got := other.projectForCandidate("candidate"); got != "team" {
		t.Fatalf("missing cross-instance takeover project: %q", got)
	}
	stale, ok := other.get(topic, "candidate")
	if !ok {
		t.Fatal("missing takeover")
	}
	got := check()
	got.PRStatus.PRNumber = 2
	*got.LastVerifiedAt = time.Time{}
	got.Manifest.ChangedFiles[0] = "modified"
	check()
	BindADEPlatformStateRepo(db)
	fresh := check()
	fresh.Manifest.ProjectID = "private"
	checkADEError(t, defaultTakeoverStore.put(fresh))
	if err := other.put(stale); err == nil {
		t.Fatal("stale takeover replaced newer snapshot")
	}
	if current, ok := other.get(topic, "candidate"); !ok || current.Manifest.ProjectID != "private" {
		t.Fatal("stale takeover read")
	}
	assertNoADEJSON(t, dir)
}

func TestADEPlatformStoresLegacyErrorsAndMCPFallback(t *testing.T) {
	dir := isolateADEStores(t)
	db := openADEStore(t, filepath.Join(t.TempDir(), "platform.db"))
	BindADEPlatformStateRepo(db)
	for _, raw := range []string{"", "  ", "{"} {
		checkADEError(t, os.WriteFile(defaultSharedKBStore.path, []byte(raw), 0o600))
		if err := defaultSharedKBStore.ensureLoadedWithError(); err == nil {
			t.Fatalf("accepted bad KB: %q", raw)
		}
	}
	p := defaultMCPv2Store.resolvePath()
	checkADEError(t, os.WriteFile(filepath.Join(dir, ".webuddy-mcp-v2.json"), []byte(`{"tokenPolicies":{"token":{"scopes":["read"]}}}`), 0o600))
	if len(defaultMCPv2Store.getTokenPolicy("token").Scopes) != 0 {
		t.Fatal("explicit override picked up home file")
	}
	bad := filepath.Join(dir, "bad.json")
	checkADEError(t, os.WriteFile(bad, []byte("{"), 0o600))
	t.Setenv("AGENTFLOW_MCP_V2_STORE", bad)
	if defaultMCPv2Store.policyLoadError() == nil {
		t.Fatal("corrupt legacy MCP store accepted")
	}
	t.Setenv("AGENTFLOW_MCP_V2_STORE", "")
	if got := defaultMCPv2Store.getTokenPolicy("token").Scopes; !reflect.DeepEqual(got, []string{"read"}) {
		t.Fatalf("missing home fallback: %v", got)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("unexpected MCP copy: %v", err)
	}
	// Runtime writes must NOT implicitly migrate the legacy file into SQL before operator import.
	defaultMCPv2Store.recordAudit(mcpAuditEntry{})
	if _, found, err := db.PlatformState.Load("mcp_v2"); err != nil || found {
		t.Fatalf("audit implicitly migrated legacy MCP file before operator import: found=%v err=%v", found, err)
	}
	checkADEError(t, os.Remove(bad))
	checkADEError(t, os.WriteFile(defaultSharedKBStore.path, []byte(`[]`), 0o600))
	checkADEError(t, exportAndApplyManualLegacyTSV(db))
	defaultMCPv2Store.recordAudit(mcpAuditEntry{})
	if got := defaultMCPv2Store.getTokenPolicy("token").Scopes; !reflect.DeepEqual(got, []string{"read"}) {
		t.Fatalf("lost policy after explicit import + audit write: %v", got)
	}
	checkADEError(t, db.DB.Exec("UPDATE ade_platform_states SET payload = ? WHERE namespace = ?", "{", "mcp_v2").Error)
	BindADEPlatformStateRepo(db)
	if defaultMCPv2Store.policyLoadError() == nil {
		t.Fatal("corrupt SQL MCP state accepted")
	}
	if ok, _ := defaultMCPv2Store.getTokenPolicy("token").allowsTool("context_save"); ok {
		t.Fatal("corrupt policy granted tool access")
	}
	db.Close()
	BindADEPlatformStateRepo(db)
	if defaultMCPv2Store.policyLoadError() == nil || defaultSharedKBStore.ensureLoadedWithError() == nil {
		t.Fatal("SQL load error lost")
	}
	if err := defaultTakeoverStore.put(&storedTakeoverSnapshot{}); err == nil {
		t.Fatal("SQL save error lost")
	}
}

func TestADEPlatformStoresProtectUnreadableState(t *testing.T) {
	isolateADEStores(t)
	db := openADEStore(t, filepath.Join(t.TempDir(), "platform.db"))
	BindADEPlatformStateRepo(db)
	// Valid JSON, but not a valid snapshot for any of these stores.
	const bad = `"wrong type"`
	namespaces := []string{"tenants", "user_rbac", "ram_governance", "mcp_v2", "autotest", "selfheal_incidents"}
	for _, ns := range namespaces {
		checkADEError(t, db.PlatformState.Save(ns, []byte(bad)))
	}
	if defaultTenantStore.bindProjectTenant("p", "t") == nil ||
		defaultGovStore.setUserRecord(1, UserRBACRecord{}) == nil ||
		defaultAutoTestStore.putCase(AutoTestCase{ID: "case"}) == nil {
		t.Fatal("write succeeded after decode failure")
	}
	err := defaultGovernanceStore.mutate(func(*governanceSnapshot) error { return nil })
	if err == nil {
		t.Fatal("RAM governance accepted invalid snapshot")
	}
	if _, err := defaultMCPv2Store.saveContext("p", "k", "text", nil, 0, "", ""); err == nil {
		t.Fatal("MCP accepted invalid snapshot")
	}
	defaultSelfHealStore.Record(SelfHealIncident{ID: "test"})
	for _, ns := range namespaces {
		raw, found, err := db.PlatformState.Load(ns)
		if err != nil || !found || string(raw) != bad {
			t.Errorf("%s changed after decode error: %q, %v", ns, raw, err)
		}
	}
}

func TestADEPlatformStoresRetention(t *testing.T) {
	dir := isolateADEStores(t)
	db := openADEStore(t, filepath.Join(t.TempDir(), "platform.db"))
	BindADEPlatformStateRepo(db)
	_, shots := defaultAutoTestStore.resolvePaths()
	checkADEError(t, os.MkdirAll(shots, 0o700))
	shot := filepath.Join(shots, "old.png")
	checkADEError(t, os.WriteFile(shot, []byte("screenshot"), 0o600))
	s := defaultAutoTestStore
	checkADEError(t, s.mutate(func(data *autoTestStoreData) error {
		data.Precedents = make([]AutoTestPrecedent, 151)
		data.Runs = make([]AutoTestRun, 201)
		data.Runs[0].StepResults = []AutoTestStepResult{{ScreenshotURL: "/shots/old.png"}}
		for i := range data.Runs {
			data.Runs[i].StartedAt = time.Unix(int64(i+1), 0).UTC()
		}
		return nil
	}))
	if _, err := os.Stat(shot); !os.IsNotExist(err) {
		t.Fatalf("evicted screenshot still exists: %v", err)
	}
	g, m, h := defaultGovernanceStore, defaultMCPv2Store, defaultSelfHealStore
	checkADEError(t, g.mutate(func(snap *governanceSnapshot) error {
		snap.Audits = make([]GovernanceAuditEntry, 501)
		return nil
	}))
	checkADEError(t, m.mutate(func(data *mcpV2Snapshot) error {
		data.Audits = make([]mcpAuditEntry, 501)
		return nil
	}))
	checkADEError(t, h.mutate(func(items *[]SelfHealIncident) error {
		*items = make([]SelfHealIncident, 301)
		return nil
	}))
	BindADEPlatformStateRepo(db)
	s.getRun("missing")
	g.listSharesForTenant("team")
	checkADEError(t, m.policyLoadError())
	if len(s.data.Runs) != 200 || len(s.data.Precedents) != 150 || len(g.snap.Audits) != 500 ||
		len(m.audits) != 500 || len(h.List()) != 300 {
		t.Fatal("unexpected history lengths after reload")
	}
	assertNoADEJSON(t, dir)
}

func TestADEPlatformGovernanceConcurrentRBACAndFailClosed(t *testing.T) {
	dir := isolateADEStores(t)
	db := openADEStore(t, filepath.Join(t.TempDir(), "platform.db"))
	BindADEPlatformStateRepo(db)

	govA := &governanceStore{baseDir: filepath.Join(dir, "gov-a")}
	govB := &governanceStore{baseDir: filepath.Join(dir, "gov-b")}
	// Seed both caches with the same empty state.
	govA.ensureLoaded()
	govB.ensureLoaded()

	// Disable different users from stale caches; both updates must survive.
	checkADEError(t, govA.setUserRecord(10, UserRBACRecord{Role: "member", Disabled: true, Note: "a"}))
	checkADEError(t, govB.setUserRecord(20, UserRBACRecord{Role: "member", Disabled: true, Note: "b"}))

	// Reads must observe cross-instance disablement immediately.
	if rec, ok := govA.getUserRecord(20); !ok || !rec.Disabled {
		t.Fatalf("govA did not observe user 20 disablement: rec=%+v ok=%v", rec, ok)
	}
	if rec, ok := govB.getUserRecord(10); !ok || !rec.Disabled {
		t.Fatalf("govB did not observe user 10 disablement: rec=%+v ok=%v", rec, ok)
	}

	checkADEError(t, govB.updateUserRecord(10, func(rec *UserRBACRecord) { rec.Note = "edited" }))
	if rec, _ := govA.getUserRecord(10); !rec.Disabled || rec.Note != "edited" {
		t.Fatalf("partial edit lost disablement: %+v", rec)
	}
	_, err := govA.updatePolicy(func(p *PlatformPolicy) { p.AllowArchiveUpload = false })
	checkADEError(t, err)
	_, err = govB.updatePolicy(func(p *PlatformPolicy) { p.DefaultUserRole = "viewer" })
	checkADEError(t, err)
	if got := govA.getPolicy(); !got.AllowLooseProjects || got.AllowArchiveUpload || got.DefaultUserRole != "viewer" {
		t.Fatalf("policy patch lost fields: %+v", got)
	}
	// Corrupt policy & RBAC rows must fail closed (never permissive defaults / enabled accounts).
	checkADEError(t, db.PlatformState.Save("platform_policy", []byte(`"corrupt"`)))
	checkADEError(t, db.PlatformState.Save("user_rbac", []byte(`"corrupt"`)))
	pol := govA.getPolicy()
	if pol.AllowLooseProjects || pol.AllowArchiveUpload || pol.DefaultUserRole != "viewer" {
		t.Fatalf("expected fail-closed policy, got %+v", pol)
	}
	if rec, ok := govA.getUserRecord(10); !ok || !rec.Disabled {
		t.Fatalf("expected fail-closed RBAC record, got rec=%+v ok=%v", rec, ok)
	}
}

func TestADEPlatformTenantFailClosedOnLoadError(t *testing.T) {
	isolateADEStores(t)
	db := openADEStore(t, filepath.Join(t.TempDir(), "platform.db"))
	BindADEPlatformStateRepo(db)

	checkADEError(t, db.PlatformState.Save("tenants", []byte(`"corrupt"`)))
	if got := defaultTenantStore.projectTenant("proj-isolated"); got != tenantStateUnavailableID {
		t.Fatalf("projectTenant failed open: got %q, want %q", got, tenantStateUnavailableID)
	}
	wf := domain.WorkflowDefinition{ID: "wf-custom", ProjectID: "proj-isolated"}
	if got := defaultTenantStore.workflowTenant(wf); got != tenantStateUnavailableID {
		t.Fatalf("workflowTenant failed open: got %q, want %q", got, tenantStateUnavailableID)
	}

	// Once DB row is repaired, retries recover automatically without rebinding.
	checkADEError(t, db.PlatformState.Save("tenants", []byte(`{"tenants":{"default":{"id":"default"}},"projectTenants":{"proj-isolated":"team-x"}}`)))
	if got := defaultTenantStore.projectTenant("proj-isolated"); got != "team-x" {
		t.Fatalf("projectTenant did not recover after transient error: got %q", got)
	}
}

func TestADEPlatformMCPv2RetriesAfterTransientLoadError(t *testing.T) {
	isolateADEStores(t)
	db := openADEStore(t, filepath.Join(t.TempDir(), "platform.db"))
	BindADEPlatformStateRepo(db)

	checkADEError(t, db.PlatformState.Save("mcp_v2", []byte(`"corrupt"`)))
	if err := defaultMCPv2Store.policyLoadError(); err == nil {
		t.Fatal("expected load error for corrupt mcp_v2 row")
	}

	// Fix DB row in-place; next call must retry and succeed without rebinding.
	checkADEError(t, db.PlatformState.Save("mcp_v2", []byte(`{"entries":{"p1|k1":{"projectId":"p1","key":"k1","content":"ok"}}}`)))
	if err := defaultMCPv2Store.policyLoadError(); err != nil {
		t.Fatalf("expected MCPv2 recovery without rebind, got: %v", err)
	}
	entries, ok := defaultMCPv2Store.getContext("p1", "k1", "")
	if !ok || len(entries) != 1 || entries[0].Content != "ok" {
		t.Fatalf("expected recovered entry, got ok=%v entries=%+v", ok, entries)
	}
}

func TestNewServerBindsADEPlatformStoresToSQL(t *testing.T) {
	dir := isolateADEStores(t)
	dbPath := filepath.Join(t.TempDir(), "server-platform.db")

	db1, err := repo.OpenTestFile(dbPath)
	checkADEError(t, err)
	_ = New(db1, engine.New(db1, runtime.NewManager(filepath.Join(dir, "ws1"))), tracker.NewService(), "", "")
	if adePlatformStateRepo() != db1.PlatformState {
		t.Fatalf("expected New(...) to bind db1.PlatformState")
	}
	want := writeADERecords(t)
	assertNoADEJSON(t, dir)

	// Closing ephemeral test store unbinds cleanly so later unit tests never hit a closed DB.
	db1.Close()
	if adePlatformStateRepo() != nil {
		t.Fatalf("expected ephemeral test store Close() to unbind closed PlatformStateRepo")
	}

	// Restarting a fresh server against the same SQLite file recovers all 8 namespaces from SQL.
	db2 := openADEStore(t, dbPath)
	_ = New(db2, engine.New(db2, runtime.NewManager(filepath.Join(dir, "ws2"))), tracker.NewService(), "", "")
	if adePlatformStateRepo() != db2.PlatformState {
		t.Fatalf("expected New(...) to bind db2.PlatformState")
	}
	assertADERecords(t, want)
	assertNoADEJSON(t, dir)
}

func TestADEPlatformStoresBindDoesNotSeed(t *testing.T) {
	isolateADEStores(t)
	BindADEPlatformStateRepo(nil)
	writeADERecords(t)
	db := openADEStore(t, filepath.Join(t.TempDir(), "bind.db"))
	BindADEPlatformStateRepo(db)
	var count int64
	checkADEError(t, db.DB.Table("ade_platform_states").Count(&count).Error)
	if count != 0 {
		t.Fatalf("binding persisted %d rows", count)
	}
}

func TestADEPlatformLegacyFallbackRequiresExplicitImportBeforeWrite(t *testing.T) {
	dir := isolateADEStores(t)
	db := openADEStore(t, filepath.Join(t.TempDir(), "fallback.db"))
	BindADEPlatformStateRepo(db)
	path := filepath.Join(dir, ".webuddy-user-rbac.json")
	checkADEError(t, os.WriteFile(path, []byte(`{"1":{"disabled":true}}`), 0600))
	for _, flag := range []string{"0", "False", " OFF "} {
		t.Setenv("AGENTFLOW_LEGACY_JSON_FALLBACK", flag)
		if _, ok := defaultGovStore.getUserRecord(1); ok {
			t.Fatalf("fallback enabled with %q", flag)
		}
	}
	t.Setenv("AGENTFLOW_LEGACY_JSON_FALLBACK", "")
	if err := defaultGovStore.setUserRecord(2, UserRBACRecord{Role: "member"}); err == nil {
		t.Fatal("expected runtime write to refuse implicit migration of unmigrated legacy RBAC file")
	}
	if _, found, err := db.PlatformState.Load("user_rbac"); err != nil || found {
		t.Fatalf("runtime write implicitly migrated legacy RBAC file: found=%v err=%v", found, err)
	}
	checkADEError(t, exportAndApplyManualLegacyTSV(db))
	checkADEError(t, defaultGovStore.setUserRecord(2, UserRBACRecord{Role: "member"}))
	t.Setenv("AGENTFLOW_LEGACY_JSON_FALLBACK", "off")
	if rec, ok := defaultGovStore.getUserRecord(1); !ok || !rec.Disabled {
		t.Fatal("explicit import + write lost legacy user")
	}
	checkADEError(t, os.WriteFile(defaultSharedKBStore.path, []byte("null"), 0600))
	_, err := defaultSharedKBStore.upsert(adeRecords().Item)
	checkADEError(t, err)
}

func TestADEPlatformTenantConcurrentUpdates(t *testing.T) {
	isolateADEStores(t)
	db := openADEStore(t, filepath.Join(t.TempDir(), "tenants.db"))
	BindADEPlatformStateRepo(db)
	a, b := &tenantStore{}, &tenantStore{}
	checkADEError(t, a.upsertMember(DefaultTenantID, 1, "member"))
	checkADEError(t, a.upsertMember(DefaultTenantID, 2, "member"))
	if _, ok := b.userTenantRole(DefaultTenantID, 1); !ok {
		t.Fatal("initial member missing")
	}
	checkADEError(t, a.removeMember(DefaultTenantID, 1))
	checkADEError(t, a.bindProjectTenant("p", "other"))
	if _, ok := b.userTenantRole(DefaultTenantID, 1); ok || b.projectTenant("p") != "other" {
		t.Fatal("stale tenant read")
	}
	// Change the row again after B refreshed so its write starts from a stale cache.
	checkADEError(t, a.bindProjectTenant("p", "private"))
	_, err := b.switchActiveTenant(2, DefaultTenantID, true)
	checkADEError(t, err)
	if a.activeTenantForUser(2, false) != DefaultTenantID {
		t.Fatal("tenant switch missing")
	}
	if _, err := b.switchActiveTenant(1, DefaultTenantID, true); err == nil {
		t.Fatal("revoked user could switch back")
	}
	if _, ok := a.userTenantRole(DefaultTenantID, 1); ok || a.projectTenant("p") != "private" {
		t.Fatal("switch resurrected revoked access")
	}
}

func TestADEPlatformMCPConcurrentUpdates(t *testing.T) {
	isolateADEStores(t)
	db := openADEStore(t, filepath.Join(t.TempDir(), "mcp.db"))
	BindADEPlatformStateRepo(db)
	a, b := &sharedContextStore{}, &sharedContextStore{}
	checkADEError(t, b.policyLoadError())
	pol, err := a.setTokenPolicy("token", []string{"private"}, []string{"context:read"})
	checkADEError(t, err)
	if !reflect.DeepEqual(b.getTokenPolicy("token"), pol) {
		t.Fatal("stale policy read")
	}
	pol, err = a.setTokenPolicy("token", []string{"limited"}, []string{"context:read"})
	checkADEError(t, err)
	_, err = b.saveContext("p", "key", "content", nil, 0, "", "")
	checkADEError(t, err)
	if !reflect.DeepEqual(a.getTokenPolicy("token"), pol) {
		t.Fatal("context write clobbered policy")
	}
	pol, err = a.setTokenPolicy("token", []string{"limited"}, []string{"kb:read"})
	checkADEError(t, err)
	b.recordAudit(mcpAuditEntry{})
	if !reflect.DeepEqual(a.getTokenPolicy("token"), pol) || len(a.listAuditsFiltered(10, nil)) != 1 {
		t.Fatal("audit write lost policy or audit")
	}
	if entries, ok := a.getContext("p", "key", ""); !ok || entries[0].Content != "content" {
		t.Fatal("policy write lost context")
	}
}

func TestADEPlatformStoresMergeIndependentEdits(t *testing.T) {
	isolateADEStores(t)
	db := openADEStore(t, filepath.Join(t.TempDir(), "merge.db"))
	BindADEPlatformStateRepo(db)
	r := adeRecords()

	ram := &ramGovernanceStore{}
	ram.listSharesForTenant("team")
	checkADEError(t, defaultGovernanceStore.mutate(func(s *governanceSnapshot) error {
		s.Shares = append(s.Shares, r.Share)
		return nil
	}))
	checkADEError(t, ram.mutate(func(s *governanceSnapshot) error {
		s.recordAudit("team", "user", "admin", "edit", "", "")
		return nil
	}))
	if shares, _ := defaultGovernanceStore.listSharesForTenant("team"); len(shares) != 1 {
		t.Fatal("audit discarded share")
	}

	heal := &selfHealStore{path: defaultSelfHealStore.path}
	heal.List()
	r.Incident.Timestamp = time.Unix(1, 0).UTC()
	defaultSelfHealStore.Record(r.Incident)
	heal.Record(SelfHealIncident{ID: "second"})
	if _, ok := defaultSelfHealStore.MarkReviewed(r.Incident.ID, "admin", "checked"); !ok {
		t.Fatal("lost first incident")
	}
	if list := heal.List(); len(list) != 2 || list[1].Status != "reviewed" {
		t.Fatalf("stale incident history: %+v", list)
	}

	auto := &autoTestStore{}
	auto.getCase("case")
	checkADEError(t, defaultAutoTestStore.putCase(r.Case))
	checkADEError(t, auto.appendRun(AutoTestRun{ID: "run"}))
	if _, ok := auto.getCase("case"); !ok {
		t.Fatal("run discarded case")
	}
	if _, ok := defaultAutoTestStore.getRun("run"); !ok {
		t.Fatal("missing run")
	}

	kb := &sharedKBStore{path: defaultSharedKBStore.path}
	kb.list("team", "", "")
	_, rollback, err := defaultSharedKBStore.upsertWithRollback(r.Item)
	checkADEError(t, err)
	other := SharedKnowledgeItem{ID: "other", TenantID: "team", Title: "other", Content: "second"}
	_, err = kb.upsert(other)
	checkADEError(t, err)
	if _, ok := kb.get("team", "item"); !ok {
		t.Fatal("KB edit lost preceding item")
	}
	checkADEError(t, rollback())
	if items := kb.list("team", "", ""); len(items) != 1 || items[0].ID != "other" {
		t.Fatalf("rollback changed unrelated items: %+v", items)
	}
}

func TestADEPlatformTenantLoadFailureNeverLeaksProjectsOrWorkflows(t *testing.T) {
	dir := isolateADEStores(t)
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "tenant-fail-closed-isolation-secret")

	db := openADEStore(t, filepath.Join(t.TempDir(), "tenant-fail-closed.db"))
	srv := New(db, engine.New(db, runtime.NewManager(filepath.Join(dir, "ws"))), tracker.NewService(), "", "")

	alice, err := db.CreateLocalAccount("alice_fc", "pass-123456", false)
	checkADEError(t, err)
	bob, err := db.CreateLocalAccount("bob_fc", "pass-123456", false)
	checkADEError(t, err)

	tidAlice := defaultTenantStore.ensurePersonalTenantForUser(alice.ID, alice.LoginName)
	tidBob := defaultTenantStore.ensurePersonalTenantForUser(bob.ID, bob.LoginName)
	checkADEError(t, db.PutProject(domain.Project{ID: "proj-alice-private", Key: "PA", Name: "Alice Secret", OwnerID: alice.ID}))
	checkADEError(t, db.PutProject(domain.Project{ID: "proj-bob-private", Key: "PB", Name: "Bob Secret", OwnerID: bob.ID}))
	checkADEError(t, defaultTenantStore.bindProjectTenant("proj-alice-private", tidAlice))
	checkADEError(t, defaultTenantStore.bindProjectTenant("proj-bob-private", tidBob))
	checkADEError(t, db.PutWorkflow(domain.WorkflowDefinition{ID: "wf-bob-private", Name: "Bob Custom SOP", ProjectID: "proj-bob-private"}))
	checkADEError(t, defaultTenantStore.bindWorkflowTenant("wf-bob-private", tidBob))

	authClient := auth.NewClient(auth.Config{SessionSecret: "tenant-fail-closed-isolation-secret"})
	tok, err := authClient.SignUser(&auth.User{ID: alice.ID, LoginName: alice.LoginName, AuthTime: time.Now().UTC()})
	checkADEError(t, err)
	aliceCookie := &http.Cookie{Name: authCookieName, Value: tok}

	// Corrupt tenant state in SQL: currentActiveTenant and projectTenant/workflowTenant
	// must NEVER match each other via a shared unavailable sentinel.
	checkADEError(t, db.PlatformState.Save("tenants", []byte(`"corrupt"`)))

	reqProj := httptest.NewRequest(http.MethodGet, "/api/projects", nil)
	reqProj.AddCookie(aliceCookie)
	recProj := httptest.NewRecorder()
	srv.ServeHTTP(recProj, reqProj)
	if recProj.Code != http.StatusOK {
		t.Fatalf("GET /api/projects status = %d, body = %s", recProj.Code, recProj.Body.String())
	}
	var visibleProjs []domain.Project
	checkADEError(t, json.Unmarshal(recProj.Body.Bytes(), &visibleProjs))
	if len(visibleProjs) != 0 {
		t.Fatalf("expected 0 visible projects when tenant state fails to load, leaked: %+v", visibleProjs)
	}

	reqWF := httptest.NewRequest(http.MethodGet, "/api/workflows", nil)
	reqWF.AddCookie(aliceCookie)
	recWF := httptest.NewRecorder()
	srv.ServeHTTP(recWF, reqWF)
	if strings.Contains(recWF.Body.String(), "wf-bob-private") {
		t.Fatalf("leaked cross-tenant workflow when tenant state unavailable: %s", recWF.Body.String())
	}

	reqCreate := httptest.NewRequest(http.MethodPost, "/api/projects", strings.NewReader(`{"id":"proj-new","name":"Should Fail Closed"}`))
	reqCreate.Header.Set("Content-Type", "application/json")
	reqCreate.AddCookie(aliceCookie)
	recCreate := httptest.NewRecorder()
	srv.ServeHTTP(recCreate, reqCreate)
	if recCreate.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST /api/projects must fail closed (503) when tenant state unavailable, got %d: %s", recCreate.Code, recCreate.Body.String())
	}
}

func TestADEPlatformProjectCreateAbortsOnBindFailureAndPreservesApprovedReviewOnTransientReadError(t *testing.T) {
	dir := isolateADEStores(t)
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "bind-abort-and-review-preserve-secret")
	t.Setenv("AGENTFLOW_PLATFORM_ADMINS", "admin_mig")

	db := openADEStore(t, filepath.Join(t.TempDir(), "bind-review.db"))
	srv := New(db, engine.New(db, runtime.NewManager(filepath.Join(dir, "ws"))), tracker.NewService(), "", "")

	admin, err := db.CreateLocalAccount("admin_mig", "pass-123456", true)
	checkADEError(t, err)
	reviewer, err := db.CreateLocalAccount("reviewer_mig", "pass-123456", false)
	checkADEError(t, err)

	authClient := auth.NewClient(auth.Config{SessionSecret: "bind-abort-and-review-preserve-secret"})
	sign := func(u domain.User) *http.Cookie {
		tok, signErr := authClient.SignUser(&auth.User{ID: u.ID, LoginName: u.LoginName, AuthTime: time.Now().UTC()})
		checkADEError(t, signErr)
		return &http.Cookie{Name: authCookieName, Value: tok}
	}
	adminCookie := sign(admin)

	// 1. Unmigrated legacy tenants.json where admin's active tenant is "team-alpha":
	//    currentActiveTenant reads "team-alpha" via read-only legacy fallback,
	//    then bindProjectTenant refuses implicit migration. POST /api/projects MUST abort
	//    without creating an orphan project in DefaultTenantID!
	legacySnap := tenantStateSnapshot{
		Tenants: map[string]Tenant{
			DefaultTenantID: {ID: DefaultTenantID, Name: "默认空间", Slug: "default"},
			"team-alpha": {
				ID:      "team-alpha",
				Name:    "Team Alpha",
				Slug:    "team-alpha",
				OwnerID: admin.ID,
				Members: []TenantMember{{UserID: admin.ID, Role: "owner"}, {UserID: reviewer.ID, Role: "member"}},
			},
		},
		ProjectTenants:   map[string]string{"proj-alpha-existing": "team-alpha"},
		UserActiveTenant: map[int64]string{admin.ID: "team-alpha", reviewer.ID: "team-alpha"},
	}
	checkADEError(t, db.PutProject(domain.Project{
		ID:      "proj-alpha-existing",
		Key:     "PAE",
		Name:    "Existing Alpha Project",
		OwnerID: admin.ID,
		Members: []domain.ProjectMember{{UserID: reviewer.ID, Role: "member"}},
	}))
	rawSnap, err := json.Marshal(legacySnap)
	checkADEError(t, err)
	checkADEError(t, os.WriteFile(defaultTenantStore.legacyPath(), rawSnap, 0o600))

	// Ordinary non-admin member with team full access disabled MUST retain read-only
	// access to their existing tenant projects BEFORE manual SQL migration runs!
	t.Setenv("AGENTFLOW_TEAM_FULL_ACCESS", "false")
	reviewerCookie := sign(reviewer)
	reqReadBefore := httptest.NewRequest(http.MethodGet, "/api/projects", nil)
	reqReadBefore.AddCookie(reviewerCookie)
	recReadBefore := httptest.NewRecorder()
	srv.ServeHTTP(recReadBefore, reqReadBefore)
	if recReadBefore.Code != http.StatusOK || !strings.Contains(recReadBefore.Body.String(), "proj-alpha-existing") {
		t.Fatalf("expected existing non-admin member to retain read-only tenant access before SQL migration, got %d: %s", recReadBefore.Code, recReadBefore.Body.String())
	}

	reqCreate := httptest.NewRequest(http.MethodPost, "/api/projects", strings.NewReader(`{"id":"proj-alpha-new","name":"Alpha Project"}`))
	reqCreate.Header.Set("Content-Type", "application/json")
	reqCreate.AddCookie(adminCookie)
	recCreate := httptest.NewRecorder()
	srv.ServeHTTP(recCreate, reqCreate)
	if recCreate.Code == http.StatusOK {
		t.Fatalf("POST /api/projects succeeded despite failed tenant binding: %s", recCreate.Body.String())
	}
	if _, exists := db.Project("proj-alpha-new"); exists {
		t.Fatal("project was persisted without its tenant mapping after bindProjectTenant failed")
	}

	// After manual SQL migration, POST /api/projects succeeds and binds to team-alpha,
	// and a competing duplicate reservation gets 409 Conflict without deleting the winner's binding.
	checkADEError(t, exportAndApplyManualLegacyTSV(db))
	reqCreate2 := httptest.NewRequest(http.MethodPost, "/api/projects", strings.NewReader(`{"id":"proj-alpha-new","name":"Alpha Project"}`))
	reqCreate2.Header.Set("Content-Type", "application/json")
	reqCreate2.AddCookie(adminCookie)
	recCreate2 := httptest.NewRecorder()
	srv.ServeHTTP(recCreate2, reqCreate2)
	if recCreate2.Code != http.StatusOK {
		t.Fatalf("POST /api/projects after import failed: %d %s", recCreate2.Code, recCreate2.Body.String())
	}
	if _, dupErr := defaultTenantStore.reserveProjectTenant(db, "proj-alpha-new", DefaultTenantID); dupErr == nil {
		t.Fatal("expected duplicate reserveProjectTenant to reject existing project ID")
	}
	if got := defaultTenantStore.projectTenant("proj-alpha-new"); got != "team-alpha" {
		t.Fatalf("projectTenant = %q, want team-alpha", got)
	}

	// 2. Approved formal review MUST NOT be permanently invalidated by MarkReviewInvalidated
	//    during a transient tenant SQL failure!
	now := time.Now().UTC()
	wi := domain.WorkItem{
		ID:                 "wi-review-preserve",
		ProjectID:          "proj-alpha-new",
		Title:              "Keep Approved Review Safe",
		CreatedByUserID:    admin.ID,
		ReviewerUserID:     reviewer.ID,
		CurrentCandidateID: "cand-1",
		Policy:             domain.WorkItemPolicy{RequireHumanReview: true},
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	wi, err = db.CreateWorkItem(wi)
	checkADEError(t, err)
	cand := domain.Candidate{
		ID:         "cand-1",
		WorkItemID: wi.ID,
		TreeSHA:    "tree-sha-1",
		CreatedAt:  now,
	}
	cand, wi, _, err = db.CreateCandidate(cand, true)
	checkADEError(t, err)
	rev := domain.WorkItemReview{
		ID:               "rev-1",
		WorkItemID:       wi.ID,
		CandidateID:      cand.ID,
		ReviewKind:       "formal_human",
		ReviewerUserID:   reviewer.ID,
		Decision:         "approved",
		TreeSHA:          cand.TreeSHA,
		ContextVersion:   wi.ContextVersion,
		DecisionRevision: wi.DecisionRevision,
		Valid:            true,
		CreatedAt:        now,
	}
	_, wi, err = db.RecordReview(repo.RecordReviewTxParams{Review: rev})
	checkADEError(t, err)

	// Simulate transient corruption/unavailability of tenant state in SQL.
	savedTenantsRaw, found, err := db.PlatformState.Load("tenants")
	checkADEError(t, err)
	if !found {
		t.Fatal("expected imported tenants row")
	}
	checkADEError(t, db.PlatformState.Save("tenants", []byte(`"transient-corrupt"`)))

	reqSheet := httptest.NewRequest(http.MethodGet, "/api/v1/work-items/"+wi.ID+"/delivery-sheet", nil)
	reqSheet.AddCookie(adminCookie)
	recSheet := httptest.NewRecorder()
	srv.ServeHTTP(recSheet, reqSheet)
	// Whether delivery-sheet rejects with 403/503 or returns summary, the stored review row MUST remain Valid=true!
	storedRev, revFound, err := db.LatestWorkItemReviewForCandidate(wi.ID, cand.ID)
	checkADEError(t, err)
	if !revFound || !storedRev.Valid {
		t.Fatalf("transient tenant load failure permanently invalidated approved review: found=%v rev=%+v", revFound, storedRev)
	}
	// Direct call to evaluateWorkItemFormalReview(..., persistInvalidation=true) during outage also fails closed without persisting invalidation.
	wiH := &workItemsHandlers{deps: &deps{repo: db}}
	outageSummary := wiH.evaluateWorkItemFormalReview(wi, &cand, true)
	if outageSummary.Valid {
		t.Fatalf("expected review summary Valid=false during tenant outage, got %+v", outageSummary)
	}
	storedRev, _, err = db.LatestWorkItemReviewForCandidate(wi.ID, cand.ID)
	checkADEError(t, err)
	if !storedRev.Valid {
		t.Fatalf("evaluateWorkItemFormalReview persisted permanent invalidation during tenant store outage: %+v", storedRev)
	}

	// Restore tenant state: review is immediately valid & approved again!
	checkADEError(t, db.PlatformState.Save("tenants", savedTenantsRaw))
	recoveredSummary := wiH.evaluateWorkItemFormalReview(wi, &cand, true)
	if !recoveredSummary.Valid || recoveredSummary.Status != "approved" {
		t.Fatalf("expected approved review to recover intact after transient outage, got %+v", recoveredSummary)
	}
}

func TestSOPQuickCreateRejectsWithoutOrphanAgentsWhenTenantReserveFails(t *testing.T) {
	dir := isolateADEStores(t)
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "sop-reserve-fail-secret")
	t.Setenv("AGENTFLOW_PLATFORM_ADMINS", "admin_sop")

	db := openADEStore(t, filepath.Join(t.TempDir(), "platform.db"))
	srv := New(db, engine.New(db, runtime.NewManager(filepath.Join(dir, "ws"))), tracker.NewService(), "", "")

	admin, err := db.CreateLocalAccount("admin_sop", "pass-123456", true)
	checkADEError(t, err)
	authClient := auth.NewClient(auth.Config{SessionSecret: "sop-reserve-fail-secret"})
	tok, err := authClient.SignUser(&auth.User{ID: admin.ID, LoginName: admin.LoginName, AuthTime: time.Now().UTC()})
	checkADEError(t, err)
	adminCookie := &http.Cookie{Name: authCookieName, Value: tok}

	checkADEError(t, db.PutProject(domain.Project{
		ID:      "proj-sop",
		Key:     "SOP",
		Name:    "SOP Project",
		OwnerID: admin.ID,
	}))
	// Write an unmigrated legacy tenant snapshot so read access succeeds while
	// runtime tenant reservation fails closed before manual 049 SQL cutover.
	legacyTenants := tenantStateSnapshot{
		Tenants: map[string]Tenant{
			DefaultTenantID: {
				ID:      DefaultTenantID,
				Name:    "Default",
				Slug:    "default",
				OwnerID: admin.ID,
				Members: []TenantMember{{UserID: admin.ID, Role: "owner"}},
			},
		},
		ProjectTenants:   map[string]string{"proj-sop": DefaultTenantID},
		UserActiveTenant: map[int64]string{admin.ID: DefaultTenantID},
	}
	raw, err := json.Marshal(legacyTenants)
	checkADEError(t, err)
	checkADEError(t, os.WriteFile(defaultTenantStore.legacyPath(), raw, 0o600))

	beforeAgents := len(db.Agents())
	beforeWorkflows := len(db.Workflows())
	body := bytes.NewBufferString(`{
		"name": "Blocked SOP",
		"projectId": "proj-sop",
		"generic": false,
		"steps": [
			{"name": "Step One", "prompt": "Do step 1"},
			{"name": "Step Two", "prompt": "Do step 2"}
		]
	}`)
	req := httptest.NewRequest(http.MethodPost, "/api/webuddy/sop/quick-create", body)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(adminCookie)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code < 400 {
		t.Fatalf("expected sopQuickCreate to fail when tenant reservation is blocked, got %d %s", rec.Code, rec.Body.String())
	}
	if got := len(db.Agents()); got != beforeAgents {
		t.Fatalf("expected zero orphan agents persisted on failed sopQuickCreate, before=%d after=%d agents=%+v", beforeAgents, got, db.Agents())
	}
	if got := len(db.Workflows()); got != beforeWorkflows {
		t.Fatalf("expected zero workflows persisted on failed sopQuickCreate, before=%d after=%d", beforeWorkflows, got)
	}
}

func TestADEPlatformRound5Regressions_SharedKBUnavailableTenant_AutoTestDeleteError_RBACSnapshot(t *testing.T) {
	dir := isolateADEStores(t)
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "round5-regressions-secret")
	t.Setenv("AGENTFLOW_PLATFORM_ADMINS", "admin_r5")

	db := openADEStore(t, filepath.Join(t.TempDir(), "round5.db"))
	srv := New(db, engine.New(db, runtime.NewManager(filepath.Join(dir, "ws"))), tracker.NewService(), "", "")

	admin, err := db.CreateLocalAccount("admin_r5", "pass-123456", true)
	checkADEError(t, err)
	alice, err := db.CreateLocalAccount("alice_r5", "pass-123456", false)
	checkADEError(t, err)

	authClient := auth.NewClient(auth.Config{SessionSecret: "round5-regressions-secret"})
	sign := func(u domain.User) *http.Cookie {
		tok, signErr := authClient.SignUser(&auth.User{ID: u.ID, LoginName: u.LoginName, AuthTime: time.Now().UTC()})
		checkADEError(t, signErr)
		return &http.Cookie{Name: authCookieName, Value: tok}
	}
	adminCookie := sign(admin)

	// 1. AutoTest deleteCase against an unmigrated legacy snapshot MUST return an HTTP error
	//    (not HTTP 200 {"ok":true}) because mutateADEPlatformState refuses implicit migration!
	checkADEError(t, db.PutProject(domain.Project{ID: "proj-r5", Key: "PR5", Name: "Round 5 Project", OwnerID: admin.ID}))
	autoFile, _ := defaultAutoTestStore.resolvePaths()
	checkADEError(t, os.MkdirAll(filepath.Dir(autoFile), 0o700))
	legacyAuto := autoTestStoreData{
		Cases: []AutoTestCase{{
			ID:        "tc-unmigrated-1",
			TenantID:  DefaultTenantID,
			ProjectID: "proj-r5",
			Title:     "Unmigrated Login Case",
		}},
	}
	autoRaw, err := json.Marshal(legacyAuto)
	checkADEError(t, err)
	checkADEError(t, os.WriteFile(autoFile, autoRaw, 0o600))

	reqDel := httptest.NewRequest(http.MethodDelete, "/api/webuddy/autotest/cases/tc-unmigrated-1", nil)
	reqDel.AddCookie(adminCookie)
	recDel := httptest.NewRecorder()
	srv.ServeHTTP(recDel, reqDel)
	if recDel.Code < 400 {
		t.Fatalf("expected DELETE /api/webuddy/autotest/cases/tc-unmigrated-1 to fail before manual SQL cutover, got %d %s", recDel.Code, recDel.Body.String())
	}
	if _, stillThere := defaultAutoTestStore.getCase("tc-unmigrated-1"); !stillThere {
		t.Fatal("case disappeared from read fallback despite failed delete")
	}

	// Import legacy files and remove unmigrated disk files.
	checkADEError(t, exportAndApplyManualLegacyTSV(db))
	checkADEError(t, os.Remove(autoFile))

	// After SQL cutover, DELETE /api/webuddy/autotest/cases/tc-unmigrated-1 succeeds cleanly.
	reqDelOK := httptest.NewRequest(http.MethodDelete, "/api/webuddy/autotest/cases/tc-unmigrated-1", nil)
	reqDelOK.AddCookie(adminCookie)
	recDelOK := httptest.NewRecorder()
	srv.ServeHTTP(recDelOK, reqDelOK)
	if recDelOK.Code != http.StatusOK {
		t.Fatalf("expected DELETE /api/webuddy/autotest/cases/tc-unmigrated-1 to succeed after SQL cutover, got %d %s", recDelOK.Code, recDelOK.Body.String())
	}

	// 2. SharedKB MUST reject unavailable tenant sentinels when tenant state is corrupt/unavailable,
	//    preventing syncProjectKBFilesToShared or upsert from writing inaccessible items under __tenant_state_unavailable__.
	projRepoDir := filepath.Join(t.TempDir(), "proj-r5-repo")
	kbModulesDir := filepath.Join(projRepoDir, ".tmh", "knowledge", "modules")
	checkADEError(t, os.MkdirAll(kbModulesDir, 0o755))
	checkADEError(t, os.WriteFile(filepath.Join(kbModulesDir, "auth.md"), []byte("# Auth Module\n\nDetailed verified authentication architecture documentation for project sync."), 0o644))
	checkADEError(t, db.PutRepository(domain.Repository{
		ID:        "repo-r5",
		ProjectID: "proj-r5",
		Name:      "proj-r5-repo",
		LocalPath: projRepoDir,
	}))
	checkADEError(t, db.PutProject(domain.Project{
		ID:                  "proj-r5",
		Key:                 "PR5",
		Name:                "Round 5 Project",
		OwnerID:             admin.ID,
		DefaultRepositoryID: "repo-r5",
	}))

	// Corrupt tenants row in SQL so projectTenant("proj-r5") returns tenantStateUnavailableID.
	checkADEError(t, db.PlatformState.Save("tenants", []byte(`"corrupt-tenants"`)))
	if _, err := defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID: tenantStateUnavailableID,
		Title:    "Should Fail",
		Content:  "Must not persist under sentinel tenant",
	}); err == nil {
		t.Fatal("expected sharedKBStore.upsert to reject tenantStateUnavailableID")
	}
	if _, err := defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID: activeTenantUnavailableID,
		Title:    "Should Also Fail",
		Content:  "Must not persist under active sentinel tenant",
	}); err == nil {
		t.Fatal("expected sharedKBStore.upsert to reject activeTenantUnavailableID")
	}

	reqSync := httptest.NewRequest(http.MethodPost, "/api/webuddy/kb/shared/sync-project", strings.NewReader(`{"projectId":"proj-r5"}`))
	reqSync.Header.Set("Content-Type", "application/json")
	reqSync.AddCookie(adminCookie)
	recSync := httptest.NewRecorder()
	srv.ServeHTTP(recSync, reqSync)
	if recSync.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected sync-project to reject with 503 when tenant state is unavailable, got %d %s", recSync.Code, recSync.Body.String())
	}
	if rawKB, foundKB, loadErr := db.PlatformState.Load("shared_kb"); loadErr != nil || (foundKB && strings.Contains(string(rawKB), "unavailable")) {
		t.Fatalf("shared_kb persisted sentinel tenant row: found=%v err=%v raw=%s", foundKB, loadErr, rawKB)
	}

	// Restore valid tenants row.
	validTenants, err := json.Marshal(tenantStateSnapshot{
		Tenants: map[string]Tenant{
			DefaultTenantID: {ID: DefaultTenantID, Name: "Default", Slug: "default", OwnerID: admin.ID, Members: []TenantMember{{UserID: admin.ID, Role: "owner"}}},
		},
	})
	checkADEError(t, err)
	checkADEError(t, db.PlatformState.Save("tenants", validTenants))

	// 3. Platform RBAC account listing loads one snapshot and fails closed (503) if user_rbac is corrupt.
	checkADEError(t, defaultGovStore.setUserRecord(alice.ID, UserRBACRecord{
		Role: "project_creator",
		Note: "team lead",
	}))
	reqRBAC := httptest.NewRequest(http.MethodGet, "/api/platform/rbac/users", nil)
	reqRBAC.AddCookie(adminCookie)
	recRBAC := httptest.NewRecorder()
	srv.ServeHTTP(recRBAC, reqRBAC)
	if recRBAC.Code != http.StatusOK || !strings.Contains(recRBAC.Body.String(), "project_creator") || !strings.Contains(recRBAC.Body.String(), "team lead") {
		t.Fatalf("unexpected GET /api/platform/rbac/users response: %d %s", recRBAC.Code, recRBAC.Body.String())
	}

	checkADEError(t, db.PlatformState.Save("user_rbac", []byte(`"corrupt-rbac"`)))
	reqRBACBad := httptest.NewRequest(http.MethodGet, "/api/platform/rbac/users", nil)
	reqRBACBad.AddCookie(adminCookie)
	recRBACBad := httptest.NewRecorder()
	srv.ServeHTTP(recRBACBad, reqRBACBad)
	if recRBACBad.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected GET /api/platform/rbac/users to return 503 on corrupt user_rbac, got %d %s", recRBACBad.Code, recRBACBad.Body.String())
	}
}

func TestADEPlatformRound6Regressions_StaleTenantRoleOnLoadError_PrivateExportFile_SelfHealAuditFailure(t *testing.T) {
	dir := isolateADEStores(t)
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "round6-regressions-secret")
	t.Setenv("AGENTFLOW_PLATFORM_ADMINS", "root_r6")

	dbPath := filepath.Join(t.TempDir(), "round6.db")
	db := openADEStore(t, dbPath)
	srv := New(db, engine.New(db, runtime.NewManager(filepath.Join(dir, "ws"))), tracker.NewService(), "", "")

	root, err := db.CreateLocalAccount("root_r6", "pass-123456", true)
	checkADEError(t, err)
	formerAdmin, err := db.CreateLocalAccount("bob_r6", "pass-123456", false)
	checkADEError(t, err)

	// 1. Prime defaultTenantStore cache with bob_r6 as tenant admin, then simulate a
	//    SQL load failure (closed DB or corrupt row): userTenantRole / userCanManageTenant
	//    MUST reject immediately rather than authorizing from stale cached s.state!
	checkADEError(t, defaultTenantStore.mutateTenantState(func(state *tenantStateSnapshot) error {
		state.Tenants["team-r6"] = Tenant{
			ID:      "team-r6",
			Name:    "Team R6",
			Slug:    "team-r6",
			OwnerID: root.ID,
			Members: []TenantMember{
				{UserID: root.ID, Role: "owner"},
				{UserID: formerAdmin.ID, Role: "admin"},
			},
		}
		return nil
	}))
	if role, ok := defaultTenantStore.userTenantRole("team-r6", formerAdmin.ID); !ok || role != "admin" {
		t.Fatalf("expected initial admin role, got %q ok=%v", role, ok)
	}
	// Simulate transient SQL decode/load failure on tenants row.
	savedTenantsRaw, found, err := db.PlatformState.Load("tenants")
	checkADEError(t, err)
	if !found {
		t.Fatal("expected tenants row in SQL")
	}
	checkADEError(t, db.PlatformState.Save("tenants", []byte(`"transient-load-failure"`)))
	if role, ok := defaultTenantStore.userTenantRole("team-r6", formerAdmin.ID); ok || role != "" {
		t.Fatalf("stale cached tenant role survived SQL failure: role=%q ok=%v", role, ok)
	}
	d := deps{repo: db}
	if d.userCanManageTenant(formerAdmin.ID, false, "team-r6") {
		t.Fatal("userCanManageTenant authorized formerAdmin using stale cached s.state during SQL load failure")
	}
	checkADEError(t, db.PlatformState.Save("tenants", savedTenantsRaw))

	// 2. ExportValidatedLegacyADEPlatformStatesTSVFile writes owner-only 0600 files.
	checkADEError(t, os.WriteFile(filepath.Join(dir, ".webuddy-shared-kb.json"), []byte(`[]`), 0o600))
	exportPath := filepath.Join(t.TempDir(), "private-export.tsv")
	checkADEError(t, ExportValidatedLegacyADEPlatformStatesTSVFile(exportPath))
	info, err := os.Stat(exportPath)
	checkADEError(t, err)
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected exported TSV file permissions 0600, got %04o", perm)
	}
	checkADEError(t, os.Remove(filepath.Join(dir, ".webuddy-shared-kb.json")))

	// 3. Self-heal scan MUST report persistence failure (and NOT append an empty incident)
	//    when an unmigrated selfheal-incidents.json blocks audit persistence.
	healPath := defaultSelfHealStore.dataFilePath()
	checkADEError(t, os.MkdirAll(filepath.Dir(healPath), 0o700))
	checkADEError(t, os.WriteFile(healPath, []byte(`[]`), 0o600))

	authClient := auth.NewClient(auth.Config{SessionSecret: "round6-regressions-secret"})
	tok, err := authClient.SignUser(&auth.User{ID: root.ID, LoginName: root.LoginName, AuthTime: time.Now().UTC()})
	checkADEError(t, err)
	rootCookie := &http.Cookie{Name: authCookieName, Value: tok}

	reqScan := httptest.NewRequest(http.MethodPost, "/api/webuddy/selfheal/scan", nil)
	reqScan.AddCookie(rootCookie)
	recScan := httptest.NewRecorder()
	srv.ServeHTTP(recScan, reqScan)
	if recScan.Code < 400 {
		t.Fatalf("expected POST /api/webuddy/selfheal/scan to report audit persistence failure, got %d %s", recScan.Code, recScan.Body.String())
	}
	var scanResp struct {
		OK            bool               `json:"ok"`
		Error         string             `json:"error"`
		RepairedCount int                `json:"repairedCount"`
		FixedCount    int                `json:"fixedCount"`
		Fixed         []SelfHealIncident `json:"fixed"`
	}
	checkADEError(t, json.Unmarshal(recScan.Body.Bytes(), &scanResp))
	if scanResp.OK || scanResp.RepairedCount != 1 || scanResp.FixedCount != 0 || len(scanResp.Fixed) != 0 {
		t.Fatalf("expected repairedCount=1 fixedCount=0 ok=false without empty incident, got %+v", scanResp)
	}
}

func TestADEPlatformRound7Regressions_GitHubCrossTenantConflict_AutoTestRunPersistError_PresetSOPCloneReserveFirst(t *testing.T) {
	dir := isolateADEStores(t)
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "round7-regressions-secret")
	t.Setenv("AGENTFLOW_PLATFORM_ADMINS", "root_r7")

	db := openADEStore(t, filepath.Join(t.TempDir(), "round7.db"))
	srv := New(db, engine.New(db, runtime.NewManager(filepath.Join(dir, "ws"))), tracker.NewService(), "", "")

	root, err := db.CreateLocalAccount("root_r7", "pass-123456", true)
	checkADEError(t, err)
	alice, err := db.CreateLocalAccount("alice_r7", "pass-123456", false)
	checkADEError(t, err)
	bob, err := db.CreateLocalAccount("bob_r7", "pass-123456", false)
	checkADEError(t, err)

	authClient := auth.NewClient(auth.Config{SessionSecret: "round7-regressions-secret"})
	sign := func(u domain.User) *http.Cookie {
		tok, signErr := authClient.SignUser(&auth.User{ID: u.ID, LoginName: u.LoginName, AuthTime: time.Now().UTC()})
		checkADEError(t, signErr)
		return &http.Cookie{Name: authCookieName, Value: tok}
	}
	bobCookie := sign(bob)
	rootCookie := sign(root)

	// 1. GitHub project import MUST reject (409) when projectId already belongs to another tenant,
	//    never rebinding Alice's existing project into Bob's tenant!
	checkADEError(t, db.PutProject(domain.Project{
		ID:      "shared-slug-proj",
		Key:     "SSP",
		Name:    "Alice Private Project",
		OwnerID: alice.ID,
	}))
	checkADEError(t, defaultTenantStore.mutateTenantState(func(state *tenantStateSnapshot) error {
		state.Tenants["team-alice"] = Tenant{
			ID:      "team-alice",
			Name:    "Team Alice",
			Slug:    "team-alice",
			OwnerID: alice.ID,
			Members: []TenantMember{{UserID: alice.ID, Role: "owner"}},
		}
		state.Tenants["team-bob"] = Tenant{
			ID:      "team-bob",
			Name:    "Team Bob",
			Slug:    "team-bob",
			OwnerID: bob.ID,
			Members: []TenantMember{{UserID: bob.ID, Role: "owner"}},
		}
		state.ProjectTenants["shared-slug-proj"] = "team-alice"
		state.UserActiveTenant[alice.ID] = "team-alice"
		state.UserActiveTenant[bob.ID] = "team-bob"
		return nil
	}))

	reqGH := httptest.NewRequest(http.MethodPost, "http://example.com/api/v1/hub/github/bind-project", strings.NewReader(`{
		"projectId": "shared-slug-proj",
		"projectName": "Hijack Attempt",
		"cloneUrl": "https://github.com/bob-org/shared-slug-proj.git",
		"htmlUrl": "https://github.com/bob-org/shared-slug-proj",
		"fullName": "bob-org/shared-slug-proj",
		"defaultBranch": "main"
	}`))
	reqGH.Header.Set("Content-Type", "application/json")
	reqGH.Header.Set("Origin", "http://example.com")
	reqGH.AddCookie(bobCookie)
	recGH := httptest.NewRecorder()
	srv.ServeHTTP(recGH, reqGH)
	if recGH.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict on cross-tenant GitHub project import, got %d %s", recGH.Code, recGH.Body.String())
	}
	if got := defaultTenantStore.projectTenant("shared-slug-proj"); got != "team-alice" {
		t.Fatalf("cross-tenant GitHub import rebound existing project tenant to %q, want team-alice", got)
	}

	// 2. AutoTest finalizeRun / replay MUST propagate persistence failure (not HTTP 200 ok:true)
	//    when an unmigrated legacy autotest snapshot blocks SQL mutation!
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<html><body><h1>Ready</h1><button id="go">Submit</button></body></html>`))
	}))
	defer upstream.Close()
	t.Setenv("AGENTFLOW_AUTOTEST_ALLOW_LOOPBACK", "1")

	autoFile, _ := defaultAutoTestStore.resolvePaths()
	checkADEError(t, os.MkdirAll(filepath.Dir(autoFile), 0o700))
	legacyAuto := autoTestStoreData{
		Cases: []AutoTestCase{{
			ID:        "tc-r7-unmigrated",
			TenantID:  DefaultTenantID,
			ProjectID: "proj-r7-auto",
			Title:     "Unmigrated Replay Case",
			BaseURL:   upstream.URL,
			Steps: []AutoTestStep{{
				ID:        "step-1",
				Name:      "Open Home",
				Action:    "navigate",
				TargetURL: "/",
			}},
			CurrentRevision: 1,
		}},
	}
	checkADEError(t, db.PutProject(domain.Project{ID: "proj-r7-auto", Key: "PRA", Name: "Auto R7", OwnerID: root.ID}))
	autoRaw, err := json.Marshal(legacyAuto)
	checkADEError(t, err)
	checkADEError(t, os.WriteFile(autoFile, autoRaw, 0o600))

	reqRun := httptest.NewRequest(http.MethodPost, "/api/webuddy/autotest/cases/tc-r7-unmigrated/run", strings.NewReader(`{}`))
	reqRun.Header.Set("Content-Type", "application/json")
	reqRun.AddCookie(rootCookie)
	recRun := httptest.NewRecorder()
	srv.ServeHTTP(recRun, reqRun)
	if recRun.Code < 400 {
		t.Fatalf("expected autotest run to fail when persistence is blocked by unmigrated legacy snapshot, got %d %s", recRun.Code, recRun.Body.String())
	}
	checkADEError(t, os.Remove(autoFile))

	// 3. clonePresetSOPToTenant MUST reserve workflow tenant BEFORE cloning preset stage agents
	//    so a failed tenant reservation leaves ZERO orphan cloned agents in SQL!
	checkADEError(t, db.PutAgent(domain.AgentDefinition{
		ID:         "preset-stage-ag-1",
		Name:       "Preset Stage 1",
		ExecutorID: "codex",
		Prompt:     "Verify preset stage",
	}))
	checkADEError(t, db.PutWorkflow(domain.WorkflowDefinition{
		ID:      repo.PstackVerifiableDeliveryWorkflowID,
		Name:    "Verifiable Delivery",
		Status:  "published",
		Generic: true,
		Nodes: []domain.WorkflowNode{{
			ID:      "n1",
			Name:    "Stage 1",
			Type:    "agent",
			AgentID: "preset-stage-ag-1",
		}},
	}))

	// Switch to unmigrated legacy tenants snapshot (delete SQL tenants row and write legacy file)
	// so read checks pass while reserveWorkflowTenant fails closed before cloning agents!
	savedTenantsRaw, found, err := db.PlatformState.Load("tenants")
	checkADEError(t, err)
	if !found {
		t.Fatal("expected tenants row")
	}
	checkADEError(t, db.DB.Exec(`DELETE FROM ade_platform_states WHERE namespace = 'tenants'`).Error)
	checkADEError(t, os.WriteFile(defaultTenantStore.legacyPath(), savedTenantsRaw, 0o600))
	defaultTenantStore.mu.Lock()
	defaultTenantStore.loaded.Store(false)
	defaultTenantStore.loadedRaw = nil
	defaultTenantStore.snapCache = nil
	defaultTenantStore.mu.Unlock()

	beforeAgents := len(db.Agents())
	reqClone := httptest.NewRequest(http.MethodPost, "/api/tenants/team-bob/sops/"+repo.PstackVerifiableDeliveryWorkflowID+"/clone", strings.NewReader(`{"name":"Bob Custom SOP"}`))
	reqClone.Header.Set("Content-Type", "application/json")
	reqClone.AddCookie(bobCookie)
	recClone := httptest.NewRecorder()
	srv.ServeHTTP(recClone, reqClone)
	if recClone.Code < 400 {
		t.Fatalf("expected preset SOP clone to fail when tenant reservation is blocked, got %d %s", recClone.Code, recClone.Body.String())
	}
	if got := len(db.Agents()); got != beforeAgents {
		t.Fatalf("expected zero orphan cloned agents when reserveWorkflowTenant fails, before=%d after=%d agents=%+v", beforeAgents, got, db.Agents())
	}
}
