package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

var (
	wsSyncBearerRe = regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._\-]{8,}`)
	wsSyncTokenRe  = regexp.MustCompile(`\b(sk-[A-Za-z0-9_\-]{12,}|ghp_[A-Za-z0-9]{16,}|gho_[A-Za-z0-9]{16,}|bind-[A-Za-z0-9_\-]{10,}|xoxb-[A-Za-z0-9\-]{12,}|cli_[A-Za-z0-9]{12,})\b`)
	wsSyncJWTRe    = regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{8,}\b`)
)

func redactWorkspaceSyncText(s string) string {
	s = wsSyncBearerRe.ReplaceAllString(s, `${1}[REDACTED]`)
	s = wsSyncTokenRe.ReplaceAllString(s, `[REDACTED_TOKEN]`)
	s = wsSyncJWTRe.ReplaceAllString(s, `[REDACTED_JWT]`)
	return s
}

func deterministicWorkspaceSyncID(ownerUserID int64, deviceID, worktreeID, repoName, branch string) string {
	key := fmt.Sprintf("%d|%s|%s|%s|%s", ownerUserID, strings.TrimSpace(deviceID), strings.TrimSpace(worktreeID), strings.TrimSpace(repoName), strings.TrimSpace(branch))
	sum := sha1.Sum([]byte(key))
	return "ws_" + hex.EncodeToString(sum[:10])
}

type workspaceSyncUpsertInput struct {
	ID                string                        `json:"id"`
	ProjectID         string                        `json:"projectId"`
	ProjectName       string                        `json:"projectName"`
	RepositoryID      string                        `json:"repositoryId"`
	RepoName          string                        `json:"repoName"`
	RepoURL           string                        `json:"repoUrl"`
	TopicID           string                        `json:"topicId"`
	IssueID           string                        `json:"issueId"`
	IssueKey          string                        `json:"issueKey"`
	DeviceID          string                        `json:"deviceId"`
	DeviceName        string                        `json:"deviceName"`
	DeviceOS          string                        `json:"deviceOs"`
	WorktreeID        string                        `json:"worktreeId"`
	WorktreePath      string                        `json:"worktreePath"`
	Branch            string                        `json:"branch"`
	HeadSHA           string                        `json:"headSha"`
	Dirty             bool                          `json:"dirty"`
	DirtySummary      string                        `json:"dirtySummary"`
	ModifiedFiles     []string                      `json:"modifiedFiles"`
	ToolID            string                        `json:"toolId"`
	ExternalSessionID string                        `json:"externalSessionId"`
	Title             string                        `json:"title"`
	Summary           string                        `json:"summary"`
	RecentTurns       []domain.WorkspaceSessionTurn `json:"recentTurns"`
	HandoffMarkdown   string                        `json:"handoffMarkdown"`
	KeyWork           bool                          `json:"keyWork"`
	Visibility        string                        `json:"visibility"` // private | project | team
	CheckpointID      string                        `json:"checkpointId"`
	Status            string                        `json:"status"`
	NotifyTeam        bool                          `json:"notifyTeam"`
}

