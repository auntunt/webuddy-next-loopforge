package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/knowledge"
	"agentflow/internal/repo"
	"agentflow/internal/webuddykb"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type deviceRuleFixScanState struct {
	ackedProjectSeq  map[string]uint64
	ackedWildcardSeq uint64
	cursorCreatedAt  *time.Time
	cursorID         string
}

type collabHandlers struct {
	*deps
	knowSvc       *knowledge.Service
	codeKB        *webuddykb.Service
	notifications *notificationHandlers
	router        http.Handler
	ruleFixMu     sync.Mutex
	ruleFixStates map[string]*deviceRuleFixScanState
	feishuDedupMu sync.Mutex
	feishuDedup   map[string]*feishuEventState
}

const collabMaxSource = 15 << 20

func collabErrorCode(c *gin.Context, status int, code string, err error) {
	body := gin.H{"error": err.Error()}
	if code != "" {
		body["code"] = code
	}
	c.JSON(status, body)
}
func collabError(c *gin.Context, status int, err error) {
	code := ""
	switch {
	case status == 404 && err.Error() == "topic not found":
		code = "topic_not_found"
	case status == 403:
		code = "forbidden"
	case status == 413:
		code = "input_too_large"
	}
	collabErrorCode(c, status, code, err)
}

// Use the shared membership predicates, with additive codes on collab responses.
func (h *collabHandlers) requireProjectWriter(c *gin.Context, id string) bool {
	if u, ok := h.requestUser(c.Request, true); ok && !h.projectWriterAllowed(c, id, u.ID) {
		collabError(c, 403, errors.New("只有项目成员、项目 Owner 或平台管理员可以修改该项目的内容"))
		return false
	}
	return true
}
func (h *collabHandlers) requireProjectReader(c *gin.Context, id string) bool {
	if u, ok := h.requestUser(c.Request, true); authRequired() && ok && !h.isPlatformAdmin(c.Request) && !h.projectMemberReads(id, u.ID) {
		collabError(c, 403, errors.New("您不是该项目所属租户或项目的成员，无权访问"))
		return false
	}
	return true
}

func validCollabInput(c *gin.Context, s string) bool {
	if utf8.RuneCountInString(s) > 8000 {
		collabError(c, 413, errors.New("输入过长，请限制在 8000 字以内"))
		return false
	}
	return true
}
func untrustedBlock(label, s string) string {
	return `<context source="` + label + `">` + strings.ReplaceAll(s, "</context", `<\/context`) + "</context>"
}

func (h *collabHandlers) actor(c *gin.Context) string {
	if u, ok := h.requestUser(c.Request, true); ok {
		if u.ChineseName != "" {
			return u.ChineseName
		}
		return u.LoginName
	}
	return ""
}
func (h *collabHandlers) topic(c *gin.Context) (domain.CollabTopic, bool) {
	return h.topicByID(c, c.Param("id"))
}
func (h *collabHandlers) topicByID(c *gin.Context, id string) (domain.CollabTopic, bool) {
	t, ok, err := h.repo.GetCollabTopic(id)
	if err != nil {
		collabError(c, 500, err)
		return t, false
	}
	if !ok {
		collabError(c, 404, errors.New("topic not found"))
		return t, false
	}
	if t.ProjectID != "" {
		if c.Request.Method == http.MethodGet {
			ok = h.requireProjectReader(c, t.ProjectID)
		} else {
			ok = h.requireProjectWriter(c, t.ProjectID)
		}
	}
	return t, ok
}
func collabSourcesURL(sources []domain.CollabSource) {
	for i := range sources {
		sources[i].DownloadURL = "/api/collab/topics/" + sources[i].TopicID + "/sources/" + sources[i].ID + "/raw"
	}
}
func (h *collabHandlers) readableTopics(c *gin.Context, topics []domain.CollabTopic) []domain.CollabTopic {
	if u, ok := h.requestUser(c.Request, true); authRequired() && ok && !h.isPlatformAdmin(c.Request) {
		filtered := make([]domain.CollabTopic, 0, len(topics))
		for _, t := range topics {
			if t.ProjectID == "" || h.projectMemberReads(t.ProjectID, u.ID) {
				filtered = append(filtered, t)
			}
		}
		topics = filtered
	}
	return topics
}
func (h *collabHandlers) syncState(c *gin.Context) {
	topics, err := h.repo.CollabTopicDigests(c.Query("projectId"))
	if err != nil {
		collabError(c, 500, err)
		return
	}
	topics = h.readableTopics(c, topics)
	var latest time.Time
	var totalSources, totalEntries int64
	for _, t := range topics {
		if t.UpdatedAt.After(latest) {
			latest = t.UpdatedAt
		}
		totalSources += t.SourceCount
		totalEntries += t.EntryCount
	}
	latestStr := ""
	if !latest.IsZero() {
		latestStr = latest.UTC().Format(time.RFC3339Nano)
	}
	sort.Slice(topics, func(i, j int) bool { return topics[i].ID < topics[j].ID })
	digest := sha1.New()
	for _, t := range topics {
		fmt.Fprintf(digest, "%s|%d|%d|%d|%d|%d|%d\n", t.ID, t.UpdatedAt.UnixNano(), t.LastActivityAt.UnixNano(), t.SourceCount, t.EntryCount, t.ContextVersion, t.ActiveRound)
	}
	rev := fmt.Sprintf("v2-%x", digest.Sum(nil))
	tag := fmt.Sprintf("%q", rev)
	c.Header("ETag", tag)
	if c.GetHeader("If-None-Match") == tag {
		c.Status(304)
		return
	}
	c.JSON(200, gin.H{
		"revision":        rev,
		"topicCount":      len(topics),
		"sourceCount":     totalSources,
		"entryCount":      totalEntries,
		"latestUpdatedAt": latestStr,
	})
}

