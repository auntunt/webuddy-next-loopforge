package httpapi

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"agentflow/internal/application"
	"agentflow/internal/auth"
	"agentflow/internal/domain"
	"agentflow/internal/knowledge"
	"agentflow/internal/repo"
	"agentflow/internal/webuddykb"

	"github.com/gin-gonic/gin"
)

var workItemHexSHARe = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)

// adePreviewHandler decouples M1 WorkItem/Candidate APIs from M2 Three-Tier Preview Engine.
type adePreviewHandler interface {
	GetRepoContract(c *gin.Context)
	GenerateRepoContract(c *gin.Context)
	ExportRepoContract(c *gin.Context)
	LaunchCandidatePreview(c *gin.Context)
	CandidatePreviewStatus(c *gin.Context)
	StopCandidatePreview(c *gin.Context)
	ResetCandidatePreview(c *gin.Context)
}

type unconfiguredADEPreviewHandler struct{}

func (unconfiguredADEPreviewHandler) GetRepoContract(c *gin.Context) {
	c.JSON(http.StatusNotImplemented, gin.H{"error": "ade_preview_unconfigured"})
}
func (unconfiguredADEPreviewHandler) GenerateRepoContract(c *gin.Context) {
	c.JSON(http.StatusNotImplemented, gin.H{"error": "ade_preview_unconfigured"})
}
func (unconfiguredADEPreviewHandler) ExportRepoContract(c *gin.Context) {
	c.JSON(http.StatusNotImplemented, gin.H{"error": "ade_preview_unconfigured"})
}
func (unconfiguredADEPreviewHandler) LaunchCandidatePreview(c *gin.Context) {
	c.JSON(http.StatusNotImplemented, gin.H{"error": "ade_preview_unconfigured"})
}
func (unconfiguredADEPreviewHandler) CandidatePreviewStatus(c *gin.Context) {
	c.JSON(http.StatusNotImplemented, gin.H{"error": "ade_preview_unconfigured"})
}
func (unconfiguredADEPreviewHandler) StopCandidatePreview(c *gin.Context) {
	c.JSON(http.StatusNotImplemented, gin.H{"error": "ade_preview_unconfigured"})
}
func (unconfiguredADEPreviewHandler) ResetCandidatePreview(c *gin.Context) {
	c.JSON(http.StatusNotImplemented, gin.H{"error": "ade_preview_unconfigured"})
}

type workItemsHandlers struct {
	*deps
	knowSvc       *knowledge.Service
	codeKB        *webuddykb.Service
	codeReview    *codeReviewHandlers
	adePreview    adePreviewHandler
	notifications *notificationHandlers
}

func nonEmptyStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

func normalizeProvenanceBranch(raw string) string {
	b := strings.TrimSpace(raw)
	b = strings.TrimPrefix(b, "refs/heads/")
	b = strings.TrimPrefix(b, "origin/")
	return b
}

func lookupUserDisplayNameInStore(store *repo.Store, userID int64) string {
	if store == nil || userID <= 0 {
		return ""
	}
	if u, ok := store.User(userID); ok {
		return nonEmptyStr(u.ChineseName, u.LoginName)
	}
	return ""
}

func (h *workItemsHandlers) actorUser(c *gin.Context) (*auth.User, int64, string) {
	u, ok := h.requestUser(c.Request, true)
	if !ok || u == nil {
		return nil, 0, "local"
	}
	name := nonEmptyStr(u.ChineseName, u.LoginName)
	if name == "" {
		name = fmt.Sprintf("user-%d", u.ID)
	}
	return u, u.ID, name
}

// isProjectSoloMode returns true only when the project exists and has at most 1 distinct writable member.
func (h *workItemsHandlers) isProjectSoloMode(projectID string) bool {
	if h.repo == nil || strings.TrimSpace(projectID) == "" {
		return true
	}
	if teamFullAccessEnabled() {
		if def, ok := defaultTenantStore.getTenant(DefaultTenantID); ok {
			active := map[int64]bool{}
			for _, m := range def.Members {
				if m.UserID > 0 && !strings.EqualFold(strings.TrimSpace(m.Role), "viewer") {
					active[m.UserID] = true
				}
			}
			if len(active) > 1 {
				return false
			}
		}
	}
	p, ok := h.repo.Project(strings.TrimSpace(projectID))
	if !ok {
		return true
	}
	writers := map[int64]bool{}
	if p.OwnerID > 0 {
		writers[p.OwnerID] = true
	}
	for _, m := range p.Members {
		if m.UserID > 0 && !strings.EqualFold(strings.TrimSpace(m.Role), "viewer") {
			writers[m.UserID] = true
		}
	}
	return len(writers) <= 1
}

func (h *workItemsHandlers) loadWorkItemForRead(c *gin.Context) (domain.WorkItem, bool) {
	id := strings.TrimSpace(c.Param("id"))
	wi, found, err := h.repo.GetWorkItem(id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return domain.WorkItem{}, false
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "work item not found"})
		return domain.WorkItem{}, false
	}
	if authRequired() && wi.ProjectID != "" && !h.requireProjectReader(c, wi.ProjectID) {
		return domain.WorkItem{}, false
	}
	return wi, true
}

func (h *workItemsHandlers) loadWorkItemForWrite(c *gin.Context) (domain.WorkItem, bool) {
	id := strings.TrimSpace(c.Param("id"))
	wi, found, err := h.repo.GetWorkItem(id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return domain.WorkItem{}, false
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "work item not found"})
		return domain.WorkItem{}, false
	}
	if authRequired() && wi.ProjectID != "" && !h.requireProjectWriter(c, wi.ProjectID) {
		return domain.WorkItem{}, false
	}
	return wi, true
}

func validateReviewerNotAssignee(assigneeUID, reviewerUID int64) (int, string, string) {
	if assigneeUID > 0 && reviewerUID > 0 && assigneeUID == reviewerUID {
		return http.StatusUnprocessableEntity, "self_review_forbidden", "执行人与复核人不能为同一人 (Writer != Reviewer)"
	}
	return 0, "", ""
}

func classifySmartEntry(prompt, title string) (derivedTitle, kind, priority string, labels []string, verifyCmd string) {
	raw := strings.TrimSpace(prompt)
	derivedTitle = strings.TrimSpace(title)
	if derivedTitle == "" {
		lines := strings.Split(raw, "\n")
		for _, ln := range lines {
			ln = strings.TrimSpace(strings.TrimLeft(ln, "#>-* "))
			if ln != "" {
				derivedTitle = ln
				break
			}
		}
		if run := []rune(derivedTitle); len(run) > 80 {
			derivedTitle = string(run[:80])
		}
		if derivedTitle == "" {
			derivedTitle = "未命名工作项"
		}
	}
	lower := strings.ToLower(derivedTitle + "\n" + raw)
	kind = domain.WorkItemKindFeature
	switch {
	case strings.Contains(lower, "bug") || strings.Contains(lower, "修复") || strings.Contains(lower, "报错") || strings.Contains(lower, "崩溃") || strings.Contains(lower, "fix"):
		kind = domain.WorkItemKindBug
	case strings.Contains(lower, "sop") || strings.Contains(lower, "流水线") || strings.Contains(lower, "定时") || strings.Contains(lower, "巡检"):
		kind = domain.WorkItemKindSOPTask
	case strings.Contains(lower, "为什么") || strings.Contains(lower, "如何") || strings.Contains(lower, "?") || strings.Contains(lower, "？"):
		kind = domain.WorkItemKindQuestion
	case strings.Contains(lower, "重构") || strings.Contains(lower, "清理") || strings.Contains(lower, "chore") || strings.Contains(lower, "refactor"):
		kind = domain.WorkItemKindChore
	}
	priority = domain.WorkItemPriorityMedium
	if strings.Contains(lower, "紧急") || strings.Contains(lower, "p0") || strings.Contains(lower, "urgent") || strings.Contains(lower, "线上故障") {
		priority = domain.WorkItemPriorityUrgent
	} else if strings.Contains(lower, "重要") || strings.Contains(lower, "p1") || strings.Contains(lower, "high") {
		priority = domain.WorkItemPriorityHigh
	}
	if strings.Contains(lower, "预览") || strings.Contains(lower, "preview") {
		labels = append(labels, "preview")
	}
	if strings.Contains(lower, "安全") || strings.Contains(lower, "auth") || strings.Contains(lower, "rbac") {
		labels = append(labels, "security")
	}
	if strings.Contains(lower, "go test") {
		verifyCmd = "go test ./..."
	} else if strings.Contains(lower, "npm test") {
		verifyCmd = "npm test"
	}
	return derivedTitle, kind, priority, labels, verifyCmd
}

