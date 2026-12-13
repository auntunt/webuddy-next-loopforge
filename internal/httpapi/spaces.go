package httpapi

import (
	"fmt"
	"math"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentflow/internal/codereview"
	"agentflow/internal/domain"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
)

// spacesHandlers serves workbench conversations. A conversation is a chat
// room that may carry one platform requirement (issue); access, dispatch and
// approvals reuse the room handlers so both surfaces stay consistent.
type spacesHandlers struct {
	*deps
	rooms *roomsHandlers
}

type spaceMemberView struct {
	domain.SpaceMember
	ProjectRole string `json:"projectRole,omitempty"`
}

type spaceThreadView struct {
	domain.SpaceThread
	Count int `json:"count"`
}

// spaceRequirement summarises the issue a conversation carries.
type spaceRequirement struct {
	ID       string    `json:"id"`
	Number   int       `json:"number"`
	Title    string    `json:"title"`
	Status   string    `json:"status"`
	Priority string    `json:"priority"`
	Updated  time.Time `json:"updatedAt"`
}

type spaceView struct {
	domain.RequirementSpace
	Title            string                 `json:"title"`
	Requirement      *spaceRequirement      `json:"requirement,omitempty"`
	ProjectName      string                 `json:"projectName,omitempty"`
	Members          []spaceMemberView      `json:"members"`
	Artifacts        []domain.SpaceArtifact `json:"artifacts"`
	Threads          []spaceThreadView      `json:"threads"`
	Lanes            []spaceLane            `json:"lanes"`
	PendingApprovals int                    `json:"pendingApprovals"`
	LiveRuns         int                    `json:"liveRuns"`
}

type spaceListItem struct {
	domain.RequirementSpace
	Title       string            `json:"title"`
	Requirement *spaceRequirement `json:"requirement,omitempty"`
	repo.RoomSignal
}

// loadSpace resolves the room behind :id and checks access. Rooms created
// before spaces existed read as a plain conversation.
func (h *spacesHandlers) loadSpace(c *gin.Context, write bool) (domain.ChatRoom, domain.RequirementSpace, bool) {
	room, ok := h.repo.Room(c.Param("id"))
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "会话不存在"})
		return room, domain.RequirementSpace{}, false
	}
	if !h.rooms.roomAccess(c, room.ProjectID, write) {
		return room, domain.RequirementSpace{}, false
	}
	return room, h.spaceFor(room), true
}

func (h *spacesHandlers) spaceFor(room domain.ChatRoom) domain.RequirementSpace {
	if space, ok := h.repo.Space(room.ID); ok {
		return space
	}
	return domain.RequirementSpace{ID: room.ID, ProjectID: room.ProjectID,
		CreatedBy: room.CreatedBy, CreatedAt: room.CreatedAt, UpdatedAt: room.UpdatedAt}
}

// saveSpace persists the space and bumps the room so lists reorder.
func (h *spacesHandlers) saveSpace(room domain.ChatRoom, space domain.RequirementSpace) error {
	if err := h.repo.PutSpace(space); err != nil {
		return err
	}
	h.rooms.touchRoom(room)
	return nil
}

// requirementOf returns the linked issue, or nil when there is none or it
// was deleted.
func (h *spacesHandlers) requirementOf(space domain.RequirementSpace) *spaceRequirement {
	if space.IssueID == "" {
		return nil
	}
	issue, ok := h.repo.Issue(space.IssueID)
	if !ok {
		return nil
	}
	return &spaceRequirement{ID: issue.ID, Number: issue.Number, Title: issue.Title, Status: issue.Status, Priority: issue.Priority, Updated: issue.UpdatedAt}
}

func (h *spacesHandlers) post(room domain.ChatRoom, msg domain.ChatMessage) (domain.ChatMessage, error) {
	if msg.ID == "" {
		msg.ID = newChatID("msg")
	}
	msg.RoomID = room.ID
	if msg.CreatedAt.IsZero() {
		msg.CreatedAt = time.Now().UTC()
	}
	if err := h.repo.PutMessage(msg); err != nil {
		return msg, err
	}
	h.rooms.touchRoom(room)
	return msg, nil
}

func (h *spacesHandlers) spaces(c *gin.Context) {
	switch c.Request.Method {
	case http.MethodGet:
		projectID := strings.TrimSpace(c.Query("projectId"))
		if projectID == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "projectId is required"})
			return
		}
		if _, ok := h.repo.Project(projectID); !ok {
			c.JSON(http.StatusNotFound, gin.H{"error": "project not found"})
			return
		}
		if !h.rooms.roomAccess(c, projectID, false) {
			return
		}
		rooms := h.repo.Rooms(projectID)
		ids := make([]string, len(rooms))
		for i, room := range rooms {
			ids[i] = room.ID
		}
		signals := h.repo.RoomSignals(ids)
		out := make([]spaceListItem, 0, len(rooms))
		for _, room := range rooms {
			space := h.spaceFor(room)
			space.UpdatedAt = room.UpdatedAt
			out = append(out, spaceListItem{RequirementSpace: space, Title: room.Name, Requirement: h.requirementOf(space), RoomSignal: signals[room.ID]})
		}
		c.JSON(http.StatusOK, out)
	case http.MethodPost:
		h.createSpace(c)
	default:
		c.JSON(http.StatusMethodNotAllowed, gin.H{"error": "method not allowed"})
	}
}

type spaceMemberRequest struct {
	UserID int64  `json:"userId"`
	Title  string `json:"title"`
}

