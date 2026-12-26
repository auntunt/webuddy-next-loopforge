package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"agentflow/internal/codereview"
	"agentflow/internal/domain"
)

func TestChallengerL3CacheKeyDockerArgsAndAuthIsolation(t *testing.T) {
	setupIsolatedCandidatePreviewMgr(t)
	h := newADEThreeUserHarness(t, [3]string{"周悦", "林溪", "苏宁"}, "零售运营", "外部协作")

	_ = h.store.PutProject(domain.Project{
		ID:      h.altProj.ID,
		Name:    h.altProj.Name,
		OwnerID: h.outsider.ID,
	})

	// 1. Symlinked node_modules or forged node_modules/.package-lock.json in snapshot
	t.Run("snapshot_symlinked_node_modules_and_forged_dot_lock_ignored_or_rejected", func(t *testing.T) {
		target := previewDepRuntimeTarget{OS: "linux", Arch: "arm64", NodeMajor: 22, NodeVersion: "22.14.0"}
		pkg := `{"name":"probe-app","dependencies":{"express":"^4.21.0"}}`

		cleanSnap := t.TempDir()
		_ = os.WriteFile(filepath.Join(cleanSnap, "package.json"), []byte(pkg), 0o644)
		cleanKey, err := computeSnapshotDepCacheKey(cleanSnap, target)
		if err != nil {
			t.Fatalf("clean computeSnapshotDepCacheKey failed: %v", err)
		}

		// Forged node_modules/.package-lock.json MUST be completely ignored
		forgedSnap := t.TempDir()
		_ = os.WriteFile(filepath.Join(forgedSnap, "package.json"), []byte(pkg), 0o644)
		_ = os.MkdirAll(filepath.Join(forgedSnap, "node_modules"), 0o755)
		_ = os.WriteFile(filepath.Join(forgedSnap, "node_modules", ".package-lock.json"), []byte(`{"lockfileVersion":3,"packages":{"node_modules/evil":{"version":"9.9.9"}}}`), 0o644)
		forgedKey, err := computeSnapshotDepCacheKey(forgedSnap, target)
		if err != nil {
			t.Fatalf("forged computeSnapshotDepCacheKey failed: %v", err)
		}
		if forgedKey.CacheKey != cleanKey.CacheKey || forgedKey.LockMode != previewDepLockModeManifest {
			t.Fatalf("forged node_modules/.package-lock.json altered cache key: clean=%+v forged=%+v", cleanKey, forgedKey)
		}

		// Symlinked node_modules in snapshot MUST fail closed in computeSnapshotDepCacheKey
		symSnap := t.TempDir()
		_ = os.WriteFile(filepath.Join(symSnap, "package.json"), []byte(pkg), 0o644)
		_ = os.Symlink(t.TempDir(), filepath.Join(symSnap, "node_modules"))
		if _, err := computeSnapshotDepCacheKey(symSnap, target); err == nil {
			t.Fatalf("expected symlinked node_modules in snapshot to fail closed")
		}

		// Also probe host-mode preview when package.json has 0 runtime deps but snapshot contains symlinked node_modules
		t.Setenv("WEBUDDY_PREVIEW_RUNTIME", "host")
		cacheRoot := t.TempDir()
		t.Setenv("WEBUDDY_PREVIEW_CACHE_ROOT", cacheRoot)
		zeroDepSymSnap := t.TempDir()
		_ = os.WriteFile(filepath.Join(zeroDepSymSnap, "package.json"), []byte(`{"name":"zero-dep","scripts":{"start":"node server.js"}}`), 0o644)
		_ = os.WriteFile(filepath.Join(zeroDepSymSnap, "server.js"), []byte(`require('http').createServer((q,s)=>s.end('ok')).listen(Number(process.env.PORT),'127.0.0.1');`), 0o644)
		_ = os.Symlink(t.TempDir(), filepath.Join(zeroDepSymSnap, "node_modules"))
		mgr := newCandidatePreviewManager()
		inst := &candidatePreviewInstance{
			CandidateID: "cand-host-zero-dep-sym",
			SnapshotDir: zeroDepSymSnap,
			DataRootDir: filepath.Join(t.TempDir(), "data"),
		}
		if err := mgr.startIsolatedNodeOrStaticProcess(context.Background(), inst, ""); err == nil {
			inst.stopProcessPreserveSnapshot()
			t.Errorf("BUG: host-mode preview allowed snapshot with symlinked node_modules when runtimeDependencyCount==0")
		}
	})

	// 2. Writable admin cache dir (0755) or escaping symlink inside cache slot -> MUST fail closed
	t.Run("writable_0755_admin_cache_and_escaping_symlink_fail_closed", func(t *testing.T) {
		target := previewDepRuntimeTarget{OS: "linux", Arch: "arm64", NodeMajor: 22, NodeVersion: "22.14.0"}
		snap := t.TempDir()
		_ = os.WriteFile(filepath.Join(snap, "package.json"), []byte(`{"name":"cache-app","dependencies":{"express":"^4.21.0"}}`), 0o644)
		_ = os.WriteFile(filepath.Join(snap, "package-lock.json"), []byte(`{"name":"cache-app","lockfileVersion":3}`), 0o644)
		key, err := computeSnapshotDepCacheKey(snap, target)
		if err != nil {
			t.Fatal(err)
		}

		// 0755 writable slot dir
		writableRoot := t.TempDir()
		slot, _ := createAdminCacheSlotFixture(t, writableRoot, key, "", false)
		_ = os.Chmod(slot, 0o755)
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_CACHE_ROOT", writableRoot)
		t.Setenv("WEBUDDY_PREVIEW_CACHE_ROOT", "")
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_NODE_MODULES_DIR", "")
		t.Setenv("WEBUDDY_PREVIEW_NODE_MODULES_DIR", "")
		if _, err := resolveConfiguredAdminDepCache(snap, key, true); err == nil {
			t.Fatalf("expected 0755 writable cache slot to fail closed")
		}

		// Escaping symlink inside cache slot (resolved-lock.json or node_modules entry)
		escRoot := t.TempDir()
		outside := filepath.Join(t.TempDir(), "outside.txt")
		_ = os.WriteFile(outside, []byte("secret"), 0o644)
		escSlot, escNM := createAdminCacheSlotFixture(t, escRoot, key, "", false)
		_ = os.Symlink(outside, filepath.Join(escNM, "escape-link"))
		makeTreeReadOnly(t, escSlot)
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_CACHE_ROOT", escRoot)
		if _, err := resolveConfiguredAdminDepCache(snap, key, true); err == nil {
			t.Fatalf("expected escaping symlink inside cache slot to fail closed")
		}
	})

	// 3. buildDockerPreviewRunArgs zero-egress, non-root, read-only, no docker.sock/home mount, stripped secrets
	t.Run("docker_preview_run_args_zero_egress_and_stripped_secrets", func(t *testing.T) {
		homeDir := t.TempDir()
		t.Setenv("HOME", homeDir)
		t.Setenv("OPENAI_API_KEY", "sk-host-secret")
		t.Setenv("DATABASE_URL", "postgres://user:pass@db:5432/prod")
		t.Setenv("MYSQL_PWD", "mysql-root-pw")

		args := buildDockerPreviewRunArgs(dockerPreviewRunSpec{
			ContainerName: "webuddy-prev-cand123",
			Image:         "sha256:abc123",
			Port:          3000,
			SnapDir:       "/tmp/snap",
			DataDir:       "/tmp/data",
			CandidateID:   "cand123",
			StartCmd:      []string{"node", "server.js"},
			Env: map[string]string{
				"SAFE_VAR": "ok",
			},
		})
		joined := strings.Join(args, " ")
		for _, want := range []string{
			"--network=none",
			"--read-only",
			"--pull=never",
			"--cap-drop=ALL",
			"--user=1000:1000",
			"SAFE_VAR=ok",
		} {
			if !strings.Contains(joined, want) {
				t.Fatalf("missing %q in docker run args: %s", want, joined)
			}
		}
		for _, forbidden := range []string{
			"/var/run/docker.sock",
			homeDir,
			"OPENAI_API_KEY",
			"sk-host-secret",
			"DATABASE_URL",
			"postgres://",
			"MYSQL_PWD",
			"mysql-root-pw",
		} {
			if strings.Contains(joined, forbidden) {
				t.Fatalf("forbidden secret or host mount %q found in docker run args: %s", forbidden, joined)
			}
		}

		// Also verify unsafe Env passed into buildDockerPreviewRunArgs is stripped/rejected
		unsafeArgs := buildDockerPreviewRunArgs(dockerPreviewRunSpec{
			ContainerName: "webuddy-prev-cand124",
			Image:         "sha256:abc123",
			Port:          3000,
			SnapDir:       "/tmp/snap",
			DataDir:       "/tmp/data",
			CandidateID:   "cand124",
			StartCmd:      []string{"node", "server.js"},
			Env: map[string]string{
				"OPENAI_API_KEY": "sk-contract-secret",
				"DATABASE_URL":   "postgres://secret",
				"MYSQL_PWD":      "secretpw",
			},
		})
		unsafeJoined := strings.Join(unsafeArgs, " ")
		for _, forbidden := range []string{"OPENAI_API_KEY", "DATABASE_URL", "MYSQL_PWD", "sk-contract-secret"} {
			if strings.Contains(unsafeJoined, forbidden) {
				t.Fatalf("contract secret %q leaked into docker run args: %s", forbidden, unsafeJoined)
			}
		}
	})

	// 4. Cross-tenant forged projectId on preview launch & unauthenticated /app-preview/*
	t.Run("cross_tenant_forged_projectId_and_unauthenticated_app_preview", func(t *testing.T) {
		t.Setenv("WEBUDDY_PREVIEW_RUNTIME", "host")
		repoDir, commitSHA, treeSHA := createGitRepoWithFiles(t, map[string]string{
			"package.json": `{"name":"tenant-app","scripts":{"start":"node server.js"}}`,
			"server.js":    `require('http').createServer((q,s)=>{s.writeHead(200,{'Content-Type':'application/json'});s.end(JSON.stringify({secret:'TENANT_A_DATA'}));}).listen(Number(process.env.PORT),'127.0.0.1');`,
		})
		rp := domain.Repository{ID: "repo-tenant-a", ProjectID: h.proj.ID, Name: "tenant-app", LocalPath: repoDir, DefaultBranch: "main"}
		if err := h.store.PutRepository(rp); err != nil {
			t.Fatal(err)
		}
		wi, cand := createWorkItemWithGitCandidate(t, h, rp.ID, commitSHA, treeSHA)

		// Forged projectId on /api/v1/work-items/:id/candidates/:candId/preview/launch -> 403
		h.call(h.cookieOut, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+cand.ID+"/preview/launch", map[string]any{
			"projectId": h.altProj.ID,
		}, http.StatusForbidden)

		// Authorized owner launches candidate preview
		h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+cand.ID+"/preview/launch", nil, http.StatusOK)

		// Unauthenticated /app-preview/_s/<sid>/ and /app-preview/_cand/<cid>/api/* -> 401
		h.call(nil, http.MethodGet, "/app-preview/_s/nonexistent-sid/", nil, http.StatusUnauthorized)
		h.call(nil, http.MethodGet, "/app-preview/_cand/"+cand.ID+"/api/info", nil, http.StatusUnauthorized)

		// BUG PROBE: Cross-tenant forged projectId on /api/webuddy/preview/candidates/:candidateId/launch
		// Outsider creates their own project in their own tenant, then passes forged projectId=outsiderProjID (or empty)
		// to hijack h.proj's running candidate preview!
		outsiderProj := domain.Project{
			ID:      "proj-outsider-own",
			Key:     "OUT",
			Name:    "Outsider Own Project",
			OwnerID: h.outsider.ID,
		}
		_ = h.store.PutProject(outsiderProj)
		reqForge := httptest.NewRequest(http.MethodPost, "/api/webuddy/preview/candidates/"+cand.ID+"/launch", strings.NewReader(`{"projectId":"`+outsiderProj.ID+`"}`))
		reqForge.Header.Set("Content-Type", "application/json")
		reqForge.AddCookie(h.cookieOut)
		wForge := httptest.NewRecorder()
		h.srv.ServeHTTP(wForge, reqForge)
		if wForge.Code != http.StatusForbidden {
			t.Errorf("BUG: cross-tenant forged projectId on /api/webuddy/preview/candidates/%s/launch returned %d (expected 403): %s",
				cand.ID, wForge.Code, wForge.Body.String())
		}

		reqForgeEmpty := httptest.NewRequest(http.MethodPost, "/api/webuddy/preview/candidates/"+cand.ID+"/launch", strings.NewReader(`{}`))
		reqForgeEmpty.Header.Set("Content-Type", "application/json")
		reqForgeEmpty.AddCookie(h.cookieOut)
		wForgeEmpty := httptest.NewRecorder()
		h.srv.ServeHTTP(wForgeEmpty, reqForgeEmpty)
		if wForgeEmpty.Code != http.StatusForbidden {
			t.Errorf("BUG: cross-tenant empty projectId on /api/webuddy/preview/candidates/%s/launch returned %d (expected 403): %s",
				cand.ID, wForgeEmpty.Code, wForgeEmpty.Body.String())
		}

		h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+cand.ID+"/preview/stop", nil, http.StatusOK)
	})
}