func (h *workItemsHandlers) syncWorkspaceSessions(c *gin.Context) {
	if h.repo == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "store unavailable"})
		return
	}
	user, ok := h.requestUser(c.Request, true)
	if authRequired() && (!ok || user == nil) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return
	}
	var ownerID int64
	ownerName := ""
	if user != nil {
		ownerID = user.ID
		ownerName = strings.TrimSpace(user.ChineseName)
		if ownerName == "" {
			ownerName = strings.TrimSpace(user.LoginName)
		}
	}

	var body struct {
		Items []workspaceSyncUpsertInput `json:"items"`
		// Also accept a single item directly at top level.
		workspaceSyncUpsertInput
	}
	if !decode(c, &body) {
		return
	}
	items := body.Items
	if len(items) == 0 && (strings.TrimSpace(body.DeviceID) != "" || strings.TrimSpace(body.RepoName) != "" || strings.TrimSpace(body.Title) != "") {
		items = []workspaceSyncUpsertInput{body.workspaceSyncUpsertInput}
	}
	if len(items) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "items is required"})
		return
	}
	if len(items) > 30 {
		items = items[:30]
	}

	saved := make([]domain.WorkspaceSessionSync, 0, len(items))
	notifiedTotal := 0
	for _, in := range items {
		deviceID := strings.TrimSpace(in.DeviceID)
		if deviceID == "" {
			deviceID = "web-browser"
		}
		projectID := strings.TrimSpace(in.ProjectID)
		projectName := strings.TrimSpace(in.ProjectName)
		if projectID != "" {
			if !h.canReadProject(c, projectID) {
				c.JSON(http.StatusForbidden, gin.H{"error": "无权同步到该项目的工作区"})
				return
			}
			if proj, found := h.repo.Project(projectID); found && projectName == "" {
				projectName = proj.Name
			}
		}
		tenantID := ""
		if projectID != "" {
			tenantID = defaultTenantStore.projectTenant(projectID)
		}
		syncID := strings.TrimSpace(in.ID)
		if syncID == "" {
			syncID = deterministicWorkspaceSyncID(ownerID, deviceID, in.WorktreeID, in.RepoName, in.Branch)
		}
		status := strings.ToLower(strings.TrimSpace(in.Status))
		switch status {
		case "active", "paused", "handoff", "completed":
		default:
			status = "active"
		}
		files := make([]string, 0, min(len(in.ModifiedFiles), 40))
		for _, f := range in.ModifiedFiles {
			f = strings.TrimSpace(f)
			if f != "" && len(files) < 40 {
				files = append(files, f)
			}
		}
		turns := make([]domain.WorkspaceSessionTurn, 0, min(len(in.RecentTurns), 20))
		for _, t := range in.RecentTurns {
			txt := strings.TrimSpace(redactWorkspaceSyncText(t.Text))
			if txt == "" {
				continue
			}
			if len([]rune(txt)) > 600 {
				txt = string([]rune(txt)[:600]) + "…"
			}
			role := strings.ToLower(strings.TrimSpace(t.Role))
			if role != "user" && role != "assistant" && role != "system" {
				role = "user"
			}
			turns = append(turns, domain.WorkspaceSessionTurn{
				Role:      role,
				Text:      txt,
				Timestamp: strings.TrimSpace(t.Timestamp),
			})
			if len(turns) >= 20 {
				break
			}
		}
		handoff := redactWorkspaceSyncText(strings.TrimSpace(in.HandoffMarkdown))
		if len(handoff) > 16384 {
			handoff = handoff[:16384]
		}
		title := strings.TrimSpace(redactWorkspaceSyncText(in.Title))
		if title == "" {
			title = strings.TrimSpace(in.RepoName)
			if b := strings.TrimSpace(in.Branch); b != "" {
				title = strings.TrimSpace(title + " · " + b)
			}
		}
		vis := strings.ToLower(strings.TrimSpace(in.Visibility))
		switch vis {
		case "project", "team":
		default:
			vis = "private"
		}
		rec := domain.WorkspaceSessionSync{
			ID:                syncID,
			TenantID:          tenantID,
			OwnerUserID:       ownerID,
			OwnerName:         ownerName,
			ProjectID:         projectID,
			ProjectName:       projectName,
			RepositoryID:      strings.TrimSpace(in.RepositoryID),
			RepoName:          strings.TrimSpace(in.RepoName),
			RepoURL:           strings.TrimSpace(in.RepoURL),
			TopicID:           strings.TrimSpace(in.TopicID),
			IssueID:           strings.TrimSpace(in.IssueID),
			IssueKey:          strings.TrimSpace(in.IssueKey),
			DeviceID:          deviceID,
			DeviceName:        strings.TrimSpace(in.DeviceName),
			DeviceOS:          strings.TrimSpace(in.DeviceOS),
			WorktreeID:        strings.TrimSpace(in.WorktreeID),
			WorktreePath:      strings.TrimSpace(in.WorktreePath),
			Branch:            strings.TrimSpace(in.Branch),
			HeadSHA:           strings.TrimSpace(in.HeadSHA),
			Dirty:             in.Dirty,
			DirtySummary:      strings.TrimSpace(in.DirtySummary),
			ModifiedFiles:     files,
			ToolID:            strings.TrimSpace(in.ToolID),
			ExternalSessionID: strings.TrimSpace(in.ExternalSessionID),
			Title:             title,
			Summary:           strings.TrimSpace(redactWorkspaceSyncText(in.Summary)),
			RecentTurns:       turns,
			HandoffMarkdown:   handoff,
			KeyWork:           in.KeyWork,
			Visibility:        vis,
			CheckpointID:      strings.TrimSpace(in.CheckpointID),
			Status:            status,
			SyncedAt:          time.Now().UTC(),
		}
		upserted, err := h.repo.UpsertWorkspaceSessionSync(rec)
		if err != nil {
			c.JSON(http.StatusForbidden, gin.H{"error": err.Error()})
			return
		}
		saved = append(saved, upserted)
		if in.NotifyTeam && upserted.ProjectID != "" {
			q, _ := h.enqueueWorkspaceSyncNotification(upserted)
			notifiedTotal += q
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"ok":       true,
		"items":    saved,
		"notified": notifiedTotal,
	})
}

