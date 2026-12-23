package httpapi

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
)

var hexSHARe = regexp.MustCompile(`^[0-9a-fA-F]{40,64}$`)

type storedTakeoverSnapshot struct {
	Manifest            domain.CandidateFreezeManifest    `json:"manifest"`
	SnapshotArchivePath string                            `json:"snapshotArchivePath,omitempty"`
	GitBundlePath       string                            `json:"gitBundlePath,omitempty"`
	BaselinePatchPath   string                            `json:"baselinePatchPath,omitempty"`
	PRStatus            *domain.CandidatePRDeliveryStatus `json:"prStatus,omitempty"`
	VerifiedTakeover    bool                              `json:"verifiedTakeover,omitempty"`
	LastVerifiedAt      *time.Time                        `json:"lastVerifiedAt,omitempty"`
	UpdatedAt           time.Time                         `json:"updatedAt"`
}

type takeoverSnapshotStore struct {
	mu      sync.RWMutex
	baseDir string
	records map[string]*storedTakeoverSnapshot // key: topicID + "|" + candidateID
}

var defaultTakeoverStore = &takeoverSnapshotStore{
	records: map[string]*storedTakeoverSnapshot{},
}

func (s *takeoverSnapshotStore) rootDir() string {
	s.mu.RLock()
	d := s.baseDir
	s.mu.RUnlock()
	if strings.TrimSpace(d) != "" {
		return d
	}
	if env := strings.TrimSpace(os.Getenv("WEBUDDY_TAKEOVER_SNAPSHOT_DIR")); env != "" {
		return env
	}
	if up := strings.TrimSpace(os.Getenv("WEBUDDY_UPLOADED_REPOS_DIR")); up != "" {
		return filepath.Join(filepath.Dir(up), "takeover-snapshots")
	}
	return filepath.Join(os.TempDir(), "webuddy-takeover-snapshots")
}

func takeoverRecordKey(topicID, candidateID string) string {
	return strings.TrimSpace(topicID) + "|" + strings.TrimSpace(candidateID)
}

func safeTakeoverFilename(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "item"
	}
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if len(out) > 64 {
		out = out[:64]
	}
	return out
}

func (s *takeoverSnapshotStore) get(topicID, candidateID string) (*storedTakeoverSnapshot, bool) {
	key := takeoverRecordKey(topicID, candidateID)
	s.mu.RLock()
	rec, ok := s.records[key]
	s.mu.RUnlock()
	if ok && rec != nil {
		cp := *rec
		return &cp, true
	}
	// Fallback: load persisted manifest JSON from disk if present.
	metaPath := filepath.Join(s.rootDir(), safeTakeoverFilename(topicID), safeTakeoverFilename(candidateID), "manifest.json")
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, false
	}
	var loaded storedTakeoverSnapshot
	if err := json.Unmarshal(raw, &loaded); err != nil {
		return nil, false
	}
	s.mu.Lock()
	s.records[key] = &loaded
	s.mu.Unlock()
	cp := loaded
	return &cp, true
}

func (s *takeoverSnapshotStore) put(rec *storedTakeoverSnapshot) error {
	if rec == nil {
		return errors.New("nil snapshot record")
	}
	dir := filepath.Join(s.rootDir(), safeTakeoverFilename(rec.Manifest.TopicID), safeTakeoverFilename(rec.Manifest.CandidateID))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	rec.UpdatedAt = time.Now().UTC()
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0o600); err != nil {
		return err
	}
	cp := *rec
	s.mu.Lock()
	s.records[takeoverRecordKey(rec.Manifest.TopicID, rec.Manifest.CandidateID)] = &cp
	s.mu.Unlock()
	return nil
}

// checkTakeoverBranchForTopic inspects in-memory and on-disk takeover snapshots
// for topicID to check whether any snapshot targets topicBranch (or has an empty
// target branch) and whether existing snapshots target a conflicting branch.
func (s *takeoverSnapshotStore) checkTakeoverBranchForTopic(topicID, topicBranch string) (matched bool, targetConflict bool) {
	tid := strings.TrimSpace(topicID)
	want := normalizeProvenanceBranch(topicBranch)
	if tid == "" {
		return false, false
	}
	hasOtherTarget := false
	checkRec := func(rec *storedTakeoverSnapshot) {
		if rec == nil || strings.TrimSpace(rec.Manifest.TopicID) != tid {
			return
		}
		recTarget := normalizeProvenanceBranch(rec.Manifest.TargetBranch)
		if want == "" || recTarget == "" || recTarget == want {
			matched = true
		} else {
			hasOtherTarget = true
		}
	}
	s.mu.RLock()
	for _, rec := range s.records {
		checkRec(rec)
	}
	s.mu.RUnlock()
	if !matched {
		topicDir := filepath.Join(s.rootDir(), safeTakeoverFilename(tid))
		if entries, err := os.ReadDir(topicDir); err == nil {
			for _, ent := range entries {
				if !ent.IsDir() {
					continue
				}
				raw, rErr := os.ReadFile(filepath.Join(topicDir, ent.Name(), "manifest.json"))
				if rErr != nil {
					continue
				}
				var loaded storedTakeoverSnapshot
				if json.Unmarshal(raw, &loaded) == nil {
					checkRec(&loaded)
				}
			}
		}
	}
	return matched, !matched && hasOtherTarget
}