func (h *spacesHandlers) createSpace(c *gin.Context) {
	var req struct {
		ProjectID    string               `json:"projectId"`
		Title        string               `json:"title"`
		Summary      string               `json:"summary"`
		CreatorTitle string               `json:"creatorTitle"`
		Members      []spaceMemberRequest `json:"members"`
		// IssueID opens the conversation for an existing requirement; if one
		// already carries it, that conversation is returned instead.
		IssueID string `json:"issueId"`
	}
	if !decode(c, &req) {
		return
	}
	req.ProjectID, req.Title, req.Summary = strings.TrimSpace(req.ProjectID), strings.TrimSpace(req.Title), strings.TrimSpace(req.Summary)
	if req.ProjectID == "" || req.Title == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请填写项目和会话标题"})
		return
	}
	if len([]rune(req.Title)) > 80 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "标题不能超过 80 个字"})
		return
	}
	if len([]rune(req.Summary)) > 4000 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "描述不能超过 4000 个字"})
		return
	}
	if _, ok := h.repo.Project(req.ProjectID); !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "project not found"})
		return
	}
	if !h.rooms.roomAccess(c, req.ProjectID, true) {
		return
	}
	if req.IssueID = strings.TrimSpace(req.IssueID); req.IssueID != "" {
		issue, ok := h.repo.Issue(req.IssueID)
		if !ok || issue.ProjectID != req.ProjectID {
			c.JSON(http.StatusBadRequest, gin.H{"error": "需求不存在或不属于这个项目"})
			return
		}
		if existing, ok := h.repo.SpaceByIssue(issue.ID); ok {
			if room, ok := h.repo.Room(existing.ID); ok {
				c.JSON(http.StatusOK, h.view(room))
				return
			}
		}
	}
	roster := h.rosterIndex(req.ProjectID)
	for _, m := range req.Members {
		if _, ok := roster[m.UserID]; !ok {
			c.JSON(http.StatusBadRequest, gin.H{"error": "只能邀请项目成员，请先把 TA 加入项目"})
			return
		}
	}
	userID, author := h.rooms.roomActor(c)
	room := domain.ChatRoom{ID: newChatID("room"), ProjectID: req.ProjectID, Name: req.Title, CreatedBy: userID}
	if err := h.repo.PutRoom(room); err != nil {
		respond(c, err)
		return
	}
	room, _ = h.repo.Room(room.ID)
	space := h.spaceFor(room)
	space.Summary = req.Summary
	space.CreatedBy = userID
	space.IssueID = req.IssueID
	if err := h.saveSpace(room, space); err != nil {
		respond(c, err)
		return
	}
	if userID > 0 {
		name := author
		if m, ok := roster[userID]; ok {
			name = m.Name
		}
		_ = h.repo.PutSpaceMember(domain.SpaceMember{SpaceID: room.ID, UserID: userID, Name: name, Title: roomTrim(req.CreatorTitle, 20), AddedBy: userID})
	}
	for _, m := range req.Members {
		if m.UserID == userID {
			continue
		}
		_ = h.repo.PutSpaceMember(domain.SpaceMember{SpaceID: room.ID, UserID: m.UserID, Name: roster[m.UserID].Name, Title: roomTrim(m.Title, 20), AddedBy: userID})
	}
	if req := h.requirementOf(space); req != nil {
		_, _ = h.post(room, domain.ChatMessage{UserID: userID, Author: author, Kind: domain.ChatKindMilestone, IssueID: req.ID, IssueNumber: req.Number, IssueTitle: req.Title,
			Body: fmt.Sprintf("为需求 #%d「%s」开了这个会话", req.Number, req.Title)})
	}
	c.JSON(http.StatusCreated, h.view(room))
}

func (h *spacesHandlers) rosterIndex(projectID string) map[int64]domain.ChatMember {
	out := map[int64]domain.ChatMember{}
	for _, m := range h.rooms.projectRoster(projectID) {
		out[m.UserID] = m
	}
	return out
}

func (h *spacesHandlers) view(room domain.ChatRoom) spaceView {
	space := h.spaceFor(room)
	v := spaceView{RequirementSpace: space, Title: room.Name, Requirement: h.requirementOf(space)}
	if project, ok := h.repo.Project(room.ProjectID); ok {
		v.ProjectName = project.Name
	}
	roster := h.rosterIndex(room.ProjectID)
	for _, m := range h.repo.SpaceMembers(room.ID) {
		v.Members = append(v.Members, spaceMemberView{SpaceMember: m, ProjectRole: roster[m.UserID].Role})
	}
	if v.Members == nil {
		v.Members = []spaceMemberView{}
	}
	v.Artifacts = h.repo.SpaceArtifacts(room.ID)
	for i := range v.Artifacts {
		v.Artifacts[i].Body = ""
	}
	counts := h.repo.ThreadMessageCounts(room.ID)
	v.Threads = []spaceThreadView{}
	for _, t := range h.repo.SpaceThreads(room.ID) {
		v.Threads = append(v.Threads, spaceThreadView{SpaceThread: t, Count: counts[t.ID]})
	}
	v.Lanes = h.lanes(room, space)
	sig := h.repo.RoomSignals([]string{room.ID})[room.ID]
	v.PendingApprovals, v.LiveRuns = sig.PendingApprovals, sig.LiveRuns
	return v
}

func (h *spacesHandlers) space(c *gin.Context) {
	room, space, ok := h.loadSpace(c, c.Request.Method != http.MethodGet)
	if !ok {
		return
	}
	switch c.Request.Method {
	case http.MethodGet:
		c.JSON(http.StatusOK, h.view(room))
	case http.MethodPatch:
		var req struct {
			Title   *string `json:"title"`
			Summary *string `json:"summary"`
			Pinned  *bool   `json:"pinned"`
		}
		if !decode(c, &req) {
			return
		}
		if req.Title != nil {
			title := strings.TrimSpace(*req.Title)
			if title == "" || len([]rune(title)) > 80 {
				c.JSON(http.StatusBadRequest, gin.H{"error": "标题需要 1 到 80 个字"})
				return
			}
			room.Name = title
			if err := h.repo.PutRoom(room); err != nil {
				respond(c, err)
				return
			}
		}
		if req.Summary != nil {
			if len([]rune(*req.Summary)) > 4000 {
				c.JSON(http.StatusBadRequest, gin.H{"error": "描述不能超过 4000 个字"})
				return
			}
			space.Summary = strings.TrimSpace(*req.Summary)
		}
		if req.Pinned != nil {
			space.Pinned = *req.Pinned
		}
		if err := h.saveSpace(room, space); err != nil {
			respond(c, err)
			return
		}
		room, _ = h.repo.Room(room.ID)
		c.JSON(http.StatusOK, h.view(room))
	default:
		c.JSON(http.StatusMethodNotAllowed, gin.H{"error": "method not allowed"})
	}
}