func (h *workItemsHandlers) listWorkspaceSessions(c *gin.Context) {
	if h.repo == nil {
		c.JSON(http.StatusOK, gin.H{"items": []domain.WorkspaceSessionSync{}})
		return
	}
	user, ok := h.requestUser(c.Request, true)
	if authRequired() && (!ok || user == nil) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return
	}
	var myID int64
	if user != nil {
		myID = user.ID
	}
	scope := strings.ToLower(strings.TrimSpace(c.DefaultQuery("scope", "mine")))
	projectID := strings.TrimSpace(c.Query("projectId"))
	deviceID := strings.TrimSpace(c.Query("deviceId"))
	keyOnly := c.Query("keyOnly") == "1" || strings.EqualFold(c.Query("keyOnly"), "true")

	filter := repo.WorkspaceSessionSyncFilter{
		ProjectID: projectID,
		DeviceID:  deviceID,
		KeyOnly:   keyOnly,
		Limit:     50,
	}
	if scope == "team" {
		if projectID != "" && !h.canReadProject(c, projectID) {
			c.JSON(http.StatusForbidden, gin.H{"error": "无权查看该项目同步记录"})
			return
		}
		accessible := h.accessibleProjectIDs(c)
		if len(accessible) == 0 && authRequired() {
			c.JSON(http.StatusOK, gin.H{"items": []domain.WorkspaceSessionSync{}})
			return
		}
		filter.ProjectIDs = accessible
		filter.SharedOnly = true // Team scope strictly excludes private cross-device drafts.
	} else {
		filter.OwnerUserID = myID
	}

	items, err := h.repo.ListWorkspaceSessionSyncs(filter)
	if err != nil {
		respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (h *workItemsHandlers) getWorkspaceSession(c *gin.Context) {
	if h.repo == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "sync record not found"})
		return
	}
	item, found, err := h.repo.GetWorkspaceSessionSync(c.Param("id"))
	if err != nil {
		respond(c, err)
		return
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "工作区同步记录不存在"})
		return
	}
	user, ok := h.requestUser(c.Request, true)
	if authRequired() && (!ok || user == nil) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return
	}
	if user != nil && item.OwnerUserID != user.ID && !h.isPlatformAdmin(c.Request) {
		isShared := item.Visibility == "project" || item.Visibility == "team"
		if !isShared || item.ProjectID == "" || !h.canReadProject(c, item.ProjectID) {
			c.JSON(http.StatusForbidden, gin.H{"error": "无权查看该工作区同步记录"})
			return
		}
	}
	c.JSON(http.StatusOK, gin.H{"item": item})
}

func (h *workItemsHandlers) deleteWorkspaceSession(c *gin.Context) {
	if h.repo == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "sync record not found"})
		return
	}
	user, ok := h.requestUser(c.Request, true)
	if authRequired() && (!ok || user == nil) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return
	}
	var myID int64
	if user != nil {
		myID = user.ID
	}
	err := h.repo.DeleteWorkspaceSessionSync(c.Param("id"), myID, h.isPlatformAdmin(c.Request))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "工作区同步记录不存在或无权删除"})
		return
	}
	if err != nil {
		respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (h *workItemsHandlers) notifyWorkspaceSession(c *gin.Context) {
	if h.repo == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "store unavailable"})
		return
	}
	item, found, err := h.repo.GetWorkspaceSessionSync(c.Param("id"))
	if err != nil {
		respond(c, err)
		return
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "工作区同步记录不存在"})
		return
	}
	user, ok := h.requestUser(c.Request, true)
	if authRequired() && (!ok || user == nil) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return
	}
	if user != nil && item.OwnerUserID != user.ID && !h.isPlatformAdmin(c.Request) {
		c.JSON(http.StatusForbidden, gin.H{"error": "只能推送自己的工作区同步记录"})
		return
	}
	var body struct {
		ProjectID string `json:"projectId"`
		Note      string `json:"note"`
	}
	_ = c.ShouldBindJSON(&body)
	if pid := strings.TrimSpace(body.ProjectID); pid != "" && h.canReadProject(c, pid) {
		item.ProjectID = pid
		if proj, ok := h.repo.Project(pid); ok {
			item.ProjectName = proj.Name
		}
	}
	if strings.TrimSpace(item.ProjectID) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请先绑定项目，再推送到飞书/通知机器人"})
		return
	}
	if note := strings.TrimSpace(body.Note); note != "" {
		item.Summary = note
	}
	queued, configured := h.enqueueWorkspaceSyncNotification(item)
	if !configured {
		c.JSON(http.StatusPreconditionFailed, gin.H{"error": "该项目尚未配置已启用的飞书或企业微信通知机器人，请先在项目「机器人」页添加。"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "queued": queued})
}

