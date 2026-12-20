package httpapi

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"

	"agentflow/internal/domain"

	"github.com/gin-gonic/gin"
)

var assistantGroupNoteMu sync.Mutex

func newShareToken() string {
	var buf [16]byte
	_, _ = rand.Read(buf[:])
	return "shr_" + hex.EncodeToString(buf[:])
}

func appendUniqueParticipant(list []domain.AssistantParticipant, id int64, name string) []domain.AssistantParticipant {
	if id <= 0 {
		return list
	}
	for i := range list {
		if list[i].ID == id {
			if list[i].Name == "" && name != "" {
				list[i].Name = name
			}
			return list
		}
	}
	return append(list, domain.AssistantParticipant{ID: id, Name: name})
}

// PUT /api/assistant/sessions/:id/group
// Updates group collaboration settings: groupMode, mentionOnly, invitedUserIds,
// and read-only shareLinkAction ("create" | "revoke").
func (h *assistantHandlers) updateSessionGroup(c *gin.Context) {
	current, ok := h.requestUser(c.Request, true)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	ownerID, _, err := h.conversationScope(c, id, "", "", current.ID)
	if err != nil {
		c.JSON(http.StatusForbidden, gin.H{"error": err.Error()})
		return
	}
	item, loadErr := loadAssistantConversation(h.repo, ownerID, id)
	if loadErr != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "对话不存在"})
		return
	}
	var body struct {
		GroupMode       *bool   `json:"groupMode"`
		MentionOnly     *bool   `json:"mentionOnly"`
		ProjectID       string  `json:"projectId"`
		InvitedUserIDs  []int64 `json:"invitedUserIds"`
		UpdateInvited   bool    `json:"updateInvited"`
		ShareLinkAction string  `json:"shareLinkAction"` // "create" | "revoke" | ""
	}
	if !decodeLimit(c, &body, 64<<10) {
		return
	}
	if body.ProjectID != "" && item.ProjectID == "" {
		if !h.workbenchProjectAllowed(c, body.ProjectID, current.ID) {
			c.JSON(http.StatusForbidden, gin.H{"error": "无权绑定此项目"})
			return
		}
		item.ProjectID = strings.TrimSpace(body.ProjectID)
	}
	if body.GroupMode != nil {
		if *body.GroupMode && strings.TrimSpace(item.ProjectID) == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请先绑定一个项目，再开启项目协作群组"})
			return
		}
		item.GroupMode = *body.GroupMode
		if item.GroupMode {
			item.Participants = appendUniqueParticipant(item.Participants, current.ID, current.LoginName)
		}
	}
	if body.MentionOnly != nil {
		item.MentionOnly = *body.MentionOnly
	}
	if body.UpdateInvited || body.InvitedUserIDs != nil {
		seen := map[int64]bool{}
		clean := make([]int64, 0, len(body.InvitedUserIDs))
		for _, uid := range body.InvitedUserIDs {
			if uid > 0 && !seen[uid] {
				seen[uid] = true
				clean = append(clean, uid)
				if u, exists := h.repo.User(uid); exists {
					item.Participants = appendUniqueParticipant(item.Participants, u.ID, u.LoginName)
				}
			}
		}
		item.InvitedUserIDs = clean
	}
	switch strings.ToLower(strings.TrimSpace(body.ShareLinkAction)) {
	case "create":
		if strings.TrimSpace(item.ShareToken) == "" {
			item.ShareToken = newShareToken()
		}
	case "revoke":
		item.ShareToken = ""
	}
	item.UpdatedAt = time.Now().UTC()
	if err := saveAssistantConversation(h.repo, ownerID, item); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "保存群组设置失败"})
		return
	}
	saved, _ := loadAssistantConversation(h.repo, ownerID, id)
	c.JSON(http.StatusOK, decorateRunSessionView(h.repo, saved))
}