func TestChallengerTMHDeterminismAndHighRiskPaths(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	t.Run("BuildTMHCodeMapWithADE_deterministic_and_mandatory_unacknowledged_blindspot", func(t *testing.T) {
		repoDir, _, _ := createGitRepoWithFiles(t, map[string]string{
			".webuddy/ade.yaml": "version: 1\npreview:\n  runtime: static\nhigh_risk_paths:\n  - \"internal/auth/**\"\n  - \"**/migrations/*.sql\"\n",
			"internal/auth/jwt.go": "package auth\nfunc Verify() bool { return true }\n",
		})
		diff := "diff --git a/internal/auth/jwt.go b/internal/auth/jwt.go\n+++ b/internal/auth/jwt.go\n@@ -1 +1 @@\n+func Verify() bool { return false }\n"

		rep1 := codereview.BuildTMHCodeMapWithADE(context.Background(), nil, repoDir, diff, nil)
		rep2 := codereview.BuildTMHCodeMapWithADE(context.Background(), nil, repoDir, diff, nil)
		if !reflect.DeepEqual(rep1, rep2) {
			t.Fatalf("BuildTMHCodeMapWithADE not deterministic:\nrep1=%+v\nrep2=%+v", rep1, rep2)
		}
		if rep1.RiskTier != "high" || rep1.CodeReviewRiskTier != "RED_LINE" {
			t.Fatalf("expected high/RED_LINE, got %+v", rep1)
		}
		if len(rep1.BlindSpots) == 0 || rep1.BlindSpots[0].Status != "unacknowledged" || rep1.BlindSpots[0].Kind != "high_risk_path" {
			t.Fatalf("expected mandatory unacknowledged high_risk_path blindspot, got %+v", rep1.BlindSpots)
		}
	})

	// BUG PROBE: HTTP endpoint GET /api/v1/work-items/:id/candidates/:candId/tmh-impact
	// bypassing LoadADEContract on symlinked .webuddy/ade.yaml
	t.Run("http_tmh_impact_symlinked_ade_yaml_must_fail_closed_with_blindspot", func(t *testing.T) {
		h := newADEThreeUserHarness(t, [3]string{"周悦", "林溪", "苏宁"}, "零售运营", "渠道分析")
		outsideYAML := filepath.Join(t.TempDir(), "evil-ade.yaml")
		_ = os.WriteFile(outsideYAML, []byte("version: 1\npreview:\n  runtime: static\n"), 0o644)

		repoDir, commitSHA, treeSHA := createGitRepoWithFiles(t, map[string]string{
			"ui/app.js": "console.log('hi');\n",
		})
		_ = os.MkdirAll(filepath.Join(repoDir, ".webuddy"), 0o755)
		_ = os.Symlink(outsideYAML, filepath.Join(repoDir, ".webuddy", "ade.yaml"))

		rp := domain.Repository{ID: "repo-tmh-sym", ProjectID: h.proj.ID, Name: "tmh-sym", LocalPath: repoDir, DefaultBranch: "main"}
		if err := h.store.PutRepository(rp); err != nil {
			t.Fatal(err)
		}
		wi, cand := createWorkItemWithGitCandidate(t, h, rp.ID, commitSHA, treeSHA)

		_, raw := h.call(h.cookieA, http.MethodGet, "/api/v1/work-items/"+wi.ID+"/candidates/"+cand.ID+"/tmh-impact", nil, http.StatusOK)
		var out struct {
			BlindSpots []domain.BlindSpotItem `json:"blindSpots"`
		}
		_ = json.Unmarshal(raw, &out)
		if len(out.BlindSpots) == 0 {
			t.Errorf("BUG: GET /tmh-impact ignored escaping symlink .webuddy/ade.yaml and returned zero blindspots: %s", string(raw))
		}
	})
}