func computeSHA256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (h *workItemsHandlers) collectActiveAppliedRules(projectID string) ([]domain.CollabRuleRef, string) {
	var refs []domain.CollabRuleRef
	seen := map[string]bool{}
	if h.repo != nil {
		for _, r := range h.repo.Rules() {
			if r.ProjectID != "" && r.ProjectID != projectID && !r.Shared {
				continue
			}
			hash := computeSHA256Hex([]byte(r.ID + "\n" + r.Content))
			key := "rule:" + r.ID
			if seen[key] {
				continue
			}
			seen[key] = true
			refs = append(refs, domain.CollabRuleRef{
				ID:          r.ID,
				Title:       nonEmptyStr(r.Name, r.ID),
				Scope:       nonEmptyStr(r.ProjectID, "org"),
				ContentHash: hash,
				Version:     1,
				Mandatory:   true,
			})
		}
	}
	tid := defaultTenantStore.projectTenant(projectID)
	for _, item := range defaultSharedKBStore.list(tid, "", "") {
		if !isSharedKBApproved(item) {
			continue
		}
		if item.SourceProjectID != "" && item.SourceProjectID != projectID && effectiveSharedKBScope(item) == "project" {
			continue
		}
		hash := computeSHA256Hex([]byte(item.ID + "\n" + item.Content))
		key := "kb:" + item.ID
		if seen[key] {
			continue
		}
		seen[key] = true
		refs = append(refs, domain.CollabRuleRef{
			ID:          item.ID,
			Title:       item.Title,
			Scope:       effectiveSharedKBScope(item),
			ContentHash: hash,
			Version:     max(1, item.Version),
			Mandatory:   item.Mandatory,
		})
	}
	sort.Slice(refs, func(i, j int) bool {
		return refs[i].ID < refs[j].ID
	})
	return refs, computeAppliedRulesHash(refs)
}

