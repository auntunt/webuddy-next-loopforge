package httpapi

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"agentflow/internal/auth"
	"agentflow/internal/domain"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
)

var fullHexSHA40Or64Re = regexp.MustCompile(`^[0-9a-fA-F]{40}$|^[0-9a-fA-F]{64}$`)

func projectSnapshotStorageDir(projectID string) string {
	root := strings.TrimSpace(os.Getenv("WEBUDDY_TAKEOVER_SNAPSHOT_DIR"))
	if root == "" {
		if up := strings.TrimSpace(os.Getenv("WEBUDDY_UPLOADED_REPOS_DIR")); up != "" {
			root = filepath.Join(filepath.Dir(up), "candidate-snapshots")
		} else {
			root = filepath.Join(os.TempDir(), "webuddy-candidate-snapshots")
		}
	}
	return filepath.Join(root, "_project_baselines", safeTakeoverFilename(projectID))
}

func checkpointSnapshotStorageDir(checkpointID string) string {
	root := strings.TrimSpace(os.Getenv("WEBUDDY_TAKEOVER_SNAPSHOT_DIR"))
	if root == "" {
		if up := strings.TrimSpace(os.Getenv("WEBUDDY_UPLOADED_REPOS_DIR")); up != "" {
			root = filepath.Join(filepath.Dir(up), "candidate-snapshots")
		} else {
			root = filepath.Join(os.TempDir(), "webuddy-candidate-snapshots")
		}
	}
	return filepath.Join(root, "_checkpoints", safeTakeoverFilename(checkpointID))
}

