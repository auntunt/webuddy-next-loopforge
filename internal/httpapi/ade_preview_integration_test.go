package httpapi

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/preview"
)

func buildTestTarGzWithSymlinkBase64(t *testing.T, linkName, linkTarget string, files map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{
			Name: name,
			Mode: 0o644,
			Size: int64(len(content)),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if linkName != "" {
		if err := tw.WriteHeader(&tar.Header{
			Name:     linkName,
			Typeflag: tar.TypeSymlink,
			Linkname: linkTarget,
			Mode:     0o777,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func setupIsolatedCandidatePreviewMgr(t *testing.T) *candidatePreviewManager {
	t.Helper()
	origMgr := defaultCandidatePreviewMgr
	mgr := newCandidatePreviewManager()
	mgr.maxActive = 2
	mgr.rootDir = t.TempDir()
	defaultCandidatePreviewMgr = mgr
	t.Cleanup(func() {
		mgr.mu.Lock()
		for _, inst := range mgr.instances {
			inst.stopProcessPreserveSnapshot()
		}
		mgr.mu.Unlock()
		defaultCandidatePreviewMgr = origMgr
	})
	return mgr
}

func createGitRepoWithFiles(t *testing.T, files map[string]string) (repoDir, commitSHA, treeSHA string) {
	t.Helper()
	repoDir = t.TempDir()
	for rel, content := range files {
		full := filepath.Join(repoDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-b", "main")
	runGit("config", "user.email", "ade@webuddy.local")
	runGit("config", "user.name", "Webuddy ADE")
	runGit("add", "-A")
	runGit("commit", "-m", "initial snapshot")
	return repoDir, runGit("rev-parse", "HEAD"), runGit("rev-parse", "HEAD^{tree}")
}

func createWorkItemWithGitCandidate(t *testing.T, h *adeThreeUserHarness, repoID, commitSHA, treeSHA string) (domain.WorkItem, domain.Candidate) {
	t.Helper()
	_, rawWI := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items", map[string]any{
		"projectId":      h.proj.ID,
		"repositoryId":   repoID,
		"title":          "Three-Tier Preview Git Candidate",
		"assigneeUserId": h.userB.ID,
		"reviewerUserId": h.userA.ID,
		"signerUserId":   h.userC.ID,
	}, http.StatusCreated)
	var wiOut struct {
		WorkItem domain.WorkItem `json:"workItem"`
	}
	_ = json.Unmarshal(rawWI, &wiOut)

	_, rawCand := h.call(h.cookieB, http.MethodPost, "/api/v1/work-items/"+wiOut.WorkItem.ID+"/candidates", map[string]any{
		"repositoryId": repoID,
		"commitSha":    commitSHA,
		"treeSha":      treeSHA,
		"changedFiles": []string{"server.js"},
	}, http.StatusCreated)
	var candOut struct {
		Candidate domain.Candidate `json:"candidate"`
	}
	_ = json.Unmarshal(rawCand, &candOut)
	return wiOut.WorkItem, candOut.Candidate
}

func createWorkItemWithCandidate(t *testing.T, h *adeThreeUserHarness, repoID string, files map[string]string) (domain.WorkItem, domain.Candidate) {
	t.Helper()
	_, rawWI := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items", map[string]any{
		"projectId":      h.proj.ID,
		"repositoryId":   repoID,
		"title":          "Three-Tier Preview Test Item",
		"assigneeUserId": h.userB.ID,
		"reviewerUserId": h.userA.ID,
		"signerUserId":   h.userC.ID,
	}, http.StatusCreated)
	var wiOut struct {
		WorkItem domain.WorkItem `json:"workItem"`
	}
	_ = json.Unmarshal(rawWI, &wiOut)

	archB64 := buildTestTarGzBase64(t, files)
	_, rawCand := h.call(h.cookieB, http.MethodPost, "/api/v1/work-items/"+wiOut.WorkItem.ID+"/candidates", map[string]any{
		"commitSha":             "abcdef1234567890abcdef1234567890abcdef12",
		"treeSha":               "1234567890abcdef1234567890abcdef12345678",
		"changedFiles":          []string{"server.js"},
		"snapshotArchiveBase64": archB64,
	}, http.StatusCreated)
	var candOut struct {
		Candidate domain.Candidate `json:"candidate"`
	}
	_ = json.Unmarshal(rawCand, &candOut)
	return wiOut.WorkItem, candOut.Candidate
}

func TestADEThreeTierPreview_L1Contract_Authz_FailClosed_And_Isolation(t *testing.T) {
	setupIsolatedCandidatePreviewMgr(t)
	h := newADEThreeUserHarness(t, [3]string{"周悦", "林溪", "苏宁"}, "零售运营", "外部协作")

	// Give outsider access to altProj ONLY, never h.proj.
	_ = h.store.PutProject(domain.Project{
		ID:      h.altProj.ID,
		Name:    h.altProj.Name,
		OwnerID: h.outsider.ID,
	})

	// Host secret must be stripped from child preview process.
	t.Setenv("WEBUDDY_TEST_SECRET_API_KEY", "super-secret-must-not-leak")
	t.Setenv("WEBUDDY_PREVIEW_RUNTIME", "host")

	adeYAML := `version: 1
build:
  commands:
    - "node build.js"
  timeout_sec: 30
seed:
  commands:
    - "node seed.js"
  marker_file: "seeded.marker"
preview:
  runtime: "node"
  command: "node server.js"
  port: 3100
  env:
    ADE_L1_FLAG: "contract_active"
  quick_paths:
    - "/"
    - "/health"
healthcheck:
  path: "/health"
  timeout_sec: 15
  expect_status: [200]
verify:
  commands:
    - "node -e process.exit(0)"
  autotest_suite: "smoke"
high_risk_paths:
  - "internal/auth/**"
`
	files := map[string]string{
		".webuddy/ade.yaml": adeYAML,
		"package.json":      `{"name":"ade-l1-demo","version":"1.0.0"}`,
		"build.js": `const fs = require('fs');
fs.mkdirSync('dist', { recursive: true });
fs.writeFileSync('dist/built.txt', 'BUILT_OK');`,
		"seed.js": `const fs = require('fs'), path = require('path');
const dataDir = process.env.DATA_DIR;
const cntFile = path.join(dataDir, 'seed_count.txt');
const prev = fs.existsSync(cntFile) ? Number(fs.readFileSync(cntFile, 'utf8')) : 0;
fs.writeFileSync(cntFile, String(prev + 1));
fs.writeFileSync(path.join(dataDir, 'seeded.marker'), 'SEEDED_OK');`,
		"server.js": `const http = require('http'), fs = require('fs'), path = require('path');
const port = Number(process.env.PORT);
http.createServer((req, res) => {
  if (req.url === '/health') {
    res.writeHead(200, { 'Content-Type': 'application/json' });
    res.end(JSON.stringify({ ok: true }));
    return;
  }
  if (req.url === '/api/info') {
    const built = fs.existsSync('dist/built.txt') ? fs.readFileSync('dist/built.txt', 'utf8') : '';
    const seedCount = fs.existsSync(path.join(process.env.DATA_DIR, 'seed_count.txt')) ? fs.readFileSync(path.join(process.env.DATA_DIR, 'seed_count.txt'), 'utf8') : '0';
    res.writeHead(200, { 'Content-Type': 'application/json' });
    res.end(JSON.stringify({
      l1Flag: process.env.ADE_L1_FLAG || '',
      built,
      seedCount,
      hasSecret: Boolean(process.env.WEBUDDY_TEST_SECRET_API_KEY)
    }));
    return;
  }
  res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' });
  res.end('<html><head><title>L1 Demo</title></head><body><h1>L1_PREVIEW_OK</h1></body></html>');
}).listen(port, '127.0.0.1');`,
	}

	l1RepoDir, l1Commit, l1Tree := createGitRepoWithFiles(t, files)
	l1Repo := domain.Repository{
		ID:            "repo-ade-l1",
		ProjectID:     h.proj.ID,
		Name:          "ade-l1-demo",
		LocalPath:     l1RepoDir,
		DefaultBranch: "main",
	}
	if err := h.store.PutRepository(l1Repo); err != nil {
		t.Fatal(err)
	}
	wi, cand := createWorkItemWithGitCandidate(t, h, l1Repo.ID, l1Commit, l1Tree)

	// 1. Authoritative WorkItem.ProjectID check:
	//    Outsider passing forged projectId=altProj.ID (which outsider owns!) MUST still get 403 Forbidden!
	h.call(h.cookieOut, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+cand.ID+"/preview/launch", map[string]any{
		"projectId": h.altProj.ID,
	}, http.StatusForbidden)

	// 2. Authorized reviewer passes inconsistent projectId=altProj.ID -> succeeds with authoritative wi.ProjectID!
	_, rawLaunch := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+cand.ID+"/preview/launch", map[string]any{
		"projectId": h.altProj.ID,
		"entryPath": "/",
	}, http.StatusOK)
	var launchDTO candidatePreviewStatusDTO
	_ = json.Unmarshal(rawLaunch, &launchDTO)
	if !launchDTO.Running || launchDTO.ProjectID != wi.ProjectID || launchDTO.PreviewTier != "l1_contract" || launchDTO.Preset != "ade_yaml" {
		t.Fatalf("unexpected L1 launch DTO: %+v", launchDTO)
	}
	if !reflect.DeepEqual(launchDTO.QuickPaths, []string{"/", "/health"}) {
		t.Fatalf("expected L1 quick_paths [/, /health], got %+v", launchDTO.QuickPaths)
	}

	// 3. Fail-closed preview auth checks:
	//    (a) Unauthenticated /app-preview/_s/invalid -> 401
	_, _ = h.call(nil, http.MethodGet, "/app-preview/_s/invalid-sid/", nil, http.StatusUnauthorized)
	//    (b) Unauthenticated /app-preview/_cand/:id/api/info -> 401
	_, _ = h.call(nil, http.MethodGet, "/app-preview/_cand/"+cand.ID+"/api/info", nil, http.StatusUnauthorized)
	//    (c) Unauthenticated HTML GET /app-preview/_cand/:id/ -> returns zero-upstream-data reattach shell ONLY
	reqShell := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/app-preview/_cand/"+cand.ID+"/", nil)
	reqShell.Header.Set("Accept", "text/html")
	wShell := httptest.NewRecorder()
	h.srv.ServeHTTP(wShell, reqShell)
	if wShell.Code != http.StatusOK || strings.Contains(wShell.Body.String(), "L1_PREVIEW_OK") || !strings.Contains(wShell.Body.String(), "/app-preview/_s/") {
		t.Fatalf("expected zero-upstream-data reattach shell, got %d %s", wShell.Code, wShell.Body.String())
	}

	// 4. Exchange single-use auth code and verify L1 build + seed + stripped secret env
	reqAuth := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+launchDTO.AuthBootstrapURL, nil)
	wAuth := httptest.NewRecorder()
	h.srv.ServeHTTP(wAuth, reqAuth)
	if wAuth.Code != http.StatusFound {
		t.Fatalf("expected 302 from _auth, got %d %s", wAuth.Code, wAuth.Body.String())
	}
	sessLoc := wAuth.Header().Get("Location")
	if !strings.HasPrefix(sessLoc, "/app-preview/_s/") {
		t.Fatalf("expected redirect to /app-preview/_s/..., got %q", sessLoc)
	}
	sessBase := strings.TrimSuffix(sessLoc, "/")

	reqInfo := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+sessBase+"/api/info", nil)
	wInfo := httptest.NewRecorder()
	h.srv.ServeHTTP(wInfo, reqInfo)
	if wInfo.Code != http.StatusOK {
		t.Fatalf("GET /api/info via _s failed: %d %s", wInfo.Code, wInfo.Body.String())
	}
	var infoOut struct {
		L1Flag    string `json:"l1Flag"`
		Built     string `json:"built"`
		SeedCount string `json:"seedCount"`
		HasSecret bool   `json:"hasSecret"`
	}
	_ = json.Unmarshal(wInfo.Body.Bytes(), &infoOut)
	if infoOut.L1Flag != "contract_active" || infoOut.Built != "BUILT_OK" || infoOut.SeedCount != "1" || infoOut.HasSecret {
		t.Fatalf("unexpected L1 runtime execution result: %+v", infoOut)
	}

	// 5. Status & Stop & Reset endpoints under /api/v1/work-items/:id/candidates/:candId/preview/*
	_, rawSt := h.call(h.cookieA, http.MethodGet, "/api/v1/work-items/"+wi.ID+"/candidates/"+cand.ID+"/preview/status", nil, http.StatusOK)
	var stDTO candidatePreviewStatusDTO
	_ = json.Unmarshal(rawSt, &stDTO)
	if !stDTO.Running || stDTO.PreviewTier != "l1_contract" {
		t.Fatalf("unexpected status DTO: %+v", stDTO)
	}

	// Stop preserves snapshot and marker; relaunch does NOT re-run seed because marker_file exists!
	h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+cand.ID+"/preview/stop", nil, http.StatusOK)
	_, rawRelaunch := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+cand.ID+"/preview/launch", nil, http.StatusOK)
	var relaunchDTO candidatePreviewStatusDTO
	_ = json.Unmarshal(rawRelaunch, &relaunchDTO)
	reqAuth2 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+relaunchDTO.AuthBootstrapURL, nil)
	wAuth2 := httptest.NewRecorder()
	h.srv.ServeHTTP(wAuth2, reqAuth2)
	sessBase2 := strings.TrimSuffix(wAuth2.Header().Get("Location"), "/")
	reqInfo2 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+sessBase2+"/api/info", nil)
	wInfo2 := httptest.NewRecorder()
	h.srv.ServeHTTP(wInfo2, reqInfo2)
	var infoOut2 struct {
		SeedCount string `json:"seedCount"`
	}
	_ = json.Unmarshal(wInfo2.Body.Bytes(), &infoOut2)
	if infoOut2.SeedCount != "1" {
		t.Fatalf("expected seed_count to remain 1 across restart due to marker_file, got %q", infoOut2.SeedCount)
	}

	h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+cand.ID+"/preview/reset", nil, http.StatusOK)
	h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+cand.ID+"/preview/stop", nil, http.StatusOK)
}