func computeAppliedRulesHash(refs []domain.CollabRuleRef) string {
	if len(refs) == 0 {
		return ""
	}
	sorted := append([]domain.CollabRuleRef(nil), refs...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	var b strings.Builder
	for _, r := range sorted {
		b.WriteString(r.ID)
		b.WriteByte('|')
		b.WriteString(r.ContentHash)
		b.WriteByte('\n')
	}
	return computeSHA256Hex([]byte(b.String()))
}

func computeCandidateArtifactsDigest(treeSHA string, keyDigests map[string]string, changedFiles []string) string {
	var b strings.Builder
	b.WriteString("tree:")
	b.WriteString(strings.TrimSpace(treeSHA))
	b.WriteByte('\n')
	if len(keyDigests) > 0 {
		keys := make([]string, 0, len(keyDigests))
		for k := range keyDigests {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			b.WriteString("f:")
			b.WriteString(k)
			b.WriteByte('=')
			b.WriteString(keyDigests[k])
			b.WriteByte('\n')
		}
	}
	if len(changedFiles) > 0 {
		cf := append([]string(nil), changedFiles...)
		sort.Strings(cf)
		for _, f := range cf {
			b.WriteString("c:")
			b.WriteString(f)
			b.WriteByte('\n')
		}
	}
	return computeSHA256Hex([]byte(b.String()))
}

func verifyGitTreeSHAInRepo(repoPath, commitSHA, treeSHA string, allowMissingCommit bool) error {
	repoPath = strings.TrimSpace(repoPath)
	if repoPath == "" {
		return nil
	}
	if _, err := os.Stat(filepath.Join(repoPath, ".git")); err != nil {
		return nil
	}
	commitSHA = strings.TrimSpace(commitSHA)
	treeSHA = strings.TrimSpace(treeSHA)
	if strings.HasPrefix(commitSHA, "-") || strings.HasPrefix(treeSHA, "-") {
		return fmt.Errorf("非法的 commitSha 或 treeSha")
	}
	if commitSHA != "" {
		cmd := exec.Command("git", "-C", repoPath, "rev-parse", "--verify", commitSHA+"^{tree}")
		out, err := cmd.Output()
		if err == nil {
			actualTree := strings.TrimSpace(string(out))
			if actualTree != "" && !strings.EqualFold(actualTree, treeSHA) {
				return fmt.Errorf("treeSha 与提交 %s 不匹配 (expected %s, got %s)", adeShortSHA(commitSHA), actualTree, treeSHA)
			}
			return nil
		}
		if !allowMissingCommit {
			return fmt.Errorf("commitSha %s 在仓库中不存在或无法解析 Git tree", adeShortSHA(commitSHA))
		}
	}
	// If commit wasn't found locally and a snapshot archive was uploaded, verify treeSHA if present or reject non-tree objects.
	cmdType := exec.Command("git", "-C", repoPath, "cat-file", "-t", treeSHA)
	if out, err := cmdType.Output(); err == nil {
		if strings.TrimSpace(string(out)) != "tree" {
			return fmt.Errorf("treeSha %s 不是有效的 Git tree 对象", treeSHA)
		}
		return nil
	} else if !allowMissingCommit {
		return fmt.Errorf("treeSha %s 在仓库中不存在或不是有效的 Git tree 对象", treeSHA)
	}
	return nil
}

func candidateSnapshotStorageDir(workItemID, candidateID string) string {
	root := strings.TrimSpace(os.Getenv("WEBUDDY_TAKEOVER_SNAPSHOT_DIR"))
	if root == "" {
		if up := strings.TrimSpace(os.Getenv("WEBUDDY_UPLOADED_REPOS_DIR")); up != "" {
			root = filepath.Join(filepath.Dir(up), "candidate-snapshots")
		} else {
			root = filepath.Join(os.TempDir(), "webuddy-candidate-snapshots")
		}
	}
	return filepath.Join(root, safeTakeoverFilename(workItemID), safeTakeoverFilename(candidateID))
}

func resolveCandidateSnapshotPath(cand domain.Candidate) string {
	if p := strings.TrimSpace(cand.SnapshotArchivePath); p != "" {
		return p
	}
	if strings.TrimSpace(cand.WorkItemID) != "" && strings.TrimSpace(cand.ID) != "" {
		p := filepath.Join(candidateSnapshotStorageDir(cand.WorkItemID, cand.ID), "snapshot.tar.gz")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

func (h *workItemsHandlers) resolveDefaultProjectID(explicit string) string {
	if p := strings.TrimSpace(explicit); p != "" {
		return p
	}
	if h.repo != nil {
		if ps := h.repo.Projects(); len(ps) > 0 {
			return ps[0].ID
		}
	}
	return "default"
}

type smartEntrySubtaskInput struct {
	Title              string `json:"title"`
	IntentMarkdown     string `json:"intentMarkdown"`
	AcceptanceCriteria string `json:"acceptanceCriteria"`
	Kind               string `json:"kind"`
	Priority           string `json:"priority"`
}

type smartEntryInput struct {
	RequestID          string                   `json:"requestId"`
	Prompt             string                   `json:"prompt"`
	Title              string                   `json:"title"`
	ProjectID          string                   `json:"projectId"`
	RepositoryID       string                   `json:"repositoryId"`
	ParentID           string                   `json:"parentId"`
	AcceptanceCriteria string                   `json:"acceptanceCriteria"`
	Kind               string                   `json:"kind"`
	Priority           string                   `json:"priority"`
	Labels             []string                 `json:"labels"`
	BaseBranch         string                   `json:"baseBranch"`
	AssigneeUserID     int64                    `json:"assigneeUserId"`
	ReviewerUserID     int64                    `json:"reviewerUserId"`
	SignerUserID       int64                    `json:"signerUserId"`
	Attachments        []string                 `json:"attachments"`
	Subtasks           []smartEntrySubtaskInput `json:"subtasks"`
	Policy             *domain.WorkItemPolicy   `json:"policy"`
	AutoDispatch       bool                     `json:"autoDispatch"`
}

// POST /api/v1/work-items/smart-entry
// Accepts natural language + optional hints; performs deterministic classification with
// ZERO AI CLI execution unless autoDispatch == true.
func (h *workItemsHandlers) smartEntry(c *gin.Context) {
	var in smartEntryInput
	if !decodeLimit(c, &in, 2<<20) {
		return
	}
	prompt := strings.TrimSpace(in.Prompt)
	if prompt == "" && strings.TrimSpace(in.Title) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "prompt or title is required"})
		return
	}
	projectID := h.resolveDefaultProjectID(in.ProjectID)
	if authRequired() && !h.requireProjectWriter(c, projectID) {
		return
	}
	if _, ok := h.repo.Project(projectID); !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "project not found"})
		return
	}
	_, actorUID, actorName := h.actorUser(c)

	if strings.HasPrefix(strings.TrimSpace(in.BaseBranch), "-") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "baseBranch 不能以 - 开头"})
		return
	}
	if code, errCode, msg := validateReviewerNotAssignee(in.AssigneeUserID, in.ReviewerUserID); code != 0 {
		c.JSON(code, gin.H{"error": msg, "code": errCode})
		return
	}

	reqID := strings.TrimSpace(in.RequestID)
	rawBytes, _ := json.Marshal(in)
	contentSHA := computeSHA256Hex(rawBytes)
	if reqID != "" {
		if existingID, existingHash, found, err := h.repo.FindSmartEntryRequest(projectID, actorUID, reqID); err == nil && found {
			if existingHash != "" && existingHash != contentSHA {
				c.JSON(http.StatusConflict, gin.H{"error": "requestId 已绑定不同内容", "code": "idempotency_conflict"})
				return
			}
			if wi, ok, _ := h.repo.GetWorkItem(existingID); ok {
				subs, _ := h.repo.ListWorkItems(repo.WorkItemListFilter{ParentID: &wi.ID})
				c.JSON(http.StatusOK, gin.H{"ok": true, "deduplicated": true, "workItem": wi, "subtasks": subs})
				return
			}
		}
	}

	derivedTitle, kind, priority, autoLabels, autoVerifyCmd := classifySmartEntry(prompt, in.Title)
	if strings.TrimSpace(in.Kind) != "" {
		kind = strings.TrimSpace(in.Kind)
	}
	if strings.TrimSpace(in.Priority) != "" {
		priority = strings.TrimSpace(in.Priority)
	}
	labels := in.Labels
	if len(labels) == 0 {
		labels = autoLabels
	}
	policy := domain.WorkItemPolicy{SOPMode: "none", PreviewTier: "auto"}
	if in.Policy != nil {
		policy = *in.Policy
	}
	if policy.VerifyCmd == "" && autoVerifyCmd != "" {
		policy.VerifyCmd = autoVerifyCmd
	}
	if policy.WorkflowID != "" && (policy.SOPMode == "" || policy.SOPMode == "none") {
		policy.SOPMode = "attached"
	}
	if policy.ScheduleCron != "" && policy.SOPMode != "scheduled" {
		policy.SOPMode = "scheduled"
	}

	repoID := strings.TrimSpace(in.RepositoryID)
	baseBranch := strings.TrimSpace(in.BaseBranch)
	if strings.HasPrefix(baseBranch, "-") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "baseBranch 不能以 - 开头"})
		return
	}
	if repoID == "" {
		if proj, ok := h.repo.Project(projectID); ok && proj.DefaultRepositoryID != "" {
			repoID = proj.DefaultRepositoryID
		}
	}
	if repoID != "" && baseBranch == "" {
		if rp, ok := h.repo.Repository(repoID); ok {
			baseBranch = rp.DefaultBranch
		}
	}

	wi := domain.WorkItem{
		ProjectID:          projectID,
		RepositoryID:       repoID,
		ParentID:           strings.TrimSpace(in.ParentID),
		Title:              derivedTitle,
		IntentMarkdown:     nonEmptyStr(prompt, derivedTitle),
		AcceptanceCriteria: strings.TrimSpace(in.AcceptanceCriteria),
		Kind:               kind,
		Priority:           priority,
		Labels:             labels,
		Status:             domain.WorkItemStatusOpen,
		DeliveryStage:      domain.DeliveryStageNotStarted,
		BaseBranch:         baseBranch,
		ContextVersion:     1,
		ActiveRound:        1,
		AssigneeUserID:     in.AssigneeUserID,
		AssigneeName:       lookupUserDisplayNameInStore(h.repo, in.AssigneeUserID),
		ReviewerUserID:     in.ReviewerUserID,
		ReviewerName:       lookupUserDisplayNameInStore(h.repo, in.ReviewerUserID),
		SignerUserID:       in.SignerUserID,
		SignerName:         lookupUserDisplayNameInStore(h.repo, in.SignerUserID),
		Policy:             policy,
		CreatedByUserID:    actorUID,
		CreatedBy:          actorName,
		UpdatedBy:          actorName,
	}
	created, err := h.repo.CreateWorkItem(wi)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if reqID != "" {
		_ = h.repo.PutSmartEntryRequest(projectID, actorUID, reqID, created.ID, contentSHA)
	}

	var createdSubs []domain.WorkItem
	for idx, sub := range in.Subtasks {
		stTitle := strings.TrimSpace(sub.Title)
		if stTitle == "" {
			continue
		}
		child, err := h.repo.CreateWorkItem(domain.WorkItem{
			ProjectID:          created.ProjectID,
			RepositoryID:       created.RepositoryID,
			ParentID:           created.ID,
			Title:              stTitle,
			IntentMarkdown:     nonEmptyStr(sub.IntentMarkdown, stTitle),
			AcceptanceCriteria: strings.TrimSpace(sub.AcceptanceCriteria),
			Kind:               nonEmptyStr(sub.Kind, created.Kind),
			Priority:           nonEmptyStr(sub.Priority, created.Priority),
			BacklogOrder:       idx + 1,
			Status:             domain.WorkItemStatusOpen,
			DeliveryStage:      domain.DeliveryStageNotStarted,
			BaseBranch:         created.BaseBranch,
			CreatedByUserID:    actorUID,
			CreatedBy:          actorName,
			UpdatedBy:          actorName,
		})
		if err == nil {
			createdSubs = append(createdSubs, child)
		}
	}

	if len(in.Attachments) > 0 {
		_, created, _ = h.repo.AppendWorkItemEntry(domain.WorkItemEntry{
			WorkItemID:   created.ID,
			Kind:         domain.WorkItemEntryKindComment,
			AuthorUserID: actorUID,
			AuthorName:   actorName,
			BodyMarkdown: "附件：" + strings.Join(in.Attachments, ", "),
			MetaJSON:     string(adeMustJSON(map[string]any{"attachments": in.Attachments})),
		})
	}

	var dispatchedRun *domain.Run
	if in.AutoDispatch {
		updatedWI, run, _, derr := h.dispatchWorkItemInternal(c, created, dispatchWorkItemInput{})
		if derr == nil {
			created = updatedWI
			dispatchedRun = run
		}
	}

	defaultEventHub.publish("work_item_changed", created.ProjectID, created.ID)
	c.JSON(http.StatusCreated, gin.H{
		"ok":       true,
		"workItem": created,
		"subtasks": createdSubs,
		"run":      dispatchedRun,
	})
}

func (h *workItemsHandlers) viewRuns(wi domain.WorkItem) []domain.Run {
	if h.repo != nil && wi.ActiveRunID != "" {
		if runs, err := h.repo.RunViewHeaders([]string{wi.ActiveRunID}); err == nil {
			if run, ok := runs[wi.ActiveRunID]; ok {
				return []domain.Run{run}
			}
		}
	}
	return nil
}