func shortContentSHA256(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

func (h *deps) buildEffectiveKnowledgeBundle(projectID string) (domain.EffectiveKnowledgeBundle, error) {
	pid := strings.TrimSpace(projectID)
	tid := DefaultTenantID
	if pid != "" {
		tid = defaultTenantStore.projectTenant(pid)
	}
	if tid == "" {
		tid = DefaultTenantID
	}

	now := time.Now().UTC()
	items := make([]domain.EffectiveKnowledgeItem, 0)
	seenKeys := map[string]bool{}
	seenContent := map[string]bool{}
	seenSharedKBID := map[string]bool{}
	revokedSharedKBID := map[string]bool{}
	revokedTasteRelPath := map[string]bool{}

	// 0. Pre-load TasteAtoms (when DB repo is available) so taste-linked SharedKB items
	//    can never reactivate an archived/missing atom even if mutated outside the coordinator.
	var atoms []domain.TasteAtom
	atomsByID := map[string]domain.TasteAtom{}
	atomsByKBID := map[string]domain.TasteAtom{}
	if h.repo != nil {
		loadedAtoms, err := h.repo.ListTasteAtoms(repo.TasteAtomFilter{TenantID: tid, ProjectID: pid})
		if err != nil {
			return domain.EffectiveKnowledgeBundle{}, fmt.Errorf("读取项目经验规则失败: %w", err)
		}
		atoms = loadedAtoms
		for _, a := range atoms {
			atomsByID[a.ID] = a
			if strings.TrimSpace(a.SharedKBID) != "" {
				atomsByKBID[strings.TrimSpace(a.SharedKBID)] = a
			}
		}
	}

	// 1. Active (non-revoked, approved, unexpired) SharedKnowledgeItems scoped to project or org.
	kbDocs, err := defaultSharedKBStore.listWithError(tid, "", "")
	if err != nil {
		return domain.EffectiveKnowledgeBundle{}, fmt.Errorf("读取共享知识库失败: %w", err)
	}
	for _, doc := range kbDocs {
		if h.repo != nil {
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(doc.SourceRelPath)), "taste/") {
				aid := strings.TrimSpace(doc.SourceRelPath[len("taste/"):])
				if a, ok := atomsByID[aid]; !ok || a.Status != "published" {
					if doc.ID != "" {
						revokedSharedKBID[doc.ID] = true
					}
					revokedTasteRelPath[doc.SourceRelPath] = true
					continue
				}
			} else if a, linked := atomsByKBID[doc.ID]; linked && a.Status != "published" {
				if doc.ID != "" {
					revokedSharedKBID[doc.ID] = true
				}
				revokedTasteRelPath["taste/"+a.ID] = true
				continue
			}
		}
		if doc.Revoked || strings.EqualFold(doc.ApprovalStatus, "revoked") {
			if doc.ID != "" {
				revokedSharedKBID[doc.ID] = true
			}
			if strings.HasPrefix(doc.SourceRelPath, "taste/") {
				revokedTasteRelPath[doc.SourceRelPath] = true
			}
			continue
		}
		switch strings.ToLower(strings.TrimSpace(doc.ApprovalStatus)) {
		case "draft", "pending", "rejected":
			if doc.ID != "" {
				revokedSharedKBID[doc.ID] = true
			}
			if strings.HasPrefix(doc.SourceRelPath, "taste/") {
				revokedTasteRelPath[doc.SourceRelPath] = true
			}
			continue
		}
		if exp := strings.TrimSpace(doc.ExpiresAt); exp != "" {
			if expTime, perr := time.Parse(time.RFC3339, exp); perr == nil && now.After(expTime) {
				if doc.ID != "" {
					revokedSharedKBID[doc.ID] = true
				}
				if strings.HasPrefix(doc.SourceRelPath, "taste/") {
					revokedTasteRelPath[doc.SourceRelPath] = true
				}
				continue
			}
		}
		scope := effectiveSharedKBScope(doc)
		if scope == "project" && pid != "" && strings.TrimSpace(doc.SourceProjectID) != "" && strings.TrimSpace(doc.SourceProjectID) != pid {
			continue
		}
		if scope == "project" && pid == "" && strings.TrimSpace(doc.SourceProjectID) != "" {
			continue
		}
		content := strings.TrimSpace(doc.Content)
		if content == "" {
			content = strings.TrimSpace(doc.Summary)
		}
		if content == "" {
			continue
		}
		key := "shared_kb:" + doc.ID
		seenKeys[key] = true
		seenSharedKBID[doc.ID] = true
		cHash := shortContentSHA256(strings.ToLower(strings.TrimSpace(doc.Title)) + "\n" + content)
		seenContent[cHash] = true
		kind := "reference"
		if doc.Mandatory {
			kind = "rule"
		}
		items = append(items, domain.EffectiveKnowledgeItem{
			ID:         doc.ID,
			Key:        key,
			SourceType: "shared_kb",
			Kind:       kind,
			Title:      doc.Title,
			Summary:    doc.Summary,
			Content:    content,
			Scope:      scope,
			Mandatory:  doc.Mandatory,
			Tags:       append([]string(nil), doc.Tags...),
			UpdatedAt:  doc.UpdatedAt,
			ContentSHA: cHash,
		})
	}

	// 2. Published TasteAtoms (skip any whose linked SharedKB item was revoked).
	if h.repo != nil {
		for _, a := range atoms {
			if a.Status != "published" {
				continue
			}
			if a.SharedKBID != "" && (seenSharedKBID[a.SharedKBID] || revokedSharedKBID[a.SharedKBID]) {
				continue
			}
			if revokedTasteRelPath["taste/"+a.ID] {
				continue
			}
			content := strings.TrimSpace(a.Rule)
			if content == "" {
				continue
			}
			cHash := shortContentSHA256(strings.ToLower(strings.TrimSpace(a.Title)) + "\n" + content)
			if seenContent[cHash] {
				continue
			}
			key := "taste:" + a.ID
			if seenKeys[key] {
				continue
			}
			seenKeys[key] = true
			seenContent[cHash] = true
			scope := "project"
			if a.ProjectID == "" {
				scope = "org"
			}
			items = append(items, domain.EffectiveKnowledgeItem{
				ID:         a.ID,
				Key:        key,
				SourceType: "taste",
				Kind:       "rule",
				Title:      a.Title,
				Summary:    a.Rule,
				Content:    content,
				Scope:      scope,
				Mandatory:  true,
				Tags:       []string{a.Dimension},
				UpdatedAt:  a.UpdatedAt.UTC().Format(time.RFC3339),
				ContentSHA: cHash,
			})
		}

		// 3. Repository/project RuleDefinitions (skip exact TasteRuleIDs whose atom/KB is non-published).
		revokedRuleIDs := map[string]bool{}
		for rel := range revokedTasteRelPath {
			aid := strings.TrimSpace(strings.TrimPrefix(rel, "taste/"))
			if aid != "" {
				revokedRuleIDs[repo.TasteRuleID(aid)] = true
			}
		}
		for _, a := range atoms {
			if a.Status != "published" || (a.SharedKBID != "" && revokedSharedKBID[a.SharedKBID]) {
				if strings.TrimSpace(a.RuleID) != "" {
					revokedRuleIDs[strings.TrimSpace(a.RuleID)] = true
				}
				if rid := repo.TasteRuleID(a.ID); rid != "" {
					revokedRuleIDs[rid] = true
				}
			}
		}
		rules, err := h.repo.RulesWithError()
		if err != nil {
			return domain.EffectiveKnowledgeBundle{}, fmt.Errorf("读取项目执行规范失败: %w", err)
		}
		for _, rule := range rules {
			if revokedRuleIDs[rule.ID] {
				continue
			}
			rpid := strings.TrimSpace(rule.ProjectID)
			if rpid != "" && rpid != pid {
				continue
			}
			if rpid == "" && !rule.Shared {
				continue
			}
			content := strings.TrimSpace(rule.Content)
			if content == "" {
				continue
			}
			cHash := shortContentSHA256(strings.ToLower(strings.TrimSpace(rule.Name)) + "\n" + content)
			if seenContent[cHash] {
				continue
			}
			key := "rule:" + rule.ID
			if seenKeys[key] {
				continue
			}
			seenKeys[key] = true
			seenContent[cHash] = true
			scope := "project"
			if rule.Shared && rpid == "" {
				scope = "org"
			}
			items = append(items, domain.EffectiveKnowledgeItem{
				ID:         rule.ID,
				Key:        key,
				SourceType: "rule",
				Kind:       "rule",
				Title:      rule.Name,
				Summary:    rule.Description,
				Content:    content,
				Scope:      scope,
				Mandatory:  true,
				UpdatedAt:  rule.UpdatedAt.UTC().Format(time.RFC3339),
				ContentSHA: cHash,
			})
		}
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].Mandatory != items[j].Mandatory {
			return items[i].Mandatory
		}
		if items[i].Key != items[j].Key {
			return items[i].Key < items[j].Key
		}
		return items[i].ID < items[j].ID
	})

	var revBuilder strings.Builder
	mandatoryCount, referenceCount := 0, 0
	for _, it := range items {
		if it.Mandatory {
			mandatoryCount++
		} else {
			referenceCount++
		}
		revBuilder.WriteString(it.Key)
		revBuilder.WriteByte(':')
		revBuilder.WriteString(it.ContentSHA)
		revBuilder.WriteByte(':')
		if it.Mandatory {
			revBuilder.WriteByte('1')
		} else {
			revBuilder.WriteByte('0')
		}
		revBuilder.WriteByte('\n')
	}
	revSum := sha256.Sum256([]byte(revBuilder.String()))
	rev := "kbrev_" + hex.EncodeToString(revSum[:6])
	if len(items) == 0 {
		rev = "kbrev_empty"
	}

	return domain.EffectiveKnowledgeBundle{
		ProjectID:      pid,
		Revision:       rev,
		MandatoryCount: mandatoryCount,
		ReferenceCount: referenceCount,
		Items:          items,
	}, nil
}

