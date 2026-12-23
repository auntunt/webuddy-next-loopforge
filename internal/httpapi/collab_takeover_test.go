package httpapi

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/base64"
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

func buildTestTarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	for name, content := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o644,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestTakeoverHTTP_FreezeSnapshotPackageAndVerify(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "0")
	origStore := defaultTakeoverStore
	defaultTakeoverStore = &takeoverSnapshotStore{
		baseDir: t.TempDir(),
		records: map[string]*storedTakeoverSnapshot{},
	}
	t.Cleanup(func() { defaultTakeoverStore = origStore })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()

	_ = store.PutProject(domain.Project{ID: "proj-wexam", Name: "WExam"})
	_ = store.PutRepository(domain.Repository{
		ID:            "repo-wexam",
		ProjectID:     "proj-wexam",
		Name:          "wexam",
		DefaultBranch: "vnet",
	})
	topic, err := store.CreateCollabTopic(domain.CollabTopic{
		ID:           "topic-wexam-1",
		ProjectID:    "proj-wexam",
		RepositoryID: "repo-wexam",
		BaseBranch:   "vnet",
		Title:        "简答题防拖拽与保底分门槛",
		DocMarkdown:  "请禁止简答题拖拽文字并设置保底分 10 个汉字门槛",
		Status:       "active",
	})
	if err != nil {
		t.Fatalf("CreateCollabTopic: %v", err)
	}

	srv := New(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces"))), tracker.NewService(), "", "")

	doJSON := func(method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, &buf)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		return w
	}

	// Register a delivery candidate V1 first.
	wCand := doJSON(http.MethodPost, "/api/collab/topics/"+topic.ID+"/candidates", map[string]any{
		"versionLabel":    "V1",
		"commitOrRef":     "1111111111111111111111111111111111111111",
		"targetEnv":       "local_sample",
		"evidenceSummary": "已完成初版防拖拽与保底分校验",
	})
	if wCand.Code != http.StatusCreated {
		t.Fatalf("create candidate failed: %d %s", wCand.Code, wCand.Body.String())
	}
	var cand domain.DeliveryCandidate
	_ = json.Unmarshal(wCand.Body.Bytes(), &cand)

	// Negative check: reject snapshot archive that leaks .webuddy-handoff.md into business tree!
	badArchive := buildTestTarGz(t, map[string]string{
		"server/grading.js":    "exports.floor = 0;\n",
		".webuddy-handoff.md":  "# leaked handoff",
	})
	wBadFreeze := doJSON(http.MethodPost, "/api/collab/topics/"+topic.ID+"/candidates/"+cand.ID+"/freeze", map[string]any{
		"frozenCommitSha":       "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"frozenTreeSha":         "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		"snapshotArchiveBase64": base64.StdEncoding.EncodeToString(badArchive),
	})
	if wBadFreeze.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when archive leaks handoff markdown, got %d %s", wBadFreeze.Code, wBadFreeze.Body.String())
	}

	// Positive freeze: pure business archive + key file digests + separate handoffMarkdown.
	goodArchive := buildTestTarGz(t, map[string]string{
		"server/grading.js":      "exports.floor = (cn >= 10 ? 0.5 : 0);\n",
		"public/js/drop_guard.js": "export const blockDrop = true;\n",
	})
	gradingDigest := takeoverSHA256Hex([]byte("exports.floor = (cn >= 10 ? 0.5 : 0);\n"))
	guardDigest := takeoverSHA256Hex([]byte("export const blockDrop = true;\n"))
	frozenCommit := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	frozenTree := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	wFreeze := doJSON(http.MethodPost, "/api/collab/topics/"+topic.ID+"/candidates/"+cand.ID+"/freeze", map[string]any{
		"versionLabel":          "V1",
		"targetBranch":          "vnet",
		"baselineCommit":        "94dec8fa341b96757cf3f26d293b898c1a950391",
		"frozenCommitSha":       frozenCommit,
		"frozenTreeSha":         frozenTree,
		"takeoverRef":           "refs/webuddy/candidates/topic-wexam-1/" + cand.ID,
		"changedFiles":          []string{"server/grading.js", "public/js/drop_guard.js"},
		"keyFileDigests":        map[string]string{"server/grading.js": gradingDigest, "public/js/drop_guard.js": guardDigest},
		"snapshotArchiveBase64": base64.StdEncoding.EncodeToString(goodArchive),
		"snapshotArchiveSha256": takeoverSHA256Hex(goodArchive),
		"handoffMarkdown":       "值班机已完成 V1，等待林溪接管处理意见",
		"reviewComments":        []string{"伊默：请补充中文拦截提示"},
	})
	if wFreeze.Code != http.StatusOK {
		t.Fatalf("freeze failed: %d %s", wFreeze.Code, wFreeze.Body.String())
	}

	// Fetch takeover package & verify handoff + frozen SHAs.
	wPkg := doJSON(http.MethodGet, "/api/collab/topics/"+topic.ID+"/candidates/"+cand.ID+"/takeover-package", nil)
	if wPkg.Code != http.StatusOK {
		t.Fatalf("takeover-package failed: %d %s", wPkg.Code, wPkg.Body.String())
	}
	var pkgResp struct {
		OK                 bool                           `json:"ok"`
		Manifest           domain.CandidateFreezeManifest `json:"manifest"`
		HasSnapshotArchive bool                           `json:"hasSnapshotArchive"`
	}
	_ = json.Unmarshal(wPkg.Body.Bytes(), &pkgResp)
	if !pkgResp.HasSnapshotArchive || pkgResp.Manifest.FrozenCommitSHA != frozenCommit || pkgResp.Manifest.FrozenTreeSHA != frozenTree {
		t.Fatalf("unexpected takeover package: %+v", pkgResp)
	}

	// Download snapshot archive and verify integrity headers.
	wSnap := doJSON(http.MethodGet, "/api/collab/topics/"+topic.ID+"/candidates/"+cand.ID+"/snapshot", nil)
	if wSnap.Code != http.StatusOK || wSnap.Header().Get("X-Webuddy-Frozen-Tree") != frozenTree || !bytes.Equal(wSnap.Body.Bytes(), goodArchive) {
		t.Fatalf("snapshot download mismatch: code=%d treeHdr=%q len=%d", wSnap.Code, wSnap.Header().Get("X-Webuddy-Frozen-Tree"), wSnap.Body.Len())
	}

	// Negative verify-takeover 1: branch + handoff only -> 「尚未取齐 V1」, canStartV2=false, refetchAvailable=true.
	wNeg1 := doJSON(http.MethodPost, "/api/collab/topics/"+topic.ID+"/candidates/"+cand.ID+"/verify-takeover", map[string]any{
		"branchOnly": true,
	})
	if wNeg1.Code != http.StatusOK {
		t.Fatalf("verify-takeover neg1 status=%d %s", wNeg1.Code, wNeg1.Body.String())
	}
	var verResp struct {
		Verification domain.CandidateTakeoverVerification `json:"verification"`
	}
	_ = json.Unmarshal(wNeg1.Body.Bytes(), &verResp)
	if verResp.Verification.DisplayLabel != "尚未取齐 V1" || verResp.Verification.CanStartV2 || !verResp.Verification.RefetchAvailable || verResp.Verification.ModelCallsMade != 0 {
		t.Fatalf("expected 尚未取齐 V1 on branchOnly, got %+v", verResp.Verification)
	}

	// Negative verify-takeover 2: missing 1 file or mismatched tree SHA.
	wNeg2 := doJSON(http.MethodPost, "/api/collab/topics/"+topic.ID+"/candidates/"+cand.ID+"/verify-takeover", map[string]any{
		"actualCommitSha": frozenCommit,
		"actualTreeSha":   "cccccccccccccccccccccccccccccccccccccccc",
		"fileDigests":     map[string]string{"server/grading.js": gradingDigest},
	})
	_ = json.Unmarshal(wNeg2.Body.Bytes(), &verResp)
	if verResp.Verification.CanStartV2 || verResp.Verification.DisplayLabel != "尚未取齐 V1" || len(verResp.Verification.MissingFiles) == 0 {
		t.Fatalf("expected missing file + tree mismatch rejection, got %+v", verResp.Verification)
	}

	// Positive verify-takeover: exact tree SHA + all key file digests match -> unlocks V2.
	wPos := doJSON(http.MethodPost, "/api/collab/topics/"+topic.ID+"/candidates/"+cand.ID+"/verify-takeover", map[string]any{
		"actualCommitSha": frozenCommit,
		"actualTreeSha":   frozenTree,
		"fileDigests": map[string]string{
			"server/grading.js":       gradingDigest,
			"public/js/drop_guard.js": guardDigest,
		},
	})
	_ = json.Unmarshal(wPos.Body.Bytes(), &verResp)
	if !verResp.Verification.CanStartV2 || !verResp.Verification.TreeMatched || verResp.Verification.Status != domain.TakeoverStatusVerified {
		t.Fatalf("expected verified takeover, got %+v", verResp.Verification)
	}

	// Verify delivery-sheet also stamped frozenCommitSha & frozenTreeSha onto candidate V1.
	wSheet := doJSON(http.MethodGet, "/api/collab/topics/"+topic.ID+"/delivery-sheet", nil)
	if wSheet.Code != http.StatusOK || !strings.Contains(wSheet.Body.String(), frozenTree) || !strings.Contains(wSheet.Body.String(), frozenCommit) {
		t.Fatalf("expected delivery-sheet to expose frozen SHAs: code=%d body=%s", wSheet.Code, wSheet.Body.String())
	}
}