// GET /api/v1/work-items?projectId=&view=focus|backlog|all&status=&assigneeUserId=&parentId=&q=
func (h *workItemsHandlers) list(c *gin.Context) {
	projectID := strings.TrimSpace(c.Query("projectId"))
	if authRequired() && projectID != "" && !h.requireProjectReader(c, projectID) {
		return
	}
	var assigneeUID int64
	if raw := strings.TrimSpace(c.Query("assigneeUserId")); raw != "" {
		assigneeUID, _ = strconv.ParseInt(raw, 10, 64)
	}
	var parentPtr *string
	if c.Request.URL.Query().Has("parentId") {
		p := strings.TrimSpace(c.Query("parentId"))
		parentPtr = &p
	}
	items, err := h.repo.ListWorkItems(repo.WorkItemListFilter{
		ProjectID:      projectID,
		ParentID:       parentPtr,
		Status:         strings.TrimSpace(c.Query("status")),
		View:           strings.TrimSpace(c.Query("view")),
		AssigneeUserID: assigneeUID,
		Query:          strings.TrimSpace(c.Query("q")),
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if authRequired() && !h.isPlatformAdmin(c.Request) {
		_, actorUID, _ := h.actorUser(c)
		visible := h.visibleProjectIDSetForRequest(c.Request)
		scoped := make([]domain.WorkItem, 0, len(items))
		for _, it := range items {
			if it.ProjectID != "" {
				if visible[it.ProjectID] {
					scoped = append(scoped, it)
				}
			} else if actorUID > 0 && it.CreatedByUserID == actorUID {
				scoped = append(scoped, it)
			}
		}
		items = scoped
	}
	itemIDs := make([]string, 0, len(items))
	runIDs := make([]string, 0, len(items))
	for _, it := range items {
		itemIDs = append(itemIDs, it.ID)
		if it.ActiveRunID != "" {
			runIDs = append(runIDs, it.ActiveRunID)
		}
	}
	var (
		hasCand map[string]bool
		entries map[string][]domain.WorkItemEntry
		runs    map[string]domain.Run
	)
	if h.repo != nil && len(itemIDs) > 0 {
		hasCand, _ = h.repo.CandidateWorkItemIDs(itemIDs)
		entries, _ = h.repo.ListWorkItemViewEntries(itemIDs)
		runs, _ = h.repo.RunViewHeaders(runIDs)
	}
	application.PopulateWorkItemListViewStates(items, application.WorkItemViewLookup{
		Candidates: func(id string) []domain.Candidate {
			if hasCand[id] {
				return []domain.Candidate{{}}
			}
			return nil
		},
		Entries: func(id string) []domain.WorkItemEntry {
			return entries[id]
		},
		Runs: func(wi domain.WorkItem) []domain.Run {
			if wi.ActiveRunID != "" {
				if run, ok := runs[wi.ActiveRunID]; ok {
					return []domain.Run{run}
				}
			}
			return nil
		},
	})
	c.JSON(http.StatusOK, gin.H{"items": items, "total": len(items)})
}

type createWorkItemInput struct {
	ProjectID          string                 `json:"projectId"`
	RepositoryID       string                 `json:"repositoryId"`
	ParentID           string                 `json:"parentId"`
	Title              string                 `json:"title"`
	IntentMarkdown     string                 `json:"intentMarkdown"`
	AcceptanceCriteria string                 `json:"acceptanceCriteria"`
	Kind               string                 `json:"kind"`
	Priority           string                 `json:"priority"`
	Labels             []string               `json:"labels"`
	BacklogOrder       int                    `json:"backlogOrder"`
	BaseBranch         string                 `json:"baseBranch"`
	HeadCommitSHA      string                 `json:"headCommitSha"`
	BoundWorkspaceID   string                 `json:"boundWorkspaceId"`
	AssigneeUserID     int64                  `json:"assigneeUserId"`
	ReviewerUserID     int64                  `json:"reviewerUserId"`
	SignerUserID       int64                  `json:"signerUserId"`
	Policy             *domain.WorkItemPolicy `json:"policy"`
	CanvasLayout       *domain.CanvasPos      `json:"canvasLayout"`
}

// POST /api/v1/work-items
func (h *workItemsHandlers) create(c *gin.Context) {
	var in createWorkItemInput
	if !decodeLimit(c, &in, 2<<20) {
		return
	}
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "title is required"})
		return
	}
	projectID := h.resolveDefaultProjectID(in.ProjectID)
	if authRequired() && !h.requireProjectWriter(c, projectID) {
		return
	}
	if _, ok := h.repo.Project(projectID); !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "project not found"})
		return
	}
	if strings.HasPrefix(strings.TrimSpace(in.BaseBranch), "-") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "baseBranch 不能以 - 开头"})
		return
	}
	if code, errCode, msg := validateReviewerNotAssignee(in.AssigneeUserID, in.ReviewerUserID); code != 0 {
		c.JSON(code, gin.H{"error": msg, "code": errCode})
		return
	}
	_, actorUID, actorName := h.actorUser(c)
	policy := domain.WorkItemPolicy{SOPMode: "none", PreviewTier: "auto"}
	if in.Policy != nil {
		policy = *in.Policy
	}
	created, err := h.repo.CreateWorkItem(domain.WorkItem{
		ProjectID:          projectID,
		RepositoryID:       strings.TrimSpace(in.RepositoryID),
		ParentID:           strings.TrimSpace(in.ParentID),
		Title:              in.Title,
		IntentMarkdown:     nonEmptyStr(in.IntentMarkdown, in.Title),
		AcceptanceCriteria: strings.TrimSpace(in.AcceptanceCriteria),
		Kind:               nonEmptyStr(in.Kind, domain.WorkItemKindFeature),
		Priority:           nonEmptyStr(in.Priority, domain.WorkItemPriorityMedium),
		Labels:             in.Labels,
		BacklogOrder:       in.BacklogOrder,
		Status:             domain.WorkItemStatusOpen,
		DeliveryStage:      domain.DeliveryStageNotStarted,
		BaseBranch:         strings.TrimSpace(in.BaseBranch),
		HeadCommitSHA:      strings.TrimSpace(in.HeadCommitSHA),
		BoundWorkspaceID:   strings.TrimSpace(in.BoundWorkspaceID),
		AssigneeUserID:     in.AssigneeUserID,
		AssigneeName:       lookupUserDisplayNameInStore(h.repo, in.AssigneeUserID),
		ReviewerUserID:     in.ReviewerUserID,
		ReviewerName:       lookupUserDisplayNameInStore(h.repo, in.ReviewerUserID),
		SignerUserID:       in.SignerUserID,
		SignerName:         lookupUserDisplayNameInStore(h.repo, in.SignerUserID),
		Policy:             policy,
		CanvasLayout:       in.CanvasLayout,
		CreatedByUserID:    actorUID,
		CreatedBy:          actorName,
		UpdatedBy:          actorName,
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defaultEventHub.publish("work_item_changed", created.ProjectID, created.ID)
	c.JSON(http.StatusCreated, gin.H{"ok": true, "workItem": created})
}

// GET /api/v1/work-items/:id
func (h *workItemsHandlers) detail(c *gin.Context) {
	wi, ok := h.loadWorkItemForRead(c)
	if !ok {
		return
	}
	cands, _ := h.repo.ListCandidates(wi.ID)
	entries, _ := h.repo.ListWorkItemEntries(wi.ID)
	application.PopulateWorkItemViewState(&wi, cands, entries, h.viewRuns(wi))
	subtasks, _ := h.repo.ListWorkItems(repo.WorkItemListFilter{ParentID: &wi.ID})
	var curCand *domain.Candidate
	for i := range cands {
		if cands[i].ID == wi.CurrentCandidateID {
			cp := cands[i]
			curCand = &cp
			break
		}
	}
	if curCand == nil && len(cands) > 0 {
		cp := cands[len(cands)-1]
		curCand = &cp
	}
	c.JSON(http.StatusOK, gin.H{
		"workItem":         wi,
		"currentCandidate": curCand,
		"candidates":       cands,
		"entries":          entries,
		"subtasks":         subtasks,
	})
}

type patchWorkItemInput struct {
	Title              *string           `json:"title"`
	IntentMarkdown     *string           `json:"intentMarkdown"`
	AcceptanceCriteria *string           `json:"acceptanceCriteria"`
	RepositoryID       *string           `json:"repositoryId"`
	BaseBranch         *string           `json:"baseBranch"`
	HeadCommitSHA      *string           `json:"headCommitSha"`
	BoundWorkspaceID   *string           `json:"boundWorkspaceId"`
	AssigneeUserID     *int64            `json:"assigneeUserId"`
	ReviewerUserID     *int64            `json:"reviewerUserId"`
	SignerUserID       *int64            `json:"signerUserId"`
	Kind               *string           `json:"kind"`
	Priority           *string           `json:"priority"`
	Labels             []string          `json:"labels"`
	HasLabels          bool              `json:"-"`
	Status             *string           `json:"status"`
	BacklogOrder       *int              `json:"backlogOrder"`
	ParentID           *string           `json:"parentId"`
	CanvasLayout       *domain.CanvasPos `json:"canvasLayout"`
}

// PATCH /api/v1/work-items/:id
func (h *workItemsHandlers) update(c *gin.Context) {
	wi, ok := h.loadWorkItemForWrite(c)
	if !ok {
		return
	}
	var rawMap map[string]any
	bodyBytes, err := c.GetRawData()
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	_ = json.Unmarshal(bodyBytes, &rawMap)
	var in patchWorkItemInput
	if err := json.Unmarshal(bodyBytes, &in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	_, hasLabels := rawMap["labels"]
	in.HasLabels = hasLabels

	nextAssignee := wi.AssigneeUserID
	if in.AssigneeUserID != nil {
		nextAssignee = *in.AssigneeUserID
	}
	nextReviewer := wi.ReviewerUserID
	if in.ReviewerUserID != nil {
		nextReviewer = *in.ReviewerUserID
	}
	if code, errCode, msg := validateReviewerNotAssignee(nextAssignee, nextReviewer); code != 0 {
		c.JSON(code, gin.H{"error": msg, "code": errCode})
		return
	}
	if in.Status != nil && *in.Status != "" && !domain.IsValidWorkItemStatus(*in.Status) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid status: " + *in.Status})
		return
	}

	if in.BaseBranch != nil && strings.HasPrefix(strings.TrimSpace(*in.BaseBranch), "-") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "baseBranch 不能以 - 开头"})
		return
	}
	_, _, actorName := h.actorUser(c)
	// Pre-compute user display names outside the DB transaction (SQLite test pool uses MaxOpenConns=1).
	var nextAssigneeName, nextReviewerName, nextSignerName string
	if in.AssigneeUserID != nil {
		nextAssigneeName = lookupUserDisplayNameInStore(h.repo, *in.AssigneeUserID)
	}
	if in.ReviewerUserID != nil {
		nextReviewerName = lookupUserDisplayNameInStore(h.repo, *in.ReviewerUserID)
	}
	if in.SignerUserID != nil {
		nextSignerName = lookupUserDisplayNameInStore(h.repo, *in.SignerUserID)
	}
	updated, err := h.repo.UpdateWorkItem(wi.ID, func(cur *domain.WorkItem) (bool, error) {
		bumpContext := false
		if in.Title != nil && strings.TrimSpace(*in.Title) != cur.Title {
			t := strings.TrimSpace(*in.Title)
			if t == "" {
				return false, errors.New("title cannot be empty")
			}
			cur.Title = t
			bumpContext = true
		}
		if in.IntentMarkdown != nil && *in.IntentMarkdown != cur.IntentMarkdown {
			cur.IntentMarkdown = *in.IntentMarkdown
			bumpContext = true
		}
		if in.AcceptanceCriteria != nil && *in.AcceptanceCriteria != cur.AcceptanceCriteria {
			cur.AcceptanceCriteria = *in.AcceptanceCriteria
			bumpContext = true
		}
		if in.RepositoryID != nil && strings.TrimSpace(*in.RepositoryID) != cur.RepositoryID {
			cur.RepositoryID = strings.TrimSpace(*in.RepositoryID)
			bumpContext = true
		}
		if in.BaseBranch != nil && strings.TrimSpace(*in.BaseBranch) != cur.BaseBranch {
			cur.BaseBranch = strings.TrimSpace(*in.BaseBranch)
			bumpContext = true
		}
		if in.HeadCommitSHA != nil && strings.TrimSpace(*in.HeadCommitSHA) != cur.HeadCommitSHA {
			cur.HeadCommitSHA = strings.TrimSpace(*in.HeadCommitSHA)
			bumpContext = true
		}
		if in.BoundWorkspaceID != nil {
			cur.BoundWorkspaceID = strings.TrimSpace(*in.BoundWorkspaceID)
		}
		if in.AssigneeUserID != nil && *in.AssigneeUserID != cur.AssigneeUserID {
			cur.AssigneeUserID = *in.AssigneeUserID
			cur.AssigneeName = nextAssigneeName
			bumpContext = true
		}
		if in.ReviewerUserID != nil && *in.ReviewerUserID != cur.ReviewerUserID {
			cur.ReviewerUserID = *in.ReviewerUserID
			cur.ReviewerName = nextReviewerName
			bumpContext = true
		}
		if in.SignerUserID != nil && *in.SignerUserID != cur.SignerUserID {
			cur.SignerUserID = *in.SignerUserID
			cur.SignerName = nextSignerName
			bumpContext = true
		}
		if code, _, msg := validateReviewerNotAssignee(cur.AssigneeUserID, cur.ReviewerUserID); code != 0 {
			return false, errors.New(msg)
		}
		if in.Kind != nil && strings.TrimSpace(*in.Kind) != "" {
			cur.Kind = strings.TrimSpace(*in.Kind)
		}
		if in.Priority != nil && strings.TrimSpace(*in.Priority) != "" {
			cur.Priority = strings.TrimSpace(*in.Priority)
		}
		if in.HasLabels {
			cur.Labels = in.Labels
		}
		if in.Status != nil && *in.Status != "" {
			cur.Status = domain.WorkItemStatus(*in.Status)
		}
		if in.BacklogOrder != nil {
			cur.BacklogOrder = *in.BacklogOrder
		}
		if in.ParentID != nil {
			cur.ParentID = strings.TrimSpace(*in.ParentID)
		}
		if in.CanvasLayout != nil {
			cp := *in.CanvasLayout
			cur.CanvasLayout = &cp
		}
		cur.UpdatedBy = actorName
		return bumpContext, nil
	})
	if err != nil {
		if strings.Contains(err.Error(), "Writer != Reviewer") {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error(), "code": "self_review_forbidden"})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	defaultEventHub.publish("work_item_changed", updated.ProjectID, updated.ID)
	c.JSON(http.StatusOK, gin.H{"ok": true, "workItem": updated})
}