func (h *deps) resolveProjectWorkspaceSpec(projectID string) domain.ProjectWorkspaceSpec {
	pid := strings.TrimSpace(projectID)
	tid := defaultTenantStore.projectTenant(pid)
	var spec domain.ProjectWorkspaceSpec
	found := false
	if h.repo != nil {
		if s, ok, err := h.repo.GetProjectWorkspaceSpec(pid); err == nil && ok {
			spec = s
			found = true
		}
	}
	if !found {
		spec = domain.ProjectWorkspaceSpec{
			ProjectID:       pid,
			TenantID:        tid,
			BaseBranch:      "",
			KnowledgePolicy: "auto",
		}
	}
	if h.repo != nil {
		var matchedRepo *domain.Repository
		if p, pok := h.repo.Project(pid); pok {
			if defID := strings.TrimSpace(p.DefaultRepositoryID); defID != "" {
				if rp, rok := h.repo.Repository(defID); rok {
					cp := rp
					matchedRepo = &cp
				}
			}
		}
		if matchedRepo == nil && strings.TrimSpace(spec.RepositoryID) != "" {
			if rp, rok := h.repo.Repository(strings.TrimSpace(spec.RepositoryID)); rok {
				cp := rp
				matchedRepo = &cp
			}
		}
		if matchedRepo == nil {
			for _, rp := range h.repo.Repositories() {
				if strings.TrimSpace(rp.ProjectID) == pid {
					cp := rp
					matchedRepo = &cp
					break
				}
			}
		}
		if matchedRepo != nil {
			if spec.RepositoryID == "" {
				spec.RepositoryID = matchedRepo.ID
			}
			if spec.RepoName == "" {
				spec.RepoName = matchedRepo.Name
			}
			// Do NOT overwrite an explicit no-remote baseline snapshot binding with a stale repo CloneURL.
			hasExplicitSnapshotOnly := found && spec.BaselineSnapshotSHA256 != "" && strings.TrimSpace(spec.RepoCloneURL) == ""
			if spec.RepoCloneURL == "" && !hasExplicitSnapshotOnly && strings.TrimSpace(matchedRepo.CloneURL) != "" {
				spec.RepoCloneURL = strings.TrimSpace(matchedRepo.CloneURL)
			}
			if spec.BaseBranch == "" && strings.TrimSpace(matchedRepo.DefaultBranch) != "" {
				spec.BaseBranch = strings.TrimSpace(matchedRepo.DefaultBranch)
			}
		}
	}
	if spec.BaseBranch == "" {
		spec.BaseBranch = "main"
	}
	if spec.KnowledgePolicy == "" {
		spec.KnowledgePolicy = "auto"
	}
	spec.HasBaselineSnapshot = strings.TrimSpace(spec.BaselineSnapshotSHA256) != "" && strings.TrimSpace(spec.BaselineSnapshotPath) != ""
	if spec.HasBaselineSnapshot {
		if _, err := os.Stat(spec.BaselineSnapshotPath); err != nil {
			spec.HasBaselineSnapshot = false
		}
	}
	spec.CodeSourceReady = strings.TrimSpace(spec.RepoCloneURL) != "" || spec.HasBaselineSnapshot
	if bundle, err := h.buildEffectiveKnowledgeBundle(pid); err == nil {
		spec.KnowledgeRevision = bundle.Revision
	}
	return spec
}

// GET /api/v1/projects/:id/effective-knowledge
func (h *workItemsHandlers) getEffectiveKnowledge(c *gin.Context) {
	pid := strings.TrimSpace(c.Param("id"))
	if pid == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "projectId is required"})
		return
	}
	if !h.canReadProject(c, pid) {
		c.JSON(http.StatusForbidden, gin.H{"error": "无权访问该项目的知识规范"})
		return
	}
	bundle, err := h.buildEffectiveKnowledgeBundle(pid)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, bundle)
}

// GET /api/v1/projects/:id/workspace-spec
func (h *workItemsHandlers) getProjectWorkspaceSpec(c *gin.Context) {
	pid := strings.TrimSpace(c.Param("id"))
	if pid == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "projectId is required"})
		return
	}
	if !h.canReadProject(c, pid) {
		c.JSON(http.StatusForbidden, gin.H{"error": "无权访问该项目配置"})
		return
	}
	spec := h.resolveProjectWorkspaceSpec(pid)
	c.JSON(http.StatusOK, gin.H{"ok": true, "spec": spec})
}