// POST /api/assistant/sessions/:id/note
// Posts a human-to-human discussion message inside a group conversation without
// triggering AI execution (used when mentionOnly is enabled or human clicks "仅讨论").
func (h *assistantHandlers) postGroupNote(c *gin.Context) {
	current, ok := h.requestUser(c.Request, true)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	ownerID, _, err := h.conversationScope(c, id, "", "", current.ID)
	if err != nil {
		c.JSON(http.StatusForbidden, gin.H{"error": err.Error()})
		return
	}
	var body struct {
		Content     string                       `json:"content"`
		Attachments []domain.AssistantAttachment `json:"attachments,omitempty"`
		References  []domain.AssistantReference  `json:"references,omitempty"`
	}
	if !decodeLimit(c, &body, 256<<10) {
		return
	}
	text := strings.TrimSpace(body.Content)
	if text == "" && len(body.Attachments) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请输入讨论内容或添加附件"})
		return
	}
	assistantGroupNoteMu.Lock()
	item, loadErr := loadAssistantConversation(h.repo, ownerID, id)
	if loadErr != nil {
		assistantGroupNoteMu.Unlock()
		c.JSON(http.StatusNotFound, gin.H{"error": "对话不存在"})
		return
	}
	now := time.Now().UTC()
	msg := domain.AssistantMessage{
		Role:        "user",
		Content:     text,
		Attachments: body.Attachments,
		References:  body.References,
		AuthorID:    current.ID,
		AuthorName:  current.LoginName,
		CreatedAt:   now,
	}
	item.Messages = append(item.Messages, msg)
	item.Participants = appendUniqueParticipant(item.Participants, current.ID, current.LoginName)
	if (strings.TrimSpace(item.Title) == "" || item.Title == "新对话") && text != "" {
		item.Title = truncateRunes(text, 28)
	}
	item.UpdatedAt = now
	saveErr := saveAssistantConversation(h.repo, ownerID, item)
	assistantGroupNoteMu.Unlock()
	if saveErr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "发送讨论消息失败"})
		return
	}
	defaultEventHub.publish("group_message", item.ProjectID, item.ID)
	saved, _ := loadAssistantConversation(h.repo, ownerID, id)
	c.JSON(http.StatusOK, decorateRunSessionView(h.repo, saved))
}

// POST /api/assistant/sessions/:id/split
// Splits a sub-topic conversation from any message index (user or assistant),
// optionally as a new project group or private thread, and records a clickable
// child branch card on the parent conversation.
func (h *assistantHandlers) splitSessionTopic(c *gin.Context) {
	current, ok := h.requestUser(c.Request, true)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	ownerID, _, err := h.conversationScope(c, id, "", "", current.ID)
	if err != nil {
		c.JSON(http.StatusForbidden, gin.H{"error": err.Error()})
		return
	}
	source, loadErr := loadAssistantConversation(h.repo, ownerID, id)
	if loadErr != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "原会话不存在"})
		return
	}
	var body struct {
		MessageIndex int    `json:"messageIndex"`
		Title        string `json:"title"`
		AsGroup      bool   `json:"asGroup"`
		MentionOnly  bool   `json:"mentionOnly"`
	}
	if !decodeLimit(c, &body, 32<<10) {
		return
	}
	if body.MessageIndex < 0 || body.MessageIndex >= len(source.Messages) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "消息索引超出范围"})
		return
	}
	now := time.Now().UTC()
	prefix := append([]domain.AssistantMessage(nil), source.Messages[:body.MessageIndex+1]...)
	title := strings.TrimSpace(body.Title)
	if title == "" {
		snippet := strings.TrimSpace(source.Messages[body.MessageIndex].Content)
		if snippet == "" {
			snippet = source.Title
		}
		title = "子话题 · " + truncateRunes(snippet, 24)
	}
	projectID := source.ProjectID
	if !body.AsGroup {
		// Splitting into a personal thread keeps project context if present,
		// while marking groupMode=false so it is clearly distinguished.
	}
	branchID := newAssistantSessionID()
	rootID := source.RootSessionID
	if rootID == "" {
		rootID = source.ID
	}
	branchExec := source.ExecutionTarget
	if branchExec == nil {
		branchExec = h.defaultGroupExecutionTarget(current.ID)
	}
	branch := domain.AssistantSession{
		ID:               branchID,
		UserID:           current.ID,
		ProjectID:        projectID,
		IssueID:          source.IssueID,
		Title:            title,
		TitleEdited:      true,
		Model:            source.Model,
		Effort:           source.Effort,
		Executor:         h.forkExecutor(c, source, current.ID),
		ExecutionTarget:  branchExec,
		Messages:         prefix,
		GroupMode:        body.AsGroup && projectID != "",
		MentionOnly:      body.AsGroup && body.MentionOnly,
		ParentSessionID:  source.ID,
		RootSessionID:    rootID,
		ForkMessageIndex: body.MessageIndex,
		Participants:     []domain.AssistantParticipant{{ID: current.ID, Name: current.LoginName}},
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if err := saveAssistantConversation(h.repo, current.ID, branch); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "创建子话题失败"})
		return
	}

	// Record clickable child branch card on the parent conversation
	link := domain.AssistantBranchLink{
		SessionID:        branchID,
		Title:            title,
		FromMessageIndex: body.MessageIndex,
		GroupMode:        branch.GroupMode,
		CreatedBy:        current.LoginName,
		CreatedAt:        now,
	}
	source.ChildBranches = append(source.ChildBranches, link)
	source.UpdatedAt = now
	_ = saveAssistantConversation(h.repo, ownerID, source)

	savedBranch, _ := loadAssistantConversation(h.repo, current.ID, branchID)
	savedParent, _ := loadAssistantConversation(h.repo, ownerID, source.ID)
	c.JSON(http.StatusCreated, gin.H{
		"branch": decorateRunSessionView(h.repo, savedBranch),
		"parent": decorateRunSessionView(h.repo, savedParent),
		"link":   link,
	})
}