var issuePriorities = map[string]bool{"urgent": true, "high": true, "medium": true, "low": true}

// requirement turns the conversation into a platform requirement the user
// asked for: it creates the issue, links it and notes it on the timeline.
// A conversation carries at most one requirement.
func (h *spacesHandlers) requirement(c *gin.Context) {
	room, space, ok := h.loadSpace(c, true)
	if !ok {
		return
	}
	if existing := h.requirementOf(space); existing != nil {
		c.JSON(http.StatusConflict, gin.H{"error": fmt.Sprintf("这个会话已经关联了需求 #%d", existing.Number)})
		return
	}
	var req struct {
		Title       string `json:"title"`
		Description string `json:"description"`
		Priority    string `json:"priority"`
	}
	if !decode(c, &req) {
		return
	}
	req.Title, req.Description = strings.TrimSpace(req.Title), strings.TrimSpace(req.Description)
	if req.Title == "" || len([]rune(req.Title)) > 200 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "需求标题需要 1 到 200 个字"})
		return
	}
	if len([]rune(req.Description)) > 8000 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "需求描述不能超过 8000 个字"})
		return
	}
	if req.Priority == "" {
		req.Priority = "medium"
	}
	if !issuePriorities[req.Priority] {
		c.JSON(http.StatusBadRequest, gin.H{"error": "优先级只能是 urgent、high、medium 或 low"})
		return
	}
	userID, author := h.rooms.roomActor(c)
	issue, err := h.createIssue(room, req.Title, req.Description, req.Priority, userID, author)
	if err != nil {
		respond(c, err)
		return
	}
	space.IssueID = issue.ID
	if err := h.saveSpace(room, space); err != nil {
		respond(c, err)
		return
	}
	_, _ = h.post(room, domain.ChatMessage{UserID: userID, Author: author, Kind: domain.ChatKindMilestone,
		IssueID: issue.ID, IssueNumber: issue.Number, IssueTitle: issue.Title,
		Body: fmt.Sprintf("建了需求 #%d「%s」", issue.Number, issue.Title)})
	c.JSON(http.StatusCreated, h.view(room))
}

func (h *spacesHandlers) createIssue(room domain.ChatRoom, title, description, priority string, userID int64, author string) (domain.Issue, error) {
	issue := domain.Issue{
		ID: newChatID("iss"), ProjectID: room.ProjectID, Title: title, Description: description,
		Status: "todo", Priority: priority, Kind: "issue", Source: "local",
	}
	if userID > 0 {
		issue.AssigneeUserID = userID
	}
	issue.AppendOperation(domain.IssueOperation{Actor: author, ActorUserID: userID, Action: "create", Detail: "从会话「" + room.Name + "」建需求"})
	if err := h.repo.PutIssue(issue); err != nil {
		return issue, err
	}
	stored, _ := h.repo.Issue(issue.ID)
	return stored, nil
}

func (h *spacesHandlers) members(c *gin.Context) {
	room, _, ok := h.loadSpace(c, c.Request.Method != http.MethodGet)
	if !ok {
		return
	}
	roster := h.rosterIndex(room.ProjectID)
	switch c.Request.Method {
	case http.MethodGet:
		ids := make([]int64, 0, len(roster))
		for id := range roster {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		list := make([]domain.ChatMember, 0, len(ids))
		for _, id := range ids {
			list = append(list, roster[id])
		}
		c.JSON(http.StatusOK, gin.H{"members": h.view(room).Members, "roster": list})
	case http.MethodPost:
		var req spaceMemberRequest
		if !decode(c, &req) {
			return
		}
		member, ok := roster[req.UserID]
		if !ok {
			c.JSON(http.StatusBadRequest, gin.H{"error": "只能邀请项目成员，请先把 TA 加入项目"})
			return
		}
		userID, author := h.rooms.roomActor(c)
		existing := false
		for _, m := range h.repo.SpaceMembers(room.ID) {
			if m.UserID == req.UserID {
				existing = true
			}
		}
		if err := h.repo.PutSpaceMember(domain.SpaceMember{SpaceID: room.ID, UserID: req.UserID, Name: member.Name, Title: roomTrim(req.Title, 20), AddedBy: userID}); err != nil {
			respond(c, err)
			return
		}
		if !existing {
			body := "邀请了 " + member.Name
			if t := roomTrim(req.Title, 20); t != "" {
				body += "（" + t + "）"
			}
			_, _ = h.post(room, domain.ChatMessage{UserID: userID, Author: author, Kind: domain.ChatKindMilestone, Body: body})
		}
		c.JSON(http.StatusOK, h.view(room).Members)
	case http.MethodDelete:
		id, err := strconv.ParseInt(c.Query("userId"), 10, 64)
		if err != nil || id <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "userId is required"})
			return
		}
		if err := h.repo.DeleteSpaceMember(room.ID, id); err != nil {
			respond(c, err)
			return
		}
		c.JSON(http.StatusOK, h.view(room).Members)
	default:
		c.JSON(http.StatusMethodNotAllowed, gin.H{"error": "method not allowed"})
	}
}