func (h *workItemsHandlers) enqueueWorkspaceSyncNotification(item domain.WorkspaceSessionSync) (queued int, configured bool) {
	if h.repo == nil || strings.TrimSpace(item.ProjectID) == "" {
		return 0, false
	}
	bots, err := h.repo.NotificationBots(item.ProjectID)
	if err != nil {
		return 0, false
	}
	var lines []string
	lines = append(lines, fmt.Sprintf("### 关键工作同步 · %s", nonEmptyStr(nonEmptyStr(item.Title, item.RepoName), "工作区进展")))
	meta := []string{}
	if item.ProjectName != "" {
		meta = append(meta, "项目："+item.ProjectName)
	}
	if item.OwnerName != "" {
		meta = append(meta, "成员："+item.OwnerName)
	}
	if item.DeviceName != "" {
		dev := item.DeviceName
		if item.DeviceOS != "" {
			dev += " (" + item.DeviceOS + ")"
		}
		meta = append(meta, "设备："+dev)
	}
	if len(meta) > 0 {
		lines = append(lines, strings.Join(meta, " · "))
	}
	if item.RepoName != "" || item.Branch != "" {
		shaShort := item.HeadSHA
		if len(shaShort) > 8 {
			shaShort = shaShort[:8]
		}
		gitLine := fmt.Sprintf("代码：`%s` · 分支 `%s`", nonEmptyStr(item.RepoName, "-"), nonEmptyStr(item.Branch, "-"))
		if shaShort != "" {
			gitLine += fmt.Sprintf(" (`%s`)", shaShort)
		}
		if item.Dirty && item.DirtySummary != "" {
			gitLine += " · " + item.DirtySummary
		}
		lines = append(lines, gitLine)
	}
	if item.Summary != "" {
		lines = append(lines, "进展摘要："+item.Summary)
	}
	if len(item.ModifiedFiles) > 0 {
		show := item.ModifiedFiles
		if len(show) > 6 {
			show = show[:6]
		}
		lines = append(lines, "关键变更文件："+strings.Join(show, "、"))
	}
	lines = append(lines, "查看与接力："+domain.NotificationURLMarker)
	content := strings.Join(lines, "\n")

	now := time.Now().UTC()
	eventKey := fmt.Sprintf("ws:%s:%d", item.ID, now.Unix())
	for _, b := range bots {
		if !b.Enabled || b.Target == nil || strings.TrimSpace(b.Target.ID) == "" {
			continue
		}
		configured = true
		id := domain.CollabNotificationDeliveryID(eventKey, b.ID)
		delivery := domain.NotificationDelivery{
			ID:            id,
			ProjectID:     item.ProjectID,
			BotID:         b.ID,
			SourceType:    "workspace_sync",
			SourceID:      item.ID,
			SourceName:    nonEmptyStr(nonEmptyStr(item.Title, item.RepoName), "工作区同步"),
			EventType:     "succeeded",
			WaitingPolicy: "event",
			TargetID:      b.Target.ID,
			TargetType:    b.Target.Type,
			TargetName:    b.Target.Name,
			Content:       content,
			Status:        "pending",
			NextAttemptAt: now,
			CreatedAt:     now,
		}
		if err := h.repo.CreateNotificationDelivery(delivery); err == nil {
			queued++
		}
	}
	return queued, configured
}

func (h *workItemsHandlers) canReadProject(c *gin.Context, projectID string) bool {
	if !authRequired() || h.isPlatformAdmin(c.Request) {
		return true
	}
	user, ok := h.requestUser(c.Request, true)
	if !ok || user == nil {
		return false
	}
	return h.projectMemberReads(projectID, user.ID)
}

func (h *workItemsHandlers) accessibleProjectIDs(c *gin.Context) []string {
	if h.repo == nil {
		return nil
	}
	projects := h.repo.Projects()
	out := make([]string, 0, len(projects))
	for _, p := range projects {
		if h.canReadProject(c, p.ID) {
			out = append(out, p.ID)
		}
	}
	return out
}