// PUT /api/v1/projects/:id/workspace-spec
func (h *workItemsHandlers) upsertProjectWorkspaceSpec(c *gin.Context) {
	pid := strings.TrimSpace(c.Param("id"))
	if pid == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "projectId is required"})
		return
	}
	if !h.requireProjectWriter(c, pid) {
		return
	}
	var in struct {
		RepositoryID           string `json:"repositoryId"`
		RepoCloneURL           string `json:"repoCloneUrl"`
		ClearRepoCloneURL      bool   `json:"clearRepoCloneUrl"`
		BaseBranch             string `json:"baseBranch"`
		EnvironmentID          string `json:"environmentId"`
		KnowledgePolicy        string `json:"knowledgePolicy"`
		BaselineCommitSHA      string `json:"baselineCommitSha"`
		BaselineTreeSHA        string `json:"baselineTreeSha"`
		BaselineSnapshotSHA256 string `json:"baselineSnapshotSha256"`
		BaselineSnapshotBase64 string `json:"baselineSnapshotBase64"`
	}
	if !decodeLimit(c, &in, 66<<20) {
		return
	}
	_, uid, uname := h.actorUser(c)
	var newSnapshotPath, newSnapshotSHA string
	if rawB64 := strings.TrimSpace(in.BaselineSnapshotBase64); rawB64 != "" {
		if !fullHexSHA40Or64Re.MatchString(strings.TrimSpace(in.BaselineTreeSHA)) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "上传基线快照必须提供完整的 baselineTreeSha (40/64 位十六进制)", "code": "invalid_tree_sha"})
			return
		}
		rawArch, err := base64.StdEncoding.DecodeString(rawB64)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("基线快照解码失败: %v", err)})
			return
		}
		if len(rawArch) > 48<<20 {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "基线快照超过 48MB 上限"})
			return
		}
		newSnapshotSHA = computeSHA256Hex(rawArch)
		if want := strings.TrimSpace(in.BaselineSnapshotSHA256); want != "" && !strings.EqualFold(want, newSnapshotSHA) {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("基线快照校验和不匹配: expected %s, got %s", want, newSnapshotSHA)})
			return
		}
		if err := validateBusinessArchiveTarGz(rawArch); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		dir := projectSnapshotStorageDir(pid)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		archName := fmt.Sprintf("baseline-%s-%d.tar.gz", newSnapshotSHA[:12], time.Now().UnixNano())
		newSnapshotPath = filepath.Join(dir, archName)
		tmpPath := newSnapshotPath + ".tmp"
		if err := os.WriteFile(tmpPath, rawArch, 0o600); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		if err := os.Rename(tmpPath, newSnapshotPath); err != nil {
			_ = os.Remove(tmpPath)
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
	}

	// Pre-resolve default repository metadata BEFORE opening DB transaction (SQLite test pool has 1 connection).
	var defRepo *domain.Repository
	if h.repo != nil {
		if p, ok := h.repo.Project(pid); ok && strings.TrimSpace(p.DefaultRepositoryID) != "" {
			if rp, rok := h.repo.Repository(p.DefaultRepositoryID); rok {
				cp := rp
				defRepo = &cp
			}
		}
	}
	specTenantID := defaultTenantStore.projectTenant(pid)
	if isUnavailableTenantID(specTenantID) {
		if newSnapshotPath != "" {
			_ = os.Remove(newSnapshotPath)
		}
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "租户状态暂不可用"})
		return
	}

	// Atomically read-modify-write inside a locked DB transaction so concurrent updates never revert BaselineSnapshotPath.
	saved, prevSnapshotPath, err := h.repo.UpdateProjectWorkspaceSpecTx(pid, func(spec *domain.ProjectWorkspaceSpec, found bool) error {
		spec.TenantID = specTenantID
		if !found && defRepo != nil {
			spec.RepositoryID = defRepo.ID
			if spec.BaseBranch == "" && defRepo.DefaultBranch != "" {
				spec.BaseBranch = defRepo.DefaultBranch
			}
			if newSnapshotPath == "" && !in.ClearRepoCloneURL && defRepo.CloneURL != "" {
				spec.RepoCloneURL = defRepo.CloneURL
			}
		}
		if v := strings.TrimSpace(in.RepositoryID); v != "" {
			spec.RepositoryID = v
		}
		if in.ClearRepoCloneURL || (newSnapshotPath != "" && strings.TrimSpace(in.RepoCloneURL) == "") {
			spec.RepoCloneURL = ""
		} else if v := strings.TrimSpace(in.RepoCloneURL); v != "" {
			spec.RepoCloneURL = v
		}
		if v := strings.TrimSpace(in.BaseBranch); v != "" {
			spec.BaseBranch = v
		}
		if v := strings.TrimSpace(in.EnvironmentID); v != "" {
			spec.EnvironmentID = v
		}
		if v := strings.ToLower(strings.TrimSpace(in.KnowledgePolicy)); v == "auto" || v == "manual" {
			spec.KnowledgePolicy = v
		}
		if v := strings.TrimSpace(in.BaselineCommitSHA); v != "" {
			spec.BaselineCommitSHA = v
		}
		if v := strings.TrimSpace(in.BaselineTreeSHA); v != "" {
			spec.BaselineTreeSHA = v
		}
		if newSnapshotPath != "" {
			spec.BaselineSnapshotPath = newSnapshotPath
			spec.BaselineSnapshotSHA256 = newSnapshotSHA
			spec.HasBaselineSnapshot = true
		}
		spec.UpdatedByUserID = uid
		spec.UpdatedByName = uname
		spec.UpdatedAt = time.Now().UTC()
		return nil
	})
	if err != nil {
		if newSnapshotPath != "" {
			_ = os.Remove(newSnapshotPath)
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if newSnapshotPath != "" && prevSnapshotPath != "" && prevSnapshotPath != newSnapshotPath {
		// Retain prior file briefly? Only safe to remove after committed tx replaced pointer under row lock.
		_ = os.Remove(prevSnapshotPath)
	}
	if bundle, berr := h.buildEffectiveKnowledgeBundle(pid); berr == nil {
		saved.KnowledgeRevision = bundle.Revision
	}
	defaultEventHub.publish("project_spec_changed", pid, pid)
	c.JSON(http.StatusOK, gin.H{"ok": true, "spec": saved})
}

// GET /api/v1/projects/:id/workspace-spec/snapshot
func (h *workItemsHandlers) downloadProjectBaselineSnapshot(c *gin.Context) {
	pid := strings.TrimSpace(c.Param("id"))
	if pid == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "projectId is required"})
		return
	}
	if !h.canReadProject(c, pid) {
		c.JSON(http.StatusForbidden, gin.H{"error": "无权下载该项目代码基线"})
		return
	}
	spec, found, err := h.repo.GetProjectWorkspaceSpec(pid)
	if err != nil || !found || strings.TrimSpace(spec.BaselineSnapshotPath) == "" {
		c.JSON(http.StatusNotFound, gin.H{"error": "项目尚未上传基线代码快照", "code": "baseline_snapshot_missing"})
		return
	}
	raw, err := os.ReadFile(spec.BaselineSnapshotPath)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "基线代码快照文件不可用", "code": "baseline_snapshot_missing"})
		return
	}
	c.Header("Cache-Control", "private, no-store")
	if spec.BaselineSnapshotSHA256 != "" {
		c.Header("X-Snapshot-Sha256", spec.BaselineSnapshotSHA256)
	}
	if spec.BaselineTreeSHA != "" {
		c.Header("X-Tree-Sha", spec.BaselineTreeSHA)
	}
	if spec.BaselineCommitSHA != "" {
		c.Header("X-Commit-Sha", spec.BaselineCommitSHA)
	}
	c.Data(http.StatusOK, "application/gzip", raw)
}

func (h *deps) enrichCheckpointView(cp domain.WorkCheckpoint) domain.WorkCheckpoint {
	if h.repo != nil && cp.ProjectID != "" {
		if p, ok := h.repo.Project(cp.ProjectID); ok && p.Name != "" {
			cp.ProjectName = p.Name
		}
	}
	if h.repo != nil && cp.WorkItemID != "" {
		if wi, ok, _ := h.repo.GetWorkItem(cp.WorkItemID); ok && wi.Key != "" {
			cp.WorkItemKey = wi.Key
		}
	}
	if cp.DeepLink == "" {
		cp.DeepLink = "webuddy://continue?checkpointId=" + cp.ID
	}
	return cp
}