func (h *spacesHandlers) threads(c *gin.Context) {
	room, _, ok := h.loadSpace(c, c.Request.Method != http.MethodGet)
	if !ok {
		return
	}
	switch c.Request.Method {
	case http.MethodGet:
		c.JSON(http.StatusOK, h.view(room).Threads)
	case http.MethodPost:
		var req struct {
			Title     string `json:"title"`
			RunID     string `json:"runId"`
			MessageID string `json:"messageId"`
		}
		if !decode(c, &req) {
			return
		}
		if id := strings.TrimSpace(req.MessageID); id != "" {
			origin, ok := h.repo.Message(room.ID, id)
			if !ok || origin.ThreadID != "" {
				c.JSON(http.StatusBadRequest, gin.H{"error": "只能从主线消息开子线程"})
				return
			}
			for _, t := range h.repo.SpaceThreads(room.ID) {
				if t.MessageID == id {
					c.JSON(http.StatusOK, t)
					return
				}
			}
			if strings.TrimSpace(req.Title) == "" {
				req.Title = roomTrim(strings.Join(strings.Fields(origin.Body), " "), 40)
			}
		}
		thread, err := h.ensureThread(c, room, strings.TrimSpace(req.Title), strings.TrimSpace(req.RunID))
		if err != "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": err})
			return
		}
		if req.MessageID != "" && thread.RunID == "" {
			thread.MessageID = strings.TrimSpace(req.MessageID)
			if err := h.repo.PutSpaceThread(thread); err != nil {
				respond(c, err)
				return
			}
		}
		c.JSON(http.StatusOK, thread)
	default:
		c.JSON(http.StatusMethodNotAllowed, gin.H{"error": "method not allowed"})
	}
}

// ensureThread returns the run's thread when runID is set (creating it on
// first use) or opens a new discussion thread.
func (h *spacesHandlers) ensureThread(c *gin.Context, room domain.ChatRoom, title, runID string) (domain.SpaceThread, string) {
	userID, _ := h.rooms.roomActor(c)
	if runID != "" {
		if t, ok := h.repo.SpaceRunThread(room.ID, runID); ok {
			return t, ""
		}
		dispatch, ok := h.repo.DispatchMessage(room.ID, runID)
		if !ok {
			return domain.SpaceThread{}, "这个运行不是从当前会话派发的"
		}
		if title == "" {
			title = fallbackName(dispatch.WorkflowName, dispatch.WorkflowID)
		}
	}
	if title == "" || len([]rune(title)) > 80 {
		return domain.SpaceThread{}, "子线程标题需要 1 到 80 个字"
	}
	t := domain.SpaceThread{ID: newChatID("thr"), SpaceID: room.ID, Title: title, RunID: runID, CreatedBy: userID}
	if err := h.repo.PutSpaceThread(t); err != nil {
		return t, err.Error()
	}
	return t, ""
}

func (h *spacesHandlers) messages(c *gin.Context) {
	room, space, ok := h.loadSpace(c, c.Request.Method != http.MethodGet)
	if !ok {
		return
	}
	threadID := strings.TrimSpace(c.Query("threadId"))
	switch c.Request.Method {
	case http.MethodGet:
		if threadID != "" {
			if _, ok := h.repo.SpaceThread(room.ID, threadID); !ok {
				c.JSON(http.StatusNotFound, gin.H{"error": "子线程不存在"})
				return
			}
			c.JSON(http.StatusOK, h.reconcileAI(room, h.repo.TimelineMessages(room.ID, threadID, 200)))
			return
		}
		synced := h.rooms.syncRoomRuns(room, h.repo.TimelineMessages(room.ID, "", 200))
		main := synced[:0:0]
		for _, m := range synced {
			if m.ThreadID == "" {
				main = append(main, m)
			}
		}
		c.JSON(http.StatusOK, h.reconcileAI(room, main))
	case http.MethodPost:
		var req struct {
			Body         string `json:"body"`
			ThreadID     string `json:"threadId"`
			ToAI         bool   `json:"toAi"`
			Model        string `json:"model"`
			ApprovalMode string `json:"approvalMode"`
			AISessionID  string `json:"aiSessionId"`
			Attachments  []struct {
				ID string `json:"id"`
			} `json:"attachments"`
		}
		if !decode(c, &req) {
			return
		}
		body := strings.TrimSpace(req.Body)
		if body == "" && len(req.Attachments) == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "消息不能为空"})
			return
		}
		if len(req.Attachments) > workbenchAttachmentCount {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("一条消息最多附加 %d 个文件", workbenchAttachmentCount)})
			return
		}
		if len([]rune(body)) > 4000 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "消息不能超过 4000 个字"})
			return
		}
		threadID = strings.TrimSpace(req.ThreadID)
		if threadID != "" {
			if _, ok := h.repo.SpaceThread(room.ID, threadID); !ok {
				c.JSON(http.StatusNotFound, gin.H{"error": "子线程不存在"})
				return
			}
		}
		userID, author := h.rooms.roomActor(c)
		var attachments []domain.AssistantAttachment
		for _, a := range req.Attachments {
			record, _, err := loadWorkbenchAttachment(userID, a.ID)
			if userID == 0 || err != nil || record.ProjectID != room.ProjectID {
				c.JSON(http.StatusBadRequest, gin.H{"error": "附件不存在或不属于当前用户和项目，请重新上传"})
				return
			}
			attachments = append(attachments, record.AssistantAttachment)
		}
		msg, err := h.post(room, domain.ChatMessage{UserID: userID, Author: author, Kind: "text", Body: body, ThreadID: threadID, ToAI: req.ToAI, Attachments: attachments})
		if err != nil {
			respond(c, err)
			return
		}
		out := gin.H{"message": msg}
		if req.ToAI {
			reply := h.askAI(c, room, space, msg, strings.TrimSpace(req.Model), strings.TrimSpace(req.ApprovalMode), strings.TrimSpace(req.AISessionID))
			out["reply"] = reply
		}
		c.JSON(http.StatusCreated, out)
	default:
		c.JSON(http.StatusMethodNotAllowed, gin.H{"error": "method not allowed"})
	}
}