func isVerifiedTakeoverBranchForTopic(topicID, topicBranch, gotBranch, wantBranch string) bool {
	if !strings.HasPrefix(gotBranch, "webuddy/takeover-") {
		return false
	}
	matched, targetConflict := defaultTakeoverStore.checkTakeoverBranchForTopic(topicID, topicBranch)
	if targetConflict {
		return false
	}
	if wantBranch != "" && gotBranch == wantBranch {
		return true
	}
	if matched && (wantBranch == "" || wantBranch == topicBranch || wantBranch == gotBranch) {
		return true
	}
	return false
}

func validateBusinessArchiveTarGz(raw []byte) error {
	gzr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("无效的快照压缩包 (tar.gz): %w", err)
	}
	defer gzr.Close()
	tr := tar.NewReader(gzr)
	fileCount := 0
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("解析快照归档失败: %w", err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeXHeader {
			continue
		}
		rel := filepath.ToSlash(filepath.Clean(hdr.Name))
		rel = strings.TrimPrefix(rel, "./")
		if rel == "" || rel == "." {
			continue
		}
		if strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "../") || strings.Contains(rel, "/../") || rel == ".." {
			return fmt.Errorf("快照归档包含非法路径: %s", hdr.Name)
		}
		if rel == ".webuddy" || strings.HasPrefix(rel, ".webuddy/") || rel == ".webuddy-handoff.md" || rel == ".webuddy-tmh-mcp.json" {
			return fmt.Errorf("交接说明或 .webuddy 元数据不能混入业务快照归档: %s", rel)
		}
		fileCount++
	}
	if fileCount == 0 {
		return errors.New("快照归档为空")
	}
	return nil
}

func takeoverSHA256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// registerTakeoverAndPreviewRoutes wires frozen-V1 takeover endpoints, frozen-SHA PR
// verification endpoints, and isolated per-candidate app preview endpoints.
func (api *Server) registerTakeoverAndPreviewRoutes(g *gin.Engine) {
	// Frozen V1 candidate snapshot, takeover package & verification
	g.POST("/api/collab/topics/:id/candidates/:candidateId/freeze", api.collab.freezeCandidateSnapshot)
	g.GET("/api/collab/topics/:id/candidates/:candidateId/takeover-package", api.collab.getCandidateTakeoverPackage)
	g.GET("/api/collab/topics/:id/candidates/:candidateId/snapshot", api.collab.downloadCandidateSnapshot)
	g.POST("/api/collab/topics/:id/candidates/:candidateId/verify-takeover", api.collab.verifyCandidateTakeover)

	// Frozen-SHA PR verification & real delivery status
	g.POST("/api/collab/topics/:id/candidates/:candidateId/pr-verify", api.collab.verifyAndCreateCandidatePR)
	g.GET("/api/collab/topics/:id/candidates/:candidateId/pr-status", api.collab.getCandidatePRStatus)

	// Isolated per-candidate real app preview lifecycle & one-time auth
	g.GET("/api/webuddy/preview/candidates/:candidateId/status", api.webuddyEnv.candidatePreviewStatus)
	g.POST("/api/webuddy/preview/candidates/:candidateId/launch", api.webuddyEnv.candidatePreviewLaunch)
	g.POST("/api/webuddy/preview/candidates/:candidateId/stop", api.webuddyEnv.candidatePreviewStop)
	g.POST("/api/webuddy/preview/candidates/:candidateId/reset", api.webuddyEnv.candidatePreviewReset)
}

type freezeCandidateHTTPInput struct {
	VersionLabel          string                 `json:"versionLabel"`
	RepositoryID          string                 `json:"repositoryId"`
	RepoOrigin            string                 `json:"repoOrigin"`
	TargetBranch          string                 `json:"targetBranch"`
	Branch                string                 `json:"branch"`
	BaselineCommit        string                 `json:"baselineCommit"`
	FrozenCommitSHA       string                 `json:"frozenCommitSha"`
	FrozenTreeSHA         string                 `json:"frozenTreeSha"`
	TakeoverRef           string                 `json:"takeoverRef"`
	TransferMethod        string                 `json:"transferMethod"`
	ChangedFiles          []string               `json:"changedFiles"`
	KeyFileDigests        map[string]string      `json:"keyFileDigests"`
	SnapshotArchiveBase64 string                 `json:"snapshotArchiveBase64"`
	SnapshotArchiveSHA256 string                 `json:"snapshotArchiveSha256"`
	GitBundleBase64       string                 `json:"gitBundleBase64"`
	BaselinePatch         string                 `json:"baselinePatch"`
	PatchBaseCommit       string                 `json:"patchBaseCommit"`
	SourceDeviceID        string                 `json:"sourceDeviceId"`
	SourceDeviceName      string                 `json:"sourceDeviceName"`
	HandoffMarkdown       string                 `json:"handoffMarkdown"`
	OriginalPrompt        string                 `json:"originalPrompt"`
	ReviewComments        []string               `json:"reviewComments"`
	AppliedRules          []domain.CollabRuleRef `json:"appliedRules"`
}