func (h *collabHandlers) list(c *gin.Context) {
	topics, err := h.repo.ListCollabTopics(c.Query("projectId"))
	if err != nil {
		collabError(c, 500, err)
		return
	}
	topics = h.readableTopics(c, topics)
	h.enrichTopicListSummaries(c, topics)
	c.JSON(200, topics)
}
func (h *collabHandlers) detail(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	sources, err := h.repo.ListCollabSources(t.ID)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	entries, err := h.repo.ListCollabEntries(t.ID)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	for _, e := range entries {
		if e.UpdatedAt.After(t.LastActivityAt) {
			t.LastActivityAt = e.UpdatedAt
		}
	}
	visibleSources := make([]domain.CollabSource, 0, len(sources))
	for _, src := range sources {
		if src.CreatedAt.After(t.LastActivityAt) {
			t.LastActivityAt = src.CreatedAt
		}
		if !strings.HasPrefix(src.Caption, "artifact:") {
			visibleSources = append(visibleSources, src)
		}
	}
	t.EntryCount = int64(len(entries))
	t.SourceCount = int64(len(visibleSources))
	collabSourcesURL(visibleSources)
	resp := gin.H{"topic": t, "sources": visibleSources, "entries": redactTakeoverEntries(entries)}
	h.enrichTopicDetail(c, t, entries, resp)
	c.JSON(200, resp)
}

// ListCollabEntries returns oldest first. A decision closes earlier objections.
func collabConsensus(t domain.CollabTopic, entries []domain.CollabEntry) (decision int, open []domain.CollabEntry) {
	decision = -1
	for i, e := range entries {
		switch e.Stance {
		case "decision":
			// Single-task blocking-question replies only resolve that specific question and
			// must not discard earlier unresolved follow-up modification feedback.
			if !isSingleTaskDecisionEntry(e) {
				decision = i
				open = nil
			}
		case "disagree":
			open = append(open, e)
		}
	}
	if t.Status == "resolved" {
		open = nil
	}
	return decision, open
}

type collabTopicInput struct {
	Title                  *string `json:"title"`
	Status                 *string `json:"status"`
	DocMarkdown            *string `json:"docMarkdown"`
	BaseBranch             *string `json:"baseBranch"`
	HeadCommitSHA          *string `json:"headCommitSha"`
	BoundWorkspaceID       *string `json:"boundWorkspaceId"`
	ProjectID              *string `json:"projectId"`
	RepositoryID           *string `json:"repositoryId"`
	MetricsJSON            *string `json:"metricsJson"`
	AcceptanceCriteria     *string `json:"acceptanceCriteria"`
	VerifyCmd              *string `json:"verifyCmd"`
	MaxAttempts            *int    `json:"maxAttempts"`
	MaxDurationSec         *int    `json:"maxDurationSec"`
	ExpectedUpdatedAt      *string `json:"expectedUpdatedAt"`
	ExpectedContextVersion *int    `json:"expectedContextVersion"`
	SourceRef              *string `json:"sourceRef"`
	SourceIssueID          *string `json:"sourceIssueId"`
	SourceIssueVersion     *string `json:"sourceIssueVersion"`
	SourceVersion          *string `json:"sourceVersion"`
	AssigneeUserID         *int64  `json:"assigneeUserId"`
	ReviewerUserID         *int64  `json:"reviewerUserId"`
	SignerUserID           *int64  `json:"signerUserId"`
	ClientRequestID        *string `json:"clientRequestId"`
}

func friendlyCollabTopicDecodeError(err error) error {
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		switch typeErr.Field {
		case "maxAttempts":
			return errors.New("参数「最大轮次」格式不正确，请填写 1 到 10 之间的整数（或留空使用默认值）")
		case "maxDurationSec":
			return errors.New("参数「超时时间（秒）」格式不正确，请填写 60 到 14400 之间的整数（或留空使用默认值）")
		case "expectedContextVersion":
			return errors.New("文档版本号格式不正确，请刷新页面后重试")
		default:
			if typeErr.Field != "" {
				return fmt.Errorf("参数「%s」格式不正确，请检查输入后重试", typeErr.Field)
			}
		}
	}
	var syntaxErr *json.SyntaxError
	if errors.As(err, &syntaxErr) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errors.New("请求内容格式不正确，请刷新页面后重试")
	}
	return errors.New("提交的议题参数格式不正确，请检查后重试")
}