// attachment serves a file posted in the space to anyone who can read it.
func (h *spacesHandlers) attachment(c *gin.Context) {
	room, _, ok := h.loadSpace(c, false)
	if !ok {
		return
	}
	id := c.Param("attachmentId")
	if !validWorkbenchAttachmentID(id) {
		c.JSON(http.StatusNotFound, gin.H{"error": "附件不存在"})
		return
	}
	msg, found := h.repo.MessageWithAttachment(room.ID, id)
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "附件不在这个会话里"})
		return
	}
	record, file, err := openWorkbenchAttachment(msg.UserID, id)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "附件不存在"})
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || record.ProjectID != room.ProjectID {
		c.JSON(http.StatusNotFound, gin.H{"error": "附件不存在"})
		return
	}
	disposition := "attachment"
	if strings.HasPrefix(record.MimeType, "image/") && record.MimeType != "image/svg+xml" && c.Query("download") == "" {
		disposition = "inline"
	}
	c.Header("Content-Type", record.MimeType)
	c.Header("Cache-Control", "private, max-age=86400")
	c.Header("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": record.Name}))
	http.ServeContent(c.Writer, c.Request, record.Name, info.ModTime(), file)
}

// ---------- Per-Ticket Token Budget, Circuit Breaker, 1-Ticket ROI & Eject to Local Cursor ----------

const defaultTicketTokenLimit int64 = 100000

type ticketBudgetConfig struct {
	TokenLimit    int64
	CircuitBroken bool
	PauseReason   string
}

type ticketBudgetStore struct {
	mu      sync.RWMutex
	configs map[string]ticketBudgetConfig
}

var defaultTicketBudgetStore = &ticketBudgetStore{
	configs: make(map[string]ticketBudgetConfig),
}

func (s *ticketBudgetStore) get(key string) ticketBudgetConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cfg, ok := s.configs[key]
	if !ok || cfg.TokenLimit <= 0 {
		cfg.TokenLimit = defaultTicketTokenLimit
	}
	return cfg
}

func (s *ticketBudgetStore) update(key string, fn func(*ticketBudgetConfig)) ticketBudgetConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, ok := s.configs[key]
	if !ok || cfg.TokenLimit <= 0 {
		cfg.TokenLimit = defaultTicketTokenLimit
	}
	fn(&cfg)
	if cfg.TokenLimit <= 0 {
		cfg.TokenLimit = defaultTicketTokenLimit
	}
	s.configs[key] = cfg
	return cfg
}

type ticketBudgetProjection struct {
	OK                  bool     `json:"ok"`
	TicketID            string   `json:"ticketId"`
	SpaceID             string   `json:"spaceId,omitempty"`
	ProjectID           string   `json:"projectId"`
	RunID               string   `json:"runId,omitempty"`
	TokensUsed          int64    `json:"tokensUsed"`
	TokenLimit          int64    `json:"tokenLimit"`
	WarningThresholdPct int      `json:"warningThresholdPct"`
	UsagePct            float64  `json:"usagePct"`
	CostUSD             float64  `json:"costUsd"`
	CostCNY             float64  `json:"costCny"`
	Status              string   `json:"status"` // normal | warning | tripped
	CircuitBroken       bool     `json:"circuitBroken"`
	Paused              bool     `json:"paused"`
	PauseReason         string   `json:"pauseReason,omitempty"`
	Actions             []string `json:"actions"`
}

type ticketROILedger struct {
	OK                        bool      `json:"ok"`
	TicketID                  string    `json:"ticketId"`
	IssueNumber               int       `json:"issueNumber,omitempty"`
	Title                     string    `json:"title"`
	ProjectID                 string    `json:"projectId"`
	TokensUsed                int64     `json:"tokensUsed"`
	CostUSD                   float64   `json:"costUsd"`
	CostCNY                   float64   `json:"costCny"`
	ExecutionMinutes          float64   `json:"executionMinutes"`
	EstimatedManualHoursSaved float64   `json:"estimatedManualHoursSaved"`
	BlockingDefectsCaught     int       `json:"blockingDefectsCaught"`
	BlindSpotsAcknowledged    int       `json:"blindSpotsAcknowledged"`
	NewGuardrailsPinned       int       `json:"newGuardrailsPinned"`
	AutoTestPassed            int       `json:"autoTestPassed"`
	AutoTestHealed            int       `json:"autoTestHealed"`
	DeliveryMode              string    `json:"deliveryMode"`
	DeliveredPR               string    `json:"deliveredPr,omitempty"`
	ROIMultiple               float64   `json:"roiMultiple"`
	GeneratedAt               time.Time `json:"generatedAt"`
}

type resolvedTicketScope struct {
	TicketID  string
	SpaceID   string
	ProjectID string
	Issue     *domain.Issue
	Runs      []domain.Run
	LatestRun *domain.Run
}

func resolveTicketScope(d *deps, id string) (resolvedTicketScope, bool) {
	id = strings.TrimSpace(id)
	if id == "" || d == nil || d.repo == nil {
		return resolvedTicketScope{}, false
	}
	var out resolvedTicketScope
	seenRun := map[string]bool{}
	addRun := func(r domain.Run) {
		if r.ID == "" || seenRun[r.ID] {
			return
		}
		seenRun[r.ID] = true
		out.Runs = append(out.Runs, r)
		if out.LatestRun == nil || r.UpdatedAt.After(out.LatestRun.UpdatedAt) {
			cp := r
			out.LatestRun = &cp
		}
	}

	if iss, ok := d.repo.Issue(id); ok {
		out.TicketID = iss.ID
		out.ProjectID = iss.ProjectID
		out.Issue = &iss
		if sp, ok := d.repo.SpaceByIssue(iss.ID); ok {
			out.SpaceID = sp.ID
		}
	} else if room, ok := d.repo.Room(id); ok {
		out.SpaceID = room.ID
		out.ProjectID = room.ProjectID
		if sp, ok := d.repo.Space(room.ID); ok && sp.IssueID != "" {
			out.TicketID = sp.IssueID
			if iss, iok := d.repo.Issue(sp.IssueID); iok {
				out.Issue = &iss
			}
		}
		if out.TicketID == "" {
			out.TicketID = room.ID
		}
		for _, dm := range d.repo.DispatchMessages(room.ID) {
			if dm.RunID != "" {
				if run, rok := d.repo.RunView(dm.RunID); rok {
					addRun(run)
				} else if run, rok := d.repo.RunState(dm.RunID); rok {
					addRun(run)
				}
			}
		}
	} else if run, ok := d.repo.RunView(id); ok {
		addRun(run)
		out.ProjectID = firstNonEmpty(run.ExecutionContext.ProjectID, run.WorkflowSnapshot.ProjectID)
		out.TicketID = firstNonEmpty(run.ExecutionContext.IssueID, run.ID)
		if run.ExecutionContext.IssueID != "" {
			if iss, iok := d.repo.Issue(run.ExecutionContext.IssueID); iok {
				out.Issue = &iss
			}
			if sp, sok := d.repo.SpaceByIssue(run.ExecutionContext.IssueID); sok {
				out.SpaceID = sp.ID
			}
		}
	} else {
		return resolvedTicketScope{}, false
	}

	if out.Issue != nil {
		for _, r := range d.repo.Runs() {
			if r.ExecutionContext.IssueID == out.Issue.ID {
				if view, ok := d.repo.RunView(r.ID); ok {
					addRun(view)
				} else {
					addRun(r)
				}
			}
		}
	}
	return out, true
}