// POST /api/collab/topics/:id/candidates/:candidateId/freeze
func (h *collabHandlers) freezeCandidateSnapshot(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	candidateID := strings.TrimSpace(c.Param("candidateId"))
	if candidateID == "" {
		collabError(c, http.StatusBadRequest, errors.New("candidateId is required"))
		return
	}
	var in freezeCandidateHTTPInput
	if err := c.ShouldBindJSON(&in); err != nil {
		collabError(c, http.StatusBadRequest, err)
		return
	}
	frozenCommit := strings.TrimSpace(in.FrozenCommitSHA)
	frozenTree := strings.TrimSpace(in.FrozenTreeSHA)
	if !hexSHARe.MatchString(frozenCommit) || !hexSHARe.MatchString(frozenTree) {
		collabError(c, http.StatusBadRequest, errors.New("frozenCommitSha 和 frozenTreeSha 必须为完整的 Git SHA"))
		return
	}
	// Reject handoff markdown entries inside business file digests.
	for k := range in.KeyFileDigests {
		clean := filepath.ToSlash(strings.TrimSpace(k))
		if clean == ".webuddy" || strings.HasPrefix(clean, ".webuddy/") || clean == ".webuddy-handoff.md" || clean == ".webuddy-tmh-mcp.json" {
			collabError(c, http.StatusBadRequest, fmt.Errorf("交接说明文件不能混入业务文件校验清单: %s", clean))
			return
		}
	}

	dir := filepath.Join(defaultTakeoverStore.rootDir(), safeTakeoverFilename(t.ID), safeTakeoverFilename(candidateID))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		collabError(c, http.StatusInternalServerError, err)
		return
	}

	rec := &storedTakeoverSnapshot{}
	if prev, found := defaultTakeoverStore.get(t.ID, candidateID); found {
		rec = prev
	}

	archiveSHA := strings.TrimSpace(in.SnapshotArchiveSHA256)
	snapshotURL := ""
	if strings.TrimSpace(in.SnapshotArchiveBase64) != "" {
		rawArch, err := base64.StdEncoding.DecodeString(strings.TrimSpace(in.SnapshotArchiveBase64))
		if err != nil {
			collabError(c, http.StatusBadRequest, fmt.Errorf("snapshotArchiveBase64 解码失败: %w", err))
			return
		}
		if len(rawArch) > 64<<20 {
			collabError(c, http.StatusRequestEntityTooLarge, errors.New("快照归档超过 64MB 限制"))
			return
		}
		computedSHA := takeoverSHA256Hex(rawArch)
		if archiveSHA != "" && !strings.EqualFold(archiveSHA, computedSHA) {
			collabError(c, http.StatusBadRequest, fmt.Errorf("snapshotArchiveSha256 不匹配：期望 %s，实际 %s", archiveSHA, computedSHA))
			return
		}
		if err := validateBusinessArchiveTarGz(rawArch); err != nil {
			collabError(c, http.StatusBadRequest, err)
			return
		}
		archPath := filepath.Join(dir, "snapshot.tar.gz")
		if err := os.WriteFile(archPath, rawArch, 0o600); err != nil {
			collabError(c, http.StatusInternalServerError, err)
			return
		}
		archiveSHA = computedSHA
		rec.SnapshotArchivePath = archPath
		snapshotURL = fmt.Sprintf("/api/collab/topics/%s/candidates/%s/snapshot", t.ID, candidateID)
	}

	if strings.TrimSpace(in.GitBundleBase64) != "" {
		rawBundle, err := base64.StdEncoding.DecodeString(strings.TrimSpace(in.GitBundleBase64))
		if err != nil {
			collabError(c, http.StatusBadRequest, fmt.Errorf("gitBundleBase64 解码失败: %w", err))
			return
		}
		if len(rawBundle) > 64<<20 {
			collabError(c, http.StatusRequestEntityTooLarge, errors.New("git bundle 超过 64MB 限制"))
			return
		}
		bundlePath := filepath.Join(dir, "candidate.bundle")
		if err := os.WriteFile(bundlePath, rawBundle, 0o600); err != nil {
			collabError(c, http.StatusInternalServerError, err)
			return
		}
		rec.GitBundlePath = bundlePath
	}

	if strings.TrimSpace(in.BaselinePatch) != "" {
		patchPath := filepath.Join(dir, "baseline.patch")
		if err := os.WriteFile(patchPath, []byte(in.BaselinePatch), 0o600); err != nil {
			collabError(c, http.StatusInternalServerError, err)
			return
		}
		rec.BaselinePatchPath = patchPath
	}

	now := time.Now().UTC()
	targetBranch := nonEmptyStr(strings.TrimSpace(in.TargetBranch), strings.TrimSpace(t.BaseBranch))
	transferMethod := strings.TrimSpace(in.TransferMethod)
	if transferMethod == "" {
		switch {
		case strings.TrimSpace(in.TakeoverRef) != "":
			transferMethod = "git_ref"
		case rec.SnapshotArchivePath != "":
			transferMethod = "snapshot_archive"
		case rec.BaselinePatchPath != "":
			transferMethod = "baseline_patch"
		}
	}

	rec.Manifest = domain.CandidateFreezeManifest{
		CandidateID:           candidateID,
		TopicID:               t.ID,
		VersionLabel:          nonEmptyStr(strings.TrimSpace(in.VersionLabel), "V1"),
		ProjectID:             t.ProjectID,
		RepositoryID:          nonEmptyStr(strings.TrimSpace(in.RepositoryID), t.RepositoryID),
		RepoOrigin:            strings.TrimSpace(in.RepoOrigin),
		TargetBranch:          targetBranch,
		Branch:                strings.TrimSpace(in.Branch),
		BaselineCommit:        strings.TrimSpace(in.BaselineCommit),
		FrozenCommitSHA:       frozenCommit,
		FrozenTreeSHA:         frozenTree,
		TakeoverRef:           strings.TrimSpace(in.TakeoverRef),
		TransferMethod:        transferMethod,
		ChangedFiles:          append([]string(nil), in.ChangedFiles...),
		KeyFileDigests:        in.KeyFileDigests,
		SnapshotArchiveURL:    snapshotURL,
		SnapshotArchiveSHA256: archiveSHA,
		PatchBaseCommit:       nonEmptyStr(strings.TrimSpace(in.PatchBaseCommit), strings.TrimSpace(in.BaselineCommit)),
		SourceDeviceID:        strings.TrimSpace(in.SourceDeviceID),
		SourceDeviceName:      strings.TrimSpace(in.SourceDeviceName),
		HandoffMarkdown:       strings.TrimSpace(in.HandoffMarkdown),
		OriginalPrompt:        nonEmptyStr(strings.TrimSpace(in.OriginalPrompt), strings.TrimSpace(t.DocMarkdown)),
		ReviewComments:        append([]string(nil), in.ReviewComments...),
		AppliedRules:          append([]domain.CollabRuleRef(nil), in.AppliedRules...),
		FrozenAt:              now,
	}

	if err := defaultTakeoverStore.put(rec); err != nil {
		collabError(c, http.StatusInternalServerError, err)
		return
	}

	// Stamp frozen provenance onto the matching delivery_candidate entry if present.
	_ = withCollabWrite(h.repo, t, func(tx *repo.Store, _ domain.CollabTopic) error {
		entries, err := tx.ListCollabEntries(t.ID)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if e.Kind != domain.CollabEntryKindDeliveryCandidate || e.ID != candidateID {
				continue
			}
			var cand domain.DeliveryCandidate
			if err := json.Unmarshal([]byte(e.MetaJSON), &cand); err != nil {
				return err
			}
			cand.FrozenCommitSHA = frozenCommit
			cand.FrozenTreeSHA = frozenTree
			cand.TakeoverRef = rec.Manifest.TakeoverRef
			if snapshotURL != "" {
				cand.SnapshotArchiveURL = snapshotURL
				cand.SnapshotArchiveSHA256 = archiveSHA
			}
			if len(rec.Manifest.KeyFileDigests) > 0 {
				cand.KeyFileDigests = rec.Manifest.KeyFileDigests
			}
			cand.FrozenAt = &now
			raw, err := json.Marshal(cand)
			if err != nil {
				return err
			}
			e.MetaJSON = string(raw)
			_, err = tx.UpdateCollabEntry(e)
			return err
		}
		return nil
	})

	c.JSON(http.StatusOK, gin.H{
		"ok":                 true,
		"manifest":           rec.Manifest,
		"hasSnapshotArchive": rec.SnapshotArchivePath != "",
		"hasGitBundle":       rec.GitBundlePath != "",
		"hasBaselinePatch":   rec.BaselinePatchPath != "",
	})
}