// GET /api/assistant/shared/:token
// Returns a read-only snapshot of a conversation shared via ShareToken.
func (h *assistantHandlers) sharedSessionByToken(c *gin.Context) {
	token := strings.TrimSpace(c.Param("token"))
	item, ok := h.repo.AssistantSessionByShareToken(token)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "分享链接无效或已被撤销"})
		return
	}
	// Strip the token itself from the public payload and mark readOnly=true
	item.ShareToken = ""
	projectName := ""
	if item.ProjectID != "" {
		if proj, exists := h.repo.Project(item.ProjectID); exists {
			projectName = proj.Name
		}
	}
	c.JSON(http.StatusOK, readOnlyConversation{
		AssistantSession: item,
		ReadOnly:         true,
		ProjectName:      projectName,
	})
}

// POST /api/assistant/groups
// Creates a standalone project collaboration group room directly from the
// Workbench sidebar so teammates + AI can jump in immediately.
func (h *assistantHandlers) createGroupSession(c *gin.Context) {
	current, ok := h.requestUser(c.Request, true)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return
	}
	var body struct {
		ProjectID      string  `json:"projectId"`
		Title          string  `json:"title"`
		MentionOnly    *bool   `json:"mentionOnly"`
		InvitedUserIDs []int64 `json:"invitedUserIds"`
	}
	if !decodeLimit(c, &body, 32<<10) {
		return
	}
	projectID := strings.TrimSpace(body.ProjectID)
	if projectID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请先选择群组所属项目"})
		return
	}
	if !h.workbenchProjectAllowed(c, projectID, current.ID) {
		c.JSON(http.StatusForbidden, gin.H{"error": "无权在该项目下创建协作群"})
		return
	}
	title := strings.TrimSpace(body.Title)
	if title == "" {
		projName := projectID
		if p, exists := h.repo.Project(projectID); exists && strings.TrimSpace(p.Name) != "" {
			projName = strings.TrimSpace(p.Name)
		}
		title = projName + " 协作群"
	}
	mentionOnly := true
	if body.MentionOnly != nil {
		mentionOnly = *body.MentionOnly
	}
	participants := []domain.AssistantParticipant{{ID: current.ID, Name: current.LoginName}}
	seen := map[int64]bool{current.ID: true}
	invited := make([]int64, 0, len(body.InvitedUserIDs))
	for _, uid := range body.InvitedUserIDs {
		if uid > 0 && !seen[uid] {
			seen[uid] = true
			invited = append(invited, uid)
			if u, exists := h.repo.User(uid); exists {
				participants = appendUniqueParticipant(participants, u.ID, u.LoginName)
			}
		}
	}
	now := time.Now().UTC()
	intro := "已创建项目协作群「" + title + "」。\n\n团队成员可直接在本群讨论；需要 AI 查代码、改代码或跑验证时，在消息中写 `@Webuddy` 或点击「@AI 执行」。"
	sess := domain.AssistantSession{
		ID:              newAssistantSessionID(),
		UserID:          current.ID,
		ProjectID:       projectID,
		Title:           title,
		TitleEdited:     true,
		GroupMode:       true,
		MentionOnly:     mentionOnly,
		InvitedUserIDs:  invited,
		Participants:    participants,
		ExecutionTarget: h.defaultGroupExecutionTarget(current.ID),
		Messages: []domain.AssistantMessage{
			{
				Role:        "assistant",
				Content:     intro,
				SpeakerName: "Webuddy 协作群",
				CreatedAt:   now,
			},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := saveAssistantConversation(h.repo, current.ID, sess); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "创建协作群失败"})
		return
	}
	saved, _ := loadAssistantConversation(h.repo, current.ID, sess.ID)
	c.JSON(http.StatusCreated, decorateRunSessionView(h.repo, saved))
}