func sumRunUsage(run domain.Run) (tokens int64, costUSD float64, seconds float64) {
	tokens = run.Usage.TotalTokens
	costUSD = run.Usage.CostUSD
	var nodeTokens int64
	var nodeCost float64
	for _, nr := range run.Nodes {
		if nr == nil {
			continue
		}
		nodeTokens += nr.Usage.TotalTokens
		nodeCost += nr.Usage.CostUSD
		if !nr.StartedAt.IsZero() {
			end := nr.FinishedAt
			if end.IsZero() {
				end = time.Now().UTC()
			}
			if dur := end.Sub(nr.StartedAt); dur > 0 {
				seconds += dur.Seconds()
			}
		}
	}
	if tokens == 0 {
		tokens = nodeTokens
	}
	if costUSD == 0 {
		costUSD = nodeCost
	}
	return tokens, costUSD, seconds
}

func buildTicketBudgetProjection(d *deps, scope resolvedTicketScope) ticketBudgetProjection {
	cfg := defaultTicketBudgetStore.get(scope.TicketID)
	var tokensUsed int64
	var costUSD float64
	paused := false
	for _, r := range scope.Runs {
		t, c, _ := sumRunUsage(r)
		tokensUsed += t
		costUSD += c
		if r.PauseRequested || r.Status == "paused" || r.Status == "waiting" {
			paused = true
		}
	}
	if tokensUsed >= cfg.TokenLimit && !cfg.CircuitBroken {
		cfg = defaultTicketBudgetStore.update(scope.TicketID, func(c *ticketBudgetConfig) {
			c.CircuitBroken = true
			c.PauseReason = fmt.Sprintf("单工单 Token 消耗已达到熔断上限（%d / %d）并自动暂停", tokensUsed, c.TokenLimit)
		})
		if d != nil && d.engine != nil {
			for _, r := range scope.Runs {
				if r.Status == "running" || r.Status == "queued" {
					if err := d.engine.Pause(r.ID); err == nil {
						paused = true
					}
				}
			}
		}
	}
	usagePct := 0.0
	if cfg.TokenLimit > 0 {
		usagePct = math.Round((float64(tokensUsed)/float64(cfg.TokenLimit))*1000) / 10
	}
	status := "normal"
	if cfg.CircuitBroken || tokensUsed >= cfg.TokenLimit {
		status = "tripped"
	} else if usagePct >= 80.0 {
		status = "warning"
	}
	runID := ""
	if scope.LatestRun != nil {
		runID = scope.LatestRun.ID
	}
	return ticketBudgetProjection{
		OK:                  true,
		TicketID:            scope.TicketID,
		SpaceID:             scope.SpaceID,
		ProjectID:           scope.ProjectID,
		RunID:               runID,
		TokensUsed:          tokensUsed,
		TokenLimit:          cfg.TokenLimit,
		WarningThresholdPct: 80,
		UsagePct:            usagePct,
		CostUSD:             math.Round(costUSD*10000) / 10000,
		CostCNY:             math.Round(costUSD*domain.AnalyticsUSDToCNY*100) / 100,
		Status:              status,
		CircuitBroken:       cfg.CircuitBroken || tokensUsed >= cfg.TokenLimit,
		Paused:              paused,
		PauseReason:         cfg.PauseReason,
		Actions:             []string{"increase_budget", "eject_cursor"},
	}
}