// POST /api/v1/checkpoints
func (h *workItemsHandlers) createCheckpoint(c *gin.Context) {
	u, uid, uname := h.actorUser(c)
	if authRequired() && (u == nil || u.IsGuest || uid <= 0) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return
	}
	var in struct {
		ProjectID             string                        `json:"projectId"`
		WorkItemID            string                        `json:"workItemId"`
		ParentCheckpointID    string                        `json:"parentCheckpointId"`
		CandidateID           string                        `json:"candidateId"`
		SessionSyncID         string                        `json:"sessionSyncId"`
		TargetUserID          int64                         `json:"targetUserId"`
		TargetUserName        string                        `json:"targetUserName"`
		CollabMode            string                        `json:"collabMode"` // watch | co_work | handoff
		RepositoryID          string                        `json:"repositoryId"`
		RepoCloneURL          string                        `json:"repoCloneUrl"`
		BaseBranch            string                        `json:"baseBranch"`
		Branch                string                        `json:"branch"`
		BaseCommitSHA         string                        `json:"baseCommitSha"`
		CommitSHA             string                        `json:"commitSha"`
		TreeSHA               string                        `json:"treeSha"`
		SnapshotArchiveSHA256 string                        `json:"snapshotArchiveSha256"`
		SnapshotArchiveBase64 string                        `json:"snapshotArchiveBase64"`
		Goal                  string                        `json:"goal"`
		Completed             []string                      `json:"completed"`
		Decisions             []string                      `json:"decisions"`
		Remaining             []string                      `json:"remaining"`
		ChangedFiles          []string                      `json:"changedFiles"`
		KnowledgeRevision     string                        `json:"knowledgeRevision"`
		AppliedRules          []domain.CollabRuleRef        `json:"appliedRules"`
		SourceToolID          string                        `json:"sourceToolId"`
		ExternalSessionID     string                        `json:"externalSessionId"`
		ConversationTurns     []domain.WorkspaceSessionTurn `json:"conversationTurns"`
		Visibility            string                        `json:"visibility"` // private | project
	}
	if !decodeLimit(c, &in, 66<<20) {
		return
	}
	pid := strings.TrimSpace(in.ProjectID)
	wiID := strings.TrimSpace(in.WorkItemID)
	var linkedWI *domain.WorkItem
	if wiID != "" {
		if h.repo == nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "work item repository unavailable"})
			return
		}
		wi, ok, err := h.repo.GetWorkItem(wiID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		if !ok {
			c.JSON(http.StatusNotFound, gin.H{"error": "关联的工作项不存在", "code": "work_item_not_found"})
			return
		}
		if pid == "" {
			pid = strings.TrimSpace(wi.ProjectID)
		}
		if strings.TrimSpace(wi.ProjectID) != pid {
			c.JSON(http.StatusBadRequest, gin.H{"error": "关联的工作项不属于目标项目", "code": "work_item_project_mismatch"})
			return
		}
		cp := wi
		linkedWI = &cp
	}
	if pid == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "projectId is required"})
		return
	}
	if !h.canReadProject(c, pid) {
		c.JSON(http.StatusForbidden, gin.H{"error": "无权在该项目创建交接检查点"})
		return
	}
	if authRequired() && !h.isPlatformAdmin(c.Request) && !h.projectMemberWrites(pid, uid) {
		c.JSON(http.StatusForbidden, gin.H{"error": "仅项目协作者可创建交接检查点"})
		return
	}

	vis := strings.ToLower(strings.TrimSpace(in.Visibility))
	if vis != "private" {
		vis = "project"
	}
	mode := strings.ToLower(strings.TrimSpace(in.CollabMode))
	switch mode {
	case "watch", "co_work", "handoff":
	default:
		mode = "handoff"
	}

	rawB64 := strings.TrimSpace(in.SnapshotArchiveBase64)
	hasCodeSnap := rawB64 != ""
	if (hasCodeSnap || strings.TrimSpace(in.CommitSHA) != "") &&
		!fullHexSHA40Or64Re.MatchString(strings.TrimSpace(in.TreeSHA)) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "包含代码快照或提交时必须提供完整的 treeSha (40/64 位十六进制)", "code": "invalid_tree_sha"})
		return
	}
	if (mode == "handoff" || mode == "co_work") && !hasCodeSnap && strings.TrimSpace(in.CommitSHA) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "交给同事或一起做必须包含代码快照或提交；若仅共享讨论请选择 watch（一起看）", "code": "checkpoint_code_required"})
		return
	}

	// Validate snapshot bytes strictly IN MEMORY before writing anything to disk.
	var rawArch []byte
	var archSHA string
	if hasCodeSnap {
		decoded, err := base64.StdEncoding.DecodeString(rawB64)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("代码快照解码失败: %v", err)})
			return
		}
		if len(decoded) > 48<<20 {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "代码快照超过 48MB 上限"})
			return
		}
		computedSHA := computeSHA256Hex(decoded)
		if want := strings.TrimSpace(in.SnapshotArchiveSHA256); want != "" && !strings.EqualFold(want, computedSHA) {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("代码快照校验和不匹配: expected %s, got %s", want, computedSHA)})
			return
		}
		if err := validateBusinessArchiveTarGz(decoded); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		rawArch = decoded
		archSHA = computedSHA
	}

	goal := strings.TrimSpace(in.Goal)
	if goal == "" && linkedWI != nil {
		goal = linkedWI.Title
	}
	if goal == "" {
		goal = "工作现场交接"
	}

	targetName := strings.TrimSpace(in.TargetUserName)
	if in.TargetUserID <= 0 && targetName != "" {
		var matched []domain.User
		seenUID := map[int64]bool{}
		addCandidate := func(uid int64) {
			if uid <= 0 || seenUID[uid] {
				return
			}
			u, ok := h.repo.User(uid)
			if !ok {
				return
			}
			seenUID[uid] = true
			if strings.EqualFold(strings.TrimSpace(u.ChineseName), targetName) ||
				strings.EqualFold(strings.TrimSpace(u.LoginName), targetName) {
				matched = append(matched, u)
			}
		}
		if proj, ok := h.repo.Project(pid); ok {
			addCandidate(proj.OwnerID)
			for _, m := range proj.Members {
				addCandidate(m.UserID)
			}
		}
		if len(matched) != 1 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "未在当前项目中找到唯一匹配的同事，请从项目成员列表中选择", "code": "invalid_target_user"})
			return
		}
		in.TargetUserID = matched[0].ID
		targetName = nonEmptyStr(matched[0].ChineseName, matched[0].LoginName)
	}
	if in.TargetUserID > 0 {
		tu, ok := h.repo.User(in.TargetUserID)
		if !ok {
			c.JSON(http.StatusBadRequest, gin.H{"error": "指定的同事账号不存在", "code": "invalid_target_user"})
			return
		}
		targetIsAdmin := h.isPlatformAdminLogin(tu.LoginName)
		if !targetIsAdmin {
			if rec, ok := defaultGovStore.getUserRecord(tu.ID); ok && rec.Role == "admin" && !rec.Disabled {
				targetIsAdmin = true
			}
		}
		if authRequired() && !targetIsAdmin && !h.projectMemberReads(pid, tu.ID) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "指定的同事无权访问当前项目", "code": "target_user_not_member"})
			return
		}
		if targetName == "" {
			targetName = nonEmptyStr(tu.ChineseName, tu.LoginName)
		}
	}

	cpID := newADEID("cp_")
	var archPath string
	committed := false
	if hasCodeSnap {
		dir := checkpointSnapshotStorageDir(cpID)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		defer func() {
			if !committed {
				_ = os.RemoveAll(dir)
			}
		}()
		archPath = filepath.Join(dir, "snapshot.tar.gz")
		if err := os.WriteFile(archPath, rawArch, 0o600); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
	}

	redactedTurns := make([]domain.WorkspaceSessionTurn, 0, min(len(in.ConversationTurns), 20))
	for _, t := range in.ConversationTurns {
		txt := strings.TrimSpace(redactWorkspaceSyncText(t.Text))
		if txt == "" {
			continue
		}
		role := strings.ToLower(strings.TrimSpace(t.Role))
		if role != "user" && role != "assistant" && role != "system" {
			role = "user"
		}
		redactedTurns = append(redactedTurns, domain.WorkspaceSessionTurn{
			Role:      role,
			Text:      txt,
			Timestamp: t.Timestamp,
		})
	}

	var handoffWIID string
	var handoffEntry *domain.WorkItemEntry
	if mode == "handoff" && linkedWI != nil && in.TargetUserID > 0 {
		handoffWIID = linkedWI.ID
		note := fmt.Sprintf("已将当前工作现场交给 %s（检查点 `%s`）。", nonEmptyStr(targetName, fmt.Sprintf("成员#%d", in.TargetUserID)), cpID)
		if len(in.Remaining) > 0 {
			note += "\n下一步：" + strings.Join(in.Remaining, "；")
		}
		handoffEntry = &domain.WorkItemEntry{
			ID:           newADEID("ent_"),
			WorkItemID:   linkedWI.ID,
			AuthorUserID: uid,
			AuthorName:   uname,
			Kind:         domain.WorkItemEntryKindHandoff,
			BodyMarkdown: note,
		}
	}

	kRev := strings.TrimSpace(in.KnowledgeRevision)
	if kRev == "" {
		if b, berr := h.buildEffectiveKnowledgeBundle(pid); berr == nil {
			kRev = b.Revision
		}
	}
	spec := h.resolveProjectWorkspaceSpec(pid)
	repoID := nonEmptyStr(in.RepositoryID, spec.RepositoryID)
	cloneURL := nonEmptyStr(in.RepoCloneURL, spec.RepoCloneURL)
	baseBranch := nonEmptyStr(in.BaseBranch, spec.BaseBranch)

	cpTenantID := defaultTenantStore.projectTenant(pid)
	if isUnavailableTenantID(cpTenantID) {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "租户状态暂不可用"})
		return
	}

	cp, err := h.repo.CreateWorkCheckpointWithHandoffTx(domain.WorkCheckpoint{
		ID:                    cpID,
		TenantID:              cpTenantID,
		ProjectID:             pid,
		WorkItemID:            wiID,
		ParentCheckpointID:    strings.TrimSpace(in.ParentCheckpointID),
		CandidateID:           strings.TrimSpace(in.CandidateID),
		SessionSyncID:         strings.TrimSpace(in.SessionSyncID),
		CreatedByUserID:       uid,
		CreatedByName:         uname,
		TargetUserID:          in.TargetUserID,
		TargetUserName:        targetName,
		CollabMode:            mode,
		RepositoryID:          repoID,
		RepoCloneURL:          cloneURL,
		BaseBranch:            baseBranch,
		Branch:                strings.TrimSpace(in.Branch),
		BaseCommitSHA:         strings.TrimSpace(in.BaseCommitSHA),
		CommitSHA:             strings.TrimSpace(in.CommitSHA),
		TreeSHA:               strings.TrimSpace(in.TreeSHA),
		SnapshotArchiveSHA256: archSHA,
		SnapshotArchivePath:   archPath,
		HasCodeSnapshot:       hasCodeSnap,
		Goal:                  redactWorkspaceSyncText(goal),
		Completed:             in.Completed,
		Decisions:             in.Decisions,
		Remaining:             in.Remaining,
		ChangedFiles:          in.ChangedFiles,
		KnowledgeRevision:     kRev,
		AppliedRules:          in.AppliedRules,
		SourceToolID:          strings.TrimSpace(in.SourceToolID),
		ExternalSessionID:     strings.TrimSpace(in.ExternalSessionID),
		ConversationTurns:     redactedTurns,
		Visibility:            vis,
		Status:                "ready",
	}, handoffWIID, in.TargetUserID, targetName, handoffEntry)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	committed = true

	cp = h.enrichCheckpointView(cp)
	defaultEventHub.publish("checkpoint_created", pid, cp.ID)
	c.JSON(http.StatusCreated, gin.H{
		"ok":         true,
		"checkpoint": cp,
		"deepLink":   cp.DeepLink,
	})
}