// POST /api/issues/:id/group-session
// Idempotently finds or creates a dedicated project collaboration group room
// bound to the given Issue so teammates + AI can discuss & execute in one window.
func (h *assistantHandlers) ensureIssueGroupSession(c *gin.Context) {
	current, ok := h.requestUser(c.Request, true)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return
	}
	issueID := strings.TrimSpace(c.Param("id"))
	issue, exists := h.repo.Issue(issueID)
	if !exists {
		c.JSON(http.StatusNotFound, gin.H{"error": "需求不存在"})
		return
	}
	if issue.ProjectID != "" && !h.workbenchProjectAllowed(c, issue.ProjectID, current.ID) {
		c.JSON(http.StatusForbidden, gin.H{"error": "无权访问该项目的需求协作群"})
		return
	}
	// Collect known project participants from the issue and its primary linked topic
	// (strictly within the same project; NEVER expand project visibility or copy private notes).
	extraParticipantIDs := []int64{current.ID}
	if issue.AssigneeUserID > 0 {
		extraParticipantIDs = append(extraParticipantIDs, issue.AssigneeUserID)
	}
	if issue.ProjectID != "" {
		tid := defaultTenantStore.projectTenant(issue.ProjectID)
		if top, ok, err := h.repo.GetCollabTopicByIssueBinding(tid, issue.ProjectID, issue.ID); err == nil && ok {
			if top.AssigneeUserID > 0 {
				extraParticipantIDs = append(extraParticipantIDs, top.AssigneeUserID)
			}
			if top.ReviewerUserID > 0 {
				extraParticipantIDs = append(extraParticipantIDs, top.ReviewerUserID)
			}
			if top.SignerUserID > 0 {
				extraParticipantIDs = append(extraParticipantIDs, top.SignerUserID)
			}
		}
	}
	now := time.Now().UTC()
	// Precompute candidate session payload outside the DB transaction so SQLite's
	// single-connection pool cannot deadlock on nested repo reads inside tx.
	title := "需求群 · " + truncateRunes(strings.TrimSpace(issue.Title), 28)
	intro := "已为需求「" + strings.TrimSpace(issue.Title) + "」创建项目协作群组。"
	if desc := strings.TrimSpace(issue.Description); desc != "" {
		intro += "\n\n需求说明：" + truncateRunes(desc, 360)
	}
	intro += "\n\n协作提示：团队成员可直接在群内讨论；需要 AI 查代码、改代码或跑验证时，在消息中写 `@Webuddy` 或点击「@AI 执行」。"
	parts := []domain.AssistantParticipant{{ID: current.ID, Name: current.LoginName}}
	for _, uid := range extraParticipantIDs {
		if uid <= 0 || uid == current.ID {
			continue
		}
		if issue.ProjectID != "" && authRequired() && !h.projectMemberReads(issue.ProjectID, uid) {
			continue
		}
		if u, uOK := h.repo.User(uid); uOK {
			parts = appendUniqueParticipant(parts, u.ID, u.LoginName)
		}
	}
	execTarget := h.defaultGroupExecutionTarget(current.ID)
	sess, created, err := h.repo.EnsureIssueGroupSession(issue.ProjectID, issue.ID, func() domain.AssistantSession {
		return domain.AssistantSession{
			ID:              newAssistantSessionID(),
			UserID:          current.ID,
			ProjectID:       issue.ProjectID,
			IssueID:         issue.ID,
			Title:           title,
			TitleEdited:     true,
			GroupMode:       true,
			MentionOnly:     true,
			ExecutionTarget: execTarget,
			Participants:    parts,
			Messages: []domain.AssistantMessage{
				{
					Role:        "assistant",
					Content:     intro,
					SpeakerName: "Webuddy 协作群",
					CreatedAt:   now,
				},
			},
			CreatedAt: now,
			UpdatedAt: now,
		}
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "创建需求协作群失败"})
		return
	}
	if !created {
		if sess.Participants == nil {
			sess.Participants = []domain.AssistantParticipant{}
		}
		nextParts := appendUniqueParticipant(sess.Participants, current.ID, current.LoginName)
		if len(nextParts) != len(sess.Participants) {
			sess.Participants = nextParts
			_ = saveAssistantConversation(h.repo, sess.UserID, sess)
		}
		c.JSON(http.StatusOK, gin.H{
			"created": false,
			"session": decorateRunSessionView(h.repo, sess),
		})
		return
	}
	saved, _ := loadAssistantConversation(h.repo, sess.UserID, sess.ID)
	if saved.ID == "" {
		saved = sess
	}
	c.JSON(http.StatusCreated, gin.H{
		"created": true,
		"session": decorateRunSessionView(h.repo, saved),
	})
}