func ticketVerificationCounts(projectID string, reviewIDs, commits map[string]bool) (autoTestPassed, autoTestHealed, newGuardrailsPinned int) {
	if projectID == "" || (len(reviewIDs) == 0 && len(commits) == 0) {
		return 0, 0, 0
	}
	tid := defaultTenantStore.projectTenant(projectID)
	evidence := map[string]bool{}
	for id := range reviewIDs {
		evidence["review:"+id] = true
	}
	// Use the retained history before applying any project-wide display limit.
	seen := map[string]bool{}
	for _, run := range defaultAutoTestStore.reviewVerificationSnapshot(projectID).runs {
		if run.TenantID != "" && run.TenantID != tid {
			continue
		}
		if !reviewIDs[strings.TrimSpace(run.ReviewID)] && !commits[strings.TrimSpace(run.CommitSHA)] {
			continue
		}
		id := strings.TrimSpace(run.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		evidence["run:"+id] = true
		if run.CaseID != "" {
			evidence["case:"+run.CaseID] = true
		}
		if run.Status == "passed" || run.Status == "healed" {
			autoTestPassed++
		}
		if run.Status == "healed" {
			autoTestHealed++
		}
	}
	for _, it := range defaultSharedKBStore.list(tid, "", "experience") {
		if it.SourceProjectID != projectID {
			continue
		}
		linked := commits[strings.TrimSpace(it.Commit)]
		for _, ref := range it.EvidenceRefs {
			linked = linked || evidence[strings.TrimSpace(ref)]
		}
		if linked && (slices.Contains(it.Tags, "pinned-baseline") || slices.Contains(it.Tags, "永久业务底线")) {
			newGuardrailsPinned++
		}
	}
	return autoTestPassed, autoTestHealed, newGuardrailsPinned
}

func buildTicketROILedger(d *deps, scope resolvedTicketScope) ticketROILedger {
	var tokensUsed int64
	var costUSD, totalSeconds float64
	for _, r := range scope.Runs {
		t, c, s := sumRunUsage(r)
		tokensUsed += t
		costUSD += c
		totalSeconds += s
	}
	reviewIDs := map[string]bool{}
	commits := map[string]bool{}
	addCommit := func(ref string) {
		if ref = strings.TrimSpace(ref); ref != "" {
			commits[ref] = true
		}
	}
	issueID := scope.TicketID
	title := scope.TicketID
	issueNumber := 0
	deliveredPR := ""
	if scope.Issue != nil {
		issueID = scope.Issue.ID
		if scope.Issue.RepositoryBranches == nil {
			addCommit(scope.Issue.BaseBranch)
		}
		for _, branch := range scope.Issue.RepositoryBranches {
			addCommit(branch)
		}
		title = scope.Issue.Title
		issueNumber = scope.Issue.Number
		deliveredPR = strings.TrimSpace(scope.Issue.DeliveryMRURL)
	}

	blockingCaught := 0
	blindSpotsAcked := 0
	deliveryMode := "patch_only"
	if d != nil && d.repo != nil && scope.ProjectID != "" {
		reviews := d.repo.CodeReviewsForIssue(scope.ProjectID, issueID)
		for _, rev := range reviews {
			if rev.IssueID != issueID {
				continue
			}
			if id := strings.TrimSpace(rev.ID); id != "" {
				reviewIDs[id] = true
			}
			addCommit(rev.HeadCommit)
			blockingCaught += len(rev.Blocking)
			for _, bs := range rev.BlindSpots {
				if bs.Status == "acknowledged" {
					blindSpotsAcked++
				}
			}
			if deliveredPR == "" && strings.TrimSpace(rev.DeliveredPR) != "" {
				deliveredPR = strings.TrimSpace(rev.DeliveredPR)
			}
			if strings.Contains(deliveredPR, "http") || strings.Contains(deliveredPR, "#") {
				deliveryMode = "remote_pr"
			}
		}
	}

	autoTestPassed, autoTestHealed, newGuardrailsPinned := ticketVerificationCounts(scope.ProjectID, reviewIDs, commits)

	execMinutes := math.Round((totalSeconds/60.0)*10) / 10
	costCNY := math.Round(costUSD*domain.AnalyticsUSDToCNY*100) / 100
	manualHoursSaved := 0.0
	if len(scope.Runs) > 0 || blockingCaught > 0 || autoTestPassed > 0 || deliveredPR != "" {
		manualHoursSaved = 2.0 + float64(blockingCaught)*0.5 + float64(blindSpotsAcked)*0.5 + float64(autoTestPassed)*0.5
	}
	roiMultiple := 0.0
	if manualHoursSaved > 0 && costCNY > 0 {
		roiMultiple = math.Round((manualHoursSaved*300.0/costCNY)*10) / 10
	}

	return ticketROILedger{
		OK:                        true,
		TicketID:                  scope.TicketID,
		IssueNumber:               issueNumber,
		Title:                     title,
		ProjectID:                 scope.ProjectID,
		TokensUsed:                tokensUsed,
		CostUSD:                   math.Round(costUSD*10000) / 10000,
		CostCNY:                   costCNY,
		ExecutionMinutes:          execMinutes,
		EstimatedManualHoursSaved: math.Round(manualHoursSaved*10) / 10,
		BlockingDefectsCaught:     blockingCaught,
		BlindSpotsAcknowledged:    blindSpotsAcked,
		NewGuardrailsPinned:       newGuardrailsPinned,
		AutoTestPassed:            autoTestPassed,
		AutoTestHealed:            autoTestHealed,
		DeliveryMode:              deliveryMode,
		DeliveredPR:               deliveredPR,
		ROIMultiple:               roiMultiple,
		GeneratedAt:               time.Now().UTC(),
	}
}

// GET / PUT /api/spaces/:id/budget
func (h *spacesHandlers) budget(c *gin.Context) {
	room, _, ok := h.loadSpace(c, c.Request.Method != http.MethodGet)
	if !ok {
		return
	}
	scope, found := resolveTicketScope(h.deps, room.ID)
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "未找到对应的工单或需求空间"})
		return
	}
	if c.Request.Method == http.MethodPut {
		var req struct {
			TokenLimit          int64 `json:"tokenLimit"`
			AdditionalTokens    int64 `json:"additionalTokens"`
			ResetCircuitBreaker bool  `json:"resetCircuitBreaker"`
		}
		if !decode(c, &req) {
			return
		}
		defaultTicketBudgetStore.update(scope.TicketID, func(cfg *ticketBudgetConfig) {
			if req.TokenLimit > 0 {
				cfg.TokenLimit = req.TokenLimit
			}
			if req.AdditionalTokens > 0 {
				cfg.TokenLimit += req.AdditionalTokens
			}
			if req.ResetCircuitBreaker || req.AdditionalTokens > 0 || req.TokenLimit > 0 {
				cfg.CircuitBroken = false
				cfg.PauseReason = ""
			}
		})
	}
	c.JSON(http.StatusOK, buildTicketBudgetProjection(h.deps, scope))
}

// GET /api/spaces/:id/roi
func (h *spacesHandlers) roi(c *gin.Context) {
	room, _, ok := h.loadSpace(c, false)
	if !ok {
		return
	}
	scope, found := resolveTicketScope(h.deps, room.ID)
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "未找到对应的工单或需求空间"})
		return
	}
	c.JSON(http.StatusOK, buildTicketROILedger(h.deps, scope))
}