// GET /api/v1/checkpoints?scope=assigned_to_me|project|mine&projectId=...&workItemId=...
func (h *workItemsHandlers) listCheckpoints(c *gin.Context) {
	u, uid, _ := h.actorUser(c)
	if authRequired() && (u == nil || u.IsGuest || uid <= 0) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return
	}
	scope := strings.ToLower(strings.TrimSpace(c.DefaultQuery("scope", "project")))
	projectID := strings.TrimSpace(c.Query("projectId"))
	wiID := strings.TrimSpace(c.Query("workItemId"))

	if projectID != "" && !h.canReadProject(c, projectID) {
		c.JSON(http.StatusForbidden, gin.H{"error": "无权查看该项目检查点"})
		return
	}

	statusFilter := strings.TrimSpace(c.Query("status"))
	f := repo.WorkCheckpointFilter{
		ProjectID:    projectID,
		WorkItemID:   wiID,
		ViewerUserID: uid,
		Status:       statusFilter,
		Limit:        60,
	}
	switch scope {
	case "assigned_to_me":
		f.TargetUserID = uid
		if f.Status == "" {
			f.Status = "ready"
		}
		if projectID == "" {
			f.ProjectIDs = h.accessibleProjectIDs(c)
		}
	case "mine":
		f.CreatedByUserID = uid
		f.IncludePrivate = true
	default:
		if projectID == "" {
			accessible := h.accessibleProjectIDs(c)
			if len(accessible) == 0 && authRequired() {
				c.JSON(http.StatusOK, gin.H{"items": []domain.WorkCheckpoint{}})
				return
			}
			f.ProjectIDs = accessible
		}
	}
	items, err := h.repo.ListWorkCheckpoints(f)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	for i := range items {
		items[i] = h.enrichCheckpointView(items[i])
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

// GET /api/v1/checkpoints/:id
func (h *workItemsHandlers) getCheckpoint(c *gin.Context) {
	u, uid, _ := h.actorUser(c)
	if authRequired() && (u == nil || u.IsGuest || uid <= 0) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return
	}
	cp, found, err := h.repo.GetWorkCheckpoint(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "工作检查点不存在"})
		return
	}
	if cp.Visibility == "private" && cp.CreatedByUserID != uid && !h.isPlatformAdmin(c.Request) {
		c.JSON(http.StatusForbidden, gin.H{"error": "无权查看该私人检查点"})
		return
	}
	if !h.canReadProject(c, cp.ProjectID) {
		c.JSON(http.StatusForbidden, gin.H{"error": "无权查看该项目检查点"})
		return
	}
	cp = h.enrichCheckpointView(cp)
	eff, effErr := h.buildEffectiveKnowledgeBundle(cp.ProjectID)
	if effErr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": effErr.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":                         true,
		"checkpoint":                 cp,
		"effectiveKnowledgeRevision": eff.Revision,
		"effectiveKnowledgeCount":    len(eff.Items),
	})
}