func TestDeliveryProvenance_AllowsVerifiedTakeoverBranchAndRejectsUnrelated(t *testing.T) {
	origStore := defaultTakeoverStore
	defaultTakeoverStore = &takeoverSnapshotStore{
		baseDir: t.TempDir(),
		records: map[string]*storedTakeoverSnapshot{},
	}
	t.Cleanup(func() { defaultTakeoverStore = origStore })

	h := &collabHandlers{}
	topic := domain.CollabTopic{
		ID:         "topic-takeover-prov",
		ProjectID:  "proj-wexam",
		BaseBranch: "vnet",
	}

	// 1. Positive: takeover branch matches candidate ExpectedBranch (set by Companion's takeover worktree).
	if reason := h.deliveryProvenanceMismatchReason(nil, topic, domain.DeliveryCandidate{
		ID:             "cand-v2-a",
		Branch:         "webuddy/takeover-dc_13ae759a-1766489000",
		ExpectedBranch: "webuddy/takeover-dc_13ae759a-1766489000",
	}); reason != "" {
		t.Fatalf("expected verified takeover branch matching ExpectedBranch to pass, got %q", reason)
	}

	// 2. Negative: unrelated branch MUST be rejected even if ExpectedBranch matches it.
	if reason := h.deliveryProvenanceMismatchReason(nil, topic, domain.DeliveryCandidate{
		ID:             "cand-v2-bad",
		Branch:         "feat/unrelated",
		ExpectedBranch: "feat/unrelated",
	}); !strings.Contains(reason, "与议题指定分支 vnet 不一致") {
		t.Fatalf("expected unrelated branch to be rejected, got %q", reason)
	}

	// 3. Negative: takeover branch with empty ExpectedBranch and NO record in defaultTakeoverStore MUST be rejected.
	if reason := h.deliveryProvenanceMismatchReason(nil, topic, domain.DeliveryCandidate{
		ID:     "cand-v2-unverified",
		Branch: "webuddy/takeover-spoof-999",
	}); !strings.Contains(reason, "与议题指定分支 vnet 不一致") {
		t.Fatalf("expected unverified takeover branch without store record to be rejected, got %q", reason)
	}

	// Register a verified frozen takeover snapshot for topic targeting vnet.
	if err := defaultTakeoverStore.put(&storedTakeoverSnapshot{
		Manifest: domain.CandidateFreezeManifest{
			TopicID:         topic.ID,
			CandidateID:     "cand-v1",
			TargetBranch:    "vnet",
			FrozenCommitSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			FrozenTreeSHA:   "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		},
		VerifiedTakeover: true,
	}); err != nil {
		t.Fatalf("put takeover snapshot: %v", err)
	}

	// 4. Positive: verified in defaultTakeoverStore targeting vnet allows empty or topic-matching ExpectedBranch.
	for _, exp := range []string{"", "vnet", "webuddy/takeover-cand-v1-123"} {
		if reason := h.deliveryProvenanceMismatchReason(nil, topic, domain.DeliveryCandidate{
			ID:             "cand-v2-store",
			Branch:         "webuddy/takeover-cand-v1-123",
			ExpectedBranch: exp,
		}); reason != "" {
			t.Fatalf("expected store-verified takeover branch (ExpectedBranch=%q) to pass, got %q", exp, reason)
		}
	}

	// 5. Negative: mismatched ExpectedBranch MUST still be rejected.
	if reason := h.deliveryProvenanceMismatchReason(nil, topic, domain.DeliveryCandidate{
		ID:             "cand-v2-exp-mismatch",
		Branch:         "webuddy/takeover-cand-v1-123",
		ExpectedBranch: "webuddy/takeover-other-456",
	}); !strings.Contains(reason, "不能验收") {
		t.Fatalf("expected mismatched ExpectedBranch to be rejected, got %q", reason)
	}

	// 6. Negative: topic BaseBranch moved to main while takeover snapshot targeted vnet -> MUST reject!
	movedTopic := topic
	movedTopic.BaseBranch = "main"
	if reason := h.deliveryProvenanceMismatchReason(nil, movedTopic, domain.DeliveryCandidate{
		ID:             "cand-v2-moved",
		Branch:         "webuddy/takeover-cand-v1-123",
		ExpectedBranch: "webuddy/takeover-cand-v1-123",
	}); !strings.Contains(reason, "与议题指定分支 main 不一致") {
		t.Fatalf("expected topic baseBranch drift to main to be rejected, got %q", reason)
	}
}