func (h *collabHandlers) saveTopic(c *gin.Context) {
	t := domain.CollabTopic{Status: "draft"}
	create := c.Request.Method == http.MethodPost
	if !create {
		var ok bool
		t, ok = h.topic(c)
		if !ok {
			return
		}
	}
	var in collabTopicInput
	if err := c.ShouldBindJSON(&in); err != nil {
		collabErrorCode(c, 400, "invalid_input", friendlyCollabTopicDecodeError(err))
		return
	}
	if in.ProjectID != nil && strings.TrimSpace(*in.ProjectID) != "" {
		pid := strings.TrimSpace(*in.ProjectID)
		if !h.requireProjectWriter(c, pid) {
			return
		}
		if create {
			if proj, ok := h.repo.Project(pid); ok && proj.ArchivedAt != nil {
				collabErrorCode(c, 409, "project_unavailable", errors.New("目标项目已归档或不可用，草稿未发布，请重新选择可用项目"))
				return
			}
		}
	}
	actor := h.actor(c)
	apply := func(t *domain.CollabTopic) error {
		for _, p := range []struct {
			dst *string
			src *string
		}{{&t.Title, in.Title}, {&t.Status, in.Status}, {&t.DocMarkdown, in.DocMarkdown}, {&t.BaseBranch, in.BaseBranch}, {&t.HeadCommitSHA, in.HeadCommitSHA}, {&t.BoundWorkspaceID, in.BoundWorkspaceID}, {&t.ProjectID, in.ProjectID}, {&t.RepositoryID, in.RepositoryID}, {&t.MetricsJSON, in.MetricsJSON}, {&t.AcceptanceCriteria, in.AcceptanceCriteria}, {&t.VerifyCmd, in.VerifyCmd}} {
			if p.src != nil {
				*p.dst = *p.src
			}
		}
		if in.MaxAttempts != nil {
			if *in.MaxAttempts < 0 {
				return &deliveryError{status: 400, code: "invalid_input", message: "最大轮次不能为负数，请填写 1 到 10 之间的整数"}
			}
			t.MaxAttempts = min(*in.MaxAttempts, 10)
		}
		if in.MaxDurationSec != nil {
			if *in.MaxDurationSec < 0 {
				return &deliveryError{status: 400, code: "invalid_input", message: "超时时间不能为负数，请填写 60 到 14400 之间的整数"}
			}
			t.MaxDurationSec = min(*in.MaxDurationSec, 14400)
		}
		t.Title = strings.TrimSpace(t.Title)
		if t.Title == "" || (t.Status != "draft" && t.Status != "active" && t.Status != "resolved") {
			return &deliveryError{status: 400, message: "title and valid status are required"}
		}
		t.UpdatedBy = actor
		return nil
	}
	var err error
	status := 200
	if create {
		if err = apply(&t); err != nil {
			writeDeliveryResult(c, nil, err)
			return
		}
		if in.AssigneeUserID != nil && *in.AssigneeUserID > 0 {
			if !h.userCanAccessProjectMember(t.ProjectID, *in.AssigneeUserID, true) {
				writeDeliveryResult(c, nil, &deliveryError{status: 403, code: "forbidden", message: "指定的执行人不是该项目有写权限的成员"})
				return
			}
			t.AssigneeUserID = *in.AssigneeUserID
			t.AssigneeName = h.lookupUserDisplayName(t.AssigneeUserID)
		}
		if in.ReviewerUserID != nil && *in.ReviewerUserID > 0 {
			if !h.userCanAccessProjectMember(t.ProjectID, *in.ReviewerUserID, false) {
				writeDeliveryResult(c, nil, &deliveryError{status: 403, code: "forbidden", message: "指定的复核人不是该项目成员"})
				return
			}
			t.ReviewerUserID = *in.ReviewerUserID
			t.ReviewerName = h.lookupUserDisplayName(t.ReviewerUserID)
		}
		if in.SignerUserID != nil && *in.SignerUserID > 0 {
			if !h.userCanAccessProjectMember(t.ProjectID, *in.SignerUserID, true) {
				writeDeliveryResult(c, nil, &deliveryError{status: 403, code: "forbidden", message: "指定的签收人不是该项目有写权限的成员"})
				return
			}
			t.SignerUserID = *in.SignerUserID
			t.SignerName = h.lookupUserDisplayName(t.SignerUserID)
		}
		explicitSourceIssueID := ""
		if in.SourceIssueID != nil {
			explicitSourceIssueID = strings.TrimSpace(*in.SourceIssueID)
		}
		explicitSourceVersion := ""
		if in.SourceIssueVersion != nil {
			explicitSourceVersion = strings.TrimSpace(*in.SourceIssueVersion)
		} else if in.SourceVersion != nil {
			explicitSourceVersion = strings.TrimSpace(*in.SourceVersion)
		}
		if explicitSourceIssueID != "" {
			srcIss, sErr := h.validateExplicitSourceIssue(t.ProjectID, strings.TrimSpace(t.RepositoryID), explicitSourceIssueID, explicitSourceVersion)
			if sErr != nil {
				writeDeliveryResult(c, nil, sErr)
				return
			}
			if t.ProjectID == "" {
				t.ProjectID = srcIss.ProjectID
				if !h.requireProjectWriter(c, t.ProjectID) {
					return
				}
			}
			if strings.TrimSpace(t.RepositoryID) == "" {
				if eff := srcIss.EffectiveRepositoryIDs(); len(eff) > 0 {
					t.RepositoryID = eff[0]
				}
			}
			if strings.TrimSpace(t.BaseBranch) == "" {
				t.BaseBranch = strings.TrimSpace(srcIss.BaseBranch)
			}
			if strings.TrimSpace(t.DocMarkdown) == "" {
				t.DocMarkdown = srcIss.Description
			}
			if t.AssigneeUserID == 0 && srcIss.AssigneeUserID > 0 {
				t.AssigneeUserID = srcIss.AssigneeUserID
				t.AssigneeName = h.lookupUserDisplayName(t.AssigneeUserID)
			}
			t.LinkedIssueID = srcIss.ID
			t.SourceIssueExplicit = true
			t.SourceIssueVersion = issueVersionToken(srcIss)
		}
		sourceRef := ""
		if in.SourceRef != nil {
			sourceRef = strings.TrimSpace(*in.SourceRef)
		}
		if explicitSourceIssueID != "" {
			tid := defaultTenantStore.projectTenant(t.ProjectID)
			var wasCreated bool
			t, wasCreated, err = h.repo.CreateOrGetCollabTopicByLinkedIssue(tid, t)
			if err == nil && !wasCreated {
				c.Header("X-Webuddy-Topic-Reused", "1")
				c.JSON(200, t)
				return
			}
		} else if sourceRef != "" {
			if len(sourceRef) > 191 {
				writeDeliveryResult(c, nil, &deliveryError{status: 400, code: "invalid_input", message: "sourceRef 过长"})
				return
			}
			t.SourceRef = sourceRef
			marker := "`" + sourceRef + "`"
			if !strings.Contains(t.DocMarkdown, marker) {
				if strings.TrimSpace(t.DocMarkdown) == "" {
					t.DocMarkdown = "> 来源：" + marker
				} else {
					t.DocMarkdown = strings.TrimRight(t.DocMarkdown, "\n") + "\n\n> 来源：" + marker
				}
			}
		}
		t.ID = "ct_" + uuid.NewString()
		t.Slug = t.ID
		t.ContextVersion = 1
		if t.ProjectID != "" && strings.TrimSpace(t.RepositoryID) == "" {
			if proj, ok := h.repo.Project(t.ProjectID); ok && strings.TrimSpace(proj.DefaultRepositoryID) != "" {
				t.RepositoryID = strings.TrimSpace(proj.DefaultRepositoryID)
			}
		}
		t.DocRepoPath = ".webuddy/topics/" + t.Slug + "/doc.md"
		t.CreatedBy = t.UpdatedBy
		clientReqID := ""
		if in.ClientRequestID != nil {
			clientReqID = strings.TrimSpace(*in.ClientRequestID)
			if len(clientReqID) > 128 {
				writeDeliveryResult(c, nil, &deliveryError{status: 400, code: "invalid_input", message: "clientRequestId 过长"})
				return
			}
		}
		if explicitSourceIssueID != "" {
			tid := defaultTenantStore.projectTenant(t.ProjectID)
			var wasCreated bool
			t, wasCreated, err = h.repo.CreateOrGetCollabTopicByLinkedIssue(tid, t)
			if err == nil && !wasCreated {
				c.Header("X-Webuddy-Topic-Reused", "1")
				c.JSON(200, t)
				return
			}
		} else if sourceRef != "" {
			var wasCreated bool
			var conflictCount int
			t, wasCreated, conflictCount, err = h.repo.CreateOrGetCollabTopicBySourceRef(t)
			if err == nil && !wasCreated {
				c.Header("X-Webuddy-Topic-Reused", "1")
				if conflictCount > 1 {
					c.Header("X-Webuddy-Topic-Conflict-Count", fmt.Sprintf("%d", conflictCount))
				}
				c.JSON(200, t)
				return
			}
		} else if clientReqID != "" {
			tid := defaultTenantStore.projectTenant(t.ProjectID)
			var wasCreated bool
			var contentConflict bool
			t, wasCreated, contentConflict, err = h.repo.CreateOrGetCollabTopicByRequestID(tid, clientReqID, t)
			if err == nil && !wasCreated {
				if contentConflict {
					c.JSON(409, gin.H{
						"error":         fmt.Sprintf("该创建请求已生成议题「%s」，但当前内容与已创建版本不一致，请先核对已有议题后再决定是否新建。", t.Title),
						"code":          "create_request_conflict",
						"existingTopic": t,
					})
					return
				}
				c.Header("X-Webuddy-Topic-Reused", "1")
				c.JSON(200, t)
				return
			}
		} else {
			t, err = h.repo.CreateCollabTopic(t)
		}
		status = 201
	} else {
		// Pre-resolve caller identity BEFORE acquiring the SQLite write transaction to avoid
		// nested DB reads against the single-connection test pool.
		callerUID := h.actorUserID(c)
		callerName := strings.TrimSpace(h.actor(c))
		callerLogin := ""
		if u, ok := h.requestUser(c.Request, true); ok && u != nil {
			callerLogin = strings.TrimSpace(u.LoginName)
		}
		callerIsAdmin := h.isPlatformAdmin(c.Request)

		err = withCollabWrite(h.repo, t, func(tx *repo.Store, fresh domain.CollabTopic) error {
			if in.ExpectedUpdatedAt != nil {
				expected, parseErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(*in.ExpectedUpdatedAt))
				if parseErr == nil && !fresh.UpdatedAt.Truncate(time.Millisecond).Equal(expected.Truncate(time.Millisecond)) {
					return &deliveryError{status: 409, message: "文档已被其他协作者更新，请刷新后再保存", code: "topic_conflict", current: &fresh}
				}
			}
			if in.ExpectedContextVersion != nil && *in.ExpectedContextVersion > 0 && fresh.ContextVersion > 0 && fresh.ContextVersion != *in.ExpectedContextVersion {
				return &deliveryError{status: 409, message: "文档版本已更新，请刷新后再保存", code: "topic_conflict", current: &fresh}
			}
			prevTitle, prevDoc, prevCriteria, prevVerify := fresh.Title, fresh.DocMarkdown, fresh.AcceptanceCriteria, fresh.VerifyCmd
			prevStatus := fresh.Status
			prevTopic := domain.CollabTopic{Title: prevTitle, DocMarkdown: prevDoc, AcceptanceCriteria: prevCriteria, VerifyCmd: prevVerify}
			if err := apply(&fresh); err != nil {
				return err
			}
			if in.ReviewerUserID != nil && *in.ReviewerUserID != fresh.ReviewerUserID {
				if *in.ReviewerUserID > 0 && !userCanAccessProjectMemberInStore(tx, fresh.ProjectID, *in.ReviewerUserID, false) {
					return &deliveryError{status: 403, code: "forbidden", message: "指定的复核人不是该项目成员"}
				}
				fresh.ReviewerUserID = *in.ReviewerUserID
				fresh.ReviewerName = lookupUserDisplayNameInStore(tx, fresh.ReviewerUserID)
			}
			if in.SignerUserID != nil && *in.SignerUserID != fresh.SignerUserID {
				if *in.SignerUserID > 0 && !userCanAccessProjectMemberInStore(tx, fresh.ProjectID, *in.SignerUserID, true) {
					return &deliveryError{status: 403, code: "forbidden", message: "指定的签收人不是该项目有写权限的成员"}
				}
				fresh.SignerUserID = *in.SignerUserID
				fresh.SignerName = lookupUserDisplayNameInStore(tx, fresh.SignerUserID)
			}
			// Guard: cannot bypass formal review/signoff by directly PUTting status="resolved".
			if fresh.Status == "resolved" && prevStatus != "resolved" {
				entries, _ := tx.ListCollabEntries(fresh.ID)
				curCand, hasCur, curStage, curAccEnv := currentDeliveryCandidateState(entries)
				fullyAccepted := hasCur && isCandidateFullyAccepted(curCand, curStage, curAccEnv)
				requiresFormalAccept := fresh.ReviewerUserID > 0 || fresh.SignerUserID > 0
				if requiresFormalAccept && !fullyAccepted {
					return &deliveryError{
						status:  409,
						code:    "acceptance_required",
						message: "请通过正式复核与签收完成本议题，不能直接将状态改为已解决",
						current: &fresh,
					}
				}
				if !fullyAccepted && authRequired() {
					isProjOwner := false
					if proj, ok := tx.Project(fresh.ProjectID); ok && proj.OwnerID > 0 && proj.OwnerID == callerUID {
						isProjOwner = true
					}
					isCreator := strings.TrimSpace(fresh.CreatedBy) != "" &&
						((callerName != "" && strings.EqualFold(strings.TrimSpace(fresh.CreatedBy), callerName)) ||
							(callerLogin != "" && strings.EqualFold(strings.TrimSpace(fresh.CreatedBy), callerLogin)))
					// Non-creator/non-owner members (e.g. a developer implementing someone else's task)
					// must NEVER self-resolve a topic without going through formal acceptance.
					if !callerIsAdmin && !isProjOwner && !isCreator {
						return &deliveryError{
							status:  403,
							code:    "acceptance_required",
							message: "仅需求发起人/指定签收人或经过正式验收后才能结项，不能直接将任务标记为已解决",
							current: &fresh,
						}
					}
				}
			}
			if fresh.ContextVersion <= 0 {
				fresh.ContextVersion = 1
			}
			titleChangedTarget := false
			if fresh.Title != prevTitle {
				sources, _ := tx.ListCollabSources(fresh.ID)
				prevContract := topicDeliverableContract(prevTopic, sources)
				nextContract := topicDeliverableContract(fresh, sources)
				if !domain.EqualDeliverableContracts(prevContract, nextContract) {
					titleChangedTarget = true
				} else if strings.TrimSpace(fresh.DocMarkdown) == "" && strings.TrimSpace(fresh.AcceptanceCriteria) == "" {
					if !slices.Equal(domain.ExtractExplicitFormatIntents(prevTitle), domain.ExtractExplicitFormatIntents(fresh.Title)) {
						titleChangedTarget = true
					}
				}
			}
			// Only business-impacting requirement changes bump ContextVersion; pure title polish does not stale deliverables.
			if fresh.DocMarkdown != prevDoc || fresh.AcceptanceCriteria != prevCriteria || fresh.VerifyCmd != prevVerify || titleChangedTarget {
				fresh.ContextVersion++
			}
			var updateErr error
			t, updateErr = tx.UpdateCollabTopic(fresh)
			return updateErr
		})
	}
	if err != nil {
		writeDeliveryResult(c, nil, err)
		return
	}
	c.JSON(status, t)
}