func TestADEThreeTierPreview_InvalidL1FailsClosed_L2PresetFallbackAndExport(t *testing.T) {
	setupIsolatedCandidatePreviewMgr(t)
	h := newADEThreeUserHarness(t, [3]string{"周悦", "林溪", "苏宁"}, "零售运营", "渠道分析")
	t.Setenv("WEBUDDY_PREVIEW_RUNTIME", "host")

	// 1. Invalid L1 .webuddy/ade.yaml (shell chaining) MUST fail closed, never fall back to L2!
	badRepoDir, badCommit, badTree := createGitRepoWithFiles(t, map[string]string{
		".webuddy/ade.yaml": "version: 1\npreview:\n  runtime: node\n  command: \"node server.js && whoami\"\n",
		"package.json":      `{"name":"bad-l1","scripts":{"start":"node server.js"}}`,
		"server.js":         "require('http').createServer((q,s)=>s.end('ok')).listen(Number(process.env.PORT),'127.0.0.1')",
	})
	badRepo := domain.Repository{
		ID:            "repo-ade-bad-l1",
		ProjectID:     h.proj.ID,
		Name:          "ade-bad-l1",
		LocalPath:     badRepoDir,
		DefaultBranch: "main",
	}
	_ = h.store.PutRepository(badRepo)
	wiBad, candBad := createWorkItemWithGitCandidate(t, h, badRepo.ID, badCommit, badTree)
	h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wiBad.ID+"/candidates/"+candBad.ID+"/preview/launch", nil, http.StatusBadRequest)

	// 2. Repository without .webuddy/ade.yaml: GET ade-contract detects L2 preset, launch falls back to L2, export writes L1!
	repoDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repoDir, "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "package.json"), []byte(`{"name":"vite-demo","scripts":{"build":"vite build"},"devDependencies":{"vite":"^5.0.0"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "vite.config.ts"), []byte("export default {}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "dist", "index.html"), []byte("<html><body>L2_VITE_SPA_OK</body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repoDir, "internal", "auth"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.repoObj.LocalPath = repoDir
	_ = h.store.PutRepository(h.repoObj)

	_, rawGet := h.call(h.cookieA, http.MethodGet, "/api/v1/repositories/"+h.repoObj.ID+"/ade-contract", nil, http.StatusOK)
	var getOut struct {
		HasL1Contract bool                    `json:"hasL1Contract"`
		Tier          string                  `json:"tier"`
		Preset        *preview.ADEPresetMatch `json:"preset"`
	}
	_ = json.Unmarshal(rawGet, &getOut)
	if getOut.HasL1Contract || getOut.Tier != "l2_preset" || getOut.Preset == nil || getOut.Preset.Preset != "vite_spa" {
		t.Fatalf("expected L2 vite_spa preset detection, got %+v", getOut)
	}

	// Launch candidate preview WITHOUT ade.yaml -> L2 preset fallback serves dist/index.html!
	wiL2, candL2 := createWorkItemWithCandidate(t, h, h.repoObj.ID, map[string]string{
		"package.json":    `{"name":"vite-demo","scripts":{"build":"vite build"},"devDependencies":{"vite":"^5.0.0"}}`,
		"vite.config.ts":  "export default {}",
		"dist/index.html": "<html><body>L2_VITE_SPA_OK</body></html>",
	})
	_, rawL2Launch := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wiL2.ID+"/candidates/"+candL2.ID+"/preview/launch", nil, http.StatusOK)
	var l2DTO candidatePreviewStatusDTO
	_ = json.Unmarshal(rawL2Launch, &l2DTO)
	if !l2DTO.Running || l2DTO.PreviewTier != "l2_preset" || l2DTO.Preset != "vite_spa" {
		t.Fatalf("expected L2 vite_spa launch, got %+v", l2DTO)
	}
	reqAuth := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+l2DTO.AuthBootstrapURL, nil)
	wAuth := httptest.NewRecorder()
	h.srv.ServeHTTP(wAuth, reqAuth)
	reqPage := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+wAuth.Header().Get("Location"), nil)
	wPage := httptest.NewRecorder()
	h.srv.ServeHTTP(wPage, reqPage)
	if wPage.Code != http.StatusOK || !strings.Contains(wPage.Body.String(), "L2_VITE_SPA_OK") {
		t.Fatalf("expected L2 static dist/index.html served, got %d %s", wPage.Code, wPage.Body.String())
	}
	h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wiL2.ID+"/candidates/"+candL2.ID+"/preview/stop", nil, http.StatusOK)

	// Export L2 preset -> L1 .webuddy/ade.yaml
	_, rawExp := h.call(h.cookieA, http.MethodPost, "/api/v1/repositories/"+h.repoObj.ID+"/ade-contract/export", nil, http.StatusOK)
	var expOut struct {
		YAML string `json:"yaml"`
	}
	_ = json.Unmarshal(rawExp, &expOut)
	if !strings.HasPrefix(expOut.YAML, "# Generated from L2 preset: vite_spa") {
		t.Fatalf("expected exported preset comment, got:\n%s", expOut.YAML)
	}

	_, rawGetAfter := h.call(h.cookieA, http.MethodGet, "/api/v1/repositories/"+h.repoObj.ID+"/ade-contract", nil, http.StatusOK)
	var getAfter struct {
		HasL1Contract bool   `json:"hasL1Contract"`
		L1Valid       bool   `json:"l1Valid"`
		Tier          string `json:"tier"`
	}
	_ = json.Unmarshal(rawGetAfter, &getAfter)
	if !getAfter.HasL1Contract || !getAfter.L1Valid || getAfter.Tier != "l1_contract" {
		t.Fatalf("expected L1 contract active after export, got %+v", getAfter)
	}

	// Generate contract with high_risk_paths discovery
	_, rawGen := h.call(h.cookieA, http.MethodPost, "/api/v1/repositories/"+h.repoObj.ID+"/ade-contract/generate", map[string]any{"persist": true}, http.StatusOK)
	var genOut struct {
		Contract preview.ADEContract `json:"contract"`
	}
	_ = json.Unmarshal(rawGen, &genOut)
	if len(genOut.Contract.HighRiskPaths) == 0 || genOut.Contract.HighRiskPaths[0] != "internal/auth/**" {
		t.Fatalf("expected generated contract to discover internal/auth/**, got %+v", genOut.Contract.HighRiskPaths)
	}
}