// GET /api/collab/topics/:id/candidates/:candidateId/takeover-package
func (h *collabHandlers) getCandidateTakeoverPackage(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	candidateID := strings.TrimSpace(c.Param("candidateId"))
	rec, found := defaultTakeoverStore.get(t.ID, candidateID)
	if !found {
		c.JSON(http.StatusNotFound, gin.H{
			"error":            "尚未冻结该候选版本的 V1 快照",
			"status":           domain.TakeoverStatusIncomplete,
			"displayLabel":     domain.TakeoverDisplayIncomplete,
			"canStartV2":       false,
			"refetchAvailable": true,
		})
		return
	}

	manifest := rec.Manifest
	if strings.TrimSpace(manifest.OriginalPrompt) == "" {
		manifest.OriginalPrompt = strings.TrimSpace(t.DocMarkdown)
	}
	// Enrich review comments from returned acceptance receipts if not already captured.
	if entries, err := h.repo.ListCollabEntries(t.ID); err == nil {
		seen := map[string]bool{}
		for _, cm := range manifest.ReviewComments {
			seen[strings.TrimSpace(cm)] = true
		}
		for _, e := range entries {
			if e.Kind == domain.CollabEntryKindAcceptanceReceipt {
				var r domain.AcceptanceReceipt
				if json.Unmarshal([]byte(e.MetaJSON), &r) == nil && r.Stage == domain.AcceptanceStageReturned && strings.TrimSpace(r.Note) != "" {
					note := strings.TrimSpace(r.ActorName + "：" + r.Note)
					if !seen[note] {
						seen[note] = true
						manifest.ReviewComments = append(manifest.ReviewComments, note)
					}
				}
			}
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"ok":                 true,
		"manifest":           manifest,
		"hasSnapshotArchive": rec.SnapshotArchivePath != "",
		"hasGitBundle":       rec.GitBundlePath != "",
		"hasBaselinePatch":   rec.BaselinePatchPath != "",
		"snapshotUrl":        fmt.Sprintf("/api/collab/topics/%s/candidates/%s/snapshot", t.ID, candidateID),
	})
}