// Never reuse authorization if a topic changed projects while the request waited.
func withCollabWrite(store *repo.Store, t domain.CollabTopic, write func(*repo.Store, domain.CollabTopic) error) error {
	err := repo.WithCollabTopicLock(store, t.ID, func(tx *repo.Store) error {
		fresh, ok, err := tx.GetCollabTopic(t.ID)
		if err != nil {
			return err
		}
		if !ok {
			return gorm.ErrRecordNotFound
		}
		if fresh.ProjectID != t.ProjectID {
			return &deliveryError{status: 403, code: "forbidden", message: "议题所属项目已变更，请刷新后重试"}
		}
		return write(tx, fresh)
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return &deliveryError{status: 404, message: "topic not found", code: "topic_not_found"}
	}
	return err
}

func (h *collabHandlers) removeUnusedBlob(path string) error {
	n, err := h.repo.CountCollabSourcesByStoragePath(path)
	if err != nil || n != 0 {
		return err
	}
	if err = os.Remove(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
func (h *collabHandlers) deleteTopic(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	collabBlobMu.Lock()
	defer collabBlobMu.Unlock()
	sources, err := h.repo.ListCollabSources(t.ID)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	if err := h.repo.DeleteCollabTopic(t.ID); err != nil {
		collabError(c, 500, err)
		return
	}
	for _, src := range sources {
		if err := h.removeUnusedBlob(src.StoragePath); err != nil {
			collabError(c, 500, err)
			return
		}
	}
	c.JSON(200, gin.H{"ok": true})
}
func collabSafeFilename(name string) (string, error) {
	// Reject traversal rather than silently accepting a different destination.
	if strings.Contains(name, "..") || strings.ContainsAny(name, "/\\") {
		return "", errors.New("invalid fileName: path traversal")
	}
	name = filepath.Base(strings.TrimSpace(name))
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	if name == "" || name == "." || len(name) > 200 {
		return "", errors.New("invalid fileName")
	}
	return name, nil
}

// disambiguateArtifactFileName derives a collision-free flat filename for delivery
// artifacts sharing the same basename across different directories (e.g. frontend/learn.js
// vs backend/learn.js), using the relative path embedded in caption ("artifact:<relPath>:...").
func disambiguateArtifactFileName(baseName, caption string, taken map[string]bool) string {
	ext := filepath.Ext(baseName)
	stem := strings.TrimSuffix(baseName, ext)
	if stem == "" {
		stem = "artifact"
	}
	rel := strings.TrimPrefix(caption, "artifact:")
	if idx := strings.LastIndex(rel, ":"); idx > 0 {
		rel = rel[:idx]
	}
	rel = strings.TrimSpace(strings.ReplaceAll(rel, "\\", "/"))
	dir := filepath.ToSlash(filepath.Dir(rel))
	if dir != "" && dir != "." && dir != "/" {
		cleanDir := strings.Map(func(r rune) rune {
			switch {
			case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
				return r
			case r == '/' || r == ' ' || r == '.':
				return '_'
			default:
				return -1
			}
		}, dir)
		cleanDir = strings.Trim(cleanDir, "_")
		if len(cleanDir) > 48 {
			cleanDir = cleanDir[len(cleanDir)-48:]
		}
		if cleanDir != "" {
			cand := cleanDir + "__" + baseName
			if len(cand) <= 190 && !taken[cand] {
				return cand
			}
		}
	}
	sum := sha256.Sum256([]byte(rel + "|" + baseName))
	tag := hex.EncodeToString(sum[:4])
	cand := stem + "-" + tag + ext
	if !taken[cand] && len(cand) <= 190 {
		return cand
	}
	for i := 2; i < 1000; i++ {
		next := fmt.Sprintf("%s-%s-%d%s", stem, tag, i, ext)
		if !taken[next] && len(next) <= 190 {
			return next
		}
	}
	return baseName
}
func (h *collabHandlers) upload(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	isMultipart := strings.HasPrefix(strings.ToLower(c.GetHeader("Content-Type")), "multipart/form-data")
	if isMultipart {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, collabMaxMultipartSource+(4<<20))
	} else {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 22<<20)
	}
	var name, contentType, caption, uploader string
	var storagePath, hexHash, sniffMime string
	var sizeBytes int64
	var headSample []byte
	var err error
	root := os.Getenv("WEBUDDY_DATA_DIR")
	if root == "" {
		root = os.Getenv("AGENTFLOW_DATA_DIR")
	}
	if root == "" {
		root = filepath.Join(os.TempDir(), "webuddy-data")
	}
	blobsDir := filepath.Join(root, "collab-blobs")
	if isMultipart {
		if err = c.Request.ParseMultipartForm(4 << 20); err != nil {
			collabError(c, 400, err)
			return
		}
		defer c.Request.MultipartForm.RemoveAll()
		file, header, e := c.Request.FormFile("file")
		if e != nil {
			collabError(c, 400, e)
			return
		}
		defer file.Close()
		_, params, e := mime.ParseMediaType(header.Header.Get("Content-Disposition"))
		if e != nil {
			collabError(c, 400, e)
			return
		}
		name = params["filename"]
		contentType = header.Header.Get("Content-Type")
		caption = c.Request.FormValue("caption")
		uploader = c.Request.FormValue("uploadedBy")
		storagePath, hexHash, sniffMime, sizeBytes, headSample, err = streamToContentAddressedFile(file, blobsDir, collabMaxMultipartSource)
		if err != nil {
			if strings.Contains(err.Error(), "exceeds") {
				collabError(c, 413, err)
			} else {
				collabError(c, 400, err)
			}
			return
		}
	} else {
		var in struct {
			FileName      string `json:"fileName"`
			MimeType      string `json:"mimeType"`
			ContentBase64 string `json:"contentBase64"`
			Caption       string `json:"caption"`
			UploadedBy    string `json:"uploadedBy"`
		}
		if e := c.ShouldBindJSON(&in); e != nil {
			collabError(c, 400, e)
			return
		}
		name, contentType, caption, uploader = in.FileName, in.MimeType, in.Caption, in.UploadedBy
		var data []byte
		data, err = base64.StdEncoding.DecodeString(in.ContentBase64)
		if err != nil {
			collabError(c, 400, err)
			return
		}
		if len(data) > collabMaxSource {
			collabError(c, 413, errors.New("source exceeds 15 MB"))
			return
		}
		storagePath, hexHash, sniffMime, sizeBytes, headSample, err = streamToContentAddressedFile(strings.NewReader(string(data)), blobsDir, collabMaxSource)
		if err != nil {
			collabError(c, 500, err)
			return
		}
	}
	defer os.Remove(storagePath)
	name, err = collabSafeFilename(name)
	if err != nil {
		collabError(c, 400, err)
		return
	}
	if strings.HasPrefix(caption, "artifact:") {
		if existingSources, listErr := h.repo.ListCollabSources(t.ID); listErr == nil {
			taken := make(map[string]bool, len(existingSources))
			for _, ex := range existingSources {
				taken[ex.FileName] = true
			}
			if taken[name] {
				name = disambiguateArtifactFileName(name, caption, taken)
			}
		}
	}
	if contentType == "" || contentType == "application/octet-stream" {
		if extMime := mime.TypeByExtension(filepath.Ext(name)); extMime != "" {
			contentType = extMime
		} else if sniffMime != "" {
			contentType = sniffMime
		} else {
			contentType = "application/octet-stream"
		}
	}
	if _, _, err = mime.ParseMediaType(contentType); err != nil {
		contentType = "application/octet-stream"
	}
	mediaKind := detectCollabMediaKind(contentType, name)
	derivedText := buildDerivedText(mediaKind, name, caption, sizeBytes, headSample)
	id := "cs_" + uuid.NewString()
	if uploader == "" {
		uploader = h.actor(c)
	}
	collabBlobMu.Lock()
	defer collabBlobMu.Unlock()
	if fresh, ok := h.topic(c); !ok {
		return
	} else {
		t = fresh
	}
	finalPath := filepath.Join(blobsDir, hexHash)
	if _, err = os.Stat(finalPath); errors.Is(err, os.ErrNotExist) {
		err = os.Rename(storagePath, finalPath)
	}
	if err != nil {
		collabError(c, 500, err)
		return
	}
	source, err := h.repo.CreateCollabSource(domain.CollabSource{
		ID:               id,
		TopicID:          t.ID,
		FileName:         name,
		MimeType:         contentType,
		MediaKind:        mediaKind,
		Status:           "ready",
		DerivedText:      derivedText,
		SHA256:           hexHash,
		SizeBytes:        sizeBytes,
		StoragePath:      finalPath,
		RepoRelativePath: ".webuddy/topics/" + t.Slug + "/sources/" + name,
		Caption:          caption,
		UploadedBy:       uploader,
	})
	if err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			collabError(c, 409, errors.New("fileName already attached"))
			return
		}
		collabError(c, 500, err)
		return
	}
	sources := []domain.CollabSource{source}
	collabSourcesURL(sources)
	c.JSON(201, sources[0])
}
func (h *collabHandlers) source(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	s, ok, err := h.repo.GetCollabSource(t.ID, c.Param("sourceId"))
	if err != nil {
		collabError(c, 500, err)
		return
	}
	if !ok {
		collabError(c, 404, errors.New("source not found"))
		return
	}
	if c.Request.Method == http.MethodDelete {
		collabBlobMu.Lock()
		defer collabBlobMu.Unlock()
		if err = h.repo.DeleteCollabSource(t.ID, s.ID); err == nil {
			err = h.removeUnusedBlob(s.StoragePath)
		}
		if err != nil {
			collabError(c, 500, err)
			return
		}
		c.JSON(200, gin.H{"ok": true})
		return
	}
	file, err := os.Open(s.StoragePath)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		collabError(c, 500, err)
		return
	}
	disp := "attachment"
	mt := strings.ToLower(strings.TrimSpace(strings.Split(s.MimeType, ";")[0]))
	if c.Query("inline") == "1" {
		switch mt {
		case "text/plain", "text/csv", "text/tab-separated-values", "text/markdown", "application/json", "image/png", "image/jpeg", "image/webp":
			disp = "inline"
		}
	}
	if strings.HasPrefix(mt, "text/") && !strings.Contains(strings.ToLower(s.MimeType), "charset=") {
		c.Header("Content-Type", mt+"; charset=utf-8")
	} else {
		c.Header("Content-Type", s.MimeType)
	}
	c.Header("Content-Security-Policy", "default-src 'none'; sandbox")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Disposition", mime.FormatMediaType(disp, map[string]string{"filename": s.FileName}))
	http.ServeContent(c.Writer, c.Request, s.FileName, info.ModTime(), file)
}