// DELETE /api/v1/work-items/:id
func (h *workItemsHandlers) remove(c *gin.Context) {
	wi, ok := h.loadWorkItemForWrite(c)
	if !ok {
		return
	}
	if err := h.repo.DeleteWorkItem(wi.ID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defaultEventHub.publish("work_item_changed", wi.ProjectID, wi.ID)
	c.JSON(http.StatusOK, gin.H{"ok": true, "deletedId": wi.ID})
}

// POST /api/v1/work-items/:id/subtasks
func (h *workItemsHandlers) createSubtask(c *gin.Context) {
	parent, ok := h.loadWorkItemForWrite(c)
	if !ok {
		return
	}
	var in struct {
		Title              string                    `json:"title"`
		IntentMarkdown     string                    `json:"intentMarkdown"`
		AcceptanceCriteria string                    `json:"acceptanceCriteria"`
		Kind               string                    `json:"kind"`
		Priority           string                    `json:"priority"`
		AssigneeUserID     int64                     `json:"assigneeUserId"`
		Items              []smartEntrySubtaskInput  `json:"items"`
	}
	if !decodeLimit(c, &in, 1<<20) {
		return
	}
	_, actorUID, actorName := h.actorUser(c)
	var list []smartEntrySubtaskInput
	if len(in.Items) > 0 {
		list = in.Items
	} else if strings.TrimSpace(in.Title) != "" {
		list = []smartEntrySubtaskInput{{
			Title:              in.Title,
			IntentMarkdown:     in.IntentMarkdown,
			AcceptanceCriteria: in.AcceptanceCriteria,
			Kind:               in.Kind,
			Priority:           in.Priority,
		}}
	}
	if len(list) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "title or items is required"})
		return
	}
	existing, _ := h.repo.ListWorkItems(repo.WorkItemListFilter{ParentID: &parent.ID})
	baseOrder := len(existing)
	var created []domain.WorkItem
	for i, sub := range list {
		t := strings.TrimSpace(sub.Title)
		if t == "" {
			continue
		}
		item, err := h.repo.CreateWorkItem(domain.WorkItem{
			ProjectID:          parent.ProjectID,
			RepositoryID:       parent.RepositoryID,
			ParentID:           parent.ID,
			Title:              t,
			IntentMarkdown:     nonEmptyStr(sub.IntentMarkdown, t),
			AcceptanceCriteria: strings.TrimSpace(sub.AcceptanceCriteria),
			Kind:               nonEmptyStr(sub.Kind, parent.Kind),
			Priority:           nonEmptyStr(sub.Priority, parent.Priority),
			BacklogOrder:       baseOrder + i + 1,
			Status:             domain.WorkItemStatusOpen,
			DeliveryStage:      domain.DeliveryStageNotStarted,
			BaseBranch:         parent.BaseBranch,
			AssigneeUserID:     in.AssigneeUserID,
			AssigneeName:       lookupUserDisplayNameInStore(h.repo, in.AssigneeUserID),
			CreatedByUserID:    actorUID,
			CreatedBy:          actorName,
			UpdatedBy:          actorName,
		})
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		created = append(created, item)
	}
	defaultEventHub.publish("work_item_changed", parent.ProjectID, parent.ID)
	var first *domain.WorkItem
	if len(created) > 0 {
		cp := created[0]
		first = &cp
	}
	c.JSON(http.StatusCreated, gin.H{"ok": true, "subtask": first, "subtasks": created})
}