// GET /api/collab/topics/:id/candidates/:candidateId/snapshot?format=archive|bundle|patch
func (h *collabHandlers) downloadCandidateSnapshot(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	candidateID := strings.TrimSpace(c.Param("candidateId"))
	rec, found := defaultTakeoverStore.get(t.ID, candidateID)
	if !found {
		collabError(c, http.StatusNotFound, errors.New("未找到该候选版本的冻结快照"))
		return
	}
	format := strings.ToLower(strings.TrimSpace(c.DefaultQuery("format", "archive")))
	var filePath, contentType string
	switch format {
	case "archive", "tar.gz", "":
		filePath = rec.SnapshotArchivePath
		contentType = "application/gzip"
	case "bundle":
		filePath = rec.GitBundlePath
		contentType = "application/octet-stream"
	case "patch":
		filePath = rec.BaselinePatchPath
		contentType = "text/plain; charset=utf-8"
	default:
		collabError(c, http.StatusBadRequest, errors.New("format must be archive, bundle, or patch"))
		return
	}
	if filePath == "" {
		collabError(c, http.StatusNotFound, fmt.Errorf("该候选版本未提供 %s 传输文件", format))
		return
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		collabError(c, http.StatusNotFound, fmt.Errorf("读取冻结快照失败: %w", err))
		return
	}
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Webuddy-Frozen-Commit", rec.Manifest.FrozenCommitSHA)
	c.Header("X-Webuddy-Frozen-Tree", rec.Manifest.FrozenTreeSHA)
	if rec.Manifest.SnapshotArchiveSHA256 != "" {
		c.Header("X-Webuddy-Archive-Sha256", rec.Manifest.SnapshotArchiveSHA256)
	}
	c.Data(http.StatusOK, contentType, raw)
}

type verifyTakeoverHTTPInput struct {
	ActualCommitSHA string            `json:"actualCommitSha"`
	ActualTreeSHA   string            `json:"actualTreeSha"`
	FileDigests     map[string]string `json:"fileDigests"`
	PresentFiles    []string          `json:"presentFiles"`
	BranchOnly      bool              `json:"branchOnly"`
	WorktreePath    string            `json:"worktreePath"`
	HandoffPath     string            `json:"handoffPath"`
}