// GET /api/v1/checkpoints/:id/snapshot
func (h *workItemsHandlers) downloadCheckpointSnapshot(c *gin.Context) {
	u, uid, _ := h.actorUser(c)
	if authRequired() && (u == nil || u.IsGuest || uid <= 0) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return
	}
	cp, found, err := h.repo.GetWorkCheckpoint(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "工作检查点不存在"})
		return
	}
	if cp.Visibility == "private" && cp.CreatedByUserID != uid && !h.isPlatformAdmin(c.Request) {
		c.JSON(http.StatusForbidden, gin.H{"error": "无权下载该私人检查点代码快照"})
		return
	}
	if !h.canReadProject(c, cp.ProjectID) {
		c.JSON(http.StatusForbidden, gin.H{"error": "无权下载该项目检查点代码快照"})
		return
	}
	if !cp.HasCodeSnapshot || strings.TrimSpace(cp.SnapshotArchivePath) == "" {
		c.JSON(http.StatusNotFound, gin.H{"error": "该检查点未包含代码快照", "code": "checkpoint_snapshot_missing"})
		return
	}
	raw, err := os.ReadFile(cp.SnapshotArchivePath)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "代码快照文件不可用", "code": "checkpoint_snapshot_missing"})
		return
	}
	c.Header("Cache-Control", "private, no-store")
	if cp.SnapshotArchiveSHA256 != "" {
		c.Header("X-Snapshot-Sha256", cp.SnapshotArchiveSHA256)
	}
	if cp.TreeSHA != "" {
		c.Header("X-Tree-Sha", cp.TreeSHA)
	}
	if cp.CommitSHA != "" {
		c.Header("X-Commit-Sha", cp.CommitSHA)
	}
	c.Data(http.StatusOK, "application/gzip", raw)
}

// POST /api/v1/checkpoints/:id/accept
func (h *workItemsHandlers) acceptCheckpoint(c *gin.Context) {
	u, uid, _ := h.actorUser(c)
	if authRequired() && (u == nil || u.IsGuest || uid <= 0) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return
	}
	cp, found, err := h.repo.GetWorkCheckpoint(c.Param("id"))
	if err != nil || !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "工作检查点不存在"})
		return
	}
	if !h.canReadProject(c, cp.ProjectID) {
		c.JSON(http.StatusForbidden, gin.H{"error": "无权操作该检查点"})
		return
	}
	updated, err := h.repo.UpdateWorkCheckpointStatus(cp.ID, "accepted")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	updated = h.enrichCheckpointView(updated)
	defaultEventHub.publish("checkpoint_accepted", updated.ProjectID, updated.ID)
	c.JSON(http.StatusOK, gin.H{"ok": true, "checkpoint": updated})
}

