package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type createWorkRequestInput struct {
	RequestID          string `json:"requestId"`
	ProjectID          string `json:"projectId"`
	RepositoryID       string `json:"repositoryId"`
	BaseBranch         string `json:"baseBranch"`
	Title              string `json:"title"`
	Description        string `json:"description"`
	AcceptanceCriteria string `json:"acceptanceCriteria"`
	AssigneeUserID     int64  `json:"assigneeUserId"`
	ReviewerUserID     int64  `json:"reviewerUserId"`
	SignerUserID       int64  `json:"signerUserId"`
	SourceIssueID      string `json:"sourceIssueId"`
	SourceVersion      string `json:"sourceVersion"`
	SourceIssueVersion string `json:"sourceIssueVersion"`
	PrivateNote        string `json:"privateNote"`
	RequestedTool      string `json:"requestedTool"`
	ToolExplicit       bool   `json:"toolExplicit"`
	OpenToTeam         bool   `json:"openToTeam"`
}

func formatIssueKey(store *repo.Store, iss domain.Issue) string {
	if iss.Number > 0 {
		if store != nil && iss.ProjectID != "" {
			if proj, ok := store.Project(iss.ProjectID); ok && strings.TrimSpace(proj.Key) != "" {
				return fmt.Sprintf("%s-%d", strings.ToUpper(strings.TrimSpace(proj.Key)), iss.Number)
			}
		}
		return fmt.Sprintf("#%d", iss.Number)
	}
	return iss.ID
}

func issueVersionToken(iss domain.Issue) string {
	if !iss.UpdatedAt.IsZero() {
		return iss.UpdatedAt.UTC().Format(time.RFC3339Nano)
	}
	if !iss.CreatedAt.IsZero() {
		return iss.CreatedAt.UTC().Format(time.RFC3339Nano)
	}
	return ""
}

func issueVersionMatches(iss domain.Issue, expected string) bool {
	want := strings.TrimSpace(expected)
	if want == "" {
		return true
	}
	cur := issueVersionToken(iss)
	if cur == want {
		return true
	}
	wantT, err1 := time.Parse(time.RFC3339Nano, want)
	curT, err2 := time.Parse(time.RFC3339Nano, cur)
	if err1 == nil && err2 == nil {
		return curT.Truncate(time.Millisecond).Equal(wantT.Truncate(time.Millisecond))
	}
	return false
}