// POST /api/collab/topics/:id/candidates/:candidateId/verify-takeover
func (h *collabHandlers) verifyCandidateTakeover(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	candidateID := strings.TrimSpace(c.Param("candidateId"))
	var in verifyTakeoverHTTPInput
	if err := c.ShouldBindJSON(&in); err != nil {
		collabError(c, http.StatusBadRequest, err)
		return
	}

	rec, found := defaultTakeoverStore.get(t.ID, candidateID)
	if !found {
		res := domain.CandidateTakeoverVerification{
			Status:           domain.TakeoverStatusIncomplete,
			DisplayLabel:     domain.TakeoverDisplayIncomplete,
			CanStartV2:       false,
			TreeMatched:      false,
			RefetchAvailable: true,
			RefetchReason:    "服务端尚未收到该候选的冻结快照与 tree SHA，无法验证 V1 已到齐",
			Message:          fmt.Sprintf("%s：服务端缺少 V1 冻结快照，请先在执行端冻结并同步 V1", domain.TakeoverDisplayIncomplete),
			ModelCallsMade:   0,
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "verification": res})
		return
	}

	m := rec.Manifest
	res := domain.CandidateTakeoverVerification{
		ExpectedCommitSHA: m.FrozenCommitSHA,
		ActualCommitSHA:   strings.TrimSpace(in.ActualCommitSHA),
		ExpectedTreeSHA:   m.FrozenTreeSHA,
		ActualTreeSHA:     strings.TrimSpace(in.ActualTreeSHA),
		WorktreePath:      strings.TrimSpace(in.WorktreePath),
		HandoffPath:       strings.TrimSpace(in.HandoffPath),
		ModelCallsMade:    0,
	}

	if in.BranchOnly || res.ActualTreeSHA == "" {
		res.Status = domain.TakeoverStatusIncomplete
		res.DisplayLabel = domain.TakeoverDisplayIncomplete
		res.CanStartV2 = false
		res.TreeMatched = false
		res.MissingFiles = append([]string(nil), m.ChangedFiles...)
		res.RefetchAvailable = true
		res.RefetchReason = "仅提供分支和交接说明，未重建并核对 V1 文件树"
		res.Message = fmt.Sprintf("%s：仅凭分支与交接说明不能启动 V2，请点击重新获取 V1 快照", domain.TakeoverDisplayIncomplete)
		c.JSON(http.StatusOK, gin.H{"ok": true, "verification": res})
		return
	}

	presentSet := map[string]bool{}
	for _, f := range in.PresentFiles {
		presentSet[filepath.ToSlash(strings.TrimSpace(f))] = true
	}
	for f := range in.FileDigests {
		presentSet[filepath.ToSlash(strings.TrimSpace(f))] = true
	}

	keys := make([]string, 0, len(m.KeyFileDigests))
	for k := range m.KeyFileDigests {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, rel := range keys {
		want := strings.TrimSpace(m.KeyFileDigests[rel])
		got, hasDigest := in.FileDigests[rel]
		if want == domain.KeyFileDeletedDigest {
			if hasDigest && got != domain.KeyFileDeletedDigest {
				res.MismatchedFiles = append(res.MismatchedFiles, rel)
			}
			continue
		}
		if !hasDigest && !presentSet[rel] {
			res.MissingFiles = append(res.MissingFiles, rel)
			continue
		}
		if hasDigest && want != "" && !strings.EqualFold(strings.TrimSpace(got), want) {
			res.MismatchedFiles = append(res.MismatchedFiles, rel)
		}
	}

	res.TreeMatched = strings.EqualFold(res.ActualTreeSHA, res.ExpectedTreeSHA)
	if res.TreeMatched && len(res.MissingFiles) == 0 && len(res.MismatchedFiles) == 0 {
		res.Status = domain.TakeoverStatusVerified
		res.DisplayLabel = domain.TakeoverDisplayVerified
		res.CanStartV2 = true
		res.RefetchAvailable = false
		res.Message = fmt.Sprintf("%s（tree %s）", domain.TakeoverDisplayVerified, res.ActualTreeSHA[:min(10, len(res.ActualTreeSHA))])
		now := time.Now().UTC()
		rec.VerifiedTakeover = true
		rec.LastVerifiedAt = &now
		_ = defaultTakeoverStore.put(rec)
		c.JSON(http.StatusOK, gin.H{"ok": true, "verification": res})
		return
	}

	res.Status = domain.TakeoverStatusIncomplete
	res.DisplayLabel = domain.TakeoverDisplayIncomplete
	res.CanStartV2 = false
	res.RefetchAvailable = true
	var reasons []string
	if !res.TreeMatched {
		reasons = append(reasons, fmt.Sprintf("tree SHA 不符（期望 %s，实际 %s）", res.ExpectedTreeSHA[:min(10, len(res.ExpectedTreeSHA))], res.ActualTreeSHA[:min(10, len(res.ActualTreeSHA))]))
	}
	if len(res.MissingFiles) > 0 {
		reasons = append(reasons, "缺少文件："+strings.Join(res.MissingFiles, "、"))
	}
	if len(res.MismatchedFiles) > 0 {
		reasons = append(reasons, "内容不一致："+strings.Join(res.MismatchedFiles, "、"))
	}
	res.RefetchReason = strings.Join(reasons, "；")
	res.Message = fmt.Sprintf("%s：%s", domain.TakeoverDisplayIncomplete, res.RefetchReason)
	c.JSON(http.StatusOK, gin.H{"ok": true, "verification": res})
}

type candidatePRVerifyHTTPInput struct {
	SourceBranch      string `json:"sourceBranch"`
	TargetBranch      string `json:"targetBranch"`
	RepoPath          string `json:"repoPath"`
	Title             string `json:"title"`
	Body              string `json:"body"`
	CreateRemotePR    bool   `json:"createRemotePr"`
	MarkMerged        bool   `json:"markMerged"`
	MarkDeployed      bool   `json:"markDeployed"`
	DeployedDetail    string `json:"deployedDetail"`
	PRURL             string `json:"prUrl"`
	PRBaseBranch      string `json:"prBaseBranch"`
	PRHeadSHA         string `json:"prHeadSha"`
	PRTreeSHA         string `json:"prTreeSha"`
	PRState           string `json:"prState"`
}