// PUT /api/v1/work-items/:id/policy
func (h *workItemsHandlers) updatePolicy(c *gin.Context) {
	wi, ok := h.loadWorkItemForWrite(c)
	if !ok {
		return
	}
	var in domain.WorkItemPolicy
	if !decodeLimit(c, &in, 256<<10) {
		return
	}
	if in.SOPMode == "" {
		switch {
		case strings.TrimSpace(in.ScheduleCron) != "" || in.ScheduleEnabled:
			in.SOPMode = "scheduled"
		case strings.TrimSpace(in.WorkflowID) != "":
			in.SOPMode = "attached"
		default:
			in.SOPMode = "none"
		}
	}
	_, _, actorName := h.actorUser(c)
	updated, err := h.repo.UpdateWorkItem(wi.ID, func(cur *domain.WorkItem) (bool, error) {
		cur.Policy = in
		cur.UpdatedBy = actorName
		return true, nil
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defaultEventHub.publish("work_item_changed", updated.ProjectID, updated.ID)
	c.JSON(http.StatusOK, gin.H{"ok": true, "workItem": updated})
}

type dispatchWorkItemInput struct {
	WorkflowID   string `json:"workflowId"`
	ExecutorTool string `json:"executorTool"`
	Tool         string `json:"tool"`
	DeviceID     string `json:"deviceId"`
	RequestID    string `json:"requestId"`
	RunnerID     string `json:"runnerId"`
	SandboxID    string `json:"sandboxId"`
	Note         string `json:"note"`
	NextRound    bool   `json:"nextRound"`
}

func (h *workItemsHandlers) dispatchWorkItemInternal(c *gin.Context, wi domain.WorkItem, in dispatchWorkItemInput) (domain.WorkItem, *domain.Run, []domain.CollabRuleRef, error) {
	_, actorUID, actorName := h.actorUser(c)
	appliedRules, rulesHash := h.collectActiveAppliedRules(wi.ProjectID)

	wfID := nonEmptyStr(in.WorkflowID, wi.Policy.WorkflowID)
	runnerID := nonEmptyStr(in.RunnerID, wi.Policy.RunnerID)
	sandboxID := nonEmptyStr(in.SandboxID, wi.Policy.SandboxID)
	tool := nonEmptyStr(in.ExecutorTool, nonEmptyStr(in.Tool, wi.Policy.ExecutorTool))

	var startedRun *domain.Run
	if wfID != "" && h.engine != nil {
		var rc domain.RepositoryContext
		if wi.RepositoryID != "" {
			if rp, ok := h.repo.Repository(wi.RepositoryID); ok {
				rc = domain.RepositoryContext{
					RepositoryID: rp.ID,
					Name:         rp.Name,
					CloneURL:     rp.CloneURL,
					BaseBranch:   nonEmptyStr(wi.BaseBranch, rp.DefaultBranch),
				}
			}
		}
		tc := domain.TelemetryContext{
			ProjectID:         wi.ProjectID,
			WorkItemID:        wi.ID,
			ResponsibleUserID: actorUID,
			ExecutionRunnerID: runnerID,
			SandboxID:         sandboxID,
			ScheduleJobID:     wi.Policy.ScheduleJobID,
		}
		if runnerID != "" {
			tc.ExecutionMode = domain.ExecutionModeRunner
		}
		run, err := h.engine.StartWithExecutionContext(wfID, wi.IntentMarkdown, rc, tc)
		if err != nil {
			return wi, nil, appliedRules, err
		}
		startedRun = &run
	}

	updated, err := h.repo.UpdateWorkItem(wi.ID, func(cur *domain.WorkItem) (bool, error) {
		if in.NextRound || cur.CurrentCandidateID != "" {
			cur.ActiveRound++
		}
		if cur.ActiveRound <= 0 {
			cur.ActiveRound = 1
		}
		if startedRun != nil {
			cur.ActiveRunID = startedRun.ID
		}
		if tool != "" {
			cur.Policy.ExecutorTool = tool
		}
		if wfID != "" {
			cur.Policy.WorkflowID = wfID
			if cur.Policy.SOPMode == "" || cur.Policy.SOPMode == "none" {
				cur.Policy.SOPMode = "attached"
			}
		}
		cur.Status = domain.WorkItemStatusActive
		cur.DeliveryStage = domain.DeliveryStageRunning
		cur.UpdatedBy = actorName
		return false, nil
	})
	if err != nil {
		return wi, startedRun, appliedRules, err
	}

	body := fmt.Sprintf("已发起第 %d 轮执行派发", updated.ActiveRound)
	if startedRun != nil {
		body += fmt.Sprintf("（Run `%s`）", startedRun.ID)
	}
	if strings.TrimSpace(in.Note) != "" {
		body += "\n\n" + strings.TrimSpace(in.Note)
	}
	_, updated, _ = h.repo.AppendWorkItemEntry(domain.WorkItemEntry{
		WorkItemID:   updated.ID,
		Kind:         domain.WorkItemEntryKindHandoff,
		AuthorUserID: actorUID,
		AuthorName:   actorName,
		BodyMarkdown: body,
		MetaJSON: string(adeMustJSON(map[string]any{
			"kind":             "dispatch",
			"round":            updated.ActiveRound,
			"runId":            updated.ActiveRunID,
			"tool":             tool,
			"targetDeviceId":   strings.TrimSpace(in.DeviceID),
			"requestId":        strings.TrimSpace(in.RequestID),
			"appliedRules":     appliedRules,
			"appliedRulesHash": rulesHash,
		})),
	})
	return updated, startedRun, appliedRules, nil
}

// POST /api/v1/work-items/:id/dispatch
func (h *workItemsHandlers) dispatch(c *gin.Context) {
	wi, ok := h.loadWorkItemForWrite(c)
	if !ok {
		return
	}
	var in dispatchWorkItemInput
	if c.Request.ContentLength > 0 {
		if !decodeLimit(c, &in, 256<<10) {
			return
		}
	}
	updated, run, appliedRules, err := h.dispatchWorkItemInternal(c, wi, in)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	defaultEventHub.publish("work_item_changed", updated.ProjectID, updated.ID)
	c.JSON(http.StatusOK, gin.H{
		"ok":               true,
		"workItem":         updated,
		"run":              run,
		"deviceOnline":     true,
		"appliedRules":     appliedRules,
		"appliedRulesHash": computeAppliedRulesHash(appliedRules),
	})
}

// POST /api/v1/work-items/:id/entries
func (h *workItemsHandlers) createEntry(c *gin.Context) {
	wi, ok := h.loadWorkItemForWrite(c)
	if !ok {
		return
	}
	var in struct {
		CandidateID   string `json:"candidateId"`
		ParentEntryID string `json:"parentEntryId"`
		Kind          string `json:"kind"`
		Stance        string `json:"stance"`
		BodyMarkdown  string `json:"bodyMarkdown"`
		MetaJSON      string `json:"metaJson"`
	}
	if !decodeLimit(c, &in, 1<<20) {
		return
	}
	kind := strings.TrimSpace(in.Kind)
	if kind == "" {
		kind = domain.WorkItemEntryKindComment
	}
	switch kind {
	case domain.WorkItemEntryKindComment,
		domain.WorkItemEntryKindDecision,
		domain.WorkItemEntryKindQuestion,
		domain.WorkItemEntryKindAudit,
		domain.WorkItemEntryKindHandoff:
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid entry kind: " + kind})
		return
	}
	if strings.TrimSpace(in.BodyMarkdown) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "bodyMarkdown is required"})
		return
	}
	_, actorUID, actorName := h.actorUser(c)
	entry, updatedWI, err := h.repo.AppendWorkItemEntry(domain.WorkItemEntry{
		WorkItemID:    wi.ID,
		CandidateID:   strings.TrimSpace(in.CandidateID),
		ParentEntryID: strings.TrimSpace(in.ParentEntryID),
		Kind:          kind,
		Stance:        strings.TrimSpace(in.Stance),
		AuthorUserID:  actorUID,
		AuthorName:    actorName,
		MetaJSON:      in.MetaJSON,
		BodyMarkdown:  in.BodyMarkdown,
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if kind == domain.WorkItemEntryKindDecision || strings.EqualFold(entry.Stance, "disagree") {
		h.autoDistillTasteFromText(updatedWI, entry.CandidateID, entry.BodyMarkdown, "decision")
	}
	defaultEventHub.publish("work_item_changed", updatedWI.ProjectID, updatedWI.ID)
	c.JSON(http.StatusCreated, gin.H{"ok": true, "entry": entry, "workItem": updatedWI})
}

// PATCH /api/v1/work-items/:id/entries/:entryId
func (h *workItemsHandlers) editEntry(c *gin.Context) {
	wi, ok := h.loadWorkItemForWrite(c)
	if !ok {
		return
	}
	entryID := strings.TrimSpace(c.Param("entryId"))
	var in struct {
		BodyMarkdown *string `json:"bodyMarkdown"`
		Stance       *string `json:"stance"`
		MetaJSON     *string `json:"metaJson"`
	}
	if !decodeLimit(c, &in, 1<<20) {
		return
	}
	updated, err := h.repo.UpdateWorkItemEntry(wi.ID, entryID, func(ent *domain.WorkItemEntry) error {
		if ent.Kind == domain.WorkItemEntryKindCandidate || ent.Kind == domain.WorkItemEntryKindReview || ent.Kind == domain.WorkItemEntryKindSignoff {
			return errors.New("immutable delivery entry cannot be edited")
		}
		if in.BodyMarkdown != nil {
			ent.BodyMarkdown = *in.BodyMarkdown
		}
		if in.Stance != nil {
			ent.Stance = strings.TrimSpace(*in.Stance)
		}
		if in.MetaJSON != nil {
			ent.MetaJSON = *in.MetaJSON
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, repo.ErrEntryNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "entry not found"})
			return
		}
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		return
	}
	defaultEventHub.publish("work_item_changed", wi.ProjectID, wi.ID)
	c.JSON(http.StatusOK, gin.H{"ok": true, "entry": updated})
}