func workRequestContentSHA256(in createWorkRequestInput, projectID, repoID, title, desc, criteria string, assigneeUID, reviewerUID, signerUID int64) string {
	parts := []string{
		strings.TrimSpace(projectID),
		strings.TrimSpace(repoID),
		strings.TrimSpace(in.BaseBranch),
		strings.TrimSpace(in.SourceIssueID),
		strings.TrimSpace(title),
		strings.TrimSpace(desc),
		strings.TrimSpace(criteria),
		strconv.FormatInt(assigneeUID, 10),
		strconv.FormatInt(reviewerUID, 10),
		strconv.FormatInt(signerUID, 10),
		strings.ToLower(strings.TrimSpace(in.RequestedTool)),
		strconv.FormatBool(in.ToolExplicit),
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func (h *collabHandlers) lookupUserDisplayName(uid int64) string {
	return lookupUserDisplayNameInStore(h.repo, uid)
}

func lookupUserDisplayNameInStore(store *repo.Store, uid int64) string {
	if uid <= 0 || store == nil {
		return ""
	}
	if u, ok := store.User(uid); ok {
		return nonEmptyStr(strings.TrimSpace(u.ChineseName), strings.TrimSpace(u.LoginName))
	}
	return ""
}

func (h *collabHandlers) userCanAccessProjectMember(projectID string, uid int64, write bool) bool {
	return userCanAccessProjectMemberInStore(h.repo, projectID, uid, write)
}

func userCanAccessProjectMemberInStore(store *repo.Store, projectID string, uid int64, write bool) bool {
	if uid <= 0 || projectID == "" || !authRequired() {
		return true
	}
	if store == nil {
		return false
	}
	d := deps{repo: store}
	if write {
		if d.projectMemberWrites(projectID, uid) {
			return true
		}
	} else {
		if d.projectMemberReads(projectID, uid) {
			return true
		}
	}
	if u, ok := store.User(uid); ok && strings.TrimSpace(u.LoginName) != "" && store.IsPlatformAdmin(u.LoginName) {
		return true
	}
	return false
}

// validateExplicitSourceIssue validates a structured sourceIssueId + optional
// sourceVersion against project membership, project boundary, repository match,
// and optimistic version currency. Never guesses by title or ID prefix.
func (h *collabHandlers) validateExplicitSourceIssue(projectID, repoID, sourceIssueID, sourceVersion string) (domain.Issue, *deliveryError) {
	sid := strings.TrimSpace(sourceIssueID)
	if sid == "" {
		return domain.Issue{}, nil
	}
	iss, found := h.repo.Issue(sid)
	if !found {
		return domain.Issue{}, &deliveryError{
			status:  404,
			code:    "source_issue_not_found",
			message: "关联的原需求不存在或已被删除，已停止处理，不会自动新建替代单",
		}
	}
	if projectID != "" && iss.ProjectID != "" && iss.ProjectID != projectID {
		return domain.Issue{}, &deliveryError{
			status:  409,
			code:    "source_issue_project_mismatch",
			message: "原需求不属于当前目标项目，已阻断跨项目关联",
			extra:   map[string]any{"sourceIssueProjectId": iss.ProjectID, "targetProjectId": projectID},
		}
	}
	if repoID != "" {
		effRepos := iss.EffectiveRepositoryIDs()
		if len(effRepos) > 0 {
			matched := false
			for _, rid := range effRepos {
				if rid == repoID {
					matched = true
					break
				}
			}
			if !matched {
				return domain.Issue{}, &deliveryError{
					status:  409,
					code:    "source_issue_repository_mismatch",
					message: "提交的仓库与原需求绑定的仓库不一致，请核对后再提交",
					extra:   map[string]any{"sourceIssueRepositoryIds": effRepos, "requestedRepositoryId": repoID},
				}
			}
		}
	}
	if strings.TrimSpace(sourceVersion) != "" && !issueVersionMatches(iss, sourceVersion) {
		return domain.Issue{}, &deliveryError{
			status:  409,
			code:    "source_issue_changed",
			message: "原需求内容已被其他人更新，请核对差异后再确认提交，避免覆盖最新内容",
			extra: map[string]any{
				"currentIssue":   iss,
				"currentVersion": issueVersionToken(iss),
				"expectedVersion": strings.TrimSpace(sourceVersion),
			},
		}
	}
	return iss, nil
}

// validateBoundIssueBeforeRunLocked ensures dispatchTopic / acceptTakeover
// resolve an explicit source issue cleanly before freezing context, never
// resurrecting a deleted explicit issue or crossing project boundaries.
func validateBoundIssueBeforeRunLocked(tx *repo.Store, fresh *domain.CollabTopic) *deliveryError {
	if fresh == nil || strings.TrimSpace(fresh.ProjectID) == "" {
		return nil
	}
	iid := strings.TrimSpace(fresh.LinkedIssueID)
	if iid != "" {
		iss, found := tx.Issue(iid)
		if !found {
			if fresh.SourceIssueExplicit {
				return &deliveryError{
					status:  409,
					code:    "linked_issue_missing",
					message: "关联的原需求已被删除，已停止执行，不会自动复活或另建需求单",
					current: fresh,
				}
			}
			// Legacy standalone topic that generated iss_ct_* on demand may still recreate via ensureLinkedIssue.
			return nil
		}
		if iss.ProjectID != "" && iss.ProjectID != fresh.ProjectID {
			return &deliveryError{
				status:  409,
				code:    "linked_issue_project_mismatch",
				message: "关联需求与当前议题所属项目不一致，已停止执行",
				current: fresh,
			}
		}
		return nil
	}
	if fresh.SourceIssueExplicit {
		return &deliveryError{
			status:  409,
			code:    "linked_issue_missing",
			message: "显式来源需求缺失，已停止执行",
			current: fresh,
		}
	}
	fresh.LinkedIssueID = "iss_" + fresh.ID
	return nil
}

func deriveWorkRequestTitle(title, description string) string {
	t := strings.TrimSpace(title)
	if t != "" {
		return t
	}
	desc := strings.TrimSpace(description)
	if desc == "" {
		return ""
	}
	// Take first non-empty line, split at natural sentence/clause boundary if long,
	// without mutating or truncating the full description stored in DocMarkdown/Description.
	firstLine := desc
	for _, line := range strings.Split(desc, "\n") {
		if s := strings.TrimSpace(line); s != "" {
			firstLine = s
			break
		}
	}
	for _, sep := range []string{"。", "；", ";", "\n"} {
		if idx := strings.Index(firstLine, sep); idx > 0 {
			cand := strings.TrimSpace(firstLine[:idx])
			if len([]rune(cand)) >= 4 {
				firstLine = cand
				break
			}
		}
	}
	runes := []rune(firstLine)
	if len(runes) > 64 {
		return strings.TrimSpace(string(runes[:64])) + "…"
	}
	return firstLine
}

// POST /api/collab/work-requests
// Idempotent, atomic creation of a single primary Issue + primary CollabTopic +
// optional TakeoverRequest (with 0 CLI execution before explicit takeover).
func (h *collabHandlers) createWorkRequest(c *gin.Context) {
	var in createWorkRequestInput
	if err := c.ShouldBindJSON(&in); err != nil {
		collabErrorCode(c, 400, "invalid_input", friendlyCollabTopicDecodeError(err))
		return
	}
	if !validCollabInput(c, in.Title) || !validCollabInput(c, in.Description) || !validCollabInput(c, in.AcceptanceCriteria) || !validCollabInput(c, in.PrivateNote) {
		return
	}
	projectID := strings.TrimSpace(in.ProjectID)
	sourceIssueID := strings.TrimSpace(in.SourceIssueID)
	sourceVersion := nonEmptyStr(strings.TrimSpace(in.SourceVersion), strings.TrimSpace(in.SourceIssueVersion))

	// If sourceIssueId is given and projectId omitted, resolve from source issue (after verifying permissions).
	if projectID == "" && sourceIssueID != "" {
		if src, ok := h.repo.Issue(sourceIssueID); ok {
			projectID = strings.TrimSpace(src.ProjectID)
		}
	}
	if projectID == "" {
		collabErrorCode(c, 400, "project_required", errors.New("请先明确目标项目后再提交"))
		return
	}
	if !h.requireProjectWriter(c, projectID) {
		return
	}
	proj, projOK := h.repo.Project(projectID)
	if !projOK {
		collabErrorCode(c, 404, "project_not_found", errors.New("目标项目不存在"))
		return
	}
	if proj.ArchivedAt != nil {
		collabErrorCode(c, 409, "project_unavailable", errors.New("目标项目已归档或不可用，草稿未发布，请重新选择可用项目"))
		return
	}

	reqTool := strings.ToLower(strings.TrimSpace(in.RequestedTool))
	if reqTool != "" && reqTool != "codex" && reqTool != "claude" {
		collabErrorCode(c, 400, "invalid_input", errors.New("requestedTool must be codex or claude"))
		return
	}
	toolExplicit := in.ToolExplicit && reqTool != ""

	repoID := strings.TrimSpace(in.RepositoryID)
	if repoID != "" {
		rObj, ok := h.repo.Repository(repoID)
		if !ok || rObj.ProjectID != projectID {
			collabErrorCode(c, 409, "repository_project_mismatch", errors.New("所选仓库不属于目标项目"))
			return
		}
	}

	var sourceIssue domain.Issue
	hasSourceIssue := false
	if sourceIssueID != "" {
		var sErr *deliveryError
		sourceIssue, sErr = h.validateExplicitSourceIssue(projectID, repoID, sourceIssueID, sourceVersion)
		if sErr != nil {
			writeDeliveryResult(c, nil, sErr)
			return
		}
		hasSourceIssue = true
		if repoID == "" {
			if eff := sourceIssue.EffectiveRepositoryIDs(); len(eff) > 0 {
				repoID = eff[0]
			}
		}
	}
	if repoID == "" {
		if strings.TrimSpace(proj.DefaultRepositoryID) != "" {
			repoID = strings.TrimSpace(proj.DefaultRepositoryID)
		} else {
			var projRepos []domain.Repository
			for _, r := range h.repo.Repositories() {
				if r.ProjectID == projectID {
					projRepos = append(projRepos, r)
				}
			}
			if len(projRepos) == 1 {
				repoID = projRepos[0].ID
			}
		}
	}
	baseBranch := strings.TrimSpace(in.BaseBranch)
	if baseBranch == "" && hasSourceIssue {
		baseBranch = strings.TrimSpace(sourceIssue.BaseBranch)
	}
	if baseBranch == "" && repoID != "" {
		if rObj, ok := h.repo.Repository(repoID); ok && strings.TrimSpace(rObj.DefaultBranch) != "" {
			baseBranch = strings.TrimSpace(rObj.DefaultBranch)
		}
	}

	description := strings.TrimSpace(in.Description)
	if description == "" && hasSourceIssue {
		description = strings.TrimSpace(sourceIssue.Description)
	}
	title := deriveWorkRequestTitle(in.Title, description)
	if title == "" && hasSourceIssue {
		title = strings.TrimSpace(sourceIssue.Title)
	}
	if title == "" {
		collabErrorCode(c, 400, "invalid_input", errors.New("请填写任务说明或标题"))
		return
	}
	if description == "" {
		description = title
	}
	criteria := strings.TrimSpace(in.AcceptanceCriteria)

	actor := nonEmptyStr(h.actor(c), "成员")
	actorUID := h.actorUserID(c)

	assigneeUID := in.AssigneeUserID
	if assigneeUID == 0 && hasSourceIssue && sourceIssue.AssigneeUserID > 0 && sourceIssue.AssigneeUserID != actorUID {
		assigneeUID = sourceIssue.AssigneeUserID
	}
	if assigneeUID > 0 && !h.userCanAccessProjectMember(projectID, assigneeUID, true) {
		collabErrorCode(c, 403, "forbidden", errors.New("指定的执行人不是该项目有写权限的成员"))
		return
	}
	assigneeName := h.lookupUserDisplayName(assigneeUID)

	reviewerUID := in.ReviewerUserID
	if reviewerUID > 0 {
		if !formalReviewCreationEnabled() {
			collabErrorCode(c, 403, "formal_review_disabled", errors.New("当前环境暂未开启新建正式复核入口（进行中的复核任务不受影响）"))
			return
		}
		if !h.userCanAccessProjectMember(projectID, reviewerUID, false) {
			collabErrorCode(c, 403, "forbidden", errors.New("指定的复核人不是该项目成员"))
			return
		}
	}
	reviewerName := h.lookupUserDisplayName(reviewerUID)

	signerUID := in.SignerUserID
	if signerUID <= 0 {
		signerUID = actorUID
	}
	if signerUID > 0 && !h.userCanAccessProjectMember(projectID, signerUID, true) {
		collabErrorCode(c, 403, "forbidden", errors.New("指定的签收人不是该项目有写权限的成员"))
		return
	}
	signerName := nonEmptyStr(h.lookupUserDisplayName(signerUID), actor)

	reqID := strings.TrimSpace(in.RequestID)
	if reqID == "" {
		reqID = "wr_" + uuid.NewString()
	}
	if len(reqID) > 128 {
		collabErrorCode(c, 400, "invalid_input", errors.New("requestId 过长"))
		return
	}

	tenantID := defaultTenantStore.projectTenant(projectID)
	contentHash := workRequestContentSHA256(in, projectID, repoID, title, description, criteria, assigneeUID, reviewerUID, signerUID)
	privNote := strings.TrimSpace(in.PrivateNote)

	var (
		outIssue    domain.Issue
		outTopic    domain.CollabTopic
		outTakeover *collabTakeoverRequest
		replayed    bool
		createdNew  bool
	)

	txErr := repo.WithStoreTransaction(h.repo, func(tx *repo.Store) error {
		// 1. Check idempotency ledger first.
		if rec, found, err := tx.FindCollabWorkRequest(tenantID, actorUID, projectID, reqID); err != nil {
			return err
		} else if found {
			if rec.ContentSHA256 != "" && rec.ContentSHA256 != contentHash {
				existingTopic, _, _ := tx.GetCollabTopic(rec.TopicID)
				return &deliveryError{
					status:  409,
					code:    "work_request_conflict",
					message: "该请求编号已创建过不同的工作交办，请核对已有任务后再决定是否新建",
					extra: map[string]any{
						"existingIssueId": rec.IssueID,
						"existingTopicId": rec.TopicID,
						"existingTopic":   existingTopic,
					},
				}
			}
			iss, _ := tx.Issue(rec.IssueID)
			top, _, _ := tx.GetCollabTopic(rec.TopicID)
			outIssue = iss
			outTopic = top
			if rec.TakeoverRequestID != "" {
				if entries, eErr := tx.ListCollabEntries(rec.TopicID); eErr == nil {
					if _, tr := latestTakeoverRequest(entries); tr != nil {
						outTakeover = redactedTakeoverCopy(tr)
					}
				}
			}
			replayed = true
			return nil
		}

		// 2. Resolve or create single primary Issue.
		if hasSourceIssue {
			freshIss, ok := tx.Issue(sourceIssue.ID)
			if !ok {
				return &deliveryError{status: 404, code: "source_issue_not_found", message: "关联的原需求不存在或已被删除"}
			}
			if sourceVersion != "" && !issueVersionMatches(freshIss, sourceVersion) {
				return &deliveryError{
					status:  409,
					code:    "source_issue_changed",
					message: "原需求已被更新，请核对差异后再提交",
					extra:   map[string]any{"currentIssue": freshIss, "currentVersion": issueVersionToken(freshIss)},
				}
			}
			outIssue = freshIss
			// Check if an authoritative primary topic is already bound to this issue.
			if existingTop, bound, err := tx.GetCollabTopicByIssueBinding(tenantID, projectID, outIssue.ID); err != nil {
				return err
			} else if bound {
				outTopic = existingTop
				if entries, eErr := tx.ListCollabEntries(outTopic.ID); eErr == nil {
					if _, tr := latestTakeoverRequest(entries); tr != nil {
						outTakeover = redactedTakeoverCopy(tr)
					}
				}
				trID := ""
				if outTakeover != nil {
					trID = outTakeover.ID
				}
				_ = tx.CreateCollabWorkRequestRecord(repo.CollabWorkRequestRecord{
					TenantID:          tenantID,
					CreatedByUserID:   actorUID,
					ProjectID:         projectID,
					RequestID:         reqID,
					IssueID:           outIssue.ID,
					TopicID:           outTopic.ID,
					TakeoverRequestID: trID,
					ContentSHA256:     contentHash,
				})
				replayed = true
				return nil
			}
		} else {
			newIss := domain.Issue{
				ID:             "iss_" + uuid.NewString(),
				ProjectID:      projectID,
				RepositoryID:   repoID,
				BaseBranch:     baseBranch,
				Title:          title,
				Description:    description,
				Status:         "todo",
				Kind:           "requirement",
				Priority:       "medium",
				SOPMode:        "none",
				AssigneeUserID: assigneeUID,
			}
			if newIss.AssigneeUserID == 0 {
				newIss.AssigneeUserID = actorUID
			}
			if err := tx.PutIssue(newIss); err != nil {
				return err
			}
			savedIss, ok := tx.Issue(newIss.ID)
			if !ok {
				return errors.New("failed to reload created issue")
			}
			outIssue = savedIss
		}

		// 3. Create single primary CollabTopic bound via collab_issue_bindings.
		topicID := "ct_" + uuid.NewString()
		topic := domain.CollabTopic{
			ID:                  topicID,
			Slug:                topicID,
			ProjectID:           projectID,
			RepositoryID:        repoID,
			LinkedIssueID:       outIssue.ID,
			SourceIssueExplicit: true,
			SourceIssueVersion:  issueVersionToken(outIssue),
			AssigneeUserID:      assigneeUID,
			AssigneeName:        assigneeName,
			ReviewerUserID:      reviewerUID,
			ReviewerName:        reviewerName,
			SignerUserID:        signerUID,
			SignerName:          signerName,
			Title:               title,
			Status:              "active",
			DocMarkdown:         description,
			BaseBranch:          baseBranch,
			AcceptanceCriteria:  criteria,
			ContextVersion:      1,
			DocRepoPath:         ".webuddy/topics/" + topicID + "/doc.md",
			CreatedBy:           actor,
			UpdatedBy:           actor,
		}
		createdTopic, err := tx.CreateCollabTopic(topic)
		if err != nil {
			return err
		}
		boundTopicID, existed, err := tx.BindCollabIssueTopic(tenantID, projectID, outIssue.ID, createdTopic.ID)
		if err != nil {
			return err
		}
		if existed && boundTopicID != createdTopic.ID {
			// Concurrent winner won the unique issue->topic binding; roll back this topic and return winner.
			return &deliveryError{status: 409, code: "concurrent_issue_binding", message: boundTopicID}
		}
		outTopic = createdTopic

		// 4. Create open takeover request when handing off to a colleague (or team pool),
		// with ZERO CLI execution until the colleague explicitly accepts takeover.
		needTakeover := (assigneeUID > 0 && assigneeUID != actorUID) || in.OpenToTeam
		takeoverReqID := ""
		if needTakeover {
			targetName := assigneeName
			if assigneeUID == 0 {
				targetName = "项目值班人（任意有权限同事）"
			} else if targetName == "" {
				targetName = fmt.Sprintf("成员#%d", assigneeUID)
			}
			tr := collabTakeoverRequest{
				ID:                "to_" + uuid.NewString(),
				RequestID:         "to_" + reqID,
				Status:            "open",
				RequestedBy:       actor,
				RequestedByUserID: actorUID,
				AssigneeUserID:    assigneeUID,
				AssigneeName:      targetName,
				Note:              "",
				TaskRequirement:   "",
				PrivateNote:       "",
				RequestedTool:     reqTool,
				ToolExplicit:      toolExplicit,
				CreatedAt:         time.Now().UTC().Format(time.RFC3339),
			}
			rawTR, mErr := json.Marshal(tr)
			if mErr != nil {
				return mErr
			}
			body := fmt.Sprintf("请求 **%s** 接手处理本工作项。", targetName)
			if reviewerName != "" {
				body += fmt.Sprintf("\n\n复核人：%s · 签收人：%s", reviewerName, signerName)
			}
			if criteria != "" {
				body += "\n\n验收条件：" + criteria
			}
			if _, eErr := tx.CreateCollabEntry(domain.CollabEntry{
				ID:           "ce_" + uuid.NewString(),
				TopicID:      outTopic.ID,
				Kind:         "takeover_request",
				AuthorKind:   "human",
				AuthorName:   actor,
				Summary:      fmt.Sprintf("请 %s 接手处理", targetName),
				BodyMarkdown: body,
				MetaJSON:     string(rawTR),
				Items:        []domain.CollabAuditItem{},
			}); eErr != nil {
				return eErr
			}
			if privNote != "" {
				if _, nErr := tx.UpsertCollabPrivateNote(domain.CollabPrivateNote{
					ID:              "cpn_" + uuid.NewString(),
					TopicID:         outTopic.ID,
					RequestID:       tr.ID,
					SenderUserID:    actorUID,
					RecipientUserID: assigneeUID,
					Body:            privNote,
				}); nErr != nil {
					return nErr
				}
			}
			takeoverReqID = tr.ID
			outTakeover = &tr
		}

		// 5. Persist idempotency ledger atomically in the same transaction.
		if err := tx.CreateCollabWorkRequestRecord(repo.CollabWorkRequestRecord{
			TenantID:          tenantID,
			CreatedByUserID:   actorUID,
			ProjectID:         projectID,
			RequestID:         reqID,
			IssueID:           outIssue.ID,
			TopicID:           outTopic.ID,
			TakeoverRequestID: takeoverReqID,
			ContentSHA256:     contentHash,
		}); err != nil {
			return err
		}
		createdNew = true
		return nil
	})

	if txErr != nil {
		// Handle concurrent winner for either work_request_id or source_issue_id cleanly.
		var de *deliveryError
		if errors.As(txErr, &de) && de.code == "concurrent_issue_binding" && hasSourceIssue {
			if existingTop, ok, err := h.repo.GetCollabTopicByIssueBinding(tenantID, projectID, sourceIssue.ID); err == nil && ok {
				iss, _ := h.repo.Issue(sourceIssue.ID)
				var tr *collabTakeoverRequest
				if entries, eErr := h.repo.ListCollabEntries(existingTop.ID); eErr == nil {
					if _, latest := latestTakeoverRequest(entries); latest != nil {
						tr = redactedTakeoverCopy(latest)
					}
				}
				trID := ""
				if tr != nil {
					trID = tr.ID
				}
				c.JSON(http.StatusOK, gin.H{
					"ok":                true,
					"replayed":          true,
					"issueId":           iss.ID,
					"issueKey":          formatIssueKey(h.repo, iss),
					"topicId":           existingTop.ID,
					"takeoverRequestId": trID,
					"issue":             iss,
					"topic":             existingTop,
					"takeoverRequest":   tr,
				})
				return
			}
		}
		if rec, found, err := h.repo.FindCollabWorkRequest(tenantID, actorUID, projectID, reqID); err == nil && found {
			if rec.ContentSHA256 != "" && rec.ContentSHA256 != contentHash {
				existingTopic, _, _ := h.repo.GetCollabTopic(rec.TopicID)
				writeDeliveryResult(c, nil, &deliveryError{
					status:  409,
					code:    "work_request_conflict",
					message: "该请求编号已创建过不同的工作交办，请核对已有任务后再决定是否新建",
					extra:   map[string]any{"existingIssueId": rec.IssueID, "existingTopicId": rec.TopicID, "existingTopic": existingTopic},
				})
				return
			}
			iss, _ := h.repo.Issue(rec.IssueID)
			top, _, _ := h.repo.GetCollabTopic(rec.TopicID)
			c.JSON(http.StatusOK, gin.H{
				"ok":                true,
				"replayed":          true,
				"issueId":           iss.ID,
				"issueKey":          formatIssueKey(h.repo, iss),
				"topicId":           top.ID,
				"takeoverRequestId": rec.TakeoverRequestID,
				"issue":             iss,
				"topic":             top,
			})
			return
		}
		writeDeliveryResult(c, nil, txErr)
		return
	}

	// Post-commit events & deduplicated notifications (never inside transaction, never leak privateNote).
	if createdNew && !replayed {
		defaultEventHub.publish("issue_changed", projectID, outIssue.ID)
		defaultEventHub.publish("collab_changed", projectID, outTopic.ID)
		if outTakeover != nil {
			notifyMsg := fmt.Sprintf("【待接手】%s — %s 请 %s 接手处理", outTopic.Title, outTakeover.RequestedBy, outTakeover.AssigneeName)
			_, _ = h.enqueueCollabNotification(outTopic, "takeover:"+outTakeover.ID, "waiting", notifyMsg)
		}
	}

	status := http.StatusCreated
	if replayed {
		status = http.StatusOK
	}
	trID := ""
	if outTakeover != nil {
		trID = outTakeover.ID
	}
	c.JSON(status, gin.H{
		"ok":                true,
		"replayed":          replayed,
		"issueId":           outIssue.ID,
		"issueKey":          formatIssueKey(h.repo, outIssue),
		"topicId":           outTopic.ID,
		"takeoverRequestId": trID,
		"issue":             outIssue,
		"topic":             outTopic,
		"takeoverRequest":   outTakeover,
	})
}