func (h *collabHandlers) resolveProjectTargetBranchAndRepo(t domain.CollabTopic) (string, *domain.Repository) {
	if h.repo != nil {
		if strings.TrimSpace(t.RepositoryID) != "" {
			if r, ok := h.repo.Repository(t.RepositoryID); ok {
				return nonEmptyStr(strings.TrimSpace(r.DefaultBranch), strings.TrimSpace(t.BaseBranch)), &r
			}
		}
		for _, r := range h.repo.Repositories() {
			if r.ProjectID == t.ProjectID {
				cp := r
				return nonEmptyStr(strings.TrimSpace(r.DefaultBranch), strings.TrimSpace(t.BaseBranch)), &cp
			}
		}
	}
	return nonEmptyStr(strings.TrimSpace(t.BaseBranch), "main"), nil
}

func (h *collabHandlers) findCandidateAndSignoff(topicID, candidateID string) (*domain.DeliveryCandidate, *domain.AcceptanceReceipt) {
	if h.repo == nil {
		return nil, nil
	}
	entries, err := h.repo.ListCollabEntries(topicID)
	if err != nil {
		return nil, nil
	}
	var cand *domain.DeliveryCandidate
	var signoff *domain.AcceptanceReceipt
	for _, e := range entries {
		switch e.Kind {
		case domain.CollabEntryKindDeliveryCandidate:
			var v domain.DeliveryCandidate
			if json.Unmarshal([]byte(e.MetaJSON), &v) == nil && (v.ID == candidateID || e.ID == candidateID) {
				cp := v
				cand = &cp
			}
		case domain.CollabEntryKindAcceptanceReceipt:
			var r domain.AcceptanceReceipt
			if json.Unmarshal([]byte(e.MetaJSON), &r) == nil && r.CandidateID == candidateID && r.Stage == domain.AcceptanceStageBusinessAccepted {
				cp := r
				signoff = &cp
			}
		}
	}
	return cand, signoff
}