// GET /api/v1/work-items/:id/candidates
func (h *workItemsHandlers) listCandidates(c *gin.Context) {
	wi, ok := h.loadWorkItemForRead(c)
	if !ok {
		return
	}
	cands, err := h.repo.ListCandidates(wi.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"candidates": cands, "currentCandidateId": wi.CurrentCandidateID})
}

type createCandidateInput struct {
	VersionLabel          string                 `json:"versionLabel"`
	Round                 int                    `json:"round"`
	RunID                 string                 `json:"runId"`
	WriterKind            string                 `json:"writerKind"`
	WriterID              string                 `json:"writerId"`
	WriterModel           string                 `json:"writerModel"`
	WriterFamily          string                 `json:"writerFamily"`
	RepositoryID          string                 `json:"repositoryId"`
	BaseBranch            string                 `json:"baseBranch"`
	BaselineCommitSHA     string                 `json:"baselineCommitSha"`
	CommitSHA             string                 `json:"commitSha"`
	TreeSHA               string                 `json:"treeSha"`
	KeyFileDigests        map[string]string      `json:"keyFileDigests"`
	ChangedFiles          []string               `json:"changedFiles"`
	SnapshotArchiveBase64 string                 `json:"snapshotArchiveBase64"`
	SnapshotArchiveSHA256 string                 `json:"snapshotArchiveSha256"`
	AppliedRules          []domain.CollabRuleRef `json:"appliedRules"`
	TargetEnv             string                 `json:"targetEnv"`
	VerificationStatus    string                 `json:"verificationStatus"`
	EvidenceSummary       string                 `json:"evidenceSummary"`
}

// POST /api/v1/work-items/:id/candidates
func (h *workItemsHandlers) createCandidate(c *gin.Context) {
	wi, ok := h.loadWorkItemForWrite(c)
	if !ok {
		return
	}
	var in createCandidateInput
	if !decodeLimit(c, &in, 64<<20) {
		return
	}
	baselineSHA := strings.TrimSpace(in.BaselineCommitSHA)
	if strings.HasPrefix(baselineSHA, "-") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "baselineCommitSha 不能以 - 开头"})
		return
	}
	commitSHA := strings.TrimSpace(in.CommitSHA)
	treeSHA := strings.TrimSpace(in.TreeSHA)
	if commitSHA == "" || treeSHA == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "commitSha and treeSha are required", "code": "invalid_tree_sha"})
		return
	}
	if !workItemHexSHARe.MatchString(commitSHA) || !workItemHexSHARe.MatchString(treeSHA) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "commitSha 和 treeSha 必须为合法 Git SHA", "code": "invalid_tree_sha"})
		return
	}
	for k := range in.KeyFileDigests {
		clean := filepath.ToSlash(strings.TrimSpace(k))
		if clean == ".webuddy-handoff.md" || clean == ".webuddy-tmh-mcp.json" || clean == ".git" || strings.HasPrefix(clean, ".git/") {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("非业务元数据不能混入 keyFileDigests: %s", clean)})
			return
		}
	}

	hasSnapshotArchive := strings.TrimSpace(in.SnapshotArchiveBase64) != ""
	repoID := nonEmptyStr(in.RepositoryID, wi.RepositoryID)
	if repoID != "" && h.repo != nil {
		if rp, rok := h.repo.Repository(repoID); rok && strings.TrimSpace(rp.LocalPath) != "" {
			if err := verifyGitTreeSHAInRepo(rp.LocalPath, commitSHA, treeSHA, hasSnapshotArchive); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "invalid_tree_sha"})
				return
			}
		}
	}

	candID := newADEID("cand_")
	var archPath, archSHA string
	if strings.TrimSpace(in.SnapshotArchiveBase64) != "" {
		rawArch, err := base64.StdEncoding.DecodeString(strings.TrimSpace(in.SnapshotArchiveBase64))
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("snapshotArchiveBase64 解码失败: %v", err)})
			return
		}
		if len(rawArch) > 64<<20 {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "snapshot archive exceeds 64MB"})
			return
		}
		computedSHA := computeSHA256Hex(rawArch)
		if wantSHA := strings.TrimSpace(in.SnapshotArchiveSHA256); wantSHA != "" && !strings.EqualFold(wantSHA, computedSHA) {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("snapshotArchiveSha256 mismatch: expected %s, got %s", wantSHA, computedSHA)})
			return
		}
		if err := validateBusinessArchiveTarGz(rawArch); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		dir := candidateSnapshotStorageDir(wi.ID, candID)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		archPath = filepath.Join(dir, "snapshot.tar.gz")
		if err := os.WriteFile(archPath, rawArch, 0o600); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		archSHA = computedSHA
	}

	_, _, actorName := h.actorUser(c)
	writerKind := nonEmptyStr(in.WriterKind, "human")
	writerID := nonEmptyStr(in.WriterID, actorName)
	if u, ok := h.requestUser(c.Request, true); ok && u != nil && writerKind == "human" && strings.TrimSpace(in.WriterID) == "" {
		writerID = nonEmptyStr(u.LoginName, actorName)
	}

	appliedRules := in.AppliedRules
	rulesHash := computeAppliedRulesHash(appliedRules)
	if len(appliedRules) == 0 {
		appliedRules, rulesHash = h.collectActiveAppliedRules(wi.ProjectID)
	}

	artifactsDigest := computeCandidateArtifactsDigest(treeSHA, in.KeyFileDigests, in.ChangedFiles)
	cand := domain.Candidate{
		ID:                    candID,
		WorkItemID:            wi.ID,
		VersionLabel:          strings.TrimSpace(in.VersionLabel),
		Round:                 in.Round,
		RunID:                 strings.TrimSpace(in.RunID),
		WriterKind:            writerKind,
		WriterID:              writerID,
		WriterModel:           strings.TrimSpace(in.WriterModel),
		WriterFamily:          strings.TrimSpace(in.WriterFamily),
		RepositoryID:          repoID,
		BaseBranch:            nonEmptyStr(in.BaseBranch, wi.BaseBranch),
		BaselineCommitSHA:     strings.TrimSpace(in.BaselineCommitSHA),
		CommitSHA:             commitSHA,
		TreeSHA:               treeSHA,
		ArtifactsDigest:       artifactsDigest,
		KeyFileDigests:        in.KeyFileDigests,
		ChangedFiles:          append([]string(nil), in.ChangedFiles...),
		SnapshotArchivePath:   archPath,
		SnapshotArchiveSHA256: archSHA,
		ContextVersion:        wi.ContextVersion,
		DecisionRevision:      wi.DecisionRevision,
		AppliedRules:          appliedRules,
		AppliedRulesHash:      rulesHash,
		TargetEnv:             nonEmptyStr(in.TargetEnv, domain.DeliveryEnvLocalSample),
		VerificationStatus:    nonEmptyStr(in.VerificationStatus, domain.VerificationUnverified),
		EvidenceSummary:       strings.TrimSpace(in.EvidenceSummary),
	}

	savedCand, updatedWI, dedup, err := h.repo.CreateCandidate(cand, true)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defaultEventHub.publish("candidate_changed", updatedWI.ProjectID, savedCand.ID)
	status := http.StatusCreated
	if dedup {
		status = http.StatusOK
	}
	c.JSON(status, gin.H{
		"ok":           true,
		"deduplicated": dedup,
		"candidate":    savedCand,
		"workItem":     updatedWI,
	})
}