// POST /api/spaces/:id/eject
// Pauses active cloud SOP run(s), persists context to MCP v2 store, and exports
// branch, diff, failure diagnosis, and blind-spot payload for local Cursor takeover.
func (h *spacesHandlers) eject(c *gin.Context) {
	room, space, ok := h.loadSpace(c, true)
	if !ok {
		return
	}
	scope, _ := resolveTicketScope(h.deps, room.ID)
	if scope.TicketID == "" {
		scope.TicketID = firstNonEmpty(space.IssueID, room.ID)
		scope.ProjectID = room.ProjectID
	}

	runPaused := false
	runID := ""
	branch := ""
	baseBranch := "main"
	repoCloneURL := ""
	repoPath := ""
	failureDiag := ""

	for _, r := range scope.Runs {
		if runID == "" {
			runID = r.ID
		}
		for _, rc := range r.RepositoryContexts() {
			if branch == "" {
				branch = firstNonEmpty(rc.WorkBranch, rc.BaseBranch)
			}
			if rc.BaseBranch != "" {
				baseBranch = rc.BaseBranch
			}
			if repoCloneURL == "" && rc.CloneURL != "" {
				repoCloneURL = domain.StripURLCredentials(rc.CloneURL)
			}
			if repoPath == "" && rc.LocalPath != "" {
				repoPath = rc.LocalPath
			}
		}
		if failureDiag == "" {
			for _, nr := range r.Nodes {
				if nr != nil && strings.TrimSpace(nr.Error) != "" {
					failureDiag = strings.TrimSpace(nr.Error)
					break
				}
			}
		}
		if h.engine != nil && (r.Status == "running" || r.Status == "waiting" || r.Status == "queued") {
			if err := h.engine.Pause(r.ID); err == nil {
				runPaused = true
				defaultEventHub.publish("run_changed", room.ProjectID, r.ID)
			}
		}
	}

	var latestReviewID string
	var blindSpots []domain.BlindSpotItem
	var blockingFindings []string
	var diffPreview string
	if h.repo != nil {
		for _, rev := range h.repo.CodeReviews(room.ProjectID, 50) {
			if scope.Issue != nil && rev.IssueID != "" && rev.IssueID != scope.Issue.ID {
				continue
			}
			latestReviewID = rev.ID
			blindSpots = codereview.DetectBlindSpots(rev, rev.DiffPreview)
			blockingFindings = append([]string(nil), rev.Blocking...)
			diffPreview = rev.DiffPreview
			if branch == "" && rev.RepoPath != "" {
				repoPath = rev.RepoPath
			}
			break
		}
	}
	if blindSpots == nil {
		blindSpots = []domain.BlindSpotItem{}
	}
	if blockingFindings == nil {
		blockingFindings = []string{}
	}

	_, actor := h.rooms.roomActor(c)
	ctxKey := "eject:" + scope.TicketID
	if defaultMCPv2Store != nil && room.ProjectID != "" {
		summaryText := fmt.Sprintf("Ejected ticket %s (space %s, branch %s)\nDiagnosis: %s", scope.TicketID, room.ID, branch, failureDiag)
		_, _ = defaultMCPv2Store.saveContext(room.ProjectID, ctxKey, summaryText, []string{"eject", "cursor", "ticket:" + scope.TicketID}, 0, actor, "webuddy-eject")
	}
	gitCmd := "git status"
	if branch != "" {
		gitCmd = fmt.Sprintf("git fetch origin && git checkout %s", branch)
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":                 true,
		"ejected":            true,
		"ticketId":           scope.TicketID,
		"spaceId":            room.ID,
		"projectId":          room.ProjectID,
		"runId":              runID,
		"runPaused":          runPaused,
		"branch":             branch,
		"baseBranch":         baseBranch,
		"repoCloneUrl":       repoCloneURL,
		"repoPath":           repoPath,
		"mcpCommand":         fmt.Sprintf(`wb_task_pickup(ticket=%q, ejectToLocal=true)`, scope.TicketID),
		"gitCheckoutCommand": gitCmd,
		"cursorDeepLink":     fmt.Sprintf("cursor://webuddy.mcp/pickup?ticketId=%s&projectId=%s", scope.TicketID, room.ProjectID),
		"companionDeepLink":  buildCompanionEjectDeepLink(scope.TicketID, room.ProjectID, latestReviewID, room.ID, branch, baseBranch, repoCloneURL, repoPath),
		"contextKey":         ctxKey,
		"latestReviewId":     latestReviewID,
		"blindSpots":         blindSpots,
		"blockingFindings":   blockingFindings,
		"failureDiagnosis":   failureDiag,
		"diffPreview":        diffPreview,
		"exportedAt":         time.Now().UTC().Format(time.RFC3339),
	})
}

func buildCompanionEjectDeepLink(ticketID, projectID, reviewID, spaceID, branch, baseBranch, repoCloneURL, repoPath string) string {
	q := url.Values{}
	if strings.TrimSpace(ticketID) != "" {
		q.Set("ticketId", strings.TrimSpace(ticketID))
	}
	if strings.TrimSpace(projectID) != "" {
		q.Set("projectId", strings.TrimSpace(projectID))
	}
	if strings.TrimSpace(reviewID) != "" {
		q.Set("reviewId", strings.TrimSpace(reviewID))
	}
	if strings.TrimSpace(spaceID) != "" {
		q.Set("spaceId", strings.TrimSpace(spaceID))
	}
	if strings.TrimSpace(branch) != "" {
		q.Set("branch", strings.TrimSpace(branch))
	}
	if strings.TrimSpace(baseBranch) != "" {
		q.Set("baseBranch", strings.TrimSpace(baseBranch))
	}
	if strings.TrimSpace(repoCloneURL) != "" {
		q.Set("repoCloneUrl", strings.TrimSpace(repoCloneURL))
	}
	if strings.TrimSpace(repoPath) != "" {
		q.Set("repoPath", strings.TrimSpace(repoPath))
	}
	return "webuddy://eject?" + q.Encode()
}