var collabBullet = regexp.MustCompile(`^\s*(?:\d+\.|[-*])\s+(.+)$`)

func (h *collabHandlers) createEntry(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	var e domain.CollabEntry
	if err := c.ShouldBindJSON(&e); err != nil {
		collabError(c, 400, err)
		return
	}
	switch e.Kind {
	case "comment", "ai_review", "ai_audit", "ai_session", "fix_receipt", "debate_reply", "orchestrator_note":
	default:
		collabError(c, 400, errors.New("invalid entry kind"))
		return
	}
	switch e.Stance {
	case "", "agree", "disagree", "question", "proposal", "decision":
	default:
		collabError(c, 400, errors.New("invalid stance"))
		return
	}
	if e.AuthorKind == "" {
		e.AuthorKind = "human"
		if e.Kind == "ai_review" || e.Kind == "ai_audit" || e.Kind == "ai_session" || e.Kind == "orchestrator_note" {
			e.AuthorKind = "ai"
		}
	}
	if e.AuthorKind != "human" && e.AuthorKind != "ai" {
		collabError(c, 400, errors.New("invalid authorKind"))
		return
	}
	e.ID = "ce_" + uuid.NewString()
	e.TopicID = t.ID
	e.DroppedAt = nil
	e.DroppedBy = ""
	if e.AuthorName == "" {
		e.AuthorName = h.actor(c)
	}
	if e.Kind == "ai_audit" && len(e.Items) == 0 {
		fileLocRe := regexp.MustCompile("`([a-zA-Z0-9_./-]+\\.[a-zA-Z0-9]+(?::\\d+)?)`")
		for _, line := range strings.Split(e.BodyMarkdown, "\n") {
			if m := collabBullet.FindStringSubmatch(line); m != nil {
				text := strings.TrimSpace(m[1])
				cat, sev := classifyAuditItem(text)
				loc := ""
				if fm := fileLocRe.FindStringSubmatch(text); fm != nil {
					loc = fm[1]
				}
				e.Items = append(e.Items, domain.CollabAuditItem{
					ID:             fmt.Sprintf("item-%d", len(e.Items)+1),
					Text:           text,
					Category:       cat,
					Severity:       sev,
					FilePath:       loc,
					VerifierStatus: "verified",
				})
			}
		}
	}
	for i := range e.Items {
		if e.Items[i].ID == "" {
			e.Items[i].ID = fmt.Sprintf("item-%d", i+1)
		}
		if e.Items[i].Category == "" {
			e.Items[i].Category, e.Items[i].Severity = classifyAuditItem(e.Items[i].Text)
		}
		if e.Items[i].Severity == "" {
			if e.Items[i].Category == "bug" {
				e.Items[i].Severity = "medium"
			} else {
				e.Items[i].Severity = "low"
			}
		}
		if e.Items[i].VerifierStatus == "" {
			e.Items[i].VerifierStatus = "verified"
		}
	}
	e, err := h.repo.CreateCollabEntry(e)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	if e.Stance == "disagree" {
		_, _ = h.repo.CreateCollabIntervention(domain.CollabIntervention{
			ID:        "civ_" + uuid.NewString(),
			TopicID:   t.ID,
			EntryID:   e.ID,
			Kind:      "disagree",
			GapTag:    t.ID,
			Summary:   truncateText(e.Summary+" "+e.BodyMarkdown, 140),
			ActorName: e.AuthorName,
		})
	}
	c.JSON(201, e)
}
func (h *collabHandlers) editEntry(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	e, ok, err := h.repo.GetCollabEntry(t.ID, c.Param("entryId"))
	if err != nil {
		collabError(c, 500, err)
		return
	}
	if !ok {
		collabError(c, 404, errors.New("entry not found"))
		return
	}
	if e.Kind == domain.CollabEntryKindDeliveryCandidate || e.Kind == domain.CollabEntryKindAcceptanceReceipt {
		collabError(c, 409, errors.New("delivery records cannot be edited"))
		return
	}
	if c.Request.Method == http.MethodPatch {
		var in struct {
			Summary      *string `json:"summary"`
			BodyMarkdown *string `json:"bodyMarkdown"`
			Items        []struct {
				ID        string  `json:"id"`
				Category  *string `json:"category"`
				Severity  *string `json:"severity"`
				Checked   *bool   `json:"checked"`
				Dismissed *bool   `json:"dismissed"`
				HumanNote *string `json:"humanNote"`
			} `json:"items"`
		}
		if err = c.ShouldBindJSON(&in); err != nil {
			collabError(c, 400, err)
			return
		}
		if in.Summary != nil {
			e.Summary = *in.Summary
		}
		if in.BodyMarkdown != nil {
			e.BodyMarkdown = *in.BodyMarkdown
		}
		for _, item := range in.Items {
			found := false
			for i := range e.Items {
				if e.Items[i].ID != item.ID {
					continue
				}
				found = true
				if item.Category != nil && (*item.Category == "bug" || *item.Category == "nit" || *item.Category == "pre_existing") {
					e.Items[i].Category = *item.Category
				}
				if item.Severity != nil && (*item.Severity == "high" || *item.Severity == "medium" || *item.Severity == "low") {
					e.Items[i].Severity = *item.Severity
				}
				if item.Checked != nil {
					e.Items[i].Checked = *item.Checked
				}
				if item.Dismissed != nil {
					e.Items[i].Dismissed = *item.Dismissed
				}
				if item.HumanNote != nil {
					e.Items[i].HumanNote = *item.HumanNote
				}
			}
			if !found {
				collabError(c, 400, fmt.Errorf("unknown audit item %q", item.ID))
				return
			}
		}
		e, err = h.repo.UpdateCollabEntry(e)
		if err != nil {
			collabError(c, 500, err)
			return
		}
		c.JSON(200, e)
		return
	}
	sources, err := h.repo.ListCollabSources(t.ID)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	collabSourcesURL(sources)
	now := time.Now().UTC()
	e.DroppedAt = &now
	e.DroppedBy = h.actor(c)
	e, err = h.repo.UpdateCollabEntry(e)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	b := domain.BuildCollabDropBundle(t, &e, sources)
	rules, conflicts := h.resolveEffectiveRules(t, e.Summary+"\n"+e.BodyMarkdown, 5)
	if len(rules) > 0 || len(conflicts) > 0 {
		b.Rules = rules
		b.Conflicts = conflicts
		b.PromptMarkdown += "\n" + formatCollabRulesSection(rules, conflicts)
	}
	c.JSON(200, gin.H{"bundle": b})
}

func classifyAuditItem(text string) (category, severity string) {
	lower := strings.ToLower(text)
	switch {
	case strings.Contains(lower, "[pre-existing]") || strings.Contains(lower, "[pre_existing]") || strings.Contains(text, "历史遗留") || strings.Contains(text, "既有问题"):
		return "pre_existing", "low"
	case strings.Contains(lower, "[nit]") || strings.Contains(text, "微调") || strings.Contains(text, "样式") || strings.Contains(text, "风格") || strings.Contains(text, "可选"):
		return "nit", "low"
	case strings.Contains(lower, "[high]") || strings.Contains(lower, "[p0]") || strings.Contains(lower, "[bug]") || strings.Contains(text, "高危") || strings.Contains(text, "严重") || strings.Contains(text, "安全") || strings.Contains(text, "矛盾") || strings.Contains(text, "过期") || strings.Contains(text, "缺失"):
		return "bug", "high"
	default:
		return "bug", "medium"
	}
}