// POST /api/collab/topics/:id/candidates/:candidateId/pr-verify
func (h *collabHandlers) verifyAndCreateCandidatePR(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	candidateID := strings.TrimSpace(c.Param("candidateId"))
	var in candidatePRVerifyHTTPInput
	if err := c.ShouldBindJSON(&in); err != nil {
		collabError(c, http.StatusBadRequest, err)
		return
	}

	registeredTarget, repoRec := h.resolveProjectTargetBranchAndRepo(t)
	cand, signoff := h.findCandidateAndSignoff(t.ID, candidateID)
	stored, _ := defaultTakeoverStore.get(t.ID, candidateID)

	frozenCommit := ""
	frozenTree := ""
	if stored != nil {
		frozenCommit = strings.TrimSpace(stored.Manifest.FrozenCommitSHA)
		frozenTree = strings.TrimSpace(stored.Manifest.FrozenTreeSHA)
		if registeredTarget == "" {
			registeredTarget = strings.TrimSpace(stored.Manifest.TargetBranch)
		}
	}
	if cand != nil {
		if frozenCommit == "" {
			frozenCommit = firstNonEmpty(strings.TrimSpace(cand.FrozenCommitSHA), strings.TrimSpace(cand.HeadCommit), strings.TrimSpace(cand.CommitOrRef))
		}
		if frozenTree == "" {
			frozenTree = strings.TrimSpace(cand.FrozenTreeSHA)
		}
	}
	if frozenCommit == "" {
		collabError(c, http.StatusConflict, errors.New("该候选版本缺少签收冻结 SHA (frozenCommitSHA)，无法核验 PR"))
		return
	}

	var existingStatus *domain.CandidatePRDeliveryStatus
	if stored != nil && stored.PRStatus != nil {
		cp := *stored.PRStatus
		existingStatus = &cp
	}

	signedOffAt := ""
	signedOff := signoff != nil
	if signoff != nil {
		signedOffAt = signoff.CreatedAt.UTC().Format(time.RFC3339)
	}

	repoPath := strings.TrimSpace(in.RepoPath)
	if repoPath == "" && repoRec != nil {
		repoPath = strings.TrimSpace(repoRec.LocalPath)
	}

	var forgeRepo *gitForgeRepo
	gitUser, gitToken := "", ""
	if in.CreateRemotePR && repoRec != nil {
		if fr, okFR := parseForgeRepoFromRepository(*repoRec); okFR {
			forgeRepo = &fr
			var uids []int64
			if u, uOK := h.requestUser(c.Request, true); uOK && u != nil && u.ID > 0 {
				uids = append(uids, u.ID)
			}
			gitUser, gitToken = h.deps.resolveForgeCred(c.Request.Context(), fr.Host, uids...)
		}
	}

	status, err := VerifyOrCreateFrozenPR(c.Request.Context(), FrozenPRVerifyRequest{
		CandidateID:            candidateID,
		TopicID:                t.ID,
		ProjectID:              t.ProjectID,
		RegisteredTargetBranch: registeredTarget,
		RequestedBaseBranch:    strings.TrimSpace(in.TargetBranch),
		SourceBranch:           strings.TrimSpace(in.SourceBranch),
		SignoffFrozenCommitSHA: frozenCommit,
		SignoffFrozenTreeSHA:   frozenTree,
		SignedOff:              signedOff,
		SignedOffAt:            signedOffAt,
		RepoPath:               repoPath,
		Title:                  nonEmptyStr(strings.TrimSpace(in.Title), t.Title),
		Body:                   strings.TrimSpace(in.Body),
		CreateRemotePR:         in.CreateRemotePR,
		ForgeRepo:              forgeRepo,
		GitUsername:            gitUser,
		GitToken:               gitToken,
		ExistingStatus:         existingStatus,
		ObservedPRURL:          strings.TrimSpace(in.PRURL),
		ObservedPRBaseBranch:   strings.TrimSpace(in.PRBaseBranch),
		ObservedPRHeadSHA:      strings.TrimSpace(in.PRHeadSHA),
		ObservedPRTreeSHA:      strings.TrimSpace(in.PRTreeSHA),
		ObservedPRState:        strings.TrimSpace(in.PRState),
		MarkMerged:             in.MarkMerged,
		MarkDeployed:           in.MarkDeployed,
		DeployedDetail:         strings.TrimSpace(in.DeployedDetail),
	})
	if err != nil {
		c.JSON(http.StatusConflict, gin.H{
			"ok":     false,
			"error":  err.Error(),
			"status": status,
		})
		return
	}

	// Persist updated verified PR status so duplicate submissions are prevented.
	if stored == nil {
		stored = &storedTakeoverSnapshot{
			Manifest: domain.CandidateFreezeManifest{
				CandidateID:     candidateID,
				TopicID:         t.ID,
				ProjectID:       t.ProjectID,
				TargetBranch:    registeredTarget,
				FrozenCommitSHA: frozenCommit,
				FrozenTreeSHA:   frozenTree,
			},
		}
	}
	stored.PRStatus = &status
	_ = defaultTakeoverStore.put(stored)

	c.JSON(http.StatusOK, gin.H{
		"ok":     true,
		"status": status,
	})
}

// GET /api/collab/topics/:id/candidates/:candidateId/pr-status
func (h *collabHandlers) getCandidatePRStatus(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	candidateID := strings.TrimSpace(c.Param("candidateId"))
	registeredTarget, _ := h.resolveProjectTargetBranchAndRepo(t)
	cand, signoff := h.findCandidateAndSignoff(t.ID, candidateID)
	stored, _ := defaultTakeoverStore.get(t.ID, candidateID)

	if stored != nil && stored.PRStatus != nil {
		st := *stored.PRStatus
		// Refresh signedOff state if signoff occurred after PR check.
		signedOff := signoff != nil
		signedOffAt := ""
		if signoff != nil {
			signedOffAt = signoff.CreatedAt.UTC().Format(time.RFC3339)
		}
		st = enrichCandidateDeliveryProgress(st, signedOff, signedOffAt, strings.EqualFold(st.PRState, "merged"), st.CurrentStage == domain.DeliveryProgressDeployed, "")
		c.JSON(http.StatusOK, gin.H{"ok": true, "status": st})
		return
	}

	frozenCommit := ""
	frozenTree := ""
	if stored != nil {
		frozenCommit = stored.Manifest.FrozenCommitSHA
		frozenTree = stored.Manifest.FrozenTreeSHA
	}
	if cand != nil {
		if frozenCommit == "" {
			frozenCommit = firstNonEmpty(cand.FrozenCommitSHA, cand.HeadCommit, cand.CommitOrRef)
		}
		if frozenTree == "" {
			frozenTree = cand.FrozenTreeSHA
		}
	}
	signedOff := signoff != nil
	signedOffAt := ""
	if signoff != nil {
		signedOffAt = signoff.CreatedAt.UTC().Format(time.RFC3339)
	}
	st := domain.CandidatePRDeliveryStatus{
		CandidateID:            candidateID,
		TopicID:                t.ID,
		ProjectID:              t.ProjectID,
		TargetBranch:           registeredTarget,
		SignoffFrozenCommitSHA: frozenCommit,
		SignoffFrozenTreeSHA:   frozenTree,
	}
	st = enrichCandidateDeliveryProgress(st, signedOff, signedOffAt, false, false, "")
	c.JSON(http.StatusOK, gin.H{"ok": true, "status": st})
}