func TestADEL3CacheKeying_RejectsWritableOrSymlink_And_PrefixScopedDockerCleanup(t *testing.T) {
	setupIsolatedCandidatePreviewMgr(t)
	h := newADEThreeUserHarness(t, [3]string{"周悦", "林溪", "苏宁"}, "零售运营", "渠道分析")
	t.Setenv("WEBUDDY_PREVIEW_RUNTIME", "host")

	pkgBody := `{"name":"l3-cache-app","scripts":{"start":"node server.js"},"dependencies":{"demo-dep":"1.0.0"}}`
	lockBody := `{"name":"l3-cache-app","lockfileVersion":3}`
	serverBody := `const http=require('http');const dep=require('demo-dep');
http.createServer((q,s)=>{s.writeHead(200,{'Content-Type':'application/json'});s.end(JSON.stringify({dep}));}).listen(Number(process.env.PORT),'127.0.0.1');`

	// Compute expected host target cache key for L3 read-only pool
	hostTarget, err := detectHostNodeRuntimeTarget(context.Background())
	if err != nil {
		t.Skipf("node binary unavailable on host: %v", err)
	}
	keySnap := t.TempDir()
	_ = os.WriteFile(filepath.Join(keySnap, "package.json"), []byte(pkgBody), 0o644)
	_ = os.WriteFile(filepath.Join(keySnap, "package-lock.json"), []byte(lockBody), 0o644)
	expectedKey, err := computeSnapshotDepCacheKey(keySnap, hostTarget)
	if err != nil {
		t.Fatal(err)
	}

	cacheRoot := t.TempDir()
	slotDir := filepath.Join(cacheRoot, expectedKey.CacheKey)
	nmDir := filepath.Join(slotDir, "node_modules")
	if err := os.MkdirAll(filepath.Join(nmDir, "demo-dep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nmDir, "demo-dep", "index.js"), []byte(`module.exports = "L3_CACHED_DEP_OK";`), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := previewDepCacheManifest{
		SchemaVersion:     previewDepCacheSchemaVersion,
		CacheKey:          expectedKey.CacheKey,
		KeyDigest:         expectedKey.KeyDigest,
		Platform:          previewDepCacheManifestPlatform{OS: hostTarget.OS, Arch: hostTarget.Arch},
		NodeMajor:         hostTarget.NodeMajor,
		NodeVersion:       hostTarget.NodeVersion,
		PackageJSONSHA256: expectedKey.PackageJSONSHA256,
		LockMode:          expectedKey.LockMode,
		LockFiles:         expectedKey.LockFiles,
	}
	mBytes, _ := json.Marshal(manifest)
	_ = os.WriteFile(filepath.Join(slotDir, previewDepCacheManifestName), mBytes, 0o644)
	t.Cleanup(func() { makeTreeWritable(t, slotDir) })

	// 1. Writable cache slot MUST be rejected!
	t.Setenv("WEBUDDY_PREVIEW_CACHE_ROOT", cacheRoot)
	wi1, cand1 := createWorkItemWithCandidate(t, h, "", map[string]string{
		"package.json":      pkgBody,
		"package-lock.json": lockBody,
		"server.js":         serverBody,
	})
	h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi1.ID+"/candidates/"+cand1.ID+"/preview/launch", nil, http.StatusBadRequest)

	// 2. Make cache slot strictly read-only -> launch succeeds and resolves demo-dep from L3 cache!
	makeTreeReadOnly(t, slotDir)
	_, rawOK := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi1.ID+"/candidates/"+cand1.ID+"/preview/launch", nil, http.StatusOK)
	var okDTO candidatePreviewStatusDTO
	_ = json.Unmarshal(rawOK, &okDTO)
	reqAuth := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+okDTO.AuthBootstrapURL, nil)
	wAuth := httptest.NewRecorder()
	h.srv.ServeHTTP(wAuth, reqAuth)
	reqDep := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+wAuth.Header().Get("Location"), nil)
	wDep := httptest.NewRecorder()
	h.srv.ServeHTTP(wDep, reqDep)
	if wDep.Code != http.StatusOK || !strings.Contains(wDep.Body.String(), "L3_CACHED_DEP_OK") {
		t.Fatalf("expected L3 read-only cached dependency response, got %d %s", wDep.Code, wDep.Body.String())
	}
	h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi1.ID+"/candidates/"+cand1.ID+"/preview/stop", nil, http.StatusOK)

	// 3. Symlinked node_modules in snapshot MUST fail closed:
	//    (a) extractSafeTarGz ignores tar symlink entries (does not materialize symlinks on disk)
	//    (b) pre-existing symlinked node_modules in snapDir fails closed on launch
	evilTar := buildTestTarGzWithSymlinkBase64(t, "node_modules", "/tmp", map[string]string{
		"package.json": pkgBody,
		"server.js":    serverBody,
	})
	rawEvil, _ := base64.StdEncoding.DecodeString(evilTar)
	extractDest := t.TempDir()
	if err := extractSafeTarGz(extractDest, rawEvil); err != nil {
		t.Fatalf("extractSafeTarGz unexpected error: %v", err)
	}
	if _, lErr := os.Lstat(filepath.Join(extractDest, "node_modules")); !os.IsNotExist(lErr) {
		t.Fatalf("extractSafeTarGz must never create symlinked node_modules, lstat err=%v", lErr)
	}
	symSnap := t.TempDir()
	_ = os.WriteFile(filepath.Join(symSnap, "package.json"), []byte(pkgBody), 0o644)
	_ = os.WriteFile(filepath.Join(symSnap, "server.js"), []byte(serverBody), 0o644)
	_ = os.Symlink(t.TempDir(), filepath.Join(symSnap, "node_modules"))
	symMgr := newCandidatePreviewManager()
	symInst := &candidatePreviewInstance{
		CandidateID: "cand-sym-nm",
		SnapshotDir: symSnap,
		DataRootDir: filepath.Join(t.TempDir(), "data"),
	}
	if err := symMgr.startIsolatedNodeOrStaticProcess(context.Background(), symInst, ""); err == nil {
		symInst.stopProcessPreserveSnapshot()
		t.Fatalf("expected symlinked node_modules in snapDir to fail closed under WEBUDDY_PREVIEW_CACHE_ROOT")
	}

	// 4. Prefix-scoped orphaned Docker container cleanup never touches Mode-A or unrelated containers
	binDir := t.TempDir()
	rmLog := filepath.Join(binDir, "rm.log")
	fakeDocker := filepath.Join(binDir, "docker")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"ps\" ]; then\n" +
		"  printf 'webuddy-prev-cand1-abcd\\n/webuddy-cand-xyz\\nmode-a-daemon-18490\\nprod-postgres\\n'\n" +
		"  exit 0\n" +
		"fi\n" +
		"if [ \"$1\" = \"rm\" ]; then\n" +
		"  echo \"$*\" >> \"" + rmLog + "\"\n" +
		"  exit 0\n" +
		"fi\n" +
		"exit 1\n"
	if err := os.WriteFile(fakeDocker, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	removed, err := cleanupOrphanedPreviewContainers(context.Background(), fakeDocker)
	if err != nil {
		t.Fatalf("cleanupOrphanedPreviewContainers failed: %v", err)
	}
	wantRemoved := []string{"webuddy-prev-cand1-abcd", "webuddy-cand-xyz"}
	if !reflect.DeepEqual(removed, wantRemoved) {
		t.Fatalf("expected removed %v, got %v", wantRemoved, removed)
	}
	rawRM, _ := os.ReadFile(rmLog)
	rmStr := string(rawRM)
	if strings.Contains(rmStr, "mode-a-daemon") || strings.Contains(rmStr, "prod-postgres") {
		t.Fatalf("orphan cleanup touched non-ADE container: %s", rmStr)
	}

	// 5. Docker mode L1 contract hardening args verification (--pull=never, --network=none, --read-only, --cap-drop=ALL, --user=1000:1000)
	dockerLog := filepath.Join(binDir, "docker-run.log")
	fakeDockerRun := filepath.Join(binDir, "docker")
	runScript := "#!/bin/sh\necho \"$@\" >> \"" + dockerLog + "\"\n" +
		"if [ \"$1\" = \"image\" ] && [ \"$2\" = \"inspect\" ]; then\n" +
		"  case \"$*\" in\n" +
		"    *\"Config.Env\"*) echo '{\"os\":\"linux\",\"arch\":\"arm64\",\"env\":[\"NODE_VERSION=20.11.0\"]}'; exit 0 ;;\n" +
		"    *) echo sha256:verified20; exit 0 ;;\n" +
		"  esac\n" +
		"fi\n" +
		"if [ \"$1\" = \"run\" ]; then\n" +
		"  echo mock-container-started >&2\n" +
		"  exit 77\n" +
		"fi\n" +
		"exit 1\n"
	if err := os.WriteFile(fakeDockerRun, []byte(runScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("WEBUDDY_PREVIEW_RUNTIME", "docker")
	t.Setenv("WEBUDDY_PREVIEW_DOCKER_IMAGE", "node:20-bookworm")
	t.Setenv("HOST_SECRET_API_KEY", "must-never-appear")

	dockerSnap := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dockerSnap, ".webuddy"), 0o755)
	_ = os.WriteFile(filepath.Join(dockerSnap, ".webuddy", "ade.yaml"), []byte("version: 1\nseed:\n  commands:\n    - \"node scripts/seed_demo.js\"\n  marker_file: \"exam.db\"\npreview:\n  runtime: \"node\"\n  command: \"node server/index.js\"\n  port: 3000\n  env:\n    ADE_DOCKER_L1: \"yes\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dockerSnap, "package.json"), []byte(`{"name":"docker-l1","scripts":{"start":"node server/index.js"}}`), 0o644)

	dockerMgr := newCandidatePreviewManager()
	dockerInst := &candidatePreviewInstance{
		CandidateID: "cand-docker-l1",
		SnapshotDir: dockerSnap,
		DataRootDir: filepath.Join(t.TempDir(), "data"),
	}
	runErr := dockerMgr.startIsolatedNodeOrStaticProcess(context.Background(), dockerInst, "")
	if runErr == nil {
		t.Fatalf("expected mock docker run exit 77 to return error")
	}
	rawDockerLog, _ := os.ReadFile(dockerLog)
	dLog := string(rawDockerLog)
	for _, wantFlag := range []string{
		"--pull=never",
		"--network=none",
		"--read-only",
		"--cap-drop=ALL",
		"--security-opt=no-new-privileges:true",
		"--user=1000:1000",
		"ADE_DOCKER_L1=yes",
		"webuddy.preview=1",
	} {
		if !strings.Contains(dLog, wantFlag) {
			t.Fatalf("missing %q in docker run args: %s", wantFlag, dLog)
		}
	}
	if strings.Contains(dLog, "must-never-appear") || strings.Contains(dLog, "docker.sock") {
		t.Fatalf("host secret or docker.sock leaked into docker run args: %s", dLog)
	}

	// Silence unused fs import check
	_ = fs.ModePerm
}

func TestADEHardeningRegressionFixes(t *testing.T) {
	setupIsolatedCandidatePreviewMgr(t)
	h := newADEThreeUserHarness(t, [3]string{"周悦", "林溪", "苏宁"}, "金融合规", "风控审计")
	t.Setenv("WEBUDDY_PREVIEW_RUNTIME", "host")

	// 1. LaunchCandidatePreview must ignore client-supplied upstreamUrl / resetUpstreamPath (no SSRF).
	ssrfHit := false
	ssrfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ssrfHit = true
		_, _ = w.Write([]byte("SSRF_HIT"))
	}))
	defer ssrfSrv.Close()

	wi, cand := createWorkItemWithCandidate(t, h, "", map[string]string{
		"index.html": "<html><body>SAFE_SNAPSHOT_ONLY</body></html>",
	})
	_, rawLaunch := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+cand.ID+"/preview/launch", map[string]any{
		"upstreamUrl":       ssrfSrv.URL,
		"resetUpstreamPath": "/ssrf-reset",
	}, http.StatusOK)
	var launchDTO candidatePreviewStatusDTO
	_ = json.Unmarshal(rawLaunch, &launchDTO)
	reqAuth := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+launchDTO.AuthBootstrapURL, nil)
	wAuth := httptest.NewRecorder()
	h.srv.ServeHTTP(wAuth, reqAuth)
	reqPage := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+wAuth.Header().Get("Location"), nil)
	wPage := httptest.NewRecorder()
	h.srv.ServeHTTP(wPage, reqPage)
	if ssrfHit || !strings.Contains(wPage.Body.String(), "SAFE_SNAPSHOT_ONLY") {
		t.Fatalf("LaunchCandidatePreview must ignore client upstreamUrl (ssrfHit=%v body=%s)", ssrfHit, wPage.Body.String())
	}

	// 2. Legacy /api/webuddy/preview/candidates/:id/{status,launch,stop,reset} reject outsider / forged projectId with 403.
	h.call(h.cookieOut, http.MethodGet, "/api/webuddy/preview/candidates/"+cand.ID+"/status", nil, http.StatusForbidden)
	h.call(h.cookieOut, http.MethodGet, "/api/webuddy/preview/candidates/"+cand.ID+"/status?projectId="+url.QueryEscape(h.proj.ID), nil, http.StatusForbidden)
	h.call(h.cookieA, http.MethodGet, "/api/webuddy/preview/candidates/"+cand.ID+"/status?projectId=proj-forged", nil, http.StatusForbidden)
	h.call(h.cookieOut, http.MethodPost, "/api/webuddy/preview/candidates/"+cand.ID+"/reset", nil, http.StatusForbidden)
	h.call(h.cookieOut, http.MethodPost, "/api/webuddy/preview/candidates/"+cand.ID+"/stop", nil, http.StatusForbidden)
	h.call(h.cookieA, http.MethodPost, "/api/webuddy/preview/candidates/"+cand.ID+"/stop", nil, http.StatusOK)

	// 3. Docker build.commands are emitted in buildDockerPreviewEntryScript before seed and exec "$@".
	script := buildDockerPreviewEntryScript(dockerPreviewRunSpec{
		BuildCommands: [][]string{{"npm", "run", "build"}},
		SeedCommands:  [][]string{{"node", "scripts/seed.js"}},
		SeedMarker:    ".ade_seeded",
	})
	buildIdx := strings.Index(script, "'npm' 'run' 'build'")
	seedIdx := strings.Index(script, "'node' 'scripts/seed.js'")
	execIdx := strings.Index(script, `exec "$@"`)
	if buildIdx < 0 || seedIdx <= buildIdx || execIdx <= seedIdx {
		t.Fatalf("unexpected docker entry script ordering: %s", script)
	}
}