// GET /api/v1/work-items/:id/candidates/:candId/snapshot
func (h *workItemsHandlers) downloadCandidateSnapshot(c *gin.Context) {
	wi, ok := h.loadWorkItemForRead(c)
	if !ok {
		return
	}
	candID := strings.TrimSpace(c.Param("candId"))
	cand, found, err := h.repo.GetCandidate(wi.ID, candID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "candidate not found"})
		return
	}
	archPath := resolveCandidateSnapshotPath(cand)
	if archPath == "" {
		c.JSON(http.StatusNotFound, gin.H{"error": "candidate snapshot archive not uploaded"})
		return
	}
	raw, err := os.ReadFile(archPath)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "failed to read candidate snapshot: " + err.Error()})
		return
	}
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Webuddy-Frozen-Commit", cand.CommitSHA)
	c.Header("X-Webuddy-Frozen-Tree", cand.TreeSHA)
	if cand.SnapshotArchiveSHA256 != "" {
		c.Header("X-Webuddy-Archive-Sha256", cand.SnapshotArchiveSHA256)
	}
	c.Data(http.StatusOK, "application/gzip", raw)
}

// ensureCandidateForSettledRun is called from Engine.OnRunSettled to idempotently
// produce at most one immutable Candidate per RunID when TelemetryContext.WorkItemID is set.
func (h *workItemsHandlers) ensureCandidateForSettledRun(settled domain.Run) {
	wiID := strings.TrimSpace(settled.ExecutionContext.WorkItemID)
	if wiID == "" || h.repo == nil {
		return
	}
	wi, ok, err := h.repo.GetWorkItem(wiID)
	if err != nil || !ok {
		return
	}
	if existing, exists, _ := h.repo.GetCandidateByRunID(settled.ID); exists && existing.ID != "" {
		return
	}

	var commitSHA, treeSHA, repoID, baseBranch string
	repoID = wi.RepositoryID
	baseBranch = wi.BaseBranch
	for _, rc := range settled.RepositoryContexts() {
		if repoID == "" && rc.RepositoryID != "" {
			repoID = rc.RepositoryID
		}
		if baseBranch == "" && rc.BaseBranch != "" {
			baseBranch = rc.BaseBranch
		}
	}
	if commitSHA == "" && workItemHexSHARe.MatchString(strings.TrimSpace(wi.HeadCommitSHA)) {
		commitSHA = strings.TrimSpace(wi.HeadCommitSHA)
	}

	// Inspect local repo or run artifacts to derive immutable TreeSHA and optional snapshot archive.
	if repoID != "" {
		if rp, rok := h.repo.Repository(repoID); rok && strings.TrimSpace(rp.LocalPath) != "" {
			if commitSHA != "" {
				if out, err := exec.Command("git", "-C", rp.LocalPath, "rev-parse", "--verify", commitSHA+"^{tree}").Output(); err == nil {
					treeSHA = strings.TrimSpace(string(out))
				}
			} else if out, err := exec.Command("git", "-C", rp.LocalPath, "rev-parse", "--verify", "HEAD").Output(); err == nil {
				commitSHA = strings.TrimSpace(string(out))
				if tout, terr := exec.Command("git", "-C", rp.LocalPath, "rev-parse", "--verify", commitSHA+"^{tree}").Output(); terr == nil {
					treeSHA = strings.TrimSpace(string(tout))
				}
			}
		}
	}

	keyDigests := map[string]string{}
	var changedFiles []string
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	tarHasFiles := false
	now := time.Now().UTC()
	for _, art := range settled.Artifacts {
		rel := filepath.ToSlash(strings.TrimSpace(nonEmptyStr(art.Path, art.Name)))
		if rel == "" || rel == "." || strings.HasPrefix(rel, "/") || strings.Contains(rel, "..") {
			continue
		}
		if rel == ".webuddy-handoff.md" || rel == ".webuddy-tmh-mcp.json" || rel == ".git" || strings.HasPrefix(rel, ".git/") {
			continue
		}
		content := []byte(art.Content)
		keyDigests[rel] = computeSHA256Hex(content)
		changedFiles = append(changedFiles, rel)
		if hdrErr := tw.WriteHeader(&tar.Header{
			Name:    rel,
			Mode:    0o644,
			Size:    int64(len(content)),
			ModTime: now,
		}); hdrErr == nil {
			_, _ = tw.Write(content)
			tarHasFiles = true
		}
	}
	_ = tw.Close()
	_ = gzw.Close()

	if commitSHA == "" {
		commitSHA = computeSHA256Hex([]byte("run:" + settled.ID))[:40]
	}
	if treeSHA == "" {
		treeSHA = computeCandidateArtifactsDigest("run:"+settled.ID, keyDigests, changedFiles)[:40]
	}

	candID := newADEID("cand_")
	var archPath, archSHA string
	if tarHasFiles && buf.Len() > 0 {
		dir := candidateSnapshotStorageDir(wi.ID, candID)
		if os.MkdirAll(dir, 0o755) == nil {
			archPath = filepath.Join(dir, "snapshot.tar.gz")
			if os.WriteFile(archPath, buf.Bytes(), 0o600) == nil {
				archSHA = computeSHA256Hex(buf.Bytes())
			} else {
				archPath = ""
			}
		}
	}

	verStatus := domain.VerificationPassed
	if settled.Status != "succeeded" {
		verStatus = domain.VerificationFailed
	}
	writerModel := ""
	writerFamily := ""
	for _, nr := range settled.Nodes {
		if nr != nil && strings.TrimSpace(nr.Model) != "" {
			writerModel = strings.TrimSpace(nr.Model)
			writerFamily = modelFamilyFromName(writerModel)
			break
		}
	}
	appliedRules, rulesHash := h.collectActiveAppliedRules(wi.ProjectID)
	cand := domain.Candidate{
		ID:                    candID,
		WorkItemID:            wi.ID,
		RunID:                 settled.ID,
		WriterKind:            "agent",
		WriterID:              nonEmptyStr(settled.ExecutionContext.ExecutorID, nonEmptyStr(settled.WorkflowID, "agent")),
		WriterModel:           writerModel,
		WriterFamily:          writerFamily,
		RepositoryID:          repoID,
		BaseBranch:            baseBranch,
		CommitSHA:             commitSHA,
		TreeSHA:               treeSHA,
		ArtifactsDigest:       computeCandidateArtifactsDigest(treeSHA, keyDigests, changedFiles),
		KeyFileDigests:        keyDigests,
		ChangedFiles:          changedFiles,
		SnapshotArchivePath:   archPath,
		SnapshotArchiveSHA256: archSHA,
		ContextVersion:        wi.ContextVersion,
		DecisionRevision:      wi.DecisionRevision,
		AppliedRules:          appliedRules,
		AppliedRulesHash:      rulesHash,
		TargetEnv:             domain.DeliveryEnvLocalSample,
		VerificationStatus:    verStatus,
		EvidenceSummary:       fmt.Sprintf("SOP Run %s settled with status=%s", settled.ID, settled.Status),
	}
	savedCand, _, dedup, err := h.repo.CreateCandidate(cand, true)
	if err == nil && !dedup {
		defaultEventHub.publish("candidate_changed", wi.ProjectID, savedCand.ID)
		if settled.Status != "succeeded" {
			h.autoDistillTasteFromText(wi, savedCand.ID, fmt.Sprintf("SOP 运行 %s 失败（%s），请核查验证规则与前置条件", settled.WorkflowSnapshot.Name, settled.Status), "run_failed")
		}
	}
}

func modelFamilyFromName(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.Contains(m, "claude"):
		return "anthropic"
	case strings.Contains(m, "gpt") || strings.Contains(m, "o1") || strings.Contains(m, "o3") || strings.Contains(m, "codex"):
		return "openai"
	case strings.Contains(m, "gemini"):
		return "google"
	case strings.Contains(m, "deepseek"):
		return "deepseek"
	case strings.Contains(m, "qwen"):
		return "qwen"
	case strings.Contains(m, "glm"):
		return "zhipu"
	default:
		if idx := strings.IndexAny(m, "-/"); idx > 0 {
			return m[:idx]
		}
		return m
	}
}

func adeShortSHA(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func adeMustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func newADEID(prefix string) string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}