// GET /api/v1/hub/my-work
func (h *cloudHubHandlers) myWork(c *gin.Context) {
	user, tenantID, ok := h.requireActor(c)
	if !ok {
		return
	}
	accessibleProjs := h.accessibleProjects(user)
	accessibleIDs := make([]string, 0, len(accessibleProjs))
	projMap := map[string]domain.Project{}
	for _, p := range accessibleProjs {
		id, _ := p["id"].(string)
		if id != "" {
			accessibleIDs = append(accessibleIDs, id)
			if full, ok := h.repo.Project(id); ok {
				projMap[id] = full
			}
		}
	}

	// 1. Pending handoffs assigned to me
	pendingHandoffs := []domain.WorkCheckpoint{}
	if len(accessibleIDs) > 0 || !authRequired() {
		if cps, err := h.repo.ListWorkCheckpoints(repo.WorkCheckpointFilter{
			ProjectIDs:   accessibleIDs,
			TargetUserID: user.ID,
			ViewerUserID: user.ID,
			Status:       "ready",
			Limit:        20,
		}); err == nil {
			for i := range cps {
				cps[i] = h.enrichCheckpointView(cps[i])
			}
			pendingHandoffs = cps
		}
	}

	// 2. Work items: split into pending acceptances & active work
	pendingAcceptances := []gin.H{}
	activeWork := []gin.H{}
	activeCountByProj := map[string]int{}
	if wis, err := h.repo.ListWorkItems(repo.WorkItemListFilter{}); err == nil {
		for _, wi := range wis {
			if authRequired() && !h.isPlatformAdminUser(user) && !h.projectMemberReads(wi.ProjectID, user.ID) {
				continue
			}
			if wi.Status != domain.WorkItemStatusCompleted && wi.Status != domain.WorkItemStatusArchived {
				activeCountByProj[wi.ProjectID]++
			}
			projName := wi.ProjectID
			if p, ok := projMap[wi.ProjectID]; ok && p.Name != "" {
				projName = p.Name
			}
			row := gin.H{
				"id":                 wi.ID,
				"key":                wi.Key,
				"title":              wi.Title,
				"projectId":          wi.ProjectID,
				"projectName":        projName,
				"status":             wi.Status,
				"deliveryStage":      wi.DeliveryStage,
				"assigneeName":       wi.AssigneeName,
				"assigneeUserId":     wi.AssigneeUserID,
				"reviewerUserId":     wi.ReviewerUserID,
				"signerUserId":       wi.SignerUserID,
				"currentCandidateId": wi.CurrentCandidateID,
				"updatedAt":          wi.UpdatedAt,
			}
			if wi.CurrentCandidateID != "" && (wi.Status == domain.WorkItemStatusAwaitingReview || wi.Status == domain.WorkItemStatusAwaitingSignoff || wi.Status == domain.WorkItemStatusActive) {
				isSignerOrReviewer := !authRequired() || user.ID == 0 || wi.SignerUserID == user.ID || wi.ReviewerUserID == user.ID || (wi.SignerUserID == 0 && wi.ReviewerUserID == 0)
				if isSignerOrReviewer && len(pendingAcceptances) < 12 {
					pendingAcceptances = append(pendingAcceptances, row)
					continue
				}
			}
			if wi.Status != domain.WorkItemStatusCompleted && wi.Status != domain.WorkItemStatusArchived &&
				(wi.AssigneeUserID == user.ID || wi.CreatedByUserID == user.ID || !authRequired()) &&
				len(activeWork) < 12 {
				activeWork = append(activeWork, row)
			}
		}
	}

	// 3. Private cross-device drafts (strictly mine only)
	privateDrafts, _ := h.listScopedWorkspaceSessions(user, "", "", false, 10)

	// 4. Recent project checkpoints for "一起看 / 一起做"
	projectCheckpoints := []domain.WorkCheckpoint{}
	if len(accessibleIDs) > 0 || !authRequired() {
		if cps, err := h.repo.ListWorkCheckpoints(repo.WorkCheckpointFilter{
			ProjectIDs:   accessibleIDs,
			ViewerUserID: user.ID,
			Limit:        12,
		}); err == nil {
			for i := range cps {
				cps[i] = h.enrichCheckpointView(cps[i])
			}
			projectCheckpoints = cps
		}
	}

	// 5. Projects summary cards with honest code source & knowledge stats
	projectCards := make([]gin.H, 0, len(accessibleProjs))
	for _, p := range accessibleProjs {
		id, _ := p["id"].(string)
		spec := h.resolveProjectWorkspaceSpec(id)
		eff, _ := h.buildEffectiveKnowledgeBundle(id)
		memberCount := 0
		if full, ok := projMap[id]; ok {
			memberCount = len(full.Members)
			if memberCount == 0 && full.OwnerID > 0 {
				memberCount = 1
			}
		}
		projectCards = append(projectCards, gin.H{
			"id":                  id,
			"key":                 p["key"],
			"name":                p["name"],
			"memberCount":         memberCount,
			"activeTaskCount":     activeCountByProj[id],
			"knowledgeCount":      len(eff.Items),
			"mandatoryRuleCount":  eff.MandatoryCount,
			"knowledgeRevision":   eff.Revision,
			"codeSourceReady":     spec.CodeSourceReady,
			"hasBaselineSnapshot": spec.HasBaselineSnapshot,
			"hasCloneUrl":         strings.TrimSpace(spec.RepoCloneURL) != "",
			"baseBranch":          spec.BaseBranch,
			"repoName":            spec.RepoName,
		})
	}

	c.JSON(http.StatusOK, gin.H{
		"tenantId":           tenantID,
		"user":               gin.H{"id": user.ID, "loginName": user.LoginName, "chineseName": user.ChineseName},
		"pendingHandoffs":    pendingHandoffs,
		"pendingAcceptances": pendingAcceptances,
		"activeWork":         activeWork,
		"privateDrafts":      privateDrafts,
		"projectCheckpoints": projectCheckpoints,
		"projects":           projectCards,
	})
}

// Helper for auth.User typing in unused check
var _ = (*auth.User)(nil)
