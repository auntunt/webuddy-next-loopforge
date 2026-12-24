package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

var (
	collabDeviceIDRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{1,120}$`)
	collabSourceRefRe = regexp.MustCompile("`([^`\\s]{3,240})`")
)

func (h *collabHandlers) actorUserID(c *gin.Context) int64 {
	if u, ok := h.requestUser(c.Request, true); ok && u != nil {
		return u.ID
	}
	return 0
}

func lookupUserIDByNameIn(store *repo.Store, name string) int64 {
	want := strings.TrimSpace(name)
	if want == "" || store == nil {
		return 0
	}
	if u, ok := store.UserByLoginName(want); ok {
		return u.ID
	}
	for _, u := range store.Users() {
		if strings.EqualFold(strings.TrimSpace(u.LoginName), want) ||
			(strings.TrimSpace(u.ChineseName) != "" && strings.EqualFold(strings.TrimSpace(u.ChineseName), want)) {
			return u.ID
		}
	}
	return 0
}

func (h *collabHandlers) isProjectOwnerOrAdmin(c *gin.Context, projectID string) bool {
	if !authRequired() || h.isPlatformAdmin(c.Request) {
		return true
	}
	u, ok := h.requestUser(c.Request, true)
	if !ok || u == nil {
		return false
	}
	if projectID != "" {
		if p, found := h.repo.Project(projectID); found && p.OwnerID == u.ID {
			return true
		}
	}
	tid := defaultTenantStore.projectTenant(projectID)
	if role, in := defaultTenantStore.userTenantRole(tid, u.ID); in && (role == "owner" || role == "admin") {
		return true
	}
	return false
}

func (h *collabHandlers) isOrgOrPlatformAdmin(c *gin.Context, projectID string) bool {
	if !authRequired() || h.isPlatformAdmin(c.Request) {
		return true
	}
	u, ok := h.requestUser(c.Request, true)
	if !ok || u == nil {
		return false
	}
	tid := defaultTenantStore.projectTenant(projectID)
	role, in := defaultTenantStore.userTenantRole(tid, u.ID)
	return in && (role == "owner" || role == "admin")
}

func (h *collabHandlers) linkedIssueSummary(t domain.CollabTopic) *domain.CollabLinkedIssue {
	if strings.TrimSpace(t.LinkedIssueID) == "" || h.repo == nil {
		return nil
	}
	iss, ok := h.repo.Issue(t.LinkedIssueID)
	if !ok {
		return nil
	}
	key := iss.ID
	if iss.Number > 0 {
		key = fmt.Sprintf("#%d", iss.Number)
		if proj, found := h.repo.Project(iss.ProjectID); found && strings.TrimSpace(proj.Key) != "" {
			key = fmt.Sprintf("%s-%d", strings.ToUpper(strings.TrimSpace(proj.Key)), iss.Number)
		}
	}
	return &domain.CollabLinkedIssue{
		ID:     iss.ID,
		Key:    key,
		Number: iss.Number,
		Title:  iss.Title,
		Status: iss.Status,
		URL:    "/#/issues?issueId=" + iss.ID,
	}
}

func (h *collabHandlers) ensureLinkedIssue(t domain.CollabTopic) *domain.CollabLinkedIssue {
	if strings.TrimSpace(t.LinkedIssueID) == "" || strings.TrimSpace(t.ProjectID) == "" || h.repo == nil {
		return nil
	}
	if _, ok := h.repo.Issue(t.LinkedIssueID); !ok {
		if t.SourceIssueExplicit {
			return nil
		}
		iss := domain.Issue{
			ID:           t.LinkedIssueID,
			ProjectID:    t.ProjectID,
			Title:        t.Title,
			Description:  strings.TrimSpace(t.DocMarkdown) + "\n\n关联协作议题：#collab:" + t.ID,
			Kind:         "task",
			Priority:     "medium",
			Status:       "in_progress",
			SOPMode:      "none",
			RepositoryID: t.RepositoryID,
		}
		if err := h.repo.PutIssue(iss); err == nil {
			tid := defaultTenantStore.projectTenant(t.ProjectID)
			_, _, _ = h.repo.BindCollabIssueTopic(tid, t.ProjectID, iss.ID, t.ID)
			defaultEventHub.publish("issue_changed", t.ProjectID, iss.ID)
		}
	}
	return h.linkedIssueSummary(t)
}

func (h *collabHandlers) updateLinkedIssueStatus(t domain.CollabTopic, status string) {
	if strings.TrimSpace(t.LinkedIssueID) == "" || strings.TrimSpace(status) == "" || h.repo == nil {
		return
	}
	if _, err := h.repo.PatchIssue(t.LinkedIssueID, func(iss *domain.Issue) error {
		if iss.Status != status {
			iss.Status = status
		}
		return nil
	}); err == nil {
		defaultEventHub.publish("issue_changed", t.ProjectID, t.LinkedIssueID)
	}
}

func (h *collabHandlers) hasNotificationChannel(projectID string) bool {
	if strings.TrimSpace(projectID) == "" || h.repo == nil {
		return false
	}
	bots, err := h.repo.NotificationBots(projectID)
	if err != nil {
		return false
	}
	for _, b := range bots {
		if b.Enabled && b.Target != nil && strings.TrimSpace(b.Target.ID) != "" {
			return true
		}
	}
	return false
}

func (h *collabHandlers) enqueueCollabNotification(t domain.CollabTopic, eventKey, eventType, message string) (queued int, configured bool) {
	return h.enqueueCollabNotificationWithMeta(t, eventKey, eventType, message, "")
}

func (h *collabHandlers) enqueueCollabNotificationWithMeta(t domain.CollabTopic, eventKey, eventType, message, metaJSON string) (queued int, configured bool) {
	if strings.TrimSpace(t.ProjectID) == "" || h.repo == nil {
		return 0, false
	}
	bots, err := h.repo.NotificationBots(t.ProjectID)
	if err != nil {
		return 0, false
	}
	now := time.Now().UTC()
	for _, b := range bots {
		if !b.Enabled || b.Target == nil || strings.TrimSpace(b.Target.ID) == "" {
			continue
		}
		configured = true
		id := domain.CollabNotificationDeliveryID(eventKey, b.ID)
		if _, err := h.repo.NotificationDelivery(id); err == nil {
			continue // deduplicated
		}
		content := strings.TrimSpace(message) + "\n直达任务：" + domain.NotificationURLMarker
		item := domain.NotificationDelivery{
			ID:            id,
			ProjectID:     t.ProjectID,
			BotID:         b.ID,
			SourceType:    "collab_topic",
			SourceID:      t.ID,
			SourceName:    t.Title,
			EventType:     eventType,
			WaitingPolicy: "event",
			TargetID:      b.Target.ID,
			TargetType:    b.Target.Type,
			TargetName:    b.Target.Name,
			Content:       content,
			MetaJSON:      metaJSON,
			Status:        "pending",
			NextAttemptAt: now,
			CreatedAt:     now,
		}
		if err := h.repo.CreateNotificationDelivery(item); err == nil {
			queued++
		}
	}
	return queued, configured
}

func extractBlockingQuestions(entries []domain.CollabEntry) []domain.CollabBlockingQuestion {
	out := make([]domain.CollabBlockingQuestion, 0)
	for _, e := range entries {
		if e.Stance != "question" || strings.TrimSpace(e.MetaJSON) == "" {
			continue
		}
		var q domain.CollabBlockingQuestion
		if json.Unmarshal([]byte(e.MetaJSON), &q) != nil || strings.TrimSpace(q.QuestionID) == "" {
			continue
		}
		if q.Prompt == "" {
			q.Prompt = nonEmptyStr(e.Summary, e.BodyMarkdown)
		}
		if q.Status == "" {
			q.Status = "open"
		}
		out = append(out, q)
	}
	return out
}

const (
	collabHandoffCheckNotice    = "【转交接力提示】原设备已接单执行，可能已产生部分本地改动或外部副作用。请先核对仓库现状、已有提交与外部状态，确认无需重复执行后再继续完成剩余目标。"
	collabUnconfirmedStopNotice = "【未确认停止强行接管提示 / 转交接力提示】未能确认原设备已退出，旧进程可能仍在运行。接手前请务必核对原设备产物与外部状态，避免重复触发不可逆操作。"
)

func extractBlockingQuestionsForRound(entries []domain.CollabEntry, activeRound int) []domain.CollabBlockingQuestion {
	out := extractBlockingQuestions(entries)
	if activeRound <= 0 {
		return out
	}
	for i := range out {
		if out[i].Round > 0 && out[i].Round < activeRound && (out[i].Status == "" || out[i].Status == "open" || out[i].Status == "replied") {
			out[i].Status = "superseded"
		}
	}
	return out
}

func supersedeStaleBlockingQuestions(tx *repo.Store, entries []domain.CollabEntry, activeRound int) []string {
	if activeRound <= 0 {
		return nil
	}
	var archivedPrompts []string
	for _, e := range entries {
		if e.Stance != "question" || strings.TrimSpace(e.MetaJSON) == "" {
			continue
		}
		var q domain.CollabBlockingQuestion
		if json.Unmarshal([]byte(e.MetaJSON), &q) != nil || strings.TrimSpace(q.QuestionID) == "" {
			continue
		}
		if q.Round <= 0 || q.Round >= activeRound {
			continue
		}
		if q.Status != "" && q.Status != "open" && q.Status != "replied" {
			continue
		}
		wasOpen := q.Status == "" || q.Status == "open"
		q.Status = "superseded"
		raw, err := json.Marshal(q)
		if err != nil {
			continue
		}
		e.MetaJSON = string(raw)
		if _, err := tx.UpdateCollabEntry(e); err == nil && wasOpen {
			p := strings.TrimSpace(nonEmptyStr(q.Prompt, e.Summary))
			if p != "" {
				archivedPrompts = append(archivedPrompts, truncateText(p, 80))
			}
		}
	}
	return archivedPrompts
}

func closeBlockingQuestionsForCancel(tx *repo.Store, entries []domain.CollabEntry, round int) int {
	closed := 0
	for _, e := range entries {
		if e.Stance != "question" || strings.TrimSpace(e.MetaJSON) == "" {
			continue
		}
		var q domain.CollabBlockingQuestion
		if json.Unmarshal([]byte(e.MetaJSON), &q) != nil || strings.TrimSpace(q.QuestionID) == "" {
			continue
		}
		if round > 0 && q.Round > 0 && q.Round > round {
			continue
		}
		if q.Status != "" && q.Status != "open" && q.Status != "replied" {
			continue
		}
		q.Status = "closed"
		if raw, err := json.Marshal(q); err == nil {
			e.MetaJSON = string(raw)
			if _, err := tx.UpdateCollabEntry(e); err == nil {
				closed++
			}
		}
	}
	return closed
}

func cancelPendingReplyCommands(tx *repo.Store, topicID string, round int) {
	cmds, err := tx.ListCollabCommandsByFilter(topicID, []string{"queued", "claimed", "waiting_rule_fix", "waiting_catalog"}, "reply", 0, 100)
	if err != nil {
		return
	}
	for _, cm := range cmds {
		if round > 0 && cm.TargetRound > 0 && cm.TargetRound > round {
			continue
		}
		cm.Status = "cancelled"
		cm.RejectReason = "loop_cancelled: 任务已取消"
		_, _ = tx.UpdateCollabCommand(cm)
	}
}

func isTerminalCancelReject(reason string, run domain.CollabDispatchRun, hasRun bool) bool {
	if strings.Contains(reason, "loop_cancelled") || strings.Contains(reason, "Loop 已取消") {
		return true
	}
	return hasRun && strings.EqualFold(strings.TrimSpace(run.Status), "cancelled")
}

func formatCancellerLabel(actor, deviceName string) string {
	a := strings.TrimSpace(actor)
	d := strings.TrimSpace(deviceName)
	switch {
	case a != "" && d != "" && a != d:
		return fmt.Sprintf("%s（%s）", a, d)
	case a != "":
		return a
	case d != "":
		return d
	default:
		return "执行端"
	}
}

func applyCommandHandoffNotice(metaJSON, text string) string {
	if strings.TrimSpace(metaJSON) == "" || strings.Contains(text, "【转交接力提示】") || strings.Contains(text, "【未确认停止强行接管提示】") {
		return text
	}
	var m struct {
		HandoffNotice           string `json:"handoffNotice"`
		SideEffectCheckRequired bool   `json:"sideEffectCheckRequired"`
	}
	if json.Unmarshal([]byte(metaJSON), &m) != nil {
		return text
	}
	notice := strings.TrimSpace(m.HandoffNotice)
	if notice == "" && m.SideEffectCheckRequired {
		notice = collabHandoffCheckNotice
	}
	if notice == "" {
		return text
	}
	if strings.TrimSpace(text) == "" {
		return notice
	}
	return notice + "\n\n" + text
}

func deviceSupportsTool(dev domain.CollabDevice, tool string) bool {
	want := strings.ToLower(strings.TrimSpace(tool))
	if want == "" || len(dev.Tools) == 0 {
		return true
	}
	for _, t := range dev.Tools {
		if strings.EqualFold(strings.TrimSpace(t), want) {
			return true
		}
	}
	return false
}

func deviceHasCapability(dev domain.CollabDevice, want string) bool {
	target := strings.ToLower(strings.TrimSpace(want))
	if target == "" {
		return true
	}
	for _, capName := range dev.Capabilities {
		if strings.EqualFold(strings.TrimSpace(capName), target) {
			return true
		}
	}
	return false
}

func projectRepoCount(store *repo.Store, projectID string) int {
	pid := strings.TrimSpace(projectID)
	if store == nil || pid == "" {
		return 0
	}
	n := 0
	for _, rp := range store.Repositories() {
		if strings.TrimSpace(rp.ProjectID) == pid {
			n++
		}
	}
	return n
}

var collabCatalogRetryBackoff = 2 * time.Second

func (h *collabHandlers) eligibleDispatchDevices(c *gin.Context, t domain.CollabTopic, tool string) (ownedCapable, ownedOnline, otherOnline []domain.CollabDevice) {
	if h.repo == nil {
		return nil, nil, nil
	}
	all, err := h.repo.ListCollabDevices()
	if err != nil {
		return nil, nil, nil
	}
	if !authRequired() {
		for _, dev := range all {
			if dev.Status != "online" {
				continue
			}
			ownedOnline = append(ownedOnline, dev)
			if deviceSupportsTool(dev, tool) {
				ownedCapable = append(ownedCapable, dev)
			}
		}
		return ownedCapable, ownedOnline, nil
	}
	actorUID := h.actorUserID(c)
	isAdmin := h.isPlatformAdmin(c.Request)
	for _, dev := range all {
		if dev.Status != "online" {
			continue
		}
		if dev.OwnerUserID == actorUID || dev.OwnerUserID == 0 {
			ownedOnline = append(ownedOnline, dev)
			if deviceSupportsTool(dev, tool) {
				ownedCapable = append(ownedCapable, dev)
			}
			continue
		}
		if isAdmin && (t.ProjectID == "" || h.projectMemberReads(t.ProjectID, dev.OwnerUserID)) && deviceSupportsTool(dev, tool) {
			otherOnline = append(otherOnline, dev)
		}
	}
	return ownedCapable, ownedOnline, otherOnline
}

func (h *collabHandlers) canHandoffTopic(c *gin.Context, t domain.CollabTopic) bool {
	if c == nil || !authRequired() || strings.TrimSpace(t.ProjectID) == "" {
		return true
	}
	u, ok := h.requestUser(c.Request, true)
	if !ok || u == nil {
		return false
	}
	return h.isPlatformAdmin(c.Request) || h.projectWriterAllowed(c, t.ProjectID, u.ID)
}

func (h *collabHandlers) enrichTopicDetail(c *gin.Context, t domain.CollabTopic, entries []domain.CollabEntry, resp gin.H) {
	if li := h.linkedIssueSummary(t); li != nil {
		resp["linkedIssue"] = li
	}
	recentCmds, _ := h.repo.ListCollabCommands(t.ID, 50)
	activeCmds, _ := listActiveCollabCommands(h.repo, t.ID)
	cmds := mergeCollabCommands(recentCmds, activeCmds)
	if cmds == nil {
		cmds = []domain.CollabCommand{}
	}
	resp["commands"] = cmds
	latest, hasLatest, _ := h.repo.LatestCollabDispatchRun(t.ID)
	qs := extractBlockingQuestionsForRound(entries, t.ActiveRound)
	if hasLatest && strings.EqualFold(strings.TrimSpace(latest.Status), "cancelled") {
		for i := range qs {
			if (qs[i].Round <= 0 || latest.Round <= 0 || qs[i].Round <= latest.Round) &&
				(qs[i].Status == "" || qs[i].Status == "open" || qs[i].Status == "replied") {
				qs[i].Status = "closed"
			}
		}
	}
	var viewerUser domain.User
	var hasViewerUser bool
	viewerUID := int64(0)
	if c != nil {
		if u, ok := h.requestUser(c.Request, true); ok && u != nil {
			viewerUser = u.ToDomain()
			viewerUID = u.ID
			hasViewerUser = true
		}
	}
	for i := range qs {
		if qs[i].AssigneeUserID == 0 && strings.TrimSpace(qs[i].Assignee) != "" {
			qs[i].AssigneeUserID = lookupUserIDByNameIn(h.repo, qs[i].Assignee)
		}
		forMe := false
		if !authRequired() || !hasViewerUser || viewerUID == 0 {
			forMe = true
		} else if qs[i].AssigneeUserID > 0 {
			forMe = qs[i].AssigneeUserID == viewerUID
		} else if strings.TrimSpace(qs[i].Assignee) != "" {
			want := strings.TrimSpace(qs[i].Assignee)
			forMe = strings.EqualFold(want, strings.TrimSpace(viewerUser.LoginName)) ||
				(strings.TrimSpace(viewerUser.ChineseName) != "" && strings.EqualFold(want, strings.TrimSpace(viewerUser.ChineseName)))
		} else if len(qs[i].AllowedUserIDs) > 0 {
			forMe = slices.Contains(qs[i].AllowedUserIDs, viewerUID)
		} else {
			forMe = true
		}
		val := forMe
		qs[i].ForMe = &val
	}
	resp["questions"] = qs
	rules, conflicts := h.resolveEffectiveRules(t, "", 5)
	resp["rules"] = rules
	resp["ruleConflicts"] = conflicts
	resp["notificationConfigured"] = h.hasNotificationChannel(t.ProjectID)
	_, latestTR := latestTakeoverRequest(entries)
	canHandoff := false
	actorUID := int64(0)
	if c != nil {
		actorUID = h.actorUserID(c)
		activeTool := strings.TrimSpace(t.ExecutorTool)
		if activeTool == "" && latestTR != nil && latestTR.Status == "open" && latestTR.ToolExplicit && strings.TrimSpace(latestTR.RequestedTool) != "" {
			activeTool = strings.TrimSpace(latestTR.RequestedTool)
		}
		if activeTool == "" && hasLatest {
			activeTool = strings.TrimSpace(latest.BuilderModel)
		}
		ownedCapable, ownedOnline, otherOnline := h.eligibleDispatchDevices(c, t, activeTool)
		execOffline := false
		if t.ExecutorDeviceID != "" {
			if ed, ok, _ := h.repo.GetCollabDevice(t.ExecutorDeviceID); ok && ed.Status != "online" {
				execOffline = true
			}
		}
		seen := map[string]bool{}
		avail := make([]domain.CollabDevice, 0, len(ownedOnline)+len(otherOnline))
		addDev := func(d domain.CollabDevice) {
			if d.ID != "" && !seen[d.ID] {
				seen[d.ID] = true
				avail = append(avail, d)
			}
		}
		hasAltOwnedCapable := false
		for _, d := range ownedCapable {
			addDev(d)
			if d.ID != t.ExecutorDeviceID {
				hasAltOwnedCapable = true
			}
		}
		if len(ownedCapable) == 0 || (execOffline && !hasAltOwnedCapable) {
			for _, d := range otherOnline {
				addDev(d)
			}
		}
		for _, d := range ownedOnline {
			addDev(d)
		}
		resp["availableDevices"] = avail
		canHandoff = h.canHandoffTopic(c, t)
		resp["canHandoff"] = canHandoff
		if canHandoff {
			resp["takeoverCandidates"] = h.projectTakeoverCandidates(c, t, activeTool)
		}
	}
	if latestTR != nil {
		trView := redactedTakeoverCopy(latestTR)
		if c != nil && canViewTakeoverPrivateNote(actorUID, latestTR, canHandoff) {
			trView.PrivateNote = resolveTakeoverPrivateNote(h.repo, latestTR)
		}
		resp["takeoverRequest"] = trView
		if latestTR.Status == "open" {
			if tn := h.takeoverNotificationSummary(t, latestTR); tn != nil {
				resp["takeoverNotification"] = tn
			}
		}
	}
	if t.ExecutorDeviceID != "" {
		if dev, ok, err := h.repo.GetCollabDevice(t.ExecutorDeviceID); err == nil && ok {
			resp["executorDevice"] = dev
		}
	}
	if hasLatest {
		resp["latestRun"] = latest
		stateCmds := cmds
		if latest.Status == "stopping_old_device" || latest.Status == "stop_unconfirmed" {
			stateCmds = mergeCollabCommands(cmds, listHandoffStateCommands(h.repo, t.ID))
		}
		if stopState, stopReason, cancelID := computeHandoffStopState(h.repo, latest, stateCmds); stopState != "" {
			resp["handoffStopState"] = stopState
			if stopReason != "" {
				resp["handoffStopReason"] = stopReason
			}
			if cancelID != "" && (latest.Status == "stopping_old_device" || latest.Status == "stop_unconfirmed") {
				resp["handoffId"] = cancelID
			}
		}
		if latest.Status == "stopping_old_device" || latest.Status == "stop_unconfirmed" {
			cancelCmd, awaiting := findPendingHandoffUndo(stateCmds, t.ExecutorDeviceID)
			if cancelCmd != nil {
				resp["handoffId"] = cancelCmd.ID
				_, actID, _, initiatedBy, _, _, _, _, _, _ := parseHandoffCancelMeta(cancelCmd.MetaJSON)
				if actID != "" && len(awaiting) == 0 {
					if aw, ok, _ := h.repo.GetCollabCommand(actID); ok && aw.Status == "awaiting_stop" {
						awaiting = []domain.CollabCommand{aw}
					}
				}
				resp["handoffInitiatedBy"] = nonEmptyStr(initiatedBy, nonEmptyStr(cancelCmd.CreatedBy, latest.CreatedBy))
				resp["handoffTargetDeviceId"] = t.ExecutorDeviceID
				resp["handoffTargetDeviceName"] = t.ExecutorDeviceName
				if cancelCmd.Status == "queued" && len(awaiting) > 0 {
					resp["canUndoHandoff"] = true
				}
			}
		}
		dec := deliveryDecision(t, entries)
		if isActiveCollabRun(latest.Status) && dec.DecidedAt != nil && dec.DecidedAt.After(latest.CreatedAt) {
			resp["pendingDecisionAdoption"] = gin.H{
				"decisionEntryId": dec.DecisionEntryID,
				"revisionNumber":  dec.RevisionNumber,
				"summary":         dec.Summary,
				"message":         "运行中新增决议，将在下一安全阶段按版本采纳",
			}
		}
	}
	if allSources, sErr := h.repo.ListCollabSources(t.ID); sErr == nil {
		if sheet, shErr := h.buildUnifiedDeliverySheet(t, entries); shErr == nil {
			ws := h.buildCollabWorkSummary(c, t, entries, allSources, sheet)
			resp["workSummary"] = ws
			if ws.EnvBlock != nil {
				resp["envBlock"] = ws.EnvBlock
			}
		}
	}
}

func isActiveCollabRun(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "queued", "queued_for_device", "waiting_catalog", "stopping_old_device", "stop_unconfirmed", "running", "verifying":
		return true
	}
	return false
}

// resolveEffectiveRules selects bounded, approved, non-revoked, non-expired rules
// visible to t.ProjectID inside the project's tenant, plus any detected conflicts.
func (h *collabHandlers) resolveEffectiveRules(t domain.CollabTopic, extraQuery string, maxRules int) ([]domain.CollabRuleRef, []domain.CollabRuleConflict) {
	rules, conflicts, _, _ := h.resolveEffectiveRulesDetailed(t, extraQuery, maxRules)
	return rules, conflicts
}

func formatMandatoryBudgetError(omitted, truncated []domain.CollabRuleRef) string {
	var parts []string
	if len(omitted) > 0 {
		names := make([]string, 0, min(len(omitted), 5))
		for i := 0; i < len(omitted) && i < 5; i++ {
			names = append(names, nonEmptyStr(omitted[i].Title, omitted[i].ID))
		}
		parts = append(parts, fmt.Sprintf("有 %d 条强制规则超出单轮预算未能纳入（%s）", len(omitted), strings.Join(names, "、")))
	}
	if len(truncated) > 0 {
		names := make([]string, 0, min(len(truncated), 5))
		for i := 0; i < len(truncated) && i < 5; i++ {
			names = append(names, nonEmptyStr(truncated[i].Title, truncated[i].ID))
		}
		parts = append(parts, fmt.Sprintf("有 %d 条强制规则超过单条长度上限会被截断（%s）", len(truncated), strings.Join(names, "、")))
	}
	return strings.Join(parts, "；") + "。为避免遗漏强制业务条件，已阻止本次派发；请精简或合并规则后再试。"
}

func mandatoryRulesBudgetDeliveryError(omitted, truncated []domain.CollabRuleRef) *deliveryError {
	if len(omitted) == 0 && len(truncated) == 0 {
		return nil
	}
	return &deliveryError{
		status:  409,
		code:    "mandatory_rules_budget_exceeded",
		message: formatMandatoryBudgetError(omitted, truncated),
		extra: map[string]any{
			"omittedMandatoryRules":   omitted,
			"truncatedMandatoryRules": truncated,
		},
	}
}

func mergeUniqueRuleRefs(a, b []domain.CollabRuleRef) []domain.CollabRuleRef {
	if len(b) == 0 {
		return a
	}
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]domain.CollabRuleRef, 0, len(a)+len(b))
	for _, r := range a {
		if r.ID != "" && seen[r.ID] {
			continue
		}
		if r.ID != "" {
			seen[r.ID] = true
		}
		out = append(out, r)
	}
	for _, r := range b {
		if r.ID != "" && seen[r.ID] {
			continue
		}
		if r.ID != "" {
			seen[r.ID] = true
		}
		out = append(out, r)
	}
	return out
}

// validateMandatoryRulesForCommand is the single shared completeness check used by
// dispatch, follow-up, human-question reply, handoff, takeover, auto-reverify, and
// device claim so truncated or omitted mandatory rules are never silently executed.
func (h *collabHandlers) validateMandatoryRulesForCommand(
	t domain.CollabTopic,
	entries []domain.CollabEntry,
	sources []domain.CollabSource,
	extraInstruction string,
	extraRuleQuery string,
) (frozenCollabContext, *deliveryError) {
	frozen := h.buildFrozenContext(t, entries, sources, extraInstruction)
	if strings.TrimSpace(extraRuleQuery) != "" {
		extraRules, extraConflicts, extraOmitted, extraTruncated := h.resolveEffectiveRulesDetailed(t, extraRuleQuery, 5)
		frozen.Rules = extraRules
		frozen.Conflicts = extraConflicts
		frozen.RulesMarkdown = strings.TrimSpace(formatCollabRulesSection(extraRules, extraConflicts))
		frozen.OmittedMandatoryRules = mergeUniqueRuleRefs(frozen.OmittedMandatoryRules, extraOmitted)
		frozen.TruncatedMandatoryRules = mergeUniqueRuleRefs(frozen.TruncatedMandatoryRules, extraTruncated)
	}
	return frozen, mandatoryRulesBudgetDeliveryError(frozen.OmittedMandatoryRules, frozen.TruncatedMandatoryRules)
}

func waitingRuleFixReason(kind, detail string) string {
	detail = strings.TrimSpace(detail)
	switch kind {
	case "reply":
		if detail == "" {
			return "答复已保存，等待规则精简"
		}
		return "答复已保存，等待规则精简：" + detail
	case "continue":
		if detail == "" {
			return "修改要求已保存，等待规则精简"
		}
		return "修改要求已保存，等待规则精简：" + detail
	default:
		if detail == "" {
			return "任务已保存，等待规则精简"
		}
		return "任务已保存，等待规则精简：" + detail
	}
}

func (h *collabHandlers) resolveEffectiveRulesDetailed(t domain.CollabTopic, extraQuery string, maxRules int) ([]domain.CollabRuleRef, []domain.CollabRuleConflict, []domain.CollabRuleRef, []domain.CollabRuleRef) {
	if maxRules <= 0 {
		maxRules = 5
	}
	rules := []domain.CollabRuleRef{}
	conflicts := []domain.CollabRuleConflict{}
	omittedMandatory := []domain.CollabRuleRef{}
	truncatedMandatory := []domain.CollabRuleRef{}
	if strings.TrimSpace(t.ProjectID) == "" {
		return rules, conflicts, omittedMandatory, truncatedMandatory
	}
	tid := defaultTenantStore.projectTenant(t.ProjectID)
	query := strings.TrimSpace(t.Title + " " + extraQuery + " " + truncateText(t.DocMarkdown, 300))
	// 1. Collect all approved, non-revoked, non-expired rules in scope; put mandatory
	//    rules FIRST so ordinary reference rules can never evict them from the budget.
	allApproved := defaultSharedKBStore.listForProject(tid, t.ProjectID, "", "collab_rule")
	var mandatoryItems []SharedKnowledgeItem
	mandatoryIDs := map[string]bool{}
	for _, it := range allApproved {
		if !it.Mandatory || !isSharedKBApproved(it) {
			continue
		}
		scope := effectiveSharedKBScope(it)
		if scope == "project" && it.SourceProjectID != t.ProjectID {
			continue
		}
		mandatoryItems = append(mandatoryItems, it)
		mandatoryIDs[it.ID] = true
	}
	var ordinaryItems []SharedKnowledgeItem
	if query != "" {
		for _, it := range defaultSharedKBStore.listForProject(tid, t.ProjectID, query, "collab_rule") {
			if mandatoryIDs[it.ID] || !isSharedKBApproved(it) {
				continue
			}
			scope := effectiveSharedKBScope(it)
			if scope == "project" && it.SourceProjectID != t.ProjectID {
				continue
			}
			ordinaryItems = append(ordinaryItems, it)
		}
	}
	seen := map[string]bool{}
	var pickedItems []SharedKnowledgeItem
	buildRef := func(it SharedKnowledgeItem, maxItemRunes int) (domain.CollabRuleRef, int) {
		scope := effectiveSharedKBScope(it)
		fullContent := strings.TrimSpace(it.Content)
		delivered := fullContent
		truncated := false
		contentRunes := []rune(fullContent)
		if maxItemRunes > 0 && len(contentRunes) > maxItemRunes {
			delivered = string(contentRunes[:maxItemRunes]) + "…"
			contentRunes = []rune(delivered)
			truncated = true
		}
		fullSum := sha256.Sum256([]byte(fmt.Sprintf("%s@%d:%s", it.ID, max(1, it.Version), fullContent)))
		deliveredSum := sha256.Sum256([]byte(fmt.Sprintf("%s@%d:%s", it.ID, max(1, it.Version), delivered)))
		ref := domain.CollabRuleRef{
			ID:                   it.ID,
			Version:              max(1, it.Version),
			Scope:                scope,
			Title:                strings.TrimSpace(it.Title),
			Content:              delivered,
			AcceptanceCheck:      strings.TrimSpace(it.AcceptanceCheck),
			SourceTopicID:        it.SourceTopicID,
			SourceEntryID:        it.SourceEntryID,
			ApprovedBy:           nonEmptyStr(it.ApprovedBy, it.VerifiedBy),
			ContentHash:          hex.EncodeToString(fullSum[:8]),
			DeliveredContentHash: hex.EncodeToString(deliveredSum[:8]),
			Truncated:            truncated,
			Mandatory:            it.Mandatory,
		}
		return ref, len(contentRunes)
	}
	appendRule := func(it SharedKnowledgeItem, maxItemRunes int) (int, domain.CollabRuleRef) {
		ref, rLen := buildRef(it, maxItemRunes)
		rules = append(rules, ref)
		pickedItems = append(pickedItems, it)
		seen[it.ID] = true
		return rLen, ref
	}
	const (
		maxMandatoryRules       = 100
		maxMandatoryRunes       = 64000
		maxSingleMandatoryRunes = 16000
		maxSingleOrdinaryRunes  = 4000
		maxOrdinaryRunes        = 16000
	)
	mandatoryCount := 0
	mandatoryRunes := 0
	for _, it := range mandatoryItems {
		if seen[it.ID] {
			continue
		}
		rLen := len([]rune(strings.TrimSpace(it.Content)))
		if mandatoryCount >= maxMandatoryRules || (mandatoryCount > 0 && mandatoryRunes+min(rLen, maxSingleMandatoryRunes) > maxMandatoryRunes) {
			omittedRef, _ := buildRef(it, 200)
			omittedMandatory = append(omittedMandatory, omittedRef)
			seen[it.ID] = true
			continue
		}
		usedRunes, ref := appendRule(it, maxSingleMandatoryRunes)
		mandatoryRunes += usedRunes
		mandatoryCount++
		if ref.Truncated {
			truncatedMandatory = append(truncatedMandatory, ref)
		}
	}
	ordinaryCount := 0
	ordinaryRunes := 0
	for _, it := range ordinaryItems {
		if seen[it.ID] || ordinaryCount >= maxRules {
			break
		}
		rLen := len([]rune(strings.TrimSpace(it.Content)))
		if ordinaryCount > 0 && ordinaryRunes+min(rLen, maxSingleOrdinaryRunes) > maxOrdinaryRunes {
			break
		}
		usedRunes, _ := appendRule(it, maxSingleOrdinaryRunes)
		ordinaryRunes += usedRunes
		ordinaryCount++
	}
	// Detect direct contradictions across matched approved rules without silently picking one.
	for i := 0; i < len(pickedItems); i++ {
		if pickedItems[i].Conflict {
			conflicts = append(conflicts, domain.CollabRuleConflict{
				RuleAID: pickedItems[i].ID,
				Reason:  nonEmptyStr(pickedItems[i].ConflictNote, "规则存在未解决冲突"),
			})
		}
		for j := i + 1; j < len(pickedItems); j++ {
			if ok, note := detectSharedKBConflict(pickedItems[i], pickedItems[j]); ok {
				conflicts = append(conflicts, domain.CollabRuleConflict{
					RuleAID: pickedItems[i].ID,
					RuleBID: pickedItems[j].ID,
					Reason:  note,
				})
			}
		}
	}
	return rules, conflicts, omittedMandatory, truncatedMandatory
}

func formatCollabRulesSection(rules []domain.CollabRuleRef, conflicts []domain.CollabRuleConflict) string {
	var b strings.Builder
	if len(rules) > 0 {
		b.WriteString("## 本次生效的已批准规则（仅含授权范围内已确认规则）\n")
		for _, r := range rules {
			tag := ""
			if r.Mandatory {
				tag = " | 强制"
			}
			fmt.Fprintf(&b, "- [%s@v%d | %s%s] %s：%s\n", r.ID, r.Version, r.Scope, tag, r.Title, r.Content)
			if r.AcceptanceCheck != "" {
				fmt.Fprintf(&b, "  验收项：%s\n", r.AcceptanceCheck)
			}
			if r.SourceTopicID != "" || r.ApprovedBy != "" {
				fmt.Fprintf(&b, "  出处：议题 %s / 条目 %s（审批人：%s）\n", r.SourceTopicID, r.SourceEntryID, nonEmptyStr(r.ApprovedBy, "已确认"))
			}
		}
	}
	if len(conflicts) > 0 {
		b.WriteString("\n## 规则冲突提醒（需人工裁定，切勿静默忽略）\n")
		for _, cf := range conflicts {
			fmt.Fprintf(&b, "- %s vs %s：%s\n", cf.RuleAID, nonEmptyStr(cf.RuleBID, "历史版本"), cf.Reason)
		}
	}
	return b.String()
}

type frozenCollabContext struct {
	ContextVersion     int                         `json:"contextVersion"`
	TopicUpdatedAt     time.Time                   `json:"topicUpdatedAt"`
	DecisionRevision   int                         `json:"decisionRevision"`
	DecisionEntryID    string                      `json:"decisionEntryId,omitempty"`
	Rules                   []domain.CollabRuleRef      `json:"rules"`
	OmittedMandatoryRules   []domain.CollabRuleRef      `json:"omittedMandatoryRules,omitempty"`
	TruncatedMandatoryRules []domain.CollabRuleRef      `json:"truncatedMandatoryRules,omitempty"`
	Conflicts               []domain.CollabRuleConflict `json:"conflicts"`
	RulesMarkdown      string                      `json:"rulesMarkdown"`
	BasePromptMarkdown string                      `json:"basePromptMarkdown"`
	PromptMarkdown      string                      `json:"promptMarkdown"`
	ExpectedFiles       []string                    `json:"expectedFiles,omitempty"`
	DeliverableContract domain.DeliverableContract  `json:"deliverableContract"`
	VerifyCmd           string                      `json:"verifyCmd,omitempty"`
	RepositoryID        string                      `json:"repositoryId,omitempty"`
	BaseBranch          string                      `json:"baseBranch,omitempty"`
	HeadCommitSHA       string                      `json:"headCommitSha,omitempty"`
	BoundWorkspaceID    string                      `json:"boundWorkspaceId,omitempty"`
	MaxAttempts         int                         `json:"maxAttempts,omitempty"`
	MaxDurationSec     int                         `json:"maxDurationSec,omitempty"`
	SnapshotHash       string                      `json:"snapshotHash"`
}

func topicSourceExcludeNames(sources []domain.CollabSource) []string {
	exclude := make([]string, 0, len(sources)*2)
	for _, s := range sources {
		if strings.HasPrefix(s.Caption, "artifact:") {
			continue
		}
		if s.FileName != "" {
			exclude = append(exclude, s.FileName)
		}
		if s.RepoRelativePath != "" {
			exclude = append(exclude, s.RepoRelativePath)
		}
	}
	return exclude
}

func nonNilStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	return slices.Clone(in)
}

func applyContractMeta(m map[string]any, c domain.DeliverableContract) {
	c = c.Normalize()
	m["expectedFiles"] = nonNilStrings(c.ExpectedFiles)
	m["hasExpectedFiles"] = true
	m["onlyExts"] = nonNilStrings(c.OnlyExts)
	m["forbiddenFiles"] = nonNilStrings(c.ForbiddenFiles)
	m["forbiddenExts"] = nonNilStrings(c.ForbiddenExts)
}

func appendUniqueFold(dst []string, items ...string) []string {
	for _, it := range items {
		trimmed := strings.TrimSpace(it)
		if trimmed == "" {
			continue
		}
		dup := false
		for _, cur := range dst {
			if strings.EqualFold(strings.TrimSpace(cur), trimmed) {
				dup = true
				break
			}
		}
		if !dup {
			dst = append(dst, trimmed)
		}
	}
	return dst
}

func formatUpperExts(exts []string) string {
	out := make([]string, 0, len(exts))
	for _, e := range exts {
		if u := strings.ToUpper(strings.TrimSpace(e)); u != "" && !slices.Contains(out, u) {
			out = append(out, u)
		}
	}
	return strings.Join(out, " / ")
}

func topicDeliverableContract(t domain.CollabTopic, sources []domain.CollabSource) domain.DeliverableContract {
	goal := strings.TrimSpace(t.Title + "\n" + t.DocMarkdown + "\n" + t.AcceptanceCriteria)
	d := domain.ParseDeliverableDirective(goal, topicSourceExcludeNames(sources))
	return domain.ApplyDeliverableContract(domain.DeliverableContract{}, d, "topic", max(1, t.ContextVersion))
}

func topicExpectedFiles(t domain.CollabTopic, sources []domain.CollabSource) []string {
	return topicDeliverableContract(t, sources).ExpectedFiles
}

func effectiveTopicDeliverableContract(t domain.CollabTopic, entries []domain.CollabEntry, sources []domain.CollabSource) (domain.DeliverableContract, bool) {
	base := topicDeliverableContract(t, sources)
	baseKey := base.ContractKey()
	curCV := max(1, t.ContextVersion)
	for i := len(entries) - 1; i >= 0; i-- {
		raw := strings.TrimSpace(entries[i].MetaJSON)
		if raw == "" || (!strings.Contains(raw, "hasDeliverableContract") && !strings.Contains(raw, "hasExpectedFiles")) {
			continue
		}
		var m struct {
			Status                 string                     `json:"status"`
			HasDeliverableContract bool                       `json:"hasDeliverableContract"`
			DeliverableContract    domain.DeliverableContract `json:"deliverableContract"`
			BaseContractKey        string                     `json:"baseContractKey"`
			HasExpectedFiles       bool                       `json:"hasExpectedFiles"`
			ExpectedFiles          []string                   `json:"expectedFiles"`
			ContextVersion         int                        `json:"contextVersion"`
		}
		if json.Unmarshal([]byte(raw), &m) != nil {
			continue
		}
		if entries[i].Kind == "takeover_request" && m.Status == "cancelled" {
			continue
		}
		if m.HasDeliverableContract {
			if m.BaseContractKey == baseKey || (m.BaseContractKey == "" && m.ContextVersion >= curCV) {
				return m.DeliverableContract.Normalize(), true
			}
			continue
		}
		if m.HasExpectedFiles && m.BaseContractKey == "" && m.ContextVersion >= curCV {
			return domain.DeliverableContract{
				ExpectedFiles:  slices.Clone(m.ExpectedFiles),
				Source:         "legacy",
				ContextVersion: m.ContextVersion,
			}.Normalize(), true
		}
	}
	return base, false
}

func (h *collabHandlers) buildFrozenContext(t domain.CollabTopic, entries []domain.CollabEntry, sources []domain.CollabSource, extraInstruction string) frozenCollabContext {
	dec := deliveryDecision(t, entries)
	rules, conflicts, omittedMandatory, truncatedMandatory := h.resolveEffectiveRulesDetailed(t, extraInstruction, 5)
	rulesSection := strings.TrimSpace(formatCollabRulesSection(rules, conflicts))
	var head strings.Builder
	fmt.Fprintf(&head, "# 协作议题：%s\n\n", t.Title)
	fmt.Fprintf(&head, "## 冻结上下文快照\n- 议题：%s\n- 项目：%s\n- 仓库：%s\n- 基线分支：%s\n- 上下文版本：v%d（更新于 %s）\n- 决议修订：R%d\n",
		t.ID, t.ProjectID, t.RepositoryID, t.BaseBranch, max(1, t.ContextVersion), t.UpdatedAt.UTC().Format(time.RFC3339), dec.RevisionNumber)
	if t.LinkedIssueID != "" {
		fmt.Fprintf(&head, "- 关联需求：%s\n", t.LinkedIssueID)
	}
	if strings.TrimSpace(t.AcceptanceCriteria) != "" {
		fmt.Fprintf(&head, "\n## 验收条件\n%s\n", strings.TrimSpace(t.AcceptanceCriteria))
	}
	contract, contractOverridden := effectiveTopicDeliverableContract(t, entries, sources)
	expectedFiles := contract.ExpectedFiles
	if contractOverridden {
		head.WriteString("\n## 本轮生效交付目标（已按最新修改要求更新，替代冲突旧目标）\n")
		if len(expectedFiles) == 0 {
			head.WriteString("- 原先指定的冲突旧文件已取消，请严格按最新修改要求交付。\n")
		} else {
			for _, ef := range expectedFiles {
				fmt.Fprintf(&head, "- `%s`\n", ef)
			}
		}
		if len(contract.OnlyExts) > 0 {
			fmt.Fprintf(&head, "- 仅允许交付格式：%s（请勿在本轮额外输出或修改其他格式的业务交付文件）\n", formatUpperExts(contract.OnlyExts))
		}
		if len(contract.ForbiddenExts) > 0 {
			fmt.Fprintf(&head, "- 禁止交付格式：%s\n", formatUpperExts(contract.ForbiddenExts))
		}
		if len(contract.ForbiddenFiles) > 0 {
			fmt.Fprintf(&head, "- 禁止交付文件：%s\n", strings.Join(contract.ForbiddenFiles, "、"))
		}
	}
	var tail strings.Builder
	fmt.Fprintf(&tail, "\n## 文档正文（已冻结 v%d）\n%s\n", max(1, t.ContextVersion), t.DocMarkdown)
	var userSources []domain.CollabSource
	for _, s := range sources {
		if !strings.HasPrefix(s.Caption, "artifact:") {
			userSources = append(userSources, s)
		}
	}
	if len(userSources) > 0 {
		tail.WriteString("\n## 源头素材\n")
		for _, s := range userSources {
			fmt.Fprintf(&tail, "- %s（%s）\n", nonEmptyStr(s.RepoRelativePath, s.FileName), nonEmptyStr(s.Caption, s.FileName))
		}
	}
	if dec.DecisionEntryID != "" {
		for _, e := range entries {
			if e.ID == dec.DecisionEntryID {
				fmt.Fprintf(&tail, "\n## 最新正式决议（R%d）\n%s\n%s\n", dec.RevisionNumber, e.Summary, e.BodyMarkdown)
				break
			}
		}
	}
	cycleBoundary := currentCycleBoundaryIndex(entries)
	entryIdx := make(map[string]int, len(entries))
	for i, e := range entries {
		if e.ID != "" {
			entryIdx[e.ID] = i
		}
	}
	if _, open := collabConsensus(t, entries); len(open) > 0 {
		var activeOpen []domain.CollabEntry
		for _, e := range open {
			if idx, ok := entryIdx[e.ID]; ok && idx <= cycleBoundary {
				continue
			}
			activeOpen = append(activeOpen, e)
		}
		if len(activeOpen) > 0 {
			tail.WriteString("\n## 未解决意见与修改要求\n")
			for _, e := range activeOpen {
				fmt.Fprintf(&tail, "- [%s] %s：%s\n", e.AuthorName, e.Summary, e.BodyMarkdown)
			}
		}
	}
	seenAnsweredQ := map[string]bool{}
	var answeredQs []domain.CollabBlockingQuestion
	for i, e := range entries {
		if i <= cycleBoundary {
			continue
		}
		if e.Stance != "question" || strings.TrimSpace(e.MetaJSON) == "" {
			continue
		}
		var q domain.CollabBlockingQuestion
		if json.Unmarshal([]byte(e.MetaJSON), &q) != nil || strings.TrimSpace(q.QuestionID) == "" {
			continue
		}
		if strings.TrimSpace(q.Reply) == "" || seenAnsweredQ[q.QuestionID] {
			continue
		}
		if q.Status != "replied" && q.Status != "resolved" && q.Status != "superseded" {
			continue
		}
		if q.Prompt == "" {
			q.Prompt = strings.TrimSpace(nonEmptyStr(e.Summary, e.BodyMarkdown))
		}
		seenAnsweredQ[q.QuestionID] = true
		answeredQs = append(answeredQs, q)
	}
	if len(answeredQs) > 0 {
		tail.WriteString("\n## 本次任务已确认的业务答复（仅用于本任务，不作为全员规则）\n")
		for _, aq := range answeredQs {
			if by := strings.TrimSpace(aq.RepliedBy); by != "" {
				fmt.Fprintf(&tail, "- 问：%s\n  答（%s）：%s\n", aq.Prompt, by, strings.TrimSpace(aq.Reply))
			} else {
				fmt.Fprintf(&tail, "- 问：%s\n  答：%s\n", aq.Prompt, strings.TrimSpace(aq.Reply))
			}
		}
	}
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Kind != "takeover_request" || strings.TrimSpace(entries[i].MetaJSON) == "" {
			continue
		}
		var req collabTakeoverRequest
		if json.Unmarshal([]byte(entries[i].MetaJSON), &req) == nil && req.ID != "" && req.Status != "cancelled" {
			if tr := strings.TrimSpace(req.TaskRequirement); tr != "" {
				fmt.Fprintf(&tail, "\n## 交办补充任务要求（仅用于本任务，不作为全员规则）\n%s\n", tr)
				break
			}
		}
	}
	if strings.TrimSpace(extraInstruction) != "" {
		fmt.Fprintf(&tail, "\n## 本次追加指示\n%s\n", strings.TrimSpace(extraInstruction))
	}
	frozenUserIntent := strings.TrimSpace(head.String() + tail.String())
	if !contract.RequiresArtifactFiles() && domain.IsTextOnlyDeliveryGoal(frozenUserIntent, expectedFiles) {
		tail.WriteString("\n## 交付要求\n" + domain.CollabDeliveryFooterReadOnly + "\n")
	} else {
		tail.WriteString("\n## 交付要求\n" + domain.CollabDeliveryFooterArtifact + "\n")
	}
	basePrompt := head.String() + tail.String()
	prompt := basePrompt
	if rulesSection != "" {
		prompt = head.String() + "\n" + rulesSection + "\n" + tail.String()
	}
	sum := sha256.Sum256([]byte(prompt))
	return frozenCollabContext{
		ContextVersion:     max(1, t.ContextVersion),
		TopicUpdatedAt:     t.UpdatedAt,
		DecisionRevision:   dec.RevisionNumber,
		DecisionEntryID:    dec.DecisionEntryID,
		Rules:                   rules,
		OmittedMandatoryRules:   omittedMandatory,
		TruncatedMandatoryRules: truncatedMandatory,
		Conflicts:               conflicts,
		RulesMarkdown:      rulesSection,
		BasePromptMarkdown: basePrompt,
		PromptMarkdown:      prompt,
		ExpectedFiles:       expectedFiles,
		DeliverableContract: contract,
		VerifyCmd:           t.VerifyCmd,
		RepositoryID:        t.RepositoryID,
		BaseBranch:          t.BaseBranch,
		HeadCommitSHA:       t.HeadCommitSHA,
		BoundWorkspaceID:    t.BoundWorkspaceID,
		MaxAttempts:         t.MaxAttempts,
		MaxDurationSec:     t.MaxDurationSec,
		SnapshotHash:       hex.EncodeToString(sum[:8]),
	}
}

func checkExpectedTopicVersion(fresh domain.CollabTopic, expectedUpdatedAt string, expectedContextVersion int) error {
	if raw := strings.TrimSpace(expectedUpdatedAt); raw != "" {
		if ts, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			if !fresh.UpdatedAt.Truncate(time.Millisecond).Equal(ts.Truncate(time.Millisecond)) {
				return &deliveryError{status: 409, code: "topic_conflict", message: "文档已被其他协作者更新，请刷新后再启动", current: &fresh}
			}
		}
	}
	if expectedContextVersion > 0 && fresh.ContextVersion > 0 && fresh.ContextVersion != expectedContextVersion {
		return &deliveryError{status: 409, code: "topic_conflict", message: "文档版本已更新，请刷新后再启动", current: &fresh}
	}
	return nil
}

// POST /api/collab/devices/heartbeat
func (h *collabHandlers) deviceHeartbeat(c *gin.Context) {
	u, ok := h.requestUser(c.Request, true)
	if authRequired() && (!ok || u == nil) {
		collabError(c, 401, errors.New("请先登录"))
		return
	}
	var uid int64
	if ok && u != nil {
		uid = u.ID
	}
	var in struct {
		DeviceID     string   `json:"deviceId"`
		Name         string   `json:"name"`
		OS           string   `json:"os"`
		Arch         string   `json:"arch"`
		Tools        []string `json:"tools"`
		Capabilities []string `json:"capabilities"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		collabError(c, 400, err)
		return
	}
	id := strings.TrimSpace(in.DeviceID)
	if !collabDeviceIDRe.MatchString(id) {
		collabError(c, 400, errors.New("invalid deviceId"))
		return
	}
	if existing, found, err := h.repo.GetCollabDevice(id); err == nil && found {
		if authRequired() && !h.isPlatformAdmin(c.Request) && existing.OwnerUserID != 0 && existing.OwnerUserID != uid {
			collabError(c, 403, errors.New("该设备 ID 已被其他成员注册"))
			return
		}
	}
	dev, err := h.repo.UpsertCollabDevice(domain.CollabDevice{
		ID:           id,
		OwnerUserID:  uid,
		OwnerName:    h.actor(c),
		Name:         nonEmptyStr(strings.TrimSpace(in.Name), id),
		OS:           strings.TrimSpace(in.OS),
		Arch:         strings.TrimSpace(in.Arch),
		Tools:        in.Tools,
		Capabilities: in.Capabilities,
		Status:       "online",
		LastSeenAt:   time.Now().UTC(),
	})
	if err != nil {
		collabError(c, 500, err)
		return
	}
	c.JSON(200, gin.H{"ok": true, "device": dev})
}

func (h *collabHandlers) authorizeDeviceCaller(c *gin.Context, deviceID string) (domain.CollabDevice, bool) {
	id := strings.TrimSpace(deviceID)
	if id == "" {
		collabError(c, 400, errors.New("deviceId is required"))
		return domain.CollabDevice{}, false
	}
	dev, found, err := h.repo.GetCollabDevice(id)
	if err != nil {
		collabError(c, 500, err)
		return dev, false
	}
	if !found {
		collabError(c, 404, errors.New("device not registered"))
		return dev, false
	}
	if authRequired() && !h.isPlatformAdmin(c.Request) {
		u, ok := h.requestUser(c.Request, true)
		if !ok || u == nil || (dev.OwnerUserID != 0 && dev.OwnerUserID != u.ID) {
			collabError(c, 403, errors.New("无权代其他成员的设备领取或确认指令"))
			return dev, false
		}
	}
	return dev, true
}

// GET /api/collab/commands/claim?deviceId=...
func (h *collabHandlers) claimCommands(c *gin.Context) {
	dev, ok := h.authorizeDeviceCaller(c, c.Query("deviceId"))
	if !ok {
		return
	}
	// Touch heartbeat while polling.
	dev.LastSeenAt = time.Now().UTC()
	dev.Status = "online"
	_, _ = h.repo.UpsertCollabDevice(dev)

	rejectUnsupportedOldClient := func(cmd domain.CollabCommand, t domain.CollabTopic) bool {
		if cmd.Kind != "start" && cmd.Kind != "continue" && cmd.Kind != "reply" {
			return false
		}
		if strings.TrimSpace(t.ProjectID) == "" || projectRepoCount(h.repo, t.ProjectID) <= 1 {
			return false
		}
		if deviceHasCapability(dev, "repo_provenance_v1") {
			return false
		}
		reason := fmt.Sprintf("设备 %s 运行的旧版执行端不支持多仓库来源校验（缺少 repo_provenance_v1），已阻止自动执行以防跨仓库错写；请升级该设备上的 Webuddy Companion 或转交至已升级的执行设备", nonEmptyStr(dev.Name, dev.ID))
		cmd.Status = "rejected"
		cmd.RejectReason = reason
		_, _ = h.repo.UpdateCollabCommand(cmd)
		if run, rOK, _ := h.repo.LatestCollabDispatchRun(t.ID); rOK && (cmd.TargetRunID == "" || run.ID == cmd.TargetRunID) {
			run.Status = "rejected"
			run.Verdict = "rejected"
			run.LastError = reason
			run.Summary = reason
			_, _ = h.repo.UpdateCollabDispatchRun(run)
		}
		if t.Status != "resolved" {
			h.updateLinkedIssueStatus(t, "blocked")
		}
		return true
	}

	// First re-check waiting_rule_fix commands using (1) event-driven priority wakeups for
	// projects whose rules just changed, plus (2) a bounded advancing keyset cursor across
	// all waiting_rule_fix commands so O(1) work per heartbeat stays fair even behind 10+
	// unrelated blocked tasks in another project.
	const waitingRuleFixPageSize = 10
	var deliverable []domain.CollabCommand
	seenWaitingIDs := map[string]bool{}
	tryPromoteWaitingRuleFix := func(pcmd domain.CollabCommand) bool {
		if seenWaitingIDs[pcmd.ID] {
			return false
		}
		seenWaitingIDs[pcmd.ID] = true
		if pcmd.Kind != "start" && pcmd.Kind != "continue" && pcmd.Kind != "reply" {
			return false
		}
		t, found, tErr := h.repo.GetCollabTopic(pcmd.TopicID)
		if tErr != nil || !found || t.Status == "resolved" {
			return false
		}
		if t.ExecutorDeviceID != "" && t.ExecutorDeviceID != dev.ID {
			return false
		}
		if rejectUnsupportedOldClient(pcmd, t) {
			return false
		}
		entries, _ := h.repo.ListCollabEntries(t.ID)
		sources, _ := h.repo.ListCollabSources(t.ID)
		extraForCmd := activeCycleReopenInstruction(h.repo, t, entries, pcmd.TargetRound, pcmd.MetaJSON)
		extraQuery := ""
		if pcmd.Kind != "start" && strings.TrimSpace(pcmd.PayloadMarkdown) != "" {
			extraQuery = strings.TrimSpace(extraForCmd + "\n" + pcmd.PayloadMarkdown)
		}
		frozen, budgetErr := h.validateMandatoryRulesForCommand(t, entries, sources, extraForCmd, extraQuery)
		if budgetErr != nil {
			return false
		}
		promoted, okPromoted, prErr := h.repo.PromoteWaitingRuleFixCommandToClaimed(pcmd.ID, dev.ID)
		if prErr != nil || !okPromoted {
			return false
		}
		updatedMeta := mergeCommandRuleMeta(promoted.MetaJSON, frozen)
		promoted.MetaJSON = updatedMeta
		if promoted.Kind == "start" {
			promoted.PayloadMarkdown = applyCommandHandoffNotice(updatedMeta, frozen.PromptMarkdown)
		}
		if saved, uErr := h.repo.UpdateCollabCommand(promoted); uErr == nil {
			promoted = saved
		}
		if run, rOK, _ := h.repo.LatestCollabDispatchRun(t.ID); rOK && (promoted.TargetRunID == "" || run.ID == promoted.TargetRunID || run.Status == "waiting_rule_fix") {
			run.ContextVersion = frozen.ContextVersion
			run.RuleRefs = frozen.Rules
			if raw, mErr := json.Marshal(frozen.Rules); mErr == nil {
				run.RuleRefsJSON = string(raw)
			}
			if run.Status == "waiting_rule_fix" {
				run.Status = "queued"
				run.Verdict = "queued"
				run.LastError = ""
			}
			_, _ = h.repo.UpdateCollabDispatchRun(run)
		}
		deliverable = append(deliverable, promoted)
		return true
	}

	h.ruleFixMu.Lock()
	if h.ruleFixStates == nil {
		h.ruleFixStates = map[string]*deviceRuleFixScanState{}
	}
	scanState := h.ruleFixStates[dev.ID]
	if scanState == nil {
		scanState = &deviceRuleFixScanState{ackedProjectSeq: map[string]uint64{}}
		h.ruleFixStates[dev.ID] = scanState
	}
	if scanState.ackedProjectSeq == nil {
		scanState.ackedProjectSeq = map[string]uint64{}
	}
	wokenEntries, wokenWildcard, curWildcardSeq := defaultRuleFixWakeHub.pendingProjects(scanState.ackedProjectSeq, scanState.ackedWildcardSeq)
	if wokenWildcard && curWildcardSeq > scanState.ackedWildcardSeq {
		scanState.ackedWildcardSeq = curWildcardSeq
	}
	curAfterTime := scanState.cursorCreatedAt
	curAfterID := scanState.cursorID
	h.ruleFixMu.Unlock()

	// Pass 1 (event-driven per-project wakeup): inspect at most 5 most-recently-updated
	// projects, dividing the 10-row budget across them so one project with many stuck rows
	// can never starve another woken project.
	if len(wokenEntries) > 0 {
		const maxWokenProjects = 5
		batch := wokenEntries
		if len(batch) > maxWokenProjects {
			batch = batch[:maxWokenProjects]
		}
		perProj := waitingRuleFixPageSize / len(batch)
		if perProj < 2 {
			perProj = 2
		}
		for _, we := range batch {
			wokenCmds, wErr := h.repo.ListWaitingRuleFixCollabCommandsForProjects(dev.ID, []string{we.projectID}, perProj)
			if wErr != nil {
				continue
			}
			promotedForProject := 0
			for _, pcmd := range wokenCmds {
				if tryPromoteWaitingRuleFix(pcmd) {
					promotedForProject++
				}
			}
			// Mark this wake sequence acked unless we filled the slice AND actually unblocked
			// commands (meaning more ready commands for this project may still be waiting).
			if promotedForProject == 0 || len(wokenCmds) < perProj {
				h.ruleFixMu.Lock()
				if st := h.ruleFixStates[dev.ID]; st != nil {
					if st.ackedProjectSeq == nil {
						st.ackedProjectSeq = map[string]uint64{}
					}
					if we.seq > st.ackedProjectSeq[we.projectID] {
						st.ackedProjectSeq[we.projectID] = we.seq
					}
				}
				h.ruleFixMu.Unlock()
			}
		}
	}

	pausedCmds, pErr := h.repo.ListWaitingRuleFixCollabCommandsAfter(dev.ID, curAfterTime, curAfterID, waitingRuleFixPageSize)
	if pErr == nil && len(pausedCmds) == 0 && curAfterTime != nil {
		// Reached end of queue; wrap once to the start of the queue on this poll.
		curAfterTime = nil
		curAfterID = ""
		pausedCmds, pErr = h.repo.ListWaitingRuleFixCollabCommandsAfter(dev.ID, nil, "", waitingRuleFixPageSize)
	}
	if pErr == nil {
		var nextCreatedAt *time.Time
		nextID := ""
		if len(pausedCmds) == waitingRuleFixPageSize {
			last := pausedCmds[len(pausedCmds)-1]
			ts := last.CreatedAt
			nextCreatedAt = &ts
			nextID = last.ID
		}
		h.ruleFixMu.Lock()
		if st := h.ruleFixStates[dev.ID]; st != nil {
			st.cursorCreatedAt = nextCreatedAt
			st.cursorID = nextID
		}
		h.ruleFixMu.Unlock()
		for _, pcmd := range pausedCmds {
			tryPromoteWaitingRuleFix(pcmd)
		}
	}

	dueCatalogCmds, _ := h.repo.ClaimDueWaitingCatalogCommands(dev.ID, time.Now().UTC().Add(-collabCatalogRetryBackoff), 10)
	for _, ccmd := range dueCatalogCmds {
		if run, rOK, _ := h.repo.LatestCollabDispatchRun(ccmd.TopicID); rOK && run.Status == "waiting_catalog" && (ccmd.TargetRunID == "" || run.ID == ccmd.TargetRunID) {
			run.Status = "queued"
			run.Verdict = "queued"
			run.LastError = ""
			_, _ = h.repo.UpdateCollabDispatchRun(run)
		}
	}

	cmds, err := h.repo.ClaimCollabCommands(dev.ID, 10)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	if len(dueCatalogCmds) > 0 {
		cmds = append(dueCatalogCmds, cmds...)
	}
	// Refresh effective rules on claim and enforce the same mandatory-rule completeness
	// gate as initial dispatch so truncated/omitted mandatory rules never launch execution.
	for i := range cmds {
		if cmds[i].Kind != "start" && cmds[i].Kind != "continue" && cmds[i].Kind != "reply" {
			deliverable = append(deliverable, cmds[i])
			continue
		}
		t, found, tErr := h.repo.GetCollabTopic(cmds[i].TopicID)
		if tErr != nil || !found || t.Status == "resolved" {
			deliverable = append(deliverable, cmds[i])
			continue
		}
		if t.ExecutorDeviceID != "" && t.ExecutorDeviceID != dev.ID {
			deliverable = append(deliverable, cmds[i])
			continue
		}
		if rejectUnsupportedOldClient(cmds[i], t) {
			continue
		}
		entries, _ := h.repo.ListCollabEntries(t.ID)
		sources, _ := h.repo.ListCollabSources(t.ID)
		extraForCmd := activeCycleReopenInstruction(h.repo, t, entries, cmds[i].TargetRound, cmds[i].MetaJSON)
		extraQuery := ""
		if cmds[i].Kind != "start" && strings.TrimSpace(cmds[i].PayloadMarkdown) != "" {
			extraQuery = strings.TrimSpace(extraForCmd + "\n" + cmds[i].PayloadMarkdown)
		}
		frozen, budgetErr := h.validateMandatoryRulesForCommand(t, entries, sources, extraForCmd, extraQuery)
		if budgetErr != nil {
			reason := waitingRuleFixReason(cmds[i].Kind, budgetErr.message)
			cmds[i].Status = "waiting_rule_fix"
			cmds[i].ClaimedByDeviceID = ""
			cmds[i].ClaimedAt = nil
			cmds[i].RejectReason = reason
			_, _ = h.repo.UpdateCollabCommand(cmds[i])
			if run, rOK, _ := h.repo.LatestCollabDispatchRun(t.ID); rOK && (cmds[i].TargetRunID == "" || run.ID == cmds[i].TargetRunID) {
				run.Status = "waiting_rule_fix"
				run.Verdict = "waiting_rule_fix"
				run.LastError = reason
				_, _ = h.repo.UpdateCollabDispatchRun(run)
			}
			continue
		}
		updatedMeta := mergeCommandRuleMeta(cmds[i].MetaJSON, frozen)
		startPayload := applyCommandHandoffNotice(updatedMeta, frozen.PromptMarkdown)
		if updatedMeta != cmds[i].MetaJSON || (cmds[i].Kind == "start" && cmds[i].PayloadMarkdown != startPayload) {
			cmds[i].MetaJSON = updatedMeta
			if cmds[i].Kind == "start" {
				cmds[i].PayloadMarkdown = startPayload
			}
			if saved, uErr := h.repo.UpdateCollabCommand(cmds[i]); uErr == nil {
				cmds[i] = saved
			}
			if cmds[i].TargetRunID != "" {
				if run, rOK, _ := h.repo.LatestCollabDispatchRun(t.ID); rOK && run.ID == cmds[i].TargetRunID {
					run.ContextVersion = frozen.ContextVersion
					run.RuleRefs = frozen.Rules
					if raw, mErr := json.Marshal(frozen.Rules); mErr == nil {
						run.RuleRefsJSON = string(raw)
					}
					_, _ = h.repo.UpdateCollabDispatchRun(run)
				}
			}
		}
		deliverable = append(deliverable, cmds[i])
	}
	if deliverable == nil {
		deliverable = []domain.CollabCommand{}
	}
	c.JSON(200, gin.H{"ok": true, "commands": deliverable})
}

func formatDeviceLabelCN(name string) string {
	n := strings.TrimSpace(name)
	if n == "" {
		return "执行设备"
	}
	if strings.HasPrefix(n, "设备") {
		return n
	}
	return "设备 " + n
}

func friendlyRejectReason(devName, raw string) string {
	label := formatDeviceLabelCN(devName)
	trimmed := strings.TrimSpace(raw)
	lower := strings.ToLower(trimmed)
	switch {
	case strings.Contains(trimmed, "旧审查确认已失效") ||
		strings.Contains(trimmed, "旧确认已失效") ||
		strings.Contains(trimmed, "不能跳过或复用旧确认") ||
		strings.Contains(trimmed, "不能复用旧确认") ||
		strings.Contains(trimmed, "不能确认旧审查结果") ||
		strings.Contains(trimmed, "不能直接确认审查并交付") ||
		strings.Contains(trimmed, "不能直接放行交付"):
		return fmt.Sprintf("%s 拒绝了已失效的审查确认：%s", label, truncateText(trimmed, 160))
	case strings.Contains(trimmed, "候选团队工作区") || strings.Contains(trimmed, "多个工作区") || strings.Contains(trimmed, "纯本地工作区") || strings.Contains(trimmed, "目标仓库已变更") || strings.Contains(trimmed, "旧版执行端"):
		return fmt.Sprintf("%s：%s", label, truncateText(trimmed, 160))
	case strings.Contains(lower, "工作区") || strings.Contains(lower, "no such file") || strings.Contains(lower, "not exist") || strings.Contains(lower, "not found") || strings.Contains(lower, "不存在") || strings.Contains(lower, "目录"):
		return label + " 找不到项目目录，已等待负责人处理"
	case strings.Contains(lower, "tool") || strings.Contains(lower, "cli") || strings.Contains(lower, "不支持") || strings.Contains(lower, "path"):
		return label + " 缺少所需执行工具，已等待负责人处理"
	case trimmed != "":
		return fmt.Sprintf("%s 无法接收任务（%s），已等待负责人处理", label, truncateText(trimmed, 100))
	default:
		return label + " 拒绝了该任务，已等待负责人处理"
	}
}

// POST /api/collab/commands/:cmdId/ack
func (h *collabHandlers) ackCommand(c *gin.Context) {
	var in struct {
		DeviceID       string `json:"deviceId"`
		Status         string `json:"status"` // applied | rejected | deferred
		ReasonCode     string `json:"reasonCode"`
		LeaseID        string `json:"leaseId"`
		RunID          string `json:"runId"`
		ContextVersion int    `json:"contextVersion"`
		Reason         string `json:"reason"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		collabError(c, 400, err)
		return
	}
	dev, ok := h.authorizeDeviceCaller(c, in.DeviceID)
	if !ok {
		return
	}
	if in.Status != "applied" && in.Status != "rejected" && in.Status != "deferred" {
		collabError(c, 400, errors.New("status must be applied, rejected, or deferred"))
		return
	}
	cmd, found, err := h.repo.GetCollabCommand(c.Param("cmdId"))
	if err != nil {
		collabError(c, 500, err)
		return
	}
	if !found {
		collabError(c, 404, errors.New("command not found"))
		return
	}
	if cmd.ClaimedByDeviceID != "" && cmd.ClaimedByDeviceID != dev.ID {
		collabError(c, 403, errors.New("command claimed by another device"))
		return
	}
	if cmd.TargetDeviceID != "" && cmd.TargetDeviceID != dev.ID {
		collabError(c, 403, errors.New("command targeted at another device"))
		return
	}
	t, ok := h.topicByID(c, cmd.TopicID)
	if !ok {
		return
	}
	var notifyKey, notifyType, notifyMsg, nextIssueStatus, friendlyReason string
	var updatedTopic domain.CollabTopic
	err = withCollabWrite(h.repo, t, func(tx *repo.Store, fresh domain.CollabTopic) error {
		cur, found, err := tx.GetCollabCommand(cmd.ID)
		if err != nil || !found {
			return err
		}
		if cur.Status == "applied" && in.Status == "applied" {
			cmd = cur
			updatedTopic = fresh
			return nil
		}
		if cur.Status == "rejected" && in.Status == "rejected" {
			cmd = cur
			friendlyReason = friendlyRejectReason(dev.Name, cur.RejectReason)
			updatedTopic = fresh
			return nil
		}
		if cur.Status == "superseded" || cur.Status == "cancelled" {
			cmd = cur
			return &deliveryError{status: 409, code: "command_superseded", message: "指令已被新交接替代或取消"}
		}
		if in.Status == "deferred" {
			deferReason := nonEmptyStr(strings.TrimSpace(in.Reason), "仓库列表暂不可用，等待恢复后自动重试")
			cur.Status = "waiting_catalog"
			cur.ClaimedByDeviceID = ""
			cur.ClaimedAt = nil
			cur.RejectReason = deferReason
			cmd, err = tx.UpdateCollabCommand(cur)
			if err != nil {
				return err
			}
			if run, rOK, _ := tx.LatestCollabDispatchRun(t.ID); rOK && (cur.TargetRunID == "" || run.ID == cur.TargetRunID || isActiveCollabRun(run.Status) || run.Status == "waiting_catalog") {
				run.Status = "waiting_catalog"
				run.Verdict = "waiting_catalog"
				run.LastError = deferReason
				run.Summary = deferReason
				_, _ = tx.UpdateCollabDispatchRun(run)
			}
			updatedTopic = fresh
			return nil
		}
		now := time.Now().UTC()
		cur.Status = in.Status
		cur.ClaimedByDeviceID = dev.ID
		cur.AppliedAt = &now
		cur.AppliedLeaseID = strings.TrimSpace(in.LeaseID)
		cur.AppliedContextVersion = in.ContextVersion
		cur.RejectReason = strings.TrimSpace(in.Reason)
		cmd, err = tx.UpdateCollabCommand(cur)
		if err != nil {
			return err
		}
		if in.Status == "applied" && cur.Kind == "reply" && cur.QuestionID != "" {
			if entries, eErr := tx.ListCollabEntries(t.ID); eErr == nil {
				for _, e := range entries {
					if e.Stance != "question" || strings.TrimSpace(e.MetaJSON) == "" {
						continue
					}
					var q domain.CollabBlockingQuestion
					if json.Unmarshal([]byte(e.MetaJSON), &q) == nil && q.QuestionID == cur.QuestionID {
						q.Status = "resolved"
						q.ResumedLeaseID = cur.AppliedLeaseID
						q.AppliedAt = now.Format(time.RFC3339)
						if raw, mErr := json.Marshal(q); mErr == nil {
							e.MetaJSON = string(raw)
							_, _ = tx.UpdateCollabEntry(e)
						}
						break
					}
				}
			}
		}
		if in.Status == "applied" {
			if run, rOK, _ := tx.LatestCollabDispatchRun(t.ID); rOK {
				if cur.Kind == "cancel" {
					var cm struct {
						HandoffCancel     bool   `json:"handoffCancel"`
						ActivateCommandID string `json:"activateCommandId"`
						NewRound          int    `json:"newRound"`
					}
					_ = json.Unmarshal([]byte(cur.MetaJSON), &cm)
					if cm.HandoffCancel || (fresh.ExecutorDeviceID != "" && cur.TargetDeviceID != fresh.ExecutorDeviceID) {
						if cm.NewRound == 0 || fresh.ActiveRound == 0 || cm.NewRound == fresh.ActiveRound {
							promoted, _ := promoteAwaitingHandoffCommands(tx, t.ID, fresh.ExecutorDeviceID, cm.ActivateCommandID, fresh.ActiveRound, false)
							if (run.Status == "stopping_old_device" || run.Status == "stop_unconfirmed") && (run.TargetDevice == "" || run.TargetDevice == fresh.ExecutorDeviceID) {
								if promoted > 0 {
									nextSt := nextQueuedRunStatus(tx, fresh.ExecutorDeviceID)
									run.Status, run.Verdict = nextSt, nextSt
									run.LastError = ""
									_, _ = tx.UpdateCollabDispatchRun(run)
									appendHandoffReleasedNote(tx, t.ID, cur.ID, dev, fresh)
								} else {
									// Distinguish duplicate callback (command already queued/claimed/applied) from missing command.
									hasPendingLive := false
									hasApplied := false
									if cm.ActivateCommandID != "" {
										if ac, ok, _ := tx.GetCollabCommand(cm.ActivateCommandID); ok && ac.Kind != "cancel" {
											if ac.Status == "queued" || ac.Status == "claimed" {
												hasPendingLive = true
											} else if ac.Status == "applied" {
												hasApplied = true
											}
										}
									}
									if !hasPendingLive && !hasApplied {
										liveCmds, _ := tx.ListCollabCommandsByFilter(t.ID, []string{"queued", "claimed", "applied"}, "", fresh.ActiveRound, 0)
										for _, lc := range liveCmds {
											if lc.Kind == "cancel" || (fresh.ExecutorDeviceID != "" && lc.TargetDeviceID != fresh.ExecutorDeviceID) {
												continue
											}
											if lc.Status == "queued" || lc.Status == "claimed" {
												hasPendingLive = true
												break
											}
											if lc.Status == "applied" {
												hasApplied = true
											}
										}
									}
									if hasPendingLive {
										nextSt := nextQueuedRunStatus(tx, fresh.ExecutorDeviceID)
										run.Status, run.Verdict = nextSt, nextSt
										run.LastError = ""
										_, _ = tx.UpdateCollabDispatchRun(run)
									} else if !hasApplied {
										run.Status, run.Verdict = "failed", "failed"
										run.LastError = "原设备已确认停止，但未找到可放行的待执行指令，请刷新后重新派发"
										_, _ = tx.UpdateCollabDispatchRun(run)
										_, _ = tx.CreateCollabEntry(domain.CollabEntry{
											ID:           "ce_" + uuid.NewString(),
											TopicID:      t.ID,
											Kind:         "orchestrator_note",
											AuthorKind:   "ai",
											AuthorName:   "system",
											Summary:      "原设备已停止，但缺少待放行指令",
											BodyMarkdown: run.LastError,
											Items:        []domain.CollabAuditItem{},
										})
									}
								}
							}
						}
						run = domain.CollabDispatchRun{}
					} else {
						matchesRun := cur.TargetRunID != "" && (run.ID == cur.TargetRunID || run.InstanceID == cur.TargetRunID)
						sameRunOrOlder := matchesRun || (cur.TargetRunID == "" && (cur.TargetRound <= 0 || run.Round <= cur.TargetRound))
						if cur.TargetRound > 0 && run.Round > cur.TargetRound {
							sameRunOrOlder = false
						}
						closeRound := cur.TargetRound
						if closeRound <= 0 && sameRunOrOlder {
							closeRound = run.Round
						}
						if entries, eErr := tx.ListCollabEntries(t.ID); eErr == nil && (closeRound > 0 || sameRunOrOlder) {
							closeBlockingQuestionsForCancel(tx, entries, closeRound)
						}
						if closeRound > 0 || sameRunOrOlder {
							cancelPendingReplyCommands(tx, t.ID, closeRound)
						}
						if sameRunOrOlder {
							run.Status, run.Verdict = "cancelled", "cancelled"
							if strings.TrimSpace(run.Summary) == "" {
								run.Summary = fmt.Sprintf("已由 %s 取消第 %d 轮任务；如需继续请重新开始。", formatCancellerLabel(cur.CreatedBy, dev.Name), max(1, run.Round))
							}
							nextIssueStatus = "cancelled"
						} else {
							run = domain.CollabDispatchRun{}
						}
					}
				} else if cur.Kind == "continue" && !isActiveCollabRun(run.Status) {
					nextRound := max(run.Round, cur.TargetRound) + 1
					if nextRound > fresh.ActiveRound {
						fresh.ActiveRound = nextRound
					}
					lastAttempt, _ := tx.MaxCollabDispatchAttempt(t.ID)
					cmdCV := in.ContextVersion
					var cmdRules []domain.CollabRuleRef
					if strings.TrimSpace(cur.MetaJSON) != "" {
						var cm struct {
							ContextVersion int                    `json:"contextVersion"`
							RuleRefs       []domain.CollabRuleRef `json:"ruleRefs"`
						}
						if json.Unmarshal([]byte(cur.MetaJSON), &cm) == nil {
							if cmdCV <= 0 && cm.ContextVersion > 0 {
								cmdCV = cm.ContextVersion
							}
							cmdRules = cm.RuleRefs
						}
					}
					if cmdCV <= 0 {
						cmdCV = max(1, fresh.ContextVersion)
					}
					if newRun, cErr := tx.CreateCollabDispatchRun(domain.CollabDispatchRun{
						ID:                    "cdr_" + uuid.NewString(),
						RequestID:             nonEmptyStr(in.LeaseID, cur.RequestID),
						TopicID:               t.ID,
						TargetDevice:          dev.ID,
						TargetDeviceName:      dev.Name,
						InstanceID:            nonEmptyStr(in.RunID, run.InstanceID),
						LeaseID:               in.LeaseID,
						ThreadID:              run.ThreadID,
						Round:                 fresh.ActiveRound,
						Attempt:               lastAttempt + 1,
						Status:                "running",
						Verdict:               "running",
						BuilderModel:          nonEmptyStr(cur.Tool, fresh.ExecutorTool),
						BuilderFamily:         inferModelFamily(nonEmptyStr(cur.Tool, fresh.ExecutorTool)),
						ContextVersion:        cmdCV,
						AdoptedContextVersion: in.ContextVersion,
						RuleRefs:              cmdRules,
						LinkedIssueID:         fresh.LinkedIssueID,
						CreatedBy:             cur.CreatedBy,
					}); cErr == nil {
						fresh.ActiveRunID = newRun.ID
						_ = tx.SaveCollabTopicMetadata(fresh)
					}
					run = domain.CollabDispatchRun{}
				} else if run.Status == "queued" || run.Status == "queued_for_device" || run.Status == "waiting_human" {
					run.Status, run.Verdict = "running", "running"
				}
				if run.ID != "" {
					if in.RunID != "" {
						run.InstanceID = in.RunID
					}
					if in.LeaseID != "" {
						run.LeaseID = in.LeaseID
					}
					if in.ContextVersion > 0 {
						run.AdoptedContextVersion = in.ContextVersion
					}
					run.TargetDevice = dev.ID
					run.TargetDeviceName = dev.Name
					_, _ = tx.UpdateCollabDispatchRun(run)
				}
			}
			if fresh.ExecutorDeviceID == "" {
				fresh.ExecutorDeviceID = dev.ID
				fresh.ExecutorDeviceName = dev.Name
				_ = tx.SaveCollabTopicMetadata(fresh)
			}
			if cur.Kind != "cancel" {
				nextIssueStatus = "in_progress"
			}
		} else if in.Status == "rejected" && cur.Kind != "cancel" {
			run, rOK, _ := tx.LatestCollabDispatchRun(t.ID)
			if isTerminalCancelReject(cur.RejectReason, run, rOK) {
				matchesRun := rOK && cur.TargetRunID != "" && (run.ID == cur.TargetRunID || run.InstanceID == cur.TargetRunID)
				sameRunOrOlder := rOK && (matchesRun || (cur.TargetRunID == "" && (cur.TargetRound <= 0 || run.Round <= cur.TargetRound)))
				if rOK && cur.TargetRound > 0 && run.Round > cur.TargetRound {
					sameRunOrOlder = false
				}
				closeRound := cur.TargetRound
				if closeRound <= 0 && sameRunOrOlder {
					closeRound = run.Round
				}
				if entries, eErr := tx.ListCollabEntries(t.ID); eErr == nil && (closeRound > 0 || sameRunOrOlder) {
					closeBlockingQuestionsForCancel(tx, entries, closeRound)
				}
				if closeRound > 0 || sameRunOrOlder {
					cancelPendingReplyCommands(tx, t.ID, closeRound)
				}
				if sameRunOrOlder {
					run.Status = "cancelled"
					run.Verdict = "cancelled"
					if strings.TrimSpace(run.Summary) == "" {
						run.Summary = fmt.Sprintf("已由 %s 取消第 %d 轮任务；如需继续请重新开始。", formatCancellerLabel("", dev.Name), max(1, run.Round))
					}
					_, _ = tx.UpdateCollabDispatchRun(run)
					nextIssueStatus = "cancelled"
				}
				updatedTopic = fresh
				return nil
			}
			isConfirmReviewReject := false
			if cur.Kind == "reply" && strings.TrimSpace(cur.MetaJSON) != "" {
				var rejectedMeta struct {
					ReplyAction string `json:"replyAction"`
				}
				if json.Unmarshal([]byte(cur.MetaJSON), &rejectedMeta) == nil && strings.TrimSpace(rejectedMeta.ReplyAction) == "confirm_review_delivery" {
					isConfirmReviewReject = true
				}
			}
			friendlyReason = friendlyRejectReason(dev.Name, cur.RejectReason)
			// Reopen blocking question BEFORE updating the run so a rejected confirm_review_delivery
			// keeps the active run in waiting_human (instead of terminally failing it and retiring
			// the local Companion loop on the user's subsequent recovery reply).
			reopenedQuestion := false
			if cur.Kind == "reply" && cur.QuestionID != "" {
				if entries, eErr := tx.ListCollabEntries(t.ID); eErr == nil {
					for _, e := range entries {
						if e.Stance != "question" || strings.TrimSpace(e.MetaJSON) == "" {
							continue
						}
						var q domain.CollabBlockingQuestion
						if json.Unmarshal([]byte(e.MetaJSON), &q) == nil && q.QuestionID == cur.QuestionID && q.Status == "replied" {
							q.Status = "open"
							if isConfirmReviewReject && strings.TrimSpace(q.Reason) == "auto_review_ambiguous" {
								// Invalidate server-side confirmation binding too so rejected confirmations cannot be retried.
								q.Reason = "decision_required"
								q.WorkspaceDigest = ""
								q.BusinessTreeSHA = ""
								q.ChangedFiles = nil
							}
							if raw, mErr := json.Marshal(q); mErr == nil {
								e.MetaJSON = string(raw)
								_, _ = tx.UpdateCollabEntry(e)
								reopenedQuestion = true
							}
							break
						}
					}
				}
			}
			if rOK && (cur.TargetRunID == "" || run.ID == cur.TargetRunID || isActiveCollabRun(run.Status)) {
				if isConfirmReviewReject && reopenedQuestion {
					run.Status = "waiting_human"
					run.Verdict = "waiting_human"
					run.LastError = ""
					run.Summary = friendlyReason
				} else {
					run.Status = "failed"
					run.Verdict = "failed"
					run.LastError = friendlyReason
					run.Summary = friendlyReason
				}
				_, _ = tx.UpdateCollabDispatchRun(run)
			}
			// If a start command from an accepted takeover failed to launch before execution began,
			// explicitly release the takeover claim so another colleague or fixed device can take over.
			if cur.Kind == "start" {
				if entries, eErr := tx.ListCollabEntries(t.ID); eErr == nil {
					if trEntry, curTR := latestTakeoverRequest(entries); trEntry != nil && curTR != nil &&
						curTR.Status == "accepted" &&
						(cur.TargetRunID == "" || curTR.RunID == cur.TargetRunID) &&
						(curTR.AcceptedDeviceID == "" || curTR.AcceptedDeviceID == dev.ID) {
						curTR.Status = "open"
						curTR.AcceptedBy = ""
						curTR.AcceptedByUserID = 0
						curTR.AcceptedDeviceID = ""
						curTR.AcceptedAt = ""
						curTR.AcceptRequestID = ""
						curTR.RunID = ""
						if rawTR, mErr := json.Marshal(curTR); mErr == nil {
							trEntry.MetaJSON = string(rawTR)
							_, _ = tx.UpdateCollabEntry(*trEntry)
						}
						changedMeta := false
						if fresh.ExecutorDeviceID == dev.ID && (cur.TargetRunID == "" || fresh.ActiveRunID == cur.TargetRunID) {
							fresh.ExecutorDeviceID = ""
							fresh.ExecutorDeviceName = ""
							changedMeta = true
						}
						if curTR.AssigneeUserID == 0 && fresh.AssigneeUserID > 0 {
							fresh.AssigneeUserID = 0
							fresh.AssigneeName = ""
							changedMeta = true
						}
						if changedMeta {
							_ = tx.SaveCollabTopicMetadata(fresh)
						}
					}
				}
			}
			rejectEventID := "reject:" + cur.ID
			noteExists := false
			if entries, eErr := tx.ListCollabEntries(t.ID); eErr == nil {
				marker := `"eventId":"` + rejectEventID + `"`
				for _, e := range entries {
					if strings.Contains(e.MetaJSON, marker) {
						noteExists = true
						break
					}
				}
			}
			if !noteExists {
				noteMeta := map[string]any{"eventId": rejectEventID, "commandId": cur.ID, "deviceId": dev.ID, "reason": cur.RejectReason}
				actionHint := "恢复项目目录或工具环境后可直接点击「重试」或「开始处理」，也可以转交给其他在线设备。"
				if isConfirmReviewReject {
					noteMeta["replyAction"] = "confirm_review_delivery"
					actionHint = "原审查快照已作废，未生成交付候选。请在当前待答复卡片中输入说明并点击「答复并继续」重新执行审查，获取最新快照后再决定是否确认交付。"
				}
				metaRaw, _ := json.Marshal(noteMeta)
				_, _ = tx.CreateCollabEntry(domain.CollabEntry{
					ID:           "ce_" + uuid.NewString(),
					TopicID:      t.ID,
					Kind:         "orchestrator_note",
					AuthorKind:   "ai",
					AuthorName:   dev.Name,
					Summary:      friendlyReason,
					BodyMarkdown: fmt.Sprintf("%s\n\n原因详情：%s\n\n%s", friendlyReason, nonEmptyStr(cur.RejectReason, "设备拒绝接收"), actionHint),
					MetaJSON:     string(metaRaw),
					Items:        []domain.CollabAuditItem{},
				})
			}
			notifyKey = rejectEventID
			if isConfirmReviewReject && reopenedQuestion {
				notifyType = "blocked"
				notifyMsg = fmt.Sprintf("【审查确认已失效】%s — %s", fresh.Title, friendlyReason)
			} else {
				notifyType = "failed"
				notifyMsg = fmt.Sprintf("【设备拒单】%s — %s", fresh.Title, friendlyReason)
			}
			nextIssueStatus = "blocked"
		}
		updatedTopic = fresh
		return nil
	})
	if err != nil {
		writeDeliveryResult(c, nil, err)
		return
	}
	if nextIssueStatus != "" && updatedTopic.Status != "resolved" {
		h.updateLinkedIssueStatus(updatedTopic, nextIssueStatus)
	}
	defaultEventHub.publish("collab_changed", updatedTopic.ProjectID, updatedTopic.ID)
	notified, notifConfigured := 0, h.hasNotificationChannel(updatedTopic.ProjectID)
	if notifyKey != "" {
		notified, notifConfigured = h.enqueueCollabNotification(updatedTopic, notifyKey, notifyType, notifyMsg)
	}
	resp := gin.H{"ok": true, "command": cmd, "notificationsQueued": notified, "notificationConfigured": notifConfigured}
	if friendlyReason != "" {
		resp["friendlyReason"] = friendlyReason
	}
	c.JSON(200, resp)
}

// POST /api/collab/topics/:id/freeze-context
func (h *collabHandlers) freezeContext(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	var in struct {
		ExpectedUpdatedAt      string `json:"expectedUpdatedAt"`
		ExpectedContextVersion int    `json:"expectedContextVersion"`
		ExtraInstruction       string `json:"extraInstruction"`
	}
	_ = c.ShouldBindJSON(&in)
	if err := checkExpectedTopicVersion(t, in.ExpectedUpdatedAt, in.ExpectedContextVersion); err != nil {
		writeDeliveryResult(c, nil, err)
		return
	}
	entries, err := h.repo.ListCollabEntries(t.ID)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	sources, err := h.repo.ListCollabSources(t.ID)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	frozen := h.buildFrozenContext(t, entries, sources, in.ExtraInstruction)
	c.JSON(200, gin.H{"ok": true, "frozen": frozen})
}

// POST /api/collab/topics/:id/dispatch
func (h *collabHandlers) dispatchTopic(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	var in struct {
		RequestID              string `json:"requestId"`
		Tool                   string `json:"tool"`
		DeviceID               string `json:"deviceId"`
		DeviceName             string `json:"deviceName"`
		BoundWorkspaceID       string `json:"boundWorkspaceId"`
		WorktreeID             string `json:"worktreeId"`
		RepositoryID           string `json:"repositoryId"`
		BaseBranch             string `json:"baseBranch"`
		ExpectedUpdatedAt      string `json:"expectedUpdatedAt"`
		ExpectedContextVersion int    `json:"expectedContextVersion"`
		ExpectedRound          int    `json:"expectedRound"`
		ConfirmToolSwitch      bool   `json:"confirmToolSwitch"`
		ForceRestart           bool   `json:"forceRestart"`
		VerifyCmd              string `json:"verifyCmd"`
		AcceptanceCriteria     string `json:"acceptanceCriteria"`
		MaxAttempts            int    `json:"maxAttempts"`
		MaxDurationSec         int    `json:"maxDurationSec"`
		BlockOnRuleConflict    bool   `json:"blockOnRuleConflict"`
		Intent                 string `json:"intent"`
		ReopenReason           string `json:"reopenReason"`
		SourceRef              string `json:"sourceRef"`
		AllowReopen            bool   `json:"allowReopen"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		collabError(c, 400, err)
		return
	}
	reopenReason := strings.TrimSpace(in.ReopenReason)
	if reopenReason != "" && !validCollabInput(c, reopenReason) {
		return
	}
	reqBoundWT := nonEmptyStr(strings.TrimSpace(in.BoundWorkspaceID), strings.TrimSpace(in.WorktreeID))
	reqRepoID := strings.TrimSpace(in.RepositoryID)
	reqBaseBranch := strings.TrimSpace(in.BaseBranch)
	if (reqBoundWT != "" && !validCollabInput(c, reqBoundWT)) ||
		(reqRepoID != "" && !validCollabInput(c, reqRepoID)) ||
		(reqBaseBranch != "" && !validCollabInput(c, reqBaseBranch)) {
		return
	}
	explicitReopen := in.AllowReopen || strings.EqualFold(strings.TrimSpace(in.Intent), "new_round") || strings.EqualFold(strings.TrimSpace(in.Intent), "reopen")
	isEnvRecheck := strings.EqualFold(strings.TrimSpace(in.Intent), "env_recheck")
	sourceRef := strings.TrimSpace(in.SourceRef)
	reqID := strings.TrimSpace(in.RequestID)
	if reqID == "" {
		reqID = "disp_" + uuid.NewString()
	}
	tool := strings.ToLower(strings.TrimSpace(in.Tool))
	if tool == "" {
		if preEntries, pErr := h.repo.ListCollabEntries(t.ID); pErr == nil {
			if _, preTR := latestTakeoverRequest(preEntries); preTR != nil && preTR.Status == "open" && preTR.ToolExplicit && strings.TrimSpace(preTR.RequestedTool) != "" {
				tool = strings.ToLower(strings.TrimSpace(preTR.RequestedTool))
			}
		}
	}
	if tool == "" {
		tool = strings.TrimSpace(t.ExecutorTool)
	}
	if tool == "" {
		_, ownAll, _ := h.eligibleDispatchDevices(c, t, "")
		tool = inferDefaultCollabTool(ownAll)
	}
	if tool != "codex" && tool != "claude" {
		collabError(c, 400, errors.New("tool must be codex or claude"))
		return
	}
	var targetDev domain.CollabDevice
	deviceOnline := false
	reqDevID := strings.TrimSpace(in.DeviceID)
	if reqDevID == "" {
		reqDevID = t.ExecutorDeviceID
	}
	var ownedCapable, ownedOnline, otherOnline []domain.CollabDevice
	var toolMismatchErr error
	if reqDevID != "" {
		if dev, found, err := h.repo.GetCollabDevice(reqDevID); err == nil && found {
			if reqDevID == t.ExecutorDeviceID || !authRequired() || h.isPlatformAdmin(c.Request) || dev.OwnerUserID == 0 || dev.OwnerUserID == h.actorUserID(c) {
				if len(dev.Tools) > 0 && !deviceSupportsTool(dev, tool) {
					capOwned, _, capOther := h.eligibleDispatchDevices(c, t, tool)
					capList := append([]domain.CollabDevice{}, capOwned...)
					for _, od := range capOther {
						if deviceSupportsTool(od, tool) {
							capList = append(capList, od)
						}
					}
					toolMismatchErr = &deliveryError{
						status:  409,
						code:    "tool_not_supported",
						message: fmt.Sprintf("%s 不支持 %s（仅支持 %s），请切换工具或选择其他执行设备", formatDeviceLabelCN(dev.Name), tool, strings.Join(dev.Tools, "/")),
						extra:   map[string]any{"devices": capList, "tool": tool, "deviceId": dev.ID},
					}
				}
				targetDev = dev
				deviceOnline = dev.Status == "online"
			} else {
				collabError(c, 403, errors.New("不能直接绑定其他成员未交接的执行设备，请使用受权转交"))
				return
			}
		} else if strings.TrimSpace(in.DeviceID) != "" {
			collabError(c, 404, errors.New("指定的执行设备尚未注册"))
			return
		}
	} else {
		ownedCapable, ownedOnline, otherOnline = h.eligibleDispatchDevices(c, t, tool)
		if len(ownedCapable) == 1 {
			targetDev = ownedCapable[0]
			deviceOnline = true
		}
	}
	deviceMissingErr := func(unassigned bool) error {
		extra := map[string]any{"unassigned": unassigned}
		switch {
		case len(ownedCapable) > 1:
			extra["devices"] = ownedCapable
			return &deliveryError{status: 409, code: "device_required", message: "检测到多台可用执行设备，请选择执行设备", extra: extra}
		case len(otherOnline) > 0:
			extra["devices"] = otherOnline
			return &deliveryError{status: 409, code: "device_required", message: "还没开始，请选择要派发的执行设备", extra: extra}
		case len(ownedOnline) > 0:
			extra["devices"] = []domain.CollabDevice{}
			extra["incompatibleDevices"] = ownedOnline
			extra["tool"] = tool
			return &deliveryError{status: 409, code: "tool_not_supported", message: fmt.Sprintf("当前在线设备不支持 %s，请切换工具或请同事接手", tool), extra: extra}
		default:
			extra["devices"] = []domain.CollabDevice{}
			return &deliveryError{status: 409, code: "no_available_device", message: "还没开始，请选择执行设备", extra: extra}
		}
	}

	var run domain.CollabDispatchRun
	var cmd domain.CollabCommand
	var frozen frozenCollabContext
	var updatedTopic domain.CollabTopic
	alreadyActive := false
	pendingReply := false
	recovered := false
	pendingAdoption := false
	replay := false
	actor := h.actor(c)
	actorUID := h.actorUserID(c)
	isOwnerOrAdmin := h.isProjectOwnerOrAdmin(c, t.ProjectID)
	closedTakeoverReqID := ""

	err := withCollabWrite(h.repo, t, func(tx *repo.Store, fresh domain.CollabTopic) error {
		if oldCmd, found, err := tx.FindCollabCommandByRequest(t.ID, reqID); err != nil {
			return err
		} else if found {
			cmd = oldCmd
			replay = true
			if r, rOK, _ := tx.CollabDispatchByRequest(t.ID, reqID); rOK {
				run = r
			}
			updatedTopic = fresh
			return nil
		}
		if err := checkExpectedTopicVersion(fresh, in.ExpectedUpdatedAt, in.ExpectedContextVersion); err != nil {
			return err
		}
		if in.ExpectedRound > 0 && fresh.ActiveRound > 0 && in.ExpectedRound != fresh.ActiveRound {
			return &deliveryError{status: 409, code: "round_conflict", message: "当前执行轮次已更新，请刷新核对后再操作", current: &fresh}
		}
		entries, err := tx.ListCollabEntries(t.ID)
		if err != nil {
			return err
		}
		sources, err := tx.ListCollabSources(t.ID)
		if err != nil {
			return err
		}
		if isEnvRecheck {
			ownerUID := targetDev.OwnerUserID
			if ownerUID == 0 {
				ownerUID = fresh.AssigneeUserID
			}
			allowedRecheck := !authRequired() || isOwnerOrAdmin ||
				(ownerUID > 0 && ownerUID == actorUID) ||
				(fresh.AssigneeUserID > 0 && fresh.AssigneeUserID == actorUID)
			if !allowedRecheck {
				return &deliveryError{
					status:  403,
					code:    "forbidden",
					message: "仅执行人、设备主人、项目负责人或管理员可以重新检查本机环境并继续",
				}
			}
			if targetDev.ID != "" && !deviceOnline {
				return &deliveryError{
					status:  409,
					code:    "executor_offline",
					message: fmt.Sprintf("%s 当前离线，请先恢复在线后再重新检查并继续", formatDeviceLabelCN(nonEmptyStr(targetDev.Name, targetDev.ID))),
				}
			}
		}
		_, latestTR := latestTakeoverRequest(entries)
		var openTR *collabTakeoverRequest
		if latestTR != nil && latestTR.Status == "open" {
			openTR = latestTR
			if authRequired() && targetDev.OwnerUserID > 0 && actorUID > 0 && targetDev.OwnerUserID != actorUID {
				return &deliveryError{
					status:  403,
					code:    "takeover_required",
					message: "对方尚未接手，不能直接调用其个人执行设备，请等待同事点击「接手并开始」",
					current: &fresh,
				}
			}
		}
		requesterToSharedDuty := openTR != nil &&
			openTR.RequestedByUserID > 0 &&
			openTR.RequestedByUserID == actorUID &&
			targetDev.ID != "" &&
			targetDev.OwnerUserID == 0
		curCand, hasCurCand, curCandStage, curCandAccEnv := currentDeliveryCandidateState(entries)
		resolvedOrAccepted := fresh.Status == "resolved" || isCandidateFullyAccepted(curCand, curCandStage, curCandAccEnv)
		reopenExtra := ""
		var applyPendingReopen func() error
		if resolvedOrAccepted {
			if !explicitReopen || reopenReason == "" {
				return &deliveryError{
					status:  409,
					code:    "topic_already_resolved",
					message: "该议题已验收完成，不会自动重跑；如需返修请明确选择「新开一轮」并说明修改要求",
					current: &fresh,
					extra:   map[string]any{"alreadyResolved": true, "topic": fresh},
				}
			}
			if openTR != nil && !canActOnTakeover(actorUID, isOwnerOrAdmin, openTR) && !requesterToSharedDuty {
				return &deliveryError{
					status:  403,
					code:    "takeover_assigned_to_other",
					message: fmt.Sprintf("该议题已指定请 %s 接手，仅被指派人、项目负责人或管理员可启动或改派", nonEmptyStr(openTR.AssigneeName, "同事")),
					extra:   map[string]any{"takeoverRequest": redactedTakeoverCopy(openTR)},
				}
			}
			if openTR != nil && openTR.ToolExplicit && strings.TrimSpace(openTR.RequestedTool) != "" {
				want := strings.ToLower(strings.TrimSpace(openTR.RequestedTool))
				if strings.ToLower(strings.TrimSpace(tool)) != want && !in.ConfirmToolSwitch {
					return &deliveryError{
						status:  409,
						code:    "tool_switch_confirmation_required",
						message: fmt.Sprintf("发起人已明确指定使用 %s，当前选择为 %s；请切换回 %s，或确认更改工具后再接手", want, tool, want),
						extra:   map[string]any{"requestedTool": want, "selectedTool": tool},
					}
				}
			}
			if toolMismatchErr != nil {
				return toolMismatchErr
			}
			baseContract := topicDeliverableContract(fresh, sources)
			prevContract, _ := effectiveTopicDeliverableContract(fresh, entries, sources)
			directive := domain.ParseDeliverableDirective(reopenReason, topicSourceExcludeNames(sources))
			if directive.Conflict != "" {
				return &deliveryError{status: 409, code: "deliverable_conflict", message: directive.Conflict}
			}
			// Defer mutating ContextVersion/VerifyCmd and persisting the reopen entry until
			// after active-run, waiting-human, and pending-acceptance guards pass so a rejected
			// or superseded reopen never commits an orphan entry or stray version bump.
			applyPendingReopen = func() error {
				if fresh.ContextVersion <= 0 {
					fresh.ContextVersion = 1
				}
				fresh.ContextVersion++
				nextContract := domain.ApplyDeliverableContract(prevContract, directive, "reopen", fresh.ContextVersion)
				contractChanged := !domain.EqualDeliverableContracts(prevContract, nextContract)
				if contractChanged && domain.VerifyCmdReferencesObsoleteTarget(fresh.VerifyCmd, prevContract.ExpectedFiles, nextContract.ExpectedFiles, directive) {
					fresh.VerifyCmd = ""
				}
				plannedReopenRound := max(1, fresh.ActiveRound+1)
				entryMetaMap := map[string]any{
					"isSingleTaskDecision": true,
					"reopenReason":         true,
					"reopenReasonText":     reopenReason,
					"round":                plannedReopenRound,
					"requestId":            reqID,
					"queuedCommand":        true,
				}
				if contractChanged {
					entryMetaMap["hasDeliverableContract"] = true
					entryMetaMap["deliverableContract"] = nextContract
					entryMetaMap["baseContractKey"] = baseContract.ContractKey()
					entryMetaMap["hasExpectedFiles"] = true
					entryMetaMap["expectedFiles"] = nonNilStrings(nextContract.ExpectedFiles)
					entryMetaMap["contextVersion"] = fresh.ContextVersion
				}
				entryMeta, _ := json.Marshal(entryMetaMap)
				reopenEntry, rErr := tx.CreateCollabEntry(domain.CollabEntry{
					ID:           "ce_" + uuid.NewString(),
					TopicID:      t.ID,
					Kind:         "comment",
					Stance:       "note",
					AuthorKind:   "human",
					AuthorName:   actor,
					Summary:      "新开一轮修改要求",
					BodyMarkdown: reopenReason,
					MetaJSON:     string(entryMeta),
					Items:        []domain.CollabAuditItem{},
				})
				if rErr != nil {
					return rErr
				}
				entries = append(entries, reopenEntry)
				reopenExtra = reopenReason
				return nil
			}
		} else {
			if openTR != nil && !canActOnTakeover(actorUID, isOwnerOrAdmin, openTR) && !requesterToSharedDuty {
				return &deliveryError{
					status:  403,
					code:    "takeover_assigned_to_other",
					message: fmt.Sprintf("该议题已指定请 %s 接手，仅被指派人、项目负责人或管理员可启动或改派", nonEmptyStr(openTR.AssigneeName, "同事")),
					extra:   map[string]any{"takeoverRequest": redactedTakeoverCopy(openTR)},
				}
			}
			if openTR != nil && openTR.ToolExplicit && strings.TrimSpace(openTR.RequestedTool) != "" {
				want := strings.ToLower(strings.TrimSpace(openTR.RequestedTool))
				if strings.ToLower(strings.TrimSpace(tool)) != want && !in.ConfirmToolSwitch {
					return &deliveryError{
						status:  409,
						code:    "tool_switch_confirmation_required",
						message: fmt.Sprintf("发起人已明确指定使用 %s，当前选择为 %s；请切换回 %s，或确认更改工具后再接手", want, tool, want),
						extra:   map[string]any{"requestedTool": want, "selectedTool": tool},
					}
				}
			}
			if sourceRef != "" && openTR != nil {
				return &deliveryError{
					status:  409,
					code:    "takeover_already_open",
					message: fmt.Sprintf("该议题已请求 %s 接手，请打开已有进度查看或更新要求", nonEmptyStr(openTR.AssigneeName, "同事")),
					current: &fresh,
					extra:   map[string]any{"takeoverRequest": redactedTakeoverCopy(openTR), "topic": fresh},
				}
			}
		}
		if toolMismatchErr != nil {
			return toolMismatchErr
		}
		latest, hasLatest, latestErr := tx.LatestCollabDispatchRun(t.ID)
		allCmds, _ := listActiveCollabCommands(tx, t.ID)
		if pendingRC := findPendingReplyOrContinue(allCmds, fresh.ActiveRound); pendingRC != nil {
			if !hasLatest || latest.Status == "waiting_human" || isActiveCollabRun(latest.Status) || latest.Status == "done" || latest.Status == "review" || latest.Status == "passed" {
				if explicitReopen {
					activeRound := fresh.ActiveRound
					if latest.Round > activeRound {
						activeRound = latest.Round
					}
					return &deliveryError{
						status:  409,
						code:    "run_already_active",
						message: fmt.Sprintf("当前已有第 %d 轮待执行或进行中，未重复开启新一轮", max(1, activeRound)),
						current: &fresh,
						extra:   map[string]any{"alreadyActive": true, "pendingReply": pendingRC.Kind == "reply", "run": latest, "command": *pendingRC, "topic": fresh},
					}
				}
				run = latest
				cmd = *pendingRC
				alreadyActive = true
				pendingReply = pendingRC.Kind == "reply"
				updatedTopic = fresh
				return nil
			}
		}
		if latestErr == nil && hasLatest && isActiveCollabRun(latest.Status) {
			// Defense against legacy rejected runs that remained marked queued with no pending command.
			if (latest.Status == "queued" || latest.Status == "queued_for_device") && isRunOrphanedByRejection(tx, t.ID, latest.ID) {
				latest.Status, latest.Verdict = "failed", "failed"
				if latest.LastError == "" {
					latest.LastError = "上一轮指令已被执行设备拒绝，已允许重新派发"
				}
				_, _ = tx.UpdateCollabDispatchRun(latest)
			} else if !explicitReopen && latest.TargetDevice == "" && fresh.ExecutorDeviceID == "" {
				// Recover an existing legacy unassigned queued task while preserving original requestId/dedup.
				if targetDev.ID == "" && reqDevID == "" {
					return deviceMissingErr(true)
				}
				resolvedID := targetDev.ID
				resolvedName := targetDev.Name
				if resolvedID == "" {
					resolvedID = reqDevID
					resolvedName = nonEmptyStr(strings.TrimSpace(in.DeviceName), reqDevID)
				}
				if err := applyDispatchWorkspaceHints(tx, &fresh, reqBoundWT, reqRepoID, reqBaseBranch); err != nil {
					return err
				}
				frozen = h.buildFrozenContext(fresh, entries, sources, "")
				fresh.ExecutorDeviceID = resolvedID
				fresh.ExecutorDeviceName = resolvedName
				fresh.ExecutorTool = tool
				runStatus := "queued"
				if !deviceOnline {
					runStatus = "queued_for_device"
				}
				latest.TargetDevice = resolvedID
				latest.TargetDeviceName = resolvedName
				latest.Status = runStatus
				latest.Verdict = runStatus
				latest.RuleRefs = frozen.Rules
				if rUp, uErr := tx.UpdateCollabDispatchRun(latest); uErr != nil {
					return uErr
				} else {
					run = rUp
				}
				cmds, _ := tx.ListCollabCommandsByFilter(t.ID, []string{"queued", "claimed"}, "", 0, 0)
				for i := len(cmds) - 1; i >= 0; i-- {
					if (cmds[i].Status == "queued" || cmds[i].Status == "claimed") && cmds[i].TargetDeviceID == "" {
						cItem := cmds[i]
						cItem.TargetDeviceID = resolvedID
						cItem.Status = "queued"
						cItem.ClaimedByDeviceID = ""
						cItem.ClaimedAt = nil
						cItem.PayloadMarkdown = frozen.PromptMarkdown
						cItem.MetaJSON = mergeCommandRuleMeta(cItem.MetaJSON, frozen)
						cUp, cErr := tx.UpdateCollabCommand(cItem)
						if cErr != nil {
							return cErr
						}
						cmd = cUp
						break
					}
				}
				if err := tx.SaveCollabTopicMetadata(fresh); err != nil {
					return err
				}
				recovered = true
				updatedTopic = fresh
				return nil
			}
			if explicitReopen {
				return &deliveryError{
					status:  409,
					code:    "run_already_active",
					message: fmt.Sprintf("当前已有第 %d 轮正在执行，未重复开启新一轮", max(1, latest.Round)),
					current: &fresh,
					extra:   map[string]any{"alreadyActive": true, "run": latest, "topic": fresh},
				}
			}
			run = latest
			alreadyActive = true
			dec := deliveryDecision(fresh, entries)
			if dec.DecidedAt != nil && dec.DecidedAt.After(latest.CreatedAt) {
				pendingAdoption = true
			}
			updatedTopic = fresh
			return nil
		}
		if fresh.Status != "resolved" && !in.ForceRestart && !isEnvRecheck {
			openQs := openBlockingQuestionsForRound(entries, fresh.ActiveRound)
			isWaiting := latestErr == nil && hasLatest && strings.EqualFold(strings.TrimSpace(latest.Status), "waiting_human")
			hasOpenQ := len(openQs) > 0 && (!hasLatest || (!strings.EqualFold(latest.Status, "cancelled") && !strings.EqualFold(latest.Status, "failed")))
			if isWaiting || hasOpenQ {
				qids := make([]string, 0, len(openQs))
				for _, oq := range openQs {
					qids = append(qids, oq.QuestionID)
				}
				return &deliveryError{
					status:  409,
					code:    "topic_waiting_human",
					message: "当前轮次正在等待人工答复阻塞问题，请先答复并继续，不能直接开启新一轮",
					current: &fresh,
					extra:   map[string]any{"topic": fresh, "run": latest, "round": fresh.ActiveRound, "openQuestionIds": qids},
				}
			}
		}
		if !resolvedOrAccepted && !in.ForceRestart {
			runDone := latestErr == nil && hasLatest && (latest.Status == "done" || latest.Status == "review" || latest.Status == "passed")
			candPending := hasCurCand && isCandidatePendingAcceptance(curCand, curCandStage)
			candReturnedOrRetryable := hasCurCand && (curCandStage == domain.AcceptanceStageReturned ||
				curCand.VerificationStatus == domain.VerificationFailed ||
				(curCand.SourceKind == "loop_verified" && !curCand.EvidenceComplete) ||
				requirementDriftReason(fresh, entries, curCand) != "" ||
				h.ruleDriftReason(fresh, curCand) != "")
			if (candPending || runDone) && !candReturnedOrRetryable {
				extra := map[string]any{"topic": fresh}
				if hasLatest {
					extra["run"] = latest
				}
				if hasCurCand {
					extra["candidate"] = curCand
				}
				return &deliveryError{
					status:  409,
					code:    "topic_pending_acceptance",
					message: "该议题已有待验收结果，请打开查看结果后再决定签收或继续修改",
					current: &fresh,
					extra:   extra,
				}
			}
		}
		if applyPendingReopen != nil {
			if err := applyPendingReopen(); err != nil {
				return err
			}
		}
		if strings.TrimSpace(in.VerifyCmd) != "" {
			fresh.VerifyCmd = strings.TrimSpace(in.VerifyCmd)
		}
		if strings.TrimSpace(in.AcceptanceCriteria) != "" {
			fresh.AcceptanceCriteria = strings.TrimSpace(in.AcceptanceCriteria)
		}
		if in.MaxAttempts > 0 {
			fresh.MaxAttempts = min(in.MaxAttempts, 10)
		}
		if in.MaxDurationSec > 0 {
			fresh.MaxDurationSec = min(in.MaxDurationSec, 14400)
		}
		if err := applyDispatchWorkspaceHints(tx, &fresh, reqBoundWT, reqRepoID, reqBaseBranch); err != nil {
			return err
		}
		var budgetErr *deliveryError
		frozen, budgetErr = h.validateMandatoryRulesForCommand(fresh, entries, sources, reopenExtra, "")
		if budgetErr != nil {
			return budgetErr
		}
		if in.BlockOnRuleConflict && len(frozen.Conflicts) > 0 {
			return &deliveryError{status: 409, code: "rule_conflict", message: frozen.Conflicts[0].Reason}
		}
		if targetDev.ID == "" && reqDevID == "" {
			return deviceMissingErr(false)
		}
		if bindErr := validateBoundIssueBeforeRunLocked(tx, &fresh); bindErr != nil {
			return bindErr
		}
		reuseRound := false
		if prevRun, pOK, _ := tx.LatestCollabDispatchRun(t.ID); pOK && fresh.ActiveRound > 0 && prevRun.Round == fresh.ActiveRound {
			if isEnvRecheck || strings.EqualFold(strings.TrimSpace(prevRun.Status), "env_blocked") {
				reuseRound = true
			} else if prevRun.Status == "failed" && prevRun.LeaseID == "" && prevRun.InstanceID == "" {
				reuseRound = true
			}
		}
		if isEnvRecheck {
			updateEnvBlockEntriesStatus(tx, entries, fresh.ActiveRound, "rechecking")
			closeEnvBlockingQuestionsForRecheck(tx, entries, fresh.ActiveRound)
		}
		if !reuseRound || fresh.ActiveRound <= 0 {
			fresh.ActiveRound++
			if fresh.ActiveRound > 1 {
				supersedeStaleBlockingQuestions(tx, entries, fresh.ActiveRound)
			}
		} else if reopenExtra == "" {
			if recoveredReopen := activeCycleReopenInstruction(tx, fresh, entries, fresh.ActiveRound, ""); recoveredReopen != "" {
				reopenExtra = recoveredReopen
				var budgetErr2 *deliveryError
				frozen, budgetErr2 = h.validateMandatoryRulesForCommand(fresh, entries, sources, reopenExtra, "")
				if budgetErr2 != nil {
					return budgetErr2
				}
			}
		}
		if reopenExtra != "" && len(entries) > 0 {
			lastE := entries[len(entries)-1]
			if strings.Contains(lastE.MetaJSON, `"reopenReason":true`) {
				var em map[string]any
				if json.Unmarshal([]byte(lastE.MetaJSON), &em) == nil {
					if rVal, _ := em["round"].(float64); int(rVal) != fresh.ActiveRound {
						em["round"] = fresh.ActiveRound
						if raw, mErr := json.Marshal(em); mErr == nil {
							lastE.MetaJSON = string(raw)
							_, _ = tx.UpdateCollabEntry(lastE)
						}
					}
				}
			}
		}
		fresh.Status = "active"
		fresh.ExecutorTool = tool
		if targetDev.ID != "" {
			fresh.ExecutorDeviceID = targetDev.ID
			fresh.ExecutorDeviceName = targetDev.Name
		} else if reqDevID != "" {
			fresh.ExecutorDeviceID = reqDevID
			fresh.ExecutorDeviceName = nonEmptyStr(strings.TrimSpace(in.DeviceName), reqDevID)
		}
		runStatus := "queued"
		if fresh.ExecutorDeviceID != "" && !deviceOnline {
			runStatus = "queued_for_device"
		}
		lastAttempt, err := tx.MaxCollabDispatchAttempt(t.ID)
		if err != nil {
			return err
		}
		ruleRefsJSON, _ := json.Marshal(frozen.Rules)
		run = domain.CollabDispatchRun{
			ID:               "cdr_" + uuid.NewString(),
			RequestID:        reqID,
			TopicID:          t.ID,
			TargetDevice:     fresh.ExecutorDeviceID,
			TargetDeviceName: fresh.ExecutorDeviceName,
			Round:            fresh.ActiveRound,
			Attempt:          lastAttempt + 1,
			Status:           runStatus,
			Verdict:          runStatus,
			BuilderModel:     tool,
			BuilderFamily:    inferModelFamily(tool),
			ContextVersion:   frozen.ContextVersion,
			RuleRefsJSON:     string(ruleRefsJSON),
			RuleRefs:         frozen.Rules,
			LinkedIssueID:    fresh.LinkedIssueID,
			CreatedBy:        actor,
		}
		run, err = tx.CreateCollabDispatchRun(run)
		if err != nil {
			return err
		}
		fresh.ActiveRunID = run.ID
		if err := tx.SaveCollabTopicMetadata(fresh); err != nil {
			return err
		}
		metaMap := map[string]any{
			"contextVersion":      frozen.ContextVersion,
			"decisionRevision":    frozen.DecisionRevision,
			"hasDecisionRevision": true,
			"snapshotHash":        frozen.SnapshotHash,
			"ruleRefs":            frozen.Rules,
			"rulesMarkdown":       frozen.RulesMarkdown,
			"hasRules":            true,
			"basePromptMarkdown":  frozen.BasePromptMarkdown,
			"verifyCmd":           fresh.VerifyCmd,
			"hasVerifyCmd":        true,
			"maxAttempts":         fresh.MaxAttempts,
			"maxDurationSec":      fresh.MaxDurationSec,
			"round":               fresh.ActiveRound,
			"runId":               run.ID,
			"linkedIssueId":       fresh.LinkedIssueID,
			"repositoryId":        fresh.RepositoryID,
			"baseBranch":          fresh.BaseBranch,
			"headCommitSha":       fresh.HeadCommitSHA,
			"boundWorkspaceId":    fresh.BoundWorkspaceID,
		}
		if reopenExtra != "" {
			metaMap["reopenReason"] = reopenExtra
		}
		if isEnvRecheck {
			metaMap["envRecheck"] = true
			metaMap["preserveRound"] = true
		}
		applyContractMeta(metaMap, frozen.DeliverableContract)
		meta, _ := json.Marshal(metaMap)
		cmd = domain.CollabCommand{
			ID:              "cmd_" + uuid.NewString(),
			TopicID:         t.ID,
			RequestID:       reqID,
			Kind:            "start",
			Status:          "queued",
			TargetDeviceID:  fresh.ExecutorDeviceID,
			TargetRunID:     run.ID,
			TargetRound:     fresh.ActiveRound,
			Tool:            tool,
			PayloadMarkdown: frozen.PromptMarkdown,
			MetaJSON:        string(meta),
			CreatedBy:       actor,
			CreatedByUserID: actorUID,
		}
		cmd, err = tx.CreateCollabCommand(cmd)
		if err != nil {
			return err
		}
		closedTakeoverReqID = closeOpenTakeoverOnDispatchLocked(tx, entries, actor, actorUID, fresh.ExecutorDeviceID, run.ID, reqID)
		updatedTopic = fresh
		return nil
	})
	if err != nil {
		writeDeliveryResult(c, nil, err)
		return
	}
	if closedTakeoverReqID != "" {
		h.cancelTakeoverNotifications(updatedTopic.ProjectID, closedTakeoverReqID, "接手请求已由派发接管，取消旧提醒")
	}
	if replay {
		c.JSON(200, gin.H{"ok": true, "replay": true, "run": run, "command": cmd, "promptMarkdown": cmd.PayloadMarkdown, "targetDeviceId": updatedTopic.ExecutorDeviceID, "targetDeviceName": updatedTopic.ExecutorDeviceName, "deviceOnline": deviceOnline})
		return
	}
	if recovered {
		linkedIssue := h.ensureLinkedIssue(updatedTopic)
		c.JSON(200, gin.H{
			"ok":                     true,
			"recovered":              true,
			"run":                    run,
			"command":                cmd,
			"linkedIssue":            linkedIssue,
			"contextVersion":         frozen.ContextVersion,
			"ruleRefs":               frozen.Rules,
			"rulesMarkdown":          frozen.RulesMarkdown,
			"hasRules":               true,
			"basePromptMarkdown":     frozen.BasePromptMarkdown,
			"promptMarkdown":         frozen.PromptMarkdown,
			"targetDeviceId":         updatedTopic.ExecutorDeviceID,
			"targetDeviceName":       updatedTopic.ExecutorDeviceName,
			"deviceOnline":           deviceOnline,
			"notificationConfigured": h.hasNotificationChannel(updatedTopic.ProjectID),
		})
		return
	}
	if alreadyActive {
		execOnline := deviceOnline
		if updatedTopic.ExecutorDeviceID != "" {
			if ed, ok, _ := h.repo.GetCollabDevice(updatedTopic.ExecutorDeviceID); ok {
				execOnline = ed.Status == "online"
			} else {
				execOnline = false
			}
		}
		msg := "当前已有进行中的执行轮次；新决议将在下一安全阶段采纳"
		resp := gin.H{
			"ok":               true,
			"alreadyActive":    true,
			"pendingAdoption":  pendingAdoption,
			"pendingReply":     pendingReply,
			"run":              run,
			"targetDeviceId":   updatedTopic.ExecutorDeviceID,
			"targetDeviceName": updatedTopic.ExecutorDeviceName,
			"deviceOnline":     execOnline,
		}
		if cmd.ID != "" {
			resp["command"] = cmd
		}
		if pendingReply {
			resp["code"] = "pending_reply_waiting_device"
			if !execOnline {
				msg = "答复已保存，原电脑离线，请等待恢复或切换到其他在线设备继续"
			} else {
				msg = "答复已保存，正在等待执行设备接收"
			}
		}
		resp["message"] = msg
		c.JSON(200, resp)
		return
	}
	linkedIssue := h.ensureLinkedIssue(updatedTopic)
	h.updateLinkedIssueStatus(updatedTopic, "in_progress")
	defaultEventHub.publish("collab_changed", updatedTopic.ProjectID, updatedTopic.ID)
	if linkedIssue != nil {
		linkedIssue.Status = "in_progress"
	}
	resp := gin.H{
		"ok":                     true,
		"run":                    run,
		"command":                cmd,
		"linkedIssue":            linkedIssue,
		"contextVersion":         frozen.ContextVersion,
		"decisionRevision":       frozen.DecisionRevision,
		"snapshotHash":           frozen.SnapshotHash,
		"ruleRefs":               frozen.Rules,
		"rulesMarkdown":          frozen.RulesMarkdown,
		"hasRules":               true,
		"basePromptMarkdown":     frozen.BasePromptMarkdown,
		"ruleConflicts":          frozen.Conflicts,
		"promptMarkdown":         frozen.PromptMarkdown,
		"targetDeviceId":         updatedTopic.ExecutorDeviceID,
		"targetDeviceName":       updatedTopic.ExecutorDeviceName,
		"deviceOnline":           deviceOnline,
		"notificationConfigured": h.hasNotificationChannel(updatedTopic.ProjectID),
	}
	if isEnvRecheck {
		resp["envRecheck"] = true
	}
	c.JSON(201, resp)
}

// POST /api/collab/topics/:id/follow-up
// Atomically records candidate return (if candidateId set), feedback entry, and
// queues a durable claim-once command targeted at the original bound device.
// Concurrent valid peer feedback on the same candidate coalesces into a single
// unclaimed queued command; late feedback after the next round has started is
// preserved and explicitly marked as pending for the next check.
func (h *collabHandlers) followUpTopic(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	t, found, err := h.repo.GetCollabTopic(id)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	if !found {
		collabError(c, 404, errors.New("topic not found"))
		return
	}
	actor := h.actor(c)
	actorUID := h.actorUserID(c)
	if t.ProjectID != "" && authRequired() {
		isDesignatedReviewer := t.ReviewerUserID > 0 && actorUID > 0 && actorUID == t.ReviewerUserID && h.userCanAccessProjectMember(t.ProjectID, actorUID, false)
		if !isDesignatedReviewer && !h.requireProjectWriter(c, t.ProjectID) {
			return
		}
	}
	var in struct {
		RequestID              string `json:"requestId"`
		Feedback               string `json:"feedback"`
		CandidateID            string `json:"candidateId"`
		ParentEntryID          string `json:"parentEntryId"`
		ExpectedUpdatedAt      string `json:"expectedUpdatedAt"`
		ExpectedContextVersion int    `json:"expectedContextVersion"`
		ExpectedRound          int    `json:"expectedRound"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		collabError(c, 400, err)
		return
	}
	feedback := strings.TrimSpace(in.Feedback)
	if feedback == "" {
		collabError(c, 400, errors.New("请填写修改意见"))
		return
	}
	reqID := strings.TrimSpace(in.RequestID)
	if reqID == "" {
		reqID = "fu_" + uuid.NewString()
	}
	var cmd domain.CollabCommand
	var receipt *domain.AcceptanceReceipt
	var createdEntry *domain.CollabEntry
	var updatedTopic domain.CollabTopic
	replay := false
	coalesced := false
	lateFeedback := false
	resultMessage := ""

	err = withCollabWrite(h.repo, t, func(tx *repo.Store, fresh domain.CollabTopic) error {
		if fresh.ProjectID != "" && authRequired() {
			canWrite := userCanAccessProjectMemberInStore(tx, fresh.ProjectID, actorUID, true)
			isRev := fresh.ReviewerUserID > 0 && actorUID > 0 && actorUID == fresh.ReviewerUserID && userCanAccessProjectMemberInStore(tx, fresh.ProjectID, actorUID, false)
			if !canWrite && !isRev {
				return &deliveryError{status: 403, code: "forbidden", message: "你当前无权提交该议题的修改意见"}
			}
		}
		if old, found, err := tx.FindCollabCommandByRequest(t.ID, reqID); err != nil {
			return err
		} else if found {
			cmd = old
			replay = true
			updatedTopic = fresh
			return nil
		}
		entries, err := tx.ListCollabEntries(t.ID)
		if err != nil {
			return err
		}
		// Idempotent replay check for coalesced or late-feedback entries keyed by loopFeedback=reqID.
		for i := len(entries) - 1; i >= 0; i-- {
			if strings.Contains(entries[i].MetaJSON, `"loopFeedback":"`+reqID+`"`) {
				var em map[string]any
				_ = json.Unmarshal([]byte(entries[i].MetaJSON), &em)
				cp := entries[i]
				createdEntry = &cp
				replay = true
				updatedTopic = fresh
				if v, _ := em["lateFeedback"].(bool); v {
					lateFeedback = true
				}
				if cid, _ := em["coalescedIntoCommandId"].(string); cid != "" {
					coalesced = true
					if allCmds, lErr := tx.ListCollabCommandsByFilter(t.ID, nil, "continue", 0, 50); lErr == nil {
						for _, cm := range allCmds {
							if cm.ID == cid {
								cmd = cm
								break
							}
						}
					}
				}
				return nil
			}
		}
		curCand, hasCurCand, curCandStage, curCandAccEnv := currentDeliveryCandidateState(entries)
		if fresh.Status == "resolved" || isCandidateFullyAccepted(curCand, curCandStage, curCandAccEnv) {
			acceptedBy := latestBusinessAcceptedActor(entries, curCand.ID)
			verLabel := nonEmptyStr(curCand.VersionLabel, "当前版本")
			msg := fmt.Sprintf("%s 已验收完成，不能再提交旧返修；如需继续请明确选择「新开一轮」", verLabel)
			if acceptedBy != "" {
				msg = fmt.Sprintf("%s 已由 %s 签收完成，不能再提交旧返修；如需继续请明确选择「新开一轮」", verLabel, acceptedBy)
			}
			return &deliveryError{
				status:  409,
				code:    "topic_already_resolved",
				message: msg,
				current: &fresh,
				extra: map[string]any{
					"alreadyResolved": true,
					"accepted":        true,
					"acceptedBy":      acceptedBy,
					"versionLabel":    verLabel,
					"candidateId":     curCand.ID,
					"topic":           fresh,
				},
			}
		}
		if err := checkExpectedTopicVersion(fresh, in.ExpectedUpdatedAt, in.ExpectedContextVersion); err != nil {
			return err
		}
		parentID := strings.TrimSpace(in.ParentEntryID)
		candID := strings.TrimSpace(in.CandidateID)
		// Allow distinct follow-up comments from peers targeting the exact same already-returned
		// current candidate before the next candidate lands, so neither reviewer's feedback is lost.
		sameReturnedCandidate := candID != "" && hasCurCand && curCand.ID == candID && curCandStage == domain.AcceptanceStageReturned
		if in.ExpectedRound > 0 && fresh.ActiveRound > 0 && in.ExpectedRound != fresh.ActiveRound && !sameReturnedCandidate {
			return &deliveryError{
				status:  409,
				code:    "round_conflict",
				message: fmt.Sprintf("当前执行轮次已更新至第 %d 轮（页面基于第 %d 轮），请刷新核对后再提交修改", fresh.ActiveRound, in.ExpectedRound),
				current: &fresh,
			}
		}
		var targetCand domain.DeliveryCandidate
		hasTargetCand := false
		if candID != "" {
			ce, found, err := tx.GetCollabEntry(t.ID, candID)
			if err != nil {
				return err
			}
			if !found || ce.Kind != domain.CollabEntryKindDeliveryCandidate {
				return &deliveryError{status: 404, message: "candidate not found"}
			}
			var v domain.DeliveryCandidate
			if err := json.Unmarshal([]byte(ce.MetaJSON), &v); err != nil {
				return err
			}
			if v.InvalidatedByCandidateID != "" || (hasCurCand && curCand.ID != v.ID) {
				return &deliveryError{status: 409, code: "candidate_superseded", message: "不能退回已被替换的旧候选", current: &fresh}
			}
			if v.Round > 0 && fresh.ActiveRound > 0 && v.Round < fresh.ActiveRound && !sameReturnedCandidate {
				return &deliveryError{
					status:  409,
					code:    "candidate_round_superseded",
					message: fmt.Sprintf("已开启第 %d 轮执行，不能退回旧轮次（第 %d 轮）的候选", fresh.ActiveRound, v.Round),
					current: &fresh,
				}
			}
			targetCand = v
			hasTargetCand = true
			if parentID == "" {
				parentID = v.ID
			}
		}

		// Inspect existing continue commands on this candidate to coalesce concurrent peer feedback
		// or mark late feedback if the next round has already been claimed/started.
		var coalesceTarget *domain.CollabCommand
		nextRoundAlreadyStarted := false
		if candID != "" {
			existingContinues, _ := tx.ListCollabCommandsByFilter(t.ID, nil, "continue", 0, 50)
			for i := len(existingContinues) - 1; i >= 0; i-- {
				ec := existingContinues[i]
				if ec.CandidateID != candID {
					continue
				}
				if ec.Status == "queued" || ec.Status == "waiting_rule_fix" {
					cp := ec
					coalesceTarget = &cp
					break
				}
				if ec.Status == "claimed" || ec.Status == "applied" {
					nextRoundAlreadyStarted = true
					break
				}
			}
			if coalesceTarget == nil && !nextRoundAlreadyStarted {
				if latestRun, hasRun, rErr := tx.LatestCollabDispatchRun(t.ID); rErr == nil && hasRun && isActiveCollabRun(latestRun.Status) {
					if hasTargetCand && targetCand.Round > 0 && (latestRun.Round > targetCand.Round || (latestRun.CandidateID != "" && latestRun.CandidateID != candID)) {
						nextRoundAlreadyStarted = true
					}
				}
			}
		}

		// Case A: Next round has already been claimed/started — preserve the late opinion explicitly
		// as pending next round without creating a duplicate rework command or falsely claiming adoption.
		if nextRoundAlreadyStarted {
			lateMeta, _ := json.Marshal(map[string]any{
				"loopFeedback":     reqID,
				"candidateId":      candID,
				"lateFeedback":     true,
				"pendingNextRound": true,
				"queuedCommand":    false,
				"afterRound":       fresh.ActiveRound,
			})
			createdLate, err := tx.CreateCollabEntry(domain.CollabEntry{
				ID:            "ce_" + uuid.NewString(),
				TopicID:       t.ID,
				ParentEntryID: parentID,
				Kind:          "comment",
				Stance:        "disagree",
				AuthorKind:    "human",
				AuthorName:    actor,
				Summary:       "待处理补充意见（新一轮已开始）",
				BodyMarkdown:  feedback,
				MetaJSON:      string(lateMeta),
				Items:         []domain.CollabAuditItem{},
			})
			if err != nil {
				return err
			}
			createdEntry = &createdLate
			lateFeedback = true
			resultMessage = "这条意见已保存。当前一轮已开始，签收人可将它加入下一轮或选择忽略。"
			updatedTopic = fresh
			return nil
		}

		// Record returned receipt on first return of this candidate (skip duplicate return receipt when coalescing).
		if hasTargetCand && coalesceTarget == nil {
			rec := domain.AcceptanceReceipt{
				ID:          "ar_" + uuid.NewString(),
				RequestID:   reqID,
				RecordedBy:  actor,
				CandidateID: targetCand.ID,
				Stage:       domain.AcceptanceStageReturned,
				ActorName:   actor,
				Env:         targetCand.TargetEnv,
				Note:        feedback,
				CreatedAt:   time.Now().UTC(),
			}
			summary := fmt.Sprintf("%s · %s (%s)", rec.Stage, targetCand.VersionLabel, rec.Env)
			if err := appendDeliveryEntry(tx, domain.CollabEntry{
				ID:            rec.ID,
				TopicID:       t.ID,
				ParentEntryID: targetCand.ID,
				Kind:          domain.CollabEntryKindAcceptanceReceipt,
				AuthorName:    actor,
				CommitSHA:     targetCand.CommitOrRef,
				Summary:       summary,
				BodyMarkdown:  fmt.Sprintf("### %s\n\n%s：%s", summary, actor, feedback),
			}, rec); err != nil {
				return err
			}
			receipt = &rec
		}
		if fresh.Status != "active" {
			fresh.Status = "active"
		}
		if hasTargetCand && coalesceTarget == nil {
			entries, _ = tx.ListCollabEntries(t.ID)
		}
		sources, _ := tx.ListCollabSources(t.ID)
		baseContract := topicDeliverableContract(fresh, sources)
		prevContract, _ := effectiveTopicDeliverableContract(fresh, entries, sources)
		directive := domain.ParseDeliverableDirective(feedback, topicSourceExcludeNames(sources))
		if directive.Conflict != "" {
			return &deliveryError{status: 409, code: "deliverable_conflict", message: directive.Conflict}
		}
		nextContract := domain.ApplyDeliverableContract(prevContract, directive, "follow_up", max(1, fresh.ContextVersion))
		contractChanged := !domain.EqualDeliverableContracts(prevContract, nextContract)
		if contractChanged {
			if fresh.ContextVersion <= 0 {
				fresh.ContextVersion = 1
			}
			fresh.ContextVersion++
			nextContract.ContextVersion = fresh.ContextVersion
			if domain.VerifyCmdReferencesObsoleteTarget(fresh.VerifyCmd, prevContract.ExpectedFiles, nextContract.ExpectedFiles, directive) {
				fresh.VerifyCmd = ""
			}
		}
		entryMetaMap := map[string]any{"loopFeedback": reqID, "queuedCommand": true}
		entrySummary := "继续修改"
		if coalesceTarget != nil {
			entryMetaMap["coalescedIntoCommandId"] = coalesceTarget.ID
			entrySummary = "补充修改意见（已并入待执行返修）"
		}
		if contractChanged {
			entryMetaMap["hasDeliverableContract"] = true
			entryMetaMap["deliverableContract"] = nextContract
			entryMetaMap["baseContractKey"] = baseContract.ContractKey()
			entryMetaMap["hasExpectedFiles"] = true
			entryMetaMap["expectedFiles"] = nonNilStrings(nextContract.ExpectedFiles)
			entryMetaMap["contextVersion"] = fresh.ContextVersion
			entryMetaMap["deliverableDirective"] = directive
		}
		entryMeta, _ := json.Marshal(entryMetaMap)
		followEntry := domain.CollabEntry{
			ID:            "ce_" + uuid.NewString(),
			TopicID:       t.ID,
			ParentEntryID: parentID,
			Kind:          "comment",
			Stance:        "disagree",
			AuthorKind:    "human",
			AuthorName:    actor,
			Summary:       entrySummary,
			BodyMarkdown:  feedback,
			MetaJSON:      string(entryMeta),
			Items:         []domain.CollabAuditItem{},
		}
		createdFollow, err := tx.CreateCollabEntry(followEntry)
		if err != nil {
			return err
		}
		createdEntry = &createdFollow
		entriesWithFollow := append(entries, createdFollow)
		followReopenExtra := activeCycleReopenInstruction(tx, fresh, entriesWithFollow, fresh.ActiveRound, "")
		combinedPayload := feedback
		var adoptableLateIDs []string
		if coalesceTarget != nil {
			combinedPayload = strings.TrimSpace(coalesceTarget.PayloadMarkdown) + fmt.Sprintf("\n\n---\n补充修改意见（%s）：\n%s", nonEmptyStr(actor, "同事"), feedback)
		} else {
			// Automatically fold any unadopted late feedback from the prior round into this new rework round.
			allPriorCmds, _ := tx.ListCollabCommands(t.ID, 50)
			pendingLate := pendingLateFeedbackEntries(entries, allPriorCmds, false)
			for _, lf := range pendingLate {
				adoptableLateIDs = append(adoptableLateIDs, lf.EntryID)
				if lf.Body != "" {
					combinedPayload = strings.TrimSpace(combinedPayload) + fmt.Sprintf("\n\n---\n已自动纳入待处理补充意见（%s）：\n%s", nonEmptyStr(lf.AuthorName, "同事"), lf.Body)
				}
			}
		}
		frozenFollow, budgetErr := h.validateMandatoryRulesForCommand(fresh, entriesWithFollow, sources, followReopenExtra, strings.TrimSpace(followReopenExtra+"\n"+combinedPayload))
		rules := frozenFollow.Rules
		rulesMarkdown := frozenFollow.RulesMarkdown
		basePrompt := frozenFollow.BasePromptMarkdown
		cmdMetaMap := map[string]any{
			"contextVersion":      max(1, fresh.ContextVersion),
			"decisionRevision":    frozenFollow.DecisionRevision,
			"hasDecisionRevision": true,
			"ruleRefs":            rules,
			"rulesMarkdown":       rulesMarkdown,
			"hasRules":            true,
			"basePromptMarkdown":  basePrompt,
			"verifyCmd":           fresh.VerifyCmd,
			"hasVerifyCmd":        true,
			"maxAttempts":         fresh.MaxAttempts,
			"maxDurationSec":      fresh.MaxDurationSec,
			"repositoryId":        fresh.RepositoryID,
			"baseBranch":          fresh.BaseBranch,
			"headCommitSha":       fresh.HeadCommitSHA,
			"boundWorkspaceId":    fresh.BoundWorkspaceID,
		}
		if followReopenExtra != "" {
			cmdMetaMap["reopenReason"] = followReopenExtra
			cmdMetaMap["round"] = fresh.ActiveRound
		}
		applyContractMeta(cmdMetaMap, frozenFollow.DeliverableContract)
		cmdMeta, _ := json.Marshal(cmdMetaMap)
		cmdStatus := "queued"
		cmdRejectReason := ""
		if budgetErr != nil {
			cmdStatus = "waiting_rule_fix"
			cmdRejectReason = waitingRuleFixReason("continue", budgetErr.message)
		}

		// Case B: Coalesce into existing unclaimed queued continue command — zero duplicate rework runs.
		if coalesceTarget != nil {
			coalesceTarget.PayloadMarkdown = combinedPayload
			coalesceTarget.MetaJSON = string(cmdMeta)
			coalesceTarget.Status = cmdStatus
			coalesceTarget.RejectReason = cmdRejectReason
			cmd, err = tx.UpdateCollabCommand(*coalesceTarget)
			if err != nil {
				return err
			}
			coalesced = true
			resultMessage = "修改意见已并入当前待执行的返修单，不会触发重复返修"
		} else {
			cmd = domain.CollabCommand{
				ID:              "cmd_" + uuid.NewString(),
				TopicID:         t.ID,
				RequestID:       reqID,
				Kind:            "continue",
				Status:          cmdStatus,
				RejectReason:    cmdRejectReason,
				TargetDeviceID:  fresh.ExecutorDeviceID,
				TargetRunID:     fresh.ActiveRunID,
				TargetRound:     fresh.ActiveRound,
				CandidateID:     candID,
				ParentEntryID:   parentID,
				Tool:            fresh.ExecutorTool,
				PayloadMarkdown: combinedPayload,
				MetaJSON:        string(cmdMeta),
				CreatedBy:       actor,
				CreatedByUserID: actorUID,
			}
			cmd, err = tx.CreateCollabCommand(cmd)
			if err != nil {
				return err
			}
			if len(adoptableLateIDs) > 0 {
				adoptSet := make(map[string]bool, len(adoptableLateIDs))
				for _, eid := range adoptableLateIDs {
					adoptSet[eid] = true
				}
				adoptedAt := time.Now().UTC().Format(time.RFC3339)
				for _, e := range entries {
					if !adoptSet[e.ID] {
						continue
					}
					var meta map[string]any
					if json.Unmarshal([]byte(e.MetaJSON), &meta) != nil {
						meta = map[string]any{}
					}
					meta["pendingNextRound"] = false
					meta["lateFeedbackDisposition"] = "adopted"
					meta["adoptedByCommandId"] = cmd.ID
					meta["adoptedAt"] = adoptedAt
					if raw, mErr := json.Marshal(meta); mErr == nil {
						e.MetaJSON = string(raw)
						_, _ = tx.UpdateCollabEntry(e)
					}
				}
			}
		}
		if budgetErr != nil {
			if latestRun, rOK, _ := tx.LatestCollabDispatchRun(t.ID); rOK {
				latestRun.Status = "waiting_rule_fix"
				latestRun.Verdict = "waiting_rule_fix"
				latestRun.LastError = cmdRejectReason
				_, _ = tx.UpdateCollabDispatchRun(latestRun)
			}
		}
		if err := tx.SaveCollabTopicMetadata(fresh); err != nil {
			return err
		}
		updatedTopic = fresh
		return nil
	})
	if err != nil {
		writeDeliveryResult(c, nil, err)
		return
	}
	deviceOnline := false
	if updatedTopic.ExecutorDeviceID != "" {
		if dev, found, err := h.repo.GetCollabDevice(updatedTopic.ExecutorDeviceID); err == nil && found {
			deviceOnline = dev.Status == "online"
		}
	}
	deliveryState := "waiting_device_ack"
	if lateFeedback {
		deliveryState = "pending_next_round"
	} else if cmd.Status == "waiting_rule_fix" {
		deliveryState = "waiting_rule_fix"
	} else if updatedTopic.ExecutorDeviceID == "" {
		deliveryState = "unassigned"
	} else if !deviceOnline {
		deliveryState = "queued_for_offline_device"
	}
	if !replay && !lateFeedback && cmd.Status != "waiting_rule_fix" {
		h.updateLinkedIssueStatus(updatedTopic, "in_progress")
	}
	if !replay {
		defaultEventHub.publish("collab_changed", updatedTopic.ProjectID, updatedTopic.ID)
	}
	code := 201
	if replay {
		code = 200
	}
	resp := gin.H{
		"ok":               true,
		"replay":           replay,
		"coalesced":        coalesced,
		"lateFeedback":     lateFeedback,
		"pendingNextRound": lateFeedback,
		"message":          resultMessage,
		"command":          cmd,
		"entry":            createdEntry,
		"receipt":          receipt,
		"targetDeviceId":   updatedTopic.ExecutorDeviceID,
		"targetDeviceName": updatedTopic.ExecutorDeviceName,
		"deviceOnline":     deviceOnline,
		"deliveryState":    deliveryState,
	}
	if cmd.Status == "waiting_rule_fix" {
		resp["feedbackSaved"] = true
		resp["dispatchBlocked"] = true
		resp["code"] = "mandatory_rules_budget_exceeded"
		resp["message"] = cmd.RejectReason
	}
	c.JSON(code, resp)
}

// POST /api/collab/topics/:id/questions/:questionId/reply
func (h *collabHandlers) replyQuestion(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	var in struct {
		RequestID        string `json:"requestId"`
		Reply            string `json:"reply"`
		Action           string `json:"action"`
		WorkspaceDigest  string `json:"workspaceDigest"`
		BusinessTreeSHA  string `json:"businessTreeSha"`
		Round            int    `json:"round"`
		ContextVersion   int    `json:"contextVersion"`
		DecisionRevision *int   `json:"decisionRevision"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		collabError(c, 400, err)
		return
	}
	reply := strings.TrimSpace(in.Reply)
	if reply == "" {
		collabError(c, 400, errors.New("请填写答复内容"))
		return
	}
	replyAction := strings.TrimSpace(in.Action)
	if replyAction != "" && replyAction != "reply" && replyAction != "confirm_review_delivery" {
		collabError(c, 400, errors.New("不支持的答复动作"))
		return
	}
	reqID := strings.TrimSpace(in.RequestID)
	if reqID == "" {
		reqID = "rep_" + uuid.NewString()
	}
	qid := strings.TrimSpace(c.Param("questionId"))
	actor := h.actor(c)
	actorUID := h.actorUserID(c)
	canOverride := h.isProjectOwnerOrAdmin(c, t.ProjectID)

	var question domain.CollabBlockingQuestion
	var cmd domain.CollabCommand
	var updatedTopic domain.CollabTopic
	replay := false

	err := withCollabWrite(h.repo, t, func(tx *repo.Store, fresh domain.CollabTopic) error {
		entries, err := tx.ListCollabEntries(t.ID)
		if err != nil {
			return err
		}
		var qEntry *domain.CollabEntry
		var q domain.CollabBlockingQuestion
		for i := range entries {
			e := &entries[i]
			if e.Stance != "question" {
				continue
			}
			var parsed domain.CollabBlockingQuestion
			if strings.TrimSpace(e.MetaJSON) != "" && json.Unmarshal([]byte(e.MetaJSON), &parsed) == nil && parsed.QuestionID == qid {
				qEntry = e
				q = parsed
				break
			}
			if e.ID == qid {
				qEntry = e
				if strings.TrimSpace(e.MetaJSON) != "" {
					_ = json.Unmarshal([]byte(e.MetaJSON), &parsed)
				}
				if parsed.QuestionID == "" {
					parsed.QuestionID = e.ID
					parsed.Prompt = nonEmptyStr(e.Summary, e.BodyMarkdown)
					parsed.Status = "open"
				}
				q = parsed
				break
			}
		}
		if qEntry == nil {
			return &deliveryError{status: 404, code: "question_not_found", message: "未找到对应的阻塞问题"}
		}
		if len(q.AllowedUserIDs) > 0 && !canOverride {
			allowed := false
			for _, id := range q.AllowedUserIDs {
				if id == actorUID {
					allowed = true
					break
				}
			}
			if !allowed {
				return &deliveryError{status: 403, code: "forbidden", message: "无权答复该阻塞问题，请由指定负责人处理"}
			}
		}
		if q.ReplyRequestID == reqID {
			question = q
			replay = true
			if q.CommandID != "" {
				if oldCmd, found, _ := tx.GetCollabCommand(q.CommandID); found {
					cmd = oldCmd
				}
			}
			updatedTopic = fresh
			return nil
		}
		latestRun, hasLatestRun, _ := tx.LatestCollabDispatchRun(t.ID)
		if hasLatestRun && strings.EqualFold(strings.TrimSpace(latestRun.Status), "cancelled") && (q.Round <= 0 || latestRun.Round >= q.Round) {
			return &deliveryError{status: 409, code: "run_cancelled", message: "当前任务已取消，无法继续答复；已保留你输入的内容，如需继续请点击「重新开始」。"}
		}
		if hasLatestRun && q.Round > 0 && latestRun.Round == q.Round && (strings.EqualFold(latestRun.Status, "done") || strings.EqualFold(latestRun.Status, "passed")) {
			return &deliveryError{status: 409, code: "question_stale", message: "当前轮次已完成，无需继续答复。"}
		}
		if q.Status == "closed" {
			return &deliveryError{status: 409, code: "question_closed", message: "该问题已关闭，无需重复提交"}
		}
		if q.Status != "" && q.Status != "open" {
			return &deliveryError{status: 409, code: "question_already_replied", message: "该问题已答复或已关闭，无需重复提交"}
		}
		if q.Round > 0 && fresh.ActiveRound > 0 && q.Round < fresh.ActiveRound {
			return &deliveryError{status: 409, code: "question_stale", message: "该问题属于更早的执行轮次，已过期"}
		}
		if replyAction == "confirm_review_delivery" {
			if strings.TrimSpace(q.Reason) != "auto_review_ambiguous" {
				return &deliveryError{
					status:  409,
					code:    "confirm_review_not_allowed",
					message: "仅当自动审查因结论不明确暂停且未发现风险或不确定隐患时，才允许人工确认审查并交付；当前阻塞项需正常答复或修复后继续。",
				}
			}
			if strings.TrimSpace(q.WorkspaceDigest) == "" {
				return &deliveryError{
					status:  409,
					code:    "confirm_review_missing_digest",
					message: "当前暂停记录缺少工作区指纹绑定，不能直接确认审查并交付；请重新执行审查。",
				}
			}
			wantDigest := strings.TrimSpace(in.WorkspaceDigest)
			if wantDigest == "" || wantDigest != strings.TrimSpace(q.WorkspaceDigest) {
				return &deliveryError{
					status:  409,
					code:    "workspace_digest_mismatch",
					message: "必须显式携带且精确匹配当前待确认审查的工作区状态指纹，不能跳过或复用旧确认。",
				}
			}
			if strings.TrimSpace(q.BusinessTreeSHA) == "" {
				return &deliveryError{
					status:  409,
					code:    "confirm_review_missing_tree",
					message: "当前暂停记录缺少不可变文件树摘要绑定，不能直接确认审查并交付；请重新执行审查。",
				}
			}
			wantTree := strings.TrimSpace(in.BusinessTreeSHA)
			if wantTree == "" || wantTree != strings.TrimSpace(q.BusinessTreeSHA) {
				return &deliveryError{
					status:  409,
					code:    "business_tree_mismatch",
					message: "必须显式携带且精确匹配当前待确认审查的不可变文件树摘要，不能跳过或复用旧确认。",
				}
			}
			curRound := max(1, fresh.ActiveRound)
			if q.Round <= 0 || in.Round <= 0 || in.Round != q.Round || q.Round != curRound {
				return &deliveryError{
					status:  409,
					code:    "round_mismatch",
					message: "确认轮次缺失或与当前活跃轮次不一致，不能跨轮复用旧确认。",
				}
			}
			curCtxVer := max(1, fresh.ContextVersion)
			if q.ContextVersion <= 0 || in.ContextVersion <= 0 || in.ContextVersion != q.ContextVersion || q.ContextVersion != curCtxVer {
				return &deliveryError{
					status:  409,
					code:    "context_version_mismatch",
					message: "议题上下文版本缺失或已发生变化，不能确认旧版本下的审查结果，请重新核验。",
				}
			}
			curDecRev, _ := formalDecisionRevision(entries)
			if !q.HasDecisionRevision || in.DecisionRevision == nil || *in.DecisionRevision != q.DecisionRevision || q.DecisionRevision != curDecRev {
				return &deliveryError{
					status:  409,
					code:    "decision_revision_mismatch",
					message: "议题决议版本缺失或已发生变化，不能确认旧决议下的审查结果，请重新核验。",
				}
			}
		}
		now := time.Now().UTC()
		sources, _ := tx.ListCollabSources(t.ID)
		baseReplyContract := topicDeliverableContract(fresh, sources)
		prevReplyContract, _ := effectiveTopicDeliverableContract(fresh, entries, sources)
		nextReplyContract := prevReplyContract
		replyContractChanged := false
		if replyAction != "confirm_review_delivery" {
			replyDir := domain.ParseDeliverableDirective(reply, topicSourceExcludeNames(sources))
			if replyDir.Conflict != "" {
				return &deliveryError{status: 409, code: "deliverable_conflict", message: replyDir.Conflict}
			}
			nextReplyContract = domain.ApplyDeliverableContract(prevReplyContract, replyDir, "reply", max(1, fresh.ContextVersion))
			replyContractChanged = !domain.EqualDeliverableContracts(prevReplyContract, nextReplyContract)
			if replyContractChanged && domain.VerifyCmdReferencesObsoleteTarget(fresh.VerifyCmd, prevReplyContract.ExpectedFiles, nextReplyContract.ExpectedFiles, replyDir) {
				fresh.VerifyCmd = ""
				_ = tx.SaveCollabTopicMetadata(fresh)
			}
		}
		replyMetaMap := map[string]any{
			"questionId":           q.QuestionID,
			"replyRequestId":       reqID,
			"round":                q.Round,
			"isSingleTaskDecision": true,
			"isProjectRule":        false,
		}
		if replyAction == "confirm_review_delivery" {
			replyMetaMap["replyAction"] = replyAction
			replyMetaMap["expectedWorkspaceDigest"] = strings.TrimSpace(q.WorkspaceDigest)
			replyMetaMap["expectedBusinessTreeSha"] = strings.TrimSpace(q.BusinessTreeSHA)
		}
		if replyContractChanged {
			replyMetaMap["hasDeliverableContract"] = true
			replyMetaMap["deliverableContract"] = nextReplyContract
			replyMetaMap["baseContractKey"] = baseReplyContract.ContractKey()
			replyMetaMap["hasExpectedFiles"] = true
			replyMetaMap["expectedFiles"] = nonNilStrings(nextReplyContract.ExpectedFiles)
			replyMetaMap["contextVersion"] = max(1, fresh.ContextVersion)
		}
		replyMeta, _ := json.Marshal(replyMetaMap)
		replySummary := "答复并继续"
		if replyAction == "confirm_review_delivery" {
			replySummary = "人工确认审查并交付"
		}
		createdReply, err := tx.CreateCollabEntry(domain.CollabEntry{
			ID:            "ce_" + uuid.NewString(),
			TopicID:       t.ID,
			ParentEntryID: qEntry.ID,
			Kind:          "debate_reply",
			Stance:        "decision",
			AuthorKind:    "human",
			AuthorName:    actor,
			Summary:       replySummary,
			BodyMarkdown:  reply,
			MetaJSON:      string(replyMeta),
			Items:         []domain.CollabAuditItem{},
		})
		if err != nil {
			return err
		}
		cmdID := "cmd_" + uuid.NewString()
		cmdRound := max(q.Round, fresh.ActiveRound)
		q.Status = "replied"
		q.Reply = reply
		q.RepliedBy = actor
		q.RepliedByUserID = actorUID
		q.RepliedAt = now.Format(time.RFC3339)
		q.ReplyRequestID = reqID
		q.CommandID = cmdID
		raw, err := json.Marshal(q)
		if err != nil {
			return err
		}
		qEntry.MetaJSON = string(raw)
		if _, err := tx.UpdateCollabEntry(*qEntry); err != nil {
			return err
		}
		entriesWithReply := append(entries, createdReply)
		replyReopenExtra := activeCycleReopenInstruction(tx, fresh, entriesWithReply, cmdRound, "")
		frozenReply, budgetErr := h.validateMandatoryRulesForCommand(fresh, entriesWithReply, sources, replyReopenExtra, strings.TrimSpace(replyReopenExtra+"\n"+reply))
		rules := frozenReply.Rules
		rulesMarkdown := frozenReply.RulesMarkdown
		cmdMetaMap := map[string]any{
			"contextVersion":      max(1, fresh.ContextVersion),
			"decisionRevision":    frozenReply.DecisionRevision,
			"hasDecisionRevision": true,
			"ruleRefs":            rules,
			"rulesMarkdown":       rulesMarkdown,
			"hasRules":            true,
			"basePromptMarkdown":  frozenReply.BasePromptMarkdown,
			"questionId":          q.QuestionID,
			"prompt":              q.Prompt,
			"verifyCmd":           fresh.VerifyCmd,
			"hasVerifyCmd":        true,
			"repositoryId":        fresh.RepositoryID,
			"baseBranch":          fresh.BaseBranch,
			"headCommitSha":       fresh.HeadCommitSHA,
			"boundWorkspaceId":    fresh.BoundWorkspaceID,
		}
		if replyAction == "confirm_review_delivery" {
			cmdMetaMap["replyAction"] = replyAction
			cmdMetaMap["expectedWorkspaceDigest"] = strings.TrimSpace(q.WorkspaceDigest)
			cmdMetaMap["expectedBusinessTreeSha"] = strings.TrimSpace(q.BusinessTreeSHA)
		}
		if replyReopenExtra != "" {
			cmdMetaMap["reopenReason"] = replyReopenExtra
			cmdMetaMap["round"] = cmdRound
		}
		applyContractMeta(cmdMetaMap, frozenReply.DeliverableContract)
		cmdMeta, _ := json.Marshal(cmdMetaMap)
		cmdStatus := "queued"
		cmdRejectReason := ""
		if budgetErr != nil {
			cmdStatus = "waiting_rule_fix"
			cmdRejectReason = waitingRuleFixReason("reply", budgetErr.message)
		}
		cmd = domain.CollabCommand{
			ID:              cmdID,
			TopicID:         t.ID,
			RequestID:       reqID,
			Kind:            "reply",
			Status:          cmdStatus,
			RejectReason:    cmdRejectReason,
			TargetDeviceID:  fresh.ExecutorDeviceID,
			TargetRunID:     nonEmptyStr(q.RunID, fresh.ActiveRunID),
			TargetRound:     cmdRound,
			QuestionID:      q.QuestionID,
			ParentEntryID:   qEntry.ID,
			Tool:            fresh.ExecutorTool,
			PayloadMarkdown: reply,
			MetaJSON:        string(cmdMeta),
			CreatedBy:       actor,
			CreatedByUserID: actorUID,
		}
		cmd, err = tx.CreateCollabCommand(cmd)
		if err != nil {
			return err
		}
		if hasLatestRun {
			if budgetErr != nil {
				latestRun.Status = "waiting_rule_fix"
				latestRun.Verdict = "waiting_rule_fix"
				latestRun.LastError = cmdRejectReason
				_, _ = tx.UpdateCollabDispatchRun(latestRun)
			} else if latestRun.Status == "waiting_human" {
				nextSt := nextQueuedRunStatus(tx, fresh.ExecutorDeviceID)
				latestRun.Status = nextSt
				latestRun.Verdict = nextSt
				latestRun.LastError = ""
				_, _ = tx.UpdateCollabDispatchRun(latestRun)
			}
		}
		question = q
		updatedTopic = fresh
		return nil
	})
	if err != nil {
		writeDeliveryResult(c, nil, err)
		return
	}
	if strings.TrimSpace(question.QuestionID) != "" {
		h.cancelQuestionNotifications(updatedTopic.ProjectID, question.QuestionID, "阻塞问题已答复，取消待确认提醒")
	}
	deviceOnline := false
	if updatedTopic.ExecutorDeviceID != "" {
		if dev, found, err := h.repo.GetCollabDevice(updatedTopic.ExecutorDeviceID); err == nil && found {
			deviceOnline = dev.Status == "online"
		}
	}
	code := 201
	if replay {
		code = 200
	}
	deliveryState := "waiting_device_ack"
	if cmd.Status == "waiting_rule_fix" {
		deliveryState = "waiting_rule_fix"
	}
	resp := gin.H{
		"ok":            true,
		"replay":        replay,
		"question":      question,
		"command":       cmd,
		"deviceOnline":  deviceOnline,
		"deliveryState": deliveryState,
	}
	if cmd.Status == "waiting_rule_fix" {
		resp["answerSaved"] = true
		resp["dispatchBlocked"] = true
		resp["code"] = "mandatory_rules_budget_exceeded"
		resp["message"] = cmd.RejectReason
	}
	c.JSON(code, resp)
}

func mergeCommandRuleMeta(raw string, frozen frozenCollabContext) string {
	m := map[string]any{}
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &m)
	}
	m["contextVersion"] = frozen.ContextVersion
	m["decisionRevision"] = frozen.DecisionRevision
	m["hasDecisionRevision"] = true
	m["ruleRefs"] = frozen.Rules
	m["rulesMarkdown"] = frozen.RulesMarkdown
	m["hasRules"] = true
	m["basePromptMarkdown"] = applyCommandHandoffNotice(raw, frozen.BasePromptMarkdown)
	m["verifyCmd"] = frozen.VerifyCmd
	m["hasVerifyCmd"] = true
	applyContractMeta(m, frozen.DeliverableContract)
	m["maxAttempts"] = frozen.MaxAttempts
	m["maxDurationSec"] = frozen.MaxDurationSec
	m["repositoryId"] = frozen.RepositoryID
	m["baseBranch"] = frozen.BaseBranch
	m["headCommitSha"] = frozen.HeadCommitSHA
	m["boundWorkspaceId"] = frozen.BoundWorkspaceID
	out, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return string(out)
}

func isRunOrphanedByRejection(tx *repo.Store, topicID, runID string) bool {
	if active, err := tx.ListCollabCommandsByFilter(topicID, []string{"queued", "claimed", "awaiting_stop", "waiting_catalog", "waiting_rule_fix"}, "", 0, 1); err == nil && len(active) > 0 {
		return false
	}
	rejected, err := tx.ListCollabCommandsByFilter(topicID, []string{"rejected"}, "", 0, 30)
	if err != nil {
		return false
	}
	for i := len(rejected) - 1; i >= 0; i-- {
		cm := rejected[i]
		if runID == "" || cm.TargetRunID == "" || cm.TargetRunID == runID {
			return true
		}
	}
	return false
}

func hasAppliedCommandForRound(cmds []domain.CollabCommand, round int) bool {
	for _, cm := range cmds {
		if cm.Status == "applied" && cm.Kind != "cancel" && (round <= 0 || cm.TargetRound == round) {
			return true
		}
	}
	return false
}

func handoffTargetRound(kind string, activeRound int) int {
	if kind == "continue" {
		return max(0, activeRound-1)
	}
	return max(1, activeRound)
}

// POST /api/collab/topics/:id/handoff
func (h *collabHandlers) handoffTopic(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	var in struct {
		TargetDeviceID string `json:"targetDeviceId"`
		Reason         string `json:"reason"`
		ForceImmediate bool   `json:"forceImmediate"`
		ExpectedRound  int    `json:"expectedRound"`
		HandoffID      string `json:"handoffId"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		collabError(c, 400, err)
		return
	}
	dev, found, err := h.repo.GetCollabDevice(strings.TrimSpace(in.TargetDeviceID))
	if err != nil {
		collabError(c, 500, err)
		return
	}
	if !found {
		collabError(c, 404, errors.New("目标设备未注册，请先在该设备登录 Companion"))
		return
	}
	if authRequired() && !h.isPlatformAdmin(c.Request) && t.ProjectID != "" && dev.OwnerUserID != 0 && !h.projectMemberReads(t.ProjectID, dev.OwnerUserID) {
		collabError(c, 403, errors.New("目标设备所属成员无权访问该项目，不能转交"))
		return
	}
	if t.ExecutorTool != "" && len(dev.Tools) > 0 && !deviceSupportsTool(dev, t.ExecutorTool) {
		writeDeliveryResult(c, nil, &deliveryError{
			status:  409,
			code:    "tool_not_supported",
			message: fmt.Sprintf("%s 不支持 %s（仅支持 %s），请切换工具或选择其他执行设备", formatDeviceLabelCN(dev.Name), t.ExecutorTool, strings.Join(dev.Tools, "/")),
			extra:   map[string]any{"tool": t.ExecutorTool, "deviceId": dev.ID},
		})
		return
	}
	actor := h.actor(c)
	actorUID := h.actorUserID(c)
	var updated domain.CollabTopic
	var reassigned []domain.CollabCommand
	mayHavePartialProgress := false
	awaitingStop := false
	handoffState := "handed_off"
	handoffStopState := ""
	handoffStopReason := ""
	handoffID := ""
	handoffInitiatedBy := ""
	err = withCollabWrite(h.repo, t, func(tx *repo.Store, fresh domain.CollabTopic) error {
		oldDev := fresh.ExecutorDeviceID
		entries, _ := tx.ListCollabEntries(t.ID)
		sources, _ := tx.ListCollabSources(t.ID)
		activeCmds, _ := listActiveCollabCommands(tx, t.ID)
		recentCancels, _ := tx.ListCollabCommandsByFilter(t.ID, nil, "cancel", 0, 20)
		stateCmds := mergeCollabCommands(activeCmds, recentCancels)
		var pending []domain.CollabCommand
		hadClaimedCmd := false
		pendingStartMeta := ""
		for _, cm := range activeCmds {
			if cm.Kind == "start" && strings.TrimSpace(cm.MetaJSON) != "" && strings.Contains(cm.MetaJSON, "reopenReason") {
				pendingStartMeta = cm.MetaJSON
			}
			if (cm.Status == "queued" || cm.Status == "claimed") && cm.TargetDeviceID != dev.ID {
				pending = append(pending, cm)
				if cm.Status == "claimed" && cm.Kind != "cancel" && oldDev != "" && cm.TargetDeviceID == oldDev {
					hadClaimedCmd = true
				}
			}
		}
		latest, hasLatest, _ := tx.LatestCollabDispatchRun(t.ID)
		if hasLatest && (latest.Status == "stopping_old_device" || latest.Status == "stop_unconfirmed") {
			stopState, stopReason, cancelID := computeHandoffStopState(tx, latest, stateCmds)
			cancelCmd, awaiting := findPendingHandoffUndo(stateCmds, oldDev)
			if cancelCmd != nil {
				cancelID = cancelCmd.ID
			}
			actCmdID := ""
			initiator := ""
			if cancelCmd != nil {
				_, actCmdID, _, initiator, _, _, _, _, _, _ = parseHandoffCancelMeta(cancelCmd.MetaJSON)
				initiator = nonEmptyStr(initiator, cancelCmd.CreatedBy)
			}
			initiator = nonEmptyStr(initiator, nonEmptyStr(latest.CreatedBy, "同事"))
			handoffID = cancelID
			handoffInitiatedBy = initiator
			if oldDev != dev.ID {
				targetLabel := formatDeviceLabelCN(nonEmptyStr(fresh.ExecutorDeviceName, oldDev))
				curState := latest.Status
				if stopState == "stop_unconfirmed" {
					curState = "stop_unconfirmed"
				}
				return &deliveryError{
					status:  409,
					code:    "handoff_in_progress",
					message: fmt.Sprintf("%s 已发起转交，正在等原电脑停止，无需操作（目标：%s）", initiator, targetLabel),
					current: &fresh,
					extra: map[string]any{
						"handoffInProgress": true,
						"handoffState":      curState,
						"handoffId":         cancelID,
						"initiatedBy":       initiator,
						"targetDeviceId":    oldDev,
						"targetDeviceName":  fresh.ExecutorDeviceName,
						"round":             fresh.ActiveRound,
						"topic":             fresh,
					},
				}
			}
			// Same target retry or explicit forceImmediate bound to this pending handoff.
			if in.ForceImmediate {
				wantHID := strings.TrimSpace(in.HandoffID)
				if wantHID != "" && cancelID != "" && wantHID != cancelID {
					return &deliveryError{status: 409, code: "handoff_changed", message: "当前待停机的转交记录已变更，请刷新核对后再强制接管", current: &fresh}
				}
				if in.ExpectedRound > 0 && fresh.ActiveRound != in.ExpectedRound {
					return &deliveryError{status: 409, code: "handoff_changed", message: "该议题的转交轮次已更新，请刷新核对后再强制接管", current: &fresh}
				}
				unconfirmed := stopState == "stop_unconfirmed" || latest.Status == "stop_unconfirmed"
				promoted, _ := promoteAwaitingHandoffCommands(tx, t.ID, dev.ID, actCmdID, fresh.ActiveRound, unconfirmed)
				if promoted == 0 {
					// Check whether a live command already exists on dev.ID for this round.
					hasLive := false
					for _, cm := range activeCmds {
						if cm.Kind != "cancel" && cm.TargetDeviceID == dev.ID && (cm.Status == "queued" || cm.Status == "claimed") {
							hasLive = true
							reassigned = append(reassigned, cm)
						}
					}
					if !hasLive {
						return &deliveryError{status: 409, code: "handoff_missing_command", message: "未找到待放行的启动命令，请刷新或重新派发，未切换为排队"}
					}
				} else {
					for _, cm := range awaiting {
						if refreshed, ok, _ := tx.GetCollabCommand(cm.ID); ok {
							reassigned = append(reassigned, refreshed)
						}
					}
					if len(reassigned) == 0 && actCmdID != "" {
						if refreshed, ok, _ := tx.GetCollabCommand(actCmdID); ok {
							reassigned = append(reassigned, refreshed)
						}
					}
				}
				nextSt := nextQueuedRunStatus(tx, dev.ID)
				latest.Status, latest.Verdict = nextSt, nextSt
				latest.LastError = ""
				_, _ = tx.UpdateCollabDispatchRun(latest)
				handoffState = "handed_off"
				if unconfirmed {
					mayHavePartialProgress = true
					_, _ = tx.CreateCollabEntry(domain.CollabEntry{
						ID:           "ce_" + uuid.NewString(),
						TopicID:      t.ID,
						Kind:         "orchestrator_note",
						AuthorKind:   "human",
						AuthorName:   actor,
						Summary:      fmt.Sprintf("已由 %s 确认强行接管至 %s", nonEmptyStr(actor, "负责人"), dev.Name),
						BodyMarkdown: collabUnconfirmedStopNotice + " " + strings.TrimSpace(in.Reason),
						Items:        []domain.CollabAuditItem{},
					})
				}
			} else {
				awaitingStop = true
				handoffStopState = stopState
				handoffStopReason = stopReason
				reassigned = awaiting
				if stopState == "stop_unconfirmed" || latest.Status == "stop_unconfirmed" {
					handoffState = "stop_unconfirmed"
				} else {
					handoffState = "stopping_old_device"
				}
			}
			updated = fresh
			return nil
		}
		if in.ExpectedRound > 0 && fresh.ActiveRound != in.ExpectedRound {
			return &deliveryError{status: 409, code: "handoff_conflict", message: "该议题的转交轮次已更新，请刷新核对当前进度", current: &fresh}
		}
		// Extra safety: never supersede an active handoff cancel + awaiting_stop pair on a different target.
		if activeCancel, awaitingAny := findPendingHandoffUndo(stateCmds, ""); activeCancel != nil && (activeCancel.Status == "queued" || activeCancel.Status == "claimed") && len(awaitingAny) > 0 && oldDev != dev.ID {
			_, _, _, initiator, _, _, _, _, _, _ := parseHandoffCancelMeta(activeCancel.MetaJSON)
			initiator = nonEmptyStr(initiator, nonEmptyStr(activeCancel.CreatedBy, "同事"))
			return &deliveryError{
				status:  409,
				code:    "handoff_in_progress",
				message: fmt.Sprintf("%s 已发起转交，正在等原电脑停止，无需操作", initiator),
				current: &fresh,
				extra:   map[string]any{"handoffInProgress": true, "handoffId": activeCancel.ID, "initiatedBy": initiator, "targetDeviceId": oldDev, "round": fresh.ActiveRound},
			}
		}
		if pendingStartMeta == "" && fresh.ActiveRound > 0 {
			if prevStarts, _ := tx.ListCollabCommandsByFilter(t.ID, nil, "start", fresh.ActiveRound, 1); len(prevStarts) > 0 {
				pendingStartMeta = prevStarts[0].MetaJSON
			}
		}
		handoffExtra := activeCycleReopenInstruction(tx, fresh, entries, fresh.ActiveRound, pendingStartMeta)
		frozen, budgetErr := h.validateMandatoryRulesForCommand(fresh, entries, sources, handoffExtra, "")
		if budgetErr != nil {
			return budgetErr
		}
		if oldDev != "" && oldDev != dev.ID {
			oldOnline := false
			oldDevName := fresh.ExecutorDeviceName
			if od, ok, _ := tx.GetCollabDevice(oldDev); ok {
				if od.Status == "online" {
					oldOnline = true
				}
				if strings.TrimSpace(od.Name) != "" {
					oldDevName = od.Name
				}
			}
			oldStatus := ""
			if hasLatest {
				oldStatus = strings.ToLower(strings.TrimSpace(latest.Status))
			}
			oldRunning := hasLatest && (oldStatus == "running" || oldStatus == "verifying")
			// Offline does not prove an already-running subprocess exited: still wait for stop confirmation unless forceImmediate.
			needWaitStop := oldRunning && !in.ForceImmediate
			needNonBlockingCancel := !needWaitStop && (oldRunning || (oldOnline && (oldStatus == "waiting_human" || hadClaimedCmd)))
			targetCmdStatus := "queued"
			if needWaitStop {
				targetCmdStatus = "awaiting_stop"
			}
			if err := tx.SupersedeOtherDeviceCollabCommands(t.ID, dev.ID); err != nil {
				return err
			}
			prevRound := fresh.ActiveRound
			fresh.ActiveRound++
			archivedQs := supersedeStaleBlockingQuestions(tx, entries, fresh.ActiveRound)
			for _, oldCmd := range pending {
				if oldCmd.Kind == "cancel" {
					continue
				}
				newCmd := oldCmd
				newCmd.ID = "cmd_" + uuid.NewString()
				newCmd.RequestID = fmt.Sprintf("handoff:%s:%s:r%d", nonEmptyStr(oldCmd.RequestID, oldCmd.ID), dev.ID, fresh.ActiveRound)
				newCmd.Status = targetCmdStatus
				newCmd.TargetDeviceID = dev.ID
				newCmd.TargetRound = handoffTargetRound(oldCmd.Kind, fresh.ActiveRound)
				newCmd.ClaimedByDeviceID = ""
				newCmd.ClaimedAt = nil
				newCmd.AppliedAt = nil
				newCmd.AppliedLeaseID = ""
				newCmd.RejectReason = ""
				newCmd.MetaJSON = mergeCommandRuleMeta(oldCmd.MetaJSON, frozen)
				if handoffExtra != "" {
					mm := map[string]any{}
					if strings.TrimSpace(newCmd.MetaJSON) != "" {
						_ = json.Unmarshal([]byte(newCmd.MetaJSON), &mm)
					}
					mm["reopenReason"] = handoffExtra
					mm["round"] = newCmd.TargetRound
					if rawM, mErr := json.Marshal(mm); mErr == nil {
						newCmd.MetaJSON = string(rawM)
					}
				}
				if oldCmd.Kind == "start" {
					newCmd.PayloadMarkdown = applyCommandHandoffNotice(newCmd.MetaJSON, frozen.PromptMarkdown)
				}
				created, cErr := tx.CreateCollabCommand(newCmd)
				if cErr != nil {
					return cErr
				}
				reassigned = append(reassigned, created)
			}
			// If the prior device already acknowledged (applied/running/waiting_human/failed) and then went
			// offline or rejected, there is no pending command left — mint a fresh start command so the
			// target device actually claims the task while warning it to inspect partial progress first.
			if len(reassigned) == 0 && fresh.Status != "resolved" && hasLatest && (isActiveCollabRun(latest.Status) || latest.Status == "waiting_human" || latest.Status == "failed") {
				appliedForPrevRound, _ := tx.ListCollabCommandsByFilter(t.ID, []string{"applied"}, "", prevRound, 10)
				alreadyStarted := latest.Status == "running" || latest.Status == "verifying" || latest.Status == "waiting_human" || hasAppliedCommandForRound(appliedForPrevRound, prevRound)
				mayHavePartialProgress = alreadyStarted
				tool := nonEmptyStr(fresh.ExecutorTool, nonEmptyStr(latest.BuilderModel, "codex"))
				payload := frozen.PromptMarkdown
				basePrompt := frozen.BasePromptMarkdown
				handoffNotice := ""
				if alreadyStarted {
					handoffNotice = collabHandoffCheckNotice
					if oldRunning && !oldOnline && in.ForceImmediate {
						handoffNotice = collabUnconfirmedStopNotice
					}
					if len(archivedQs) > 0 {
						handoffNotice += "\n（上一轮未决问题已归档：" + strings.Join(archivedQs, "；") + "；如本轮仍需确认请重新提出。）"
					}
					payload = handoffNotice + "\n\n" + payload
					basePrompt = handoffNotice + "\n\n" + basePrompt
				}
				metaMap := map[string]any{
					"contextVersion":          frozen.ContextVersion,
					"decisionRevision":        frozen.DecisionRevision,
					"hasDecisionRevision":     true,
					"snapshotHash":            frozen.SnapshotHash,
					"ruleRefs":                frozen.Rules,
					"rulesMarkdown":           frozen.RulesMarkdown,
					"hasRules":                true,
					"basePromptMarkdown":      basePrompt,
					"verifyCmd":               fresh.VerifyCmd,
					"hasVerifyCmd":            true,
					"maxAttempts":             fresh.MaxAttempts,
					"maxDurationSec":          fresh.MaxDurationSec,
					"round":                   fresh.ActiveRound,
					"runId":                   latest.ID,
					"linkedIssueId":           fresh.LinkedIssueID,
					"handoffFromDevice":       oldDev,
					"sideEffectCheckRequired": alreadyStarted,
				}
				applyContractMeta(metaMap, frozen.DeliverableContract)
				if handoffNotice != "" {
					metaMap["handoffNotice"] = handoffNotice
				}
				if handoffExtra != "" {
					metaMap["reopenReason"] = handoffExtra
				}
				metaRaw, _ := json.Marshal(metaMap)
				created, cErr := tx.CreateCollabCommand(domain.CollabCommand{
					ID:              "cmd_" + uuid.NewString(),
					TopicID:         t.ID,
					RequestID:       fmt.Sprintf("handoff:run:%s:%s:r%d", nonEmptyStr(latest.ID, t.ID), dev.ID, fresh.ActiveRound),
					Kind:            "start",
					Status:          targetCmdStatus,
					TargetDeviceID:  dev.ID,
					TargetRunID:     latest.ID,
					TargetRound:     fresh.ActiveRound,
					Tool:            tool,
					PayloadMarkdown: payload,
					MetaJSON:        string(metaRaw),
					CreatedBy:       actor,
					CreatedByUserID: actorUID,
				})
				if cErr != nil {
					return cErr
				}
				reassigned = append(reassigned, created)
			}
			// Enqueue cancel AFTER SupersedeOtherDeviceCollabCommands so it is never immediately superseded.
			if needWaitStop || needNonBlockingCancel {
				cancelMeta := map[string]any{
					"handoffCancel":   true,
					"supersededRound": prevRound,
					"newDeviceId":     dev.ID,
					"newRound":        fresh.ActiveRound,
					"initiatedBy":     nonEmptyStr(actor, "同事"),
					"prevStatus":      oldStatus,
					"prevDeviceId":    oldDev,
					"prevDeviceName":  oldDevName,
					"prevLeaseId":     latest.LeaseID,
					"prevInstanceId":  latest.InstanceID,
				}
				if needWaitStop && len(reassigned) > 0 {
					cancelMeta["activateCommandId"] = reassigned[0].ID
				}
				cancelMetaRaw, _ := json.Marshal(cancelMeta)
				createdCancel, cErr := tx.CreateCollabCommand(domain.CollabCommand{
					ID:              "cmd_" + uuid.NewString(),
					TopicID:         t.ID,
					RequestID:       fmt.Sprintf("handoff-cancel:%s:%s:r%d:to%d", t.ID, oldDev, prevRound, fresh.ActiveRound),
					Kind:            "cancel",
					Status:          "queued",
					TargetDeviceID:  oldDev,
					TargetRunID:     latest.ID,
					TargetRound:     prevRound,
					Tool:            nonEmptyStr(fresh.ExecutorTool, latest.BuilderModel),
					PayloadMarkdown: fmt.Sprintf("任务已转交至 %s（R%d），请立即停止本机旧轮次执行。", dev.Name, fresh.ActiveRound),
					MetaJSON:        string(cancelMetaRaw),
					CreatedBy:       actor,
					CreatedByUserID: actorUID,
				})
				if cErr != nil {
					return cErr
				}
				handoffID = createdCancel.ID
				handoffInitiatedBy = nonEmptyStr(actor, "同事")
				if needWaitStop && len(reassigned) > 0 {
					awaitingStop = true
					if !oldOnline {
						handoffState = "stop_unconfirmed"
						handoffStopState = "stop_unconfirmed"
						handoffStopReason = fmt.Sprintf("暂时无法确认原电脑已停止（%s 已离线，上一轮仍处于运行/验证中）；请先核对原设备产物或等待其恢复确认停止，再决定是否强制接管", formatDeviceLabelCN(nonEmptyStr(oldDevName, oldDev)))
					} else {
						handoffState = "stopping_old_device"
						handoffStopState = "stop_requested"
						handoffStopReason = "已请求原设备停止，等待确认后才会放行新设备"
					}
				}
			}
		} else if oldDev == "" {
			if fresh.ActiveRound <= 0 {
				fresh.ActiveRound = 1
			}
			for _, oldCmd := range pending {
				if oldCmd.Kind == "cancel" {
					continue
				}
				// Reassign unassigned queued command in-place, preserving original ID & requestId dedup.
				oldCmd.Status = "queued"
				oldCmd.TargetDeviceID = dev.ID
				oldCmd.TargetRound = handoffTargetRound(oldCmd.Kind, fresh.ActiveRound)
				oldCmd.ClaimedByDeviceID = ""
				oldCmd.ClaimedAt = nil
				oldCmd.MetaJSON = mergeCommandRuleMeta(oldCmd.MetaJSON, frozen)
				if oldCmd.Kind == "start" {
					oldCmd.PayloadMarkdown = frozen.PromptMarkdown
				}
				upCmd, cErr := tx.UpdateCollabCommand(oldCmd)
				if cErr != nil {
					return cErr
				}
				reassigned = append(reassigned, upCmd)
			}
		}
		fresh.ExecutorDeviceID = dev.ID
		fresh.ExecutorDeviceName = dev.Name
		if hasLatest && (isActiveCollabRun(latest.Status) || (len(reassigned) > 0 && (latest.Status == "waiting_human" || latest.Status == "failed"))) {
			latest.TargetDevice = dev.ID
			latest.TargetDeviceName = dev.Name
			latest.Round = fresh.ActiveRound
			latest.LeaseID = ""
			latest.InstanceID = ""
			latest.LastError = ""
			if awaitingStop {
				if handoffState == "stop_unconfirmed" {
					latest.Status, latest.Verdict = "stop_unconfirmed", "stop_unconfirmed"
					latest.LastError = handoffStopReason
				} else {
					latest.Status, latest.Verdict = "stopping_old_device", "stopping_old_device"
				}
			} else if dev.Status == "online" {
				latest.Status, latest.Verdict = "queued", "queued"
			} else {
				latest.Status, latest.Verdict = "queued_for_device", "queued_for_device"
			}
			_, _ = tx.UpdateCollabDispatchRun(latest)
		}
		if err := tx.SaveCollabTopicMetadata(fresh); err != nil {
			return err
		}
		noteSummary := fmt.Sprintf("已将执行权转交至 %s", dev.Name)
		noteBody := fmt.Sprintf("原设备 `%s` 后续迟到的结果将被忽略（新轮次 R%d）。%s", nonEmptyStr(oldDev, "未绑定"), fresh.ActiveRound, strings.TrimSpace(in.Reason))
		if awaitingStop {
			if handoffState == "stop_unconfirmed" {
				noteSummary = fmt.Sprintf("暂时无法确认原电脑已停止，已暂停自动放行至 %s", dev.Name)
				noteBody = handoffStopReason
				if r := strings.TrimSpace(in.Reason); r != "" {
					noteBody += " " + r
				}
			} else {
				noteSummary = fmt.Sprintf("正在停止原设备，待确认后由 %s 接手", dev.Name)
				noteBody = fmt.Sprintf("已向原设备 `%s` 发送停止指令；确认停止后将自动放行至 %s（R%d）。%s", oldDev, dev.Name, fresh.ActiveRound, strings.TrimSpace(in.Reason))
			}
		}
		if mayHavePartialProgress {
			noteBody += "\n\n注意：原设备已接单执行，接手前请先核对仓库及外部状态，避免重复触发副作用。"
		}
		_, _ = tx.CreateCollabEntry(domain.CollabEntry{
			ID:           "ce_" + uuid.NewString(),
			TopicID:      t.ID,
			Kind:         "orchestrator_note",
			AuthorKind:   "human",
			AuthorName:   actor,
			Summary:      noteSummary,
			BodyMarkdown: noteBody,
			Items:        []domain.CollabAuditItem{},
		})
		updated = fresh
		return nil
	})
	if err != nil {
		writeDeliveryResult(c, nil, err)
		return
	}
	if reassigned == nil {
		reassigned = []domain.CollabCommand{}
	}
	resp := gin.H{"ok": true, "topic": updated, "device": dev, "commands": reassigned, "mayHavePartialProgress": mayHavePartialProgress, "awaitingStop": awaitingStop, "handoffState": handoffState}
	if handoffStopState != "" {
		resp["handoffStopState"] = handoffStopState
	}
	if handoffStopReason != "" {
		resp["handoffStopReason"] = handoffStopReason
	}
	if handoffID != "" {
		resp["handoffId"] = handoffID
	}
	if handoffInitiatedBy != "" {
		resp["handoffInitiatedBy"] = handoffInitiatedBy
	}
	c.JSON(200, resp)
}

func inferDefaultCollabTool(ownOnline []domain.CollabDevice) string {
	first := ""
	anyCodex := false
	anyClaude := false
	for _, od := range ownOnline {
		for _, dt := range od.Tools {
			lt := strings.ToLower(strings.TrimSpace(dt))
			if lt != "codex" && lt != "claude" {
				continue
			}
			if first == "" {
				first = lt
			}
			if lt == "codex" {
				anyCodex = true
			} else if lt == "claude" {
				anyClaude = true
			}
		}
	}
	if len(ownOnline) == 1 && first != "" {
		return first
	}
	if anyClaude && !anyCodex {
		return "claude"
	}
	if first != "" {
		return first
	}
	return "codex"
}

func canActOnTakeover(actorUID int64, isOwnerOrAdmin bool, req *collabTakeoverRequest) bool {
	if !authRequired() || req == nil || req.Status != "open" || req.AssigneeUserID == 0 || isOwnerOrAdmin {
		return true
	}
	return actorUID > 0 && req.AssigneeUserID == actorUID
}

func findPendingHandoffUndo(cmds []domain.CollabCommand, targetDeviceID string) (*domain.CollabCommand, []domain.CollabCommand) {
	var latestCancel *domain.CollabCommand
	for i := len(cmds) - 1; i >= 0; i-- {
		if cmds[i].Kind != "cancel" || strings.TrimSpace(cmds[i].MetaJSON) == "" {
			continue
		}
		var cm struct {
			HandoffCancel bool `json:"handoffCancel"`
		}
		if json.Unmarshal([]byte(cmds[i].MetaJSON), &cm) == nil && cm.HandoffCancel {
			if cmds[i].Status == "superseded" || cmds[i].Status == "rejected" {
				continue
			}
			cp := cmds[i]
			latestCancel = &cp
			break
		}
	}
	var awaiting []domain.CollabCommand
	for _, cm := range cmds {
		if cm.Status == "awaiting_stop" && cm.Kind != "cancel" && (targetDeviceID == "" || cm.TargetDeviceID == targetDeviceID) {
			awaiting = append(awaiting, cm)
		}
	}
	return latestCancel, awaiting
}

// POST /api/collab/topics/:id/cancel-handoff
// Cancels a pending unconfirmed handoff before the old device confirms stop,
// superseding both the queued cancel and awaiting_stop commands and restoring ownership.
func (h *collabHandlers) cancelHandoff(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	if !h.canHandoffTopic(c, t) {
		collabErrorCode(c, 403, "forbidden", errors.New("无权撤销该议题的转交"))
		return
	}
	var in struct {
		HandoffID     string `json:"handoffId"`
		ExpectedRound int    `json:"expectedRound"`
	}
	if err := c.ShouldBindJSON(&in); err != nil && !errors.Is(err, io.EOF) {
		collabError(c, 400, err)
		return
	}
	actor := h.actor(c)
	var updated domain.CollabTopic
	var restoredRun domain.CollabDispatchRun
	err := withCollabWrite(h.repo, t, func(tx *repo.Store, fresh domain.CollabTopic) error {
		latest, hasLatest, _ := tx.LatestCollabDispatchRun(t.ID)
		if !hasLatest || (latest.Status != "stopping_old_device" && latest.Status != "stop_unconfirmed") {
			return &deliveryError{status: 409, code: "handoff_not_pending", message: "当前没有待确认的转交，无法撤销"}
		}
		stateCmds := listHandoffStateCommands(tx, t.ID)
		latestCancel, awaiting := findPendingHandoffUndo(stateCmds, fresh.ExecutorDeviceID)
		if latestCancel != nil {
			_, actID, _, _, _, _, _, _, _, _ := parseHandoffCancelMeta(latestCancel.MetaJSON)
			if actID != "" && len(awaiting) == 0 {
				if aw, ok, _ := tx.GetCollabCommand(actID); ok && aw.Status == "awaiting_stop" {
					awaiting = []domain.CollabCommand{aw}
				}
			}
		}
		if latestCancel == nil || latestCancel.Status != "queued" || len(awaiting) == 0 {
			return &deliveryError{status: 409, code: "handoff_already_settled", message: "原设备已开始处理停止指令或新设备已接手，无法撤销本次转交"}
		}
		if wantHID := strings.TrimSpace(in.HandoffID); wantHID != "" && latestCancel.ID != wantHID {
			return &deliveryError{status: 409, code: "handoff_changed", message: "待撤销的转交记录已变更，请刷新后重试"}
		}
		if in.ExpectedRound > 0 && fresh.ActiveRound != in.ExpectedRound {
			return &deliveryError{status: 409, code: "handoff_changed", message: "待撤销的转交轮次已变更，请刷新后重试"}
		}
		var cm struct {
			SupersededRound int    `json:"supersededRound"`
			PrevStatus      string `json:"prevStatus"`
			PrevDeviceID    string `json:"prevDeviceId"`
			PrevDeviceName  string `json:"prevDeviceName"`
			PrevLeaseID     string `json:"prevLeaseId"`
			PrevInstanceID  string `json:"prevInstanceId"`
		}
		_ = json.Unmarshal([]byte(latestCancel.MetaJSON), &cm)
		prevDevID := nonEmptyStr(strings.TrimSpace(cm.PrevDeviceID), latestCancel.TargetDeviceID)
		prevDevName := strings.TrimSpace(cm.PrevDeviceName)
		if prevDevName == "" && prevDevID != "" {
			if od, found, _ := tx.GetCollabDevice(prevDevID); found && strings.TrimSpace(od.Name) != "" {
				prevDevName = od.Name
			} else {
				prevDevName = prevDevID
			}
		}
		for _, aw := range awaiting {
			aw.Status = "superseded"
			if _, uErr := tx.UpdateCollabCommand(aw); uErr != nil {
				return uErr
			}
		}
		latestCancel.Status = "superseded"
		if _, uErr := tx.UpdateCollabCommand(*latestCancel); uErr != nil {
			return uErr
		}
		fresh.ExecutorDeviceID = prevDevID
		fresh.ExecutorDeviceName = prevDevName
		if cm.SupersededRound > 0 {
			fresh.ActiveRound = cm.SupersededRound
			latest.Round = cm.SupersededRound
		}
		prevStatus := nonEmptyStr(strings.TrimSpace(cm.PrevStatus), "running")
		latest.TargetDevice = prevDevID
		latest.TargetDeviceName = prevDevName
		latest.LeaseID = cm.PrevLeaseID
		latest.InstanceID = cm.PrevInstanceID
		latest.Status = prevStatus
		latest.Verdict = prevStatus
		latest.LastError = ""
		if rUp, rErr := tx.UpdateCollabDispatchRun(latest); rErr != nil {
			return rErr
		} else {
			restoredRun = rUp
		}
		if err := tx.SaveCollabTopicMetadata(fresh); err != nil {
			return err
		}
		_, _ = tx.CreateCollabEntry(domain.CollabEntry{
			ID:           "ce_" + uuid.NewString(),
			TopicID:      t.ID,
			Kind:         "orchestrator_note",
			AuthorKind:   "human",
			AuthorName:   nonEmptyStr(actor, "成员"),
			Summary:      fmt.Sprintf("已撤销转交，继续等待 %s", formatDeviceLabelCN(prevDevName)),
			BodyMarkdown: fmt.Sprintf("已由 %s 撤销待确认的转交，恢复由 `%s`（R%d）持有执行权。", nonEmptyStr(actor, "成员"), nonEmptyStr(prevDevName, prevDevID), max(1, fresh.ActiveRound)),
			Items:        []domain.CollabAuditItem{},
		})
		updated = fresh
		return nil
	})
	if err != nil {
		writeDeliveryResult(c, nil, err)
		return
	}
	c.JSON(200, gin.H{"ok": true, "topic": updated, "run": restoredRun, "restoredDeviceId": updated.ExecutorDeviceID})
}

func nextQueuedRunStatus(store *repo.Store, deviceID string) string {
	if strings.TrimSpace(deviceID) != "" {
		if nd, ok, _ := store.GetCollabDevice(deviceID); ok && nd.Status == "online" {
			return "queued"
		}
	}
	return "queued_for_device"
}

func promoteAwaitingHandoffCommands(tx *repo.Store, topicID, targetDeviceID, activateCmdID string, targetRound int, warnUnconfirmed bool) (int, error) {
	var ordered []domain.CollabCommand
	seen := map[string]bool{}
	if strings.TrimSpace(activateCmdID) != "" {
		if ac, ok, err := tx.GetCollabCommand(strings.TrimSpace(activateCmdID)); err == nil && ok {
			ordered = append(ordered, ac)
			seen[ac.ID] = true
		}
	}
	awaitingAll, err := tx.ListCollabCommandsByFilter(topicID, []string{"awaiting_stop"}, "", 0, 0)
	if err != nil && len(ordered) == 0 {
		return 0, err
	}
	for _, cm := range awaitingAll {
		if !seen[cm.ID] {
			ordered = append(ordered, cm)
			seen[cm.ID] = true
		}
	}
	promoted := 0
	for _, cm := range ordered {
		if cm.Status != "awaiting_stop" || cm.Kind == "cancel" {
			continue
		}
		if targetDeviceID != "" && cm.TargetDeviceID != targetDeviceID {
			continue
		}
		if strings.TrimSpace(activateCmdID) != "" && cm.ID != strings.TrimSpace(activateCmdID) {
			if targetRound > 0 && cm.TargetRound != targetRound && cm.Kind != "reply" && cm.Kind != "continue" {
				continue
			}
		}
		cm.Status = "queued"
		if warnUnconfirmed {
			m := map[string]any{}
			if strings.TrimSpace(cm.MetaJSON) != "" {
				_ = json.Unmarshal([]byte(cm.MetaJSON), &m)
			}
			m["stopUnconfirmed"] = true
			m["sideEffectCheckRequired"] = true
			m["handoffNotice"] = collabUnconfirmedStopNotice
			if raw, mErr := json.Marshal(m); mErr == nil {
				cm.MetaJSON = string(raw)
			}
			if !strings.Contains(cm.PayloadMarkdown, collabUnconfirmedStopNotice) {
				if strings.TrimSpace(cm.PayloadMarkdown) == "" {
					cm.PayloadMarkdown = collabUnconfirmedStopNotice
				} else {
					cm.PayloadMarkdown = collabUnconfirmedStopNotice + "\n\n" + cm.PayloadMarkdown
				}
			}
		}
		if _, uErr := tx.UpdateCollabCommand(cm); uErr == nil {
			promoted++
		}
	}
	return promoted, nil
}

// computeHandoffStopState is strictly read-only: it never mutates commands or runs.
// It distinguishes "stop_requested", "stop_confirmed", and "stop_unconfirmed".
func computeHandoffStopState(store *repo.Store, latest domain.CollabDispatchRun, cmds []domain.CollabCommand) (state, reason, cancelID string) {
	var latestCancel *domain.CollabCommand
	for i := len(cmds) - 1; i >= 0; i-- {
		if cmds[i].Kind != "cancel" {
			continue
		}
		var cm struct {
			HandoffCancel bool `json:"handoffCancel"`
		}
		if json.Unmarshal([]byte(cmds[i].MetaJSON), &cm) == nil && cm.HandoffCancel {
			latestCancel = &cmds[i]
			cancelID = cmds[i].ID
			break
		}
	}
	if latest.Status == "stop_unconfirmed" {
		return "stop_unconfirmed", nonEmptyStr(latest.LastError, "暂时无法确认原电脑已停止，旧进程可能仍在运行；请先核对原设备产物后再决定是否强制接管"), cancelID
	}
	if latest.Status == "stopping_old_device" {
		if latestCancel == nil {
			return "stop_unconfirmed", "暂时无法确认原电脑已停止（未找到停止指令）；请先核对原设备产物后再决定是否强制接管", ""
		}
		if latestCancel.Status == "applied" {
			return "stop_confirmed", "原设备已确认停止", cancelID
		}
		if latestCancel.TargetDeviceID != "" && store != nil {
			if od, ok, _ := store.GetCollabDevice(latestCancel.TargetDeviceID); !ok || od.Status != "online" {
				label := formatDeviceLabelCN(nonEmptyStr(od.Name, latestCancel.TargetDeviceID))
				return "stop_unconfirmed", fmt.Sprintf("暂时无法确认原电脑已停止（%s 已离线）；请先核对原设备产物后再决定是否强制接管", label), cancelID
			}
		}
		if !latestCancel.CreatedAt.IsZero() && time.Since(latestCancel.CreatedAt) > 20*time.Second {
			label := latestCancel.TargetDeviceID
			if store != nil && latestCancel.TargetDeviceID != "" {
				if od, ok, _ := store.GetCollabDevice(latestCancel.TargetDeviceID); ok && od.Name != "" {
					label = od.Name
				}
			}
			return "stop_unconfirmed", fmt.Sprintf("暂时无法确认原电脑已停止（%s 超过 20 秒未确认停止）；请先核对原设备产物后再决定是否强制接管", formatDeviceLabelCN(label)), cancelID
		}
		return "stop_requested", "已请求原设备停止，等待确认后才会放行新设备", cancelID
	}
	if latestCancel != nil && latestCancel.Status == "applied" {
		return "stop_confirmed", "原设备已确认停止", cancelID
	}
	return "", "", ""
}

// sweepHandoffStopTimeouts runs independently of any HTTP GET request. It marks
// timed-out or offline-old-device handoffs as stop_unconfirmed without promoting
// awaiting_stop commands to queued; explicit cancel ack or forceImmediate is required.
func sweepHandoffStopTimeouts(store *repo.Store) int {
	if store == nil {
		return 0
	}
	topics, err := store.ListCollabTopics("")
	if err != nil {
		return 0
	}
	updated := 0
	for _, t := range topics {
		if t.Status == "resolved" {
			continue
		}
		latest, ok, err := store.LatestCollabDispatchRun(t.ID)
		if err != nil || !ok || latest.Status != "stopping_old_device" {
			continue
		}
		_ = withCollabWrite(store, t, func(tx *repo.Store, fresh domain.CollabTopic) error {
			cur, rOK, _ := tx.LatestCollabDispatchRun(t.ID)
			if !rOK || cur.Status != "stopping_old_device" {
				return nil
			}
			cmds := listHandoffStateCommands(tx, t.ID)
			stopState, stopReason, cancelID := computeHandoffStopState(tx, cur, cmds)
			if stopState != "stop_unconfirmed" {
				return nil
			}
			cur.Status, cur.Verdict = "stop_unconfirmed", "stop_unconfirmed"
			cur.LastError = stopReason
			if _, uErr := tx.UpdateCollabDispatchRun(cur); uErr != nil {
				return uErr
			}
			updated++
			markerKey := nonEmptyStr(cancelID, cur.ID)
			marker := `"stopUnconfirmedFor":"` + markerKey + `"`
			if entries, eErr := tx.ListCollabEntries(t.ID); eErr == nil {
				for _, e := range entries {
					if strings.Contains(e.MetaJSON, marker) {
						return nil
					}
				}
			}
			noteMeta, _ := json.Marshal(map[string]any{"stopUnconfirmedFor": markerKey, "targetDeviceId": fresh.ExecutorDeviceID})
			_, _ = tx.CreateCollabEntry(domain.CollabEntry{
				ID:           "ce_" + uuid.NewString(),
				TopicID:      t.ID,
				Kind:         "orchestrator_note",
				AuthorKind:   "ai",
				AuthorName:   "system",
				Summary:      "原设备未确认停止，已暂停自动放行",
				BodyMarkdown: stopReason,
				MetaJSON:     string(noteMeta),
				Items:        []domain.CollabAuditItem{},
			})
			return nil
		})
	}
	return updated
}

func startHandoffStopSweeper(ctx context.Context, store *repo.Store) {
	if ctx == nil || store == nil || flag.Lookup("test.v") != nil {
		return
	}
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				sweepHandoffStopTimeouts(store)
			}
		}
	}()
}

func appendHandoffReleasedNote(tx *repo.Store, topicID, cancelCmdID string, oldDev domain.CollabDevice, fresh domain.CollabTopic) {
	marker := `"releasedByCancel":"` + cancelCmdID + `"`
	if entries, err := tx.ListCollabEntries(topicID); err == nil {
		for _, e := range entries {
			if strings.Contains(e.MetaJSON, marker) {
				return
			}
		}
	}
	noteMeta, _ := json.Marshal(map[string]any{"releasedByCancel": cancelCmdID, "targetDeviceId": fresh.ExecutorDeviceID})
	_, _ = tx.CreateCollabEntry(domain.CollabEntry{
		ID:           "ce_" + uuid.NewString(),
		TopicID:      topicID,
		Kind:         "orchestrator_note",
		AuthorKind:   "ai",
		AuthorName:   "system",
		Summary:      fmt.Sprintf("%s 已确认停止，已放行至 %s", formatDeviceLabelCN(oldDev.Name), nonEmptyStr(fresh.ExecutorDeviceName, fresh.ExecutorDeviceID)),
		BodyMarkdown: fmt.Sprintf("原设备 `%s` 已停止旧轮次执行，新执行指令已放行至 `%s`（R%d）。", oldDev.ID, fresh.ExecutorDeviceID, fresh.ActiveRound),
		MetaJSON:     string(noteMeta),
		Items:        []domain.CollabAuditItem{},
	})
}

type loopEventInput struct {
	EventID                string                    `json:"eventId"`
	Kind                   string                    `json:"kind"` // status | outcome | question
	DeviceID               string                    `json:"deviceId"`
	DeviceName             string                    `json:"deviceName"`
	RunID                  string                    `json:"runId"`
	LeaseID                string                    `json:"leaseId"`
	Round                  int                       `json:"round"`
	Attempt                int                       `json:"attempt"`
	Tool                   string                    `json:"tool"`
	ThreadID               string                    `json:"threadId"`
	Source                 string                    `json:"source"` // loop | pty
	Status                 string                    `json:"status"` // queued | running | verifying | review | done | waiting_human | waiting_input | failed | cancelled
	ContextVersion         int                       `json:"contextVersion"`
	DecisionRevision       int                       `json:"decisionRevision"`
	HasDecisionRevision    bool                      `json:"hasDecisionRevision"`
	BaselineCommit         string                    `json:"baselineCommit"`
	CommitChanged          *bool                     `json:"commitChanged"`
	CommitOrRef            string                    `json:"commitOrRef"`
	DeliveryKind           string                    `json:"deliveryKind"`
	MissingFiles           []string                  `json:"missingFiles"`
	ViolatingFiles         []string                  `json:"violatingFiles"`
	DeliverableIssues      []string                  `json:"deliverableIssues"`
	TargetEnv              string                    `json:"targetEnv"`
	RequiredTargetEnv      string                    `json:"requiredTargetEnv"`
	RepositoryID           string                    `json:"repositoryId"`
	RepoOrigin             string                    `json:"repoOrigin"`
	WorktreeID             string                    `json:"worktreeId"`
	Branch                 string                    `json:"branch"`
	ExpectedBranch         string                    `json:"expectedBranch"`
	HeadCommit                    string                    `json:"headCommit"`
	HeadPublishedOnRemote         bool                      `json:"headPublishedOnRemote"`
	PublishedRef                  string                    `json:"publishedRef"`
	AncestorCommits               []string                  `json:"ancestorCommits"`
	Summary                string                    `json:"summary"`
	Detail                 string                    `json:"detail"`
	Error                  string                    `json:"error"`
	Reason                 string                    `json:"reason"`
	FailureKind            string                    `json:"failureKind"`
	ErrorClass             string                    `json:"errorClass"`
	Diagnostic             string                    `json:"diagnostic"`
	ExecutionStage         string                    `json:"executionStage"`
	ModelInvoked           *bool                     `json:"modelInvoked"`
	QuestionID             string                    `json:"questionId"`
	Question               string                    `json:"question"`
	WorkspaceDigest        string                    `json:"workspaceDigest"`
	BusinessTreeSHA        string                    `json:"businessTreeSha"`
	ChangedFiles           []string                  `json:"changedFiles"`
	Options                []string                  `json:"options"`
	Impact                 string                    `json:"impact"`
	Assignee               string                    `json:"assignee"`
	RequireHumanAcceptance      bool                      `json:"requireHumanAcceptance"`
	Files                         []domain.DeliveryArtifact `json:"files"`
	ArtifactProofChecked          bool                      `json:"artifactProofChecked"`
	OmittedFilesCommittedInHead   bool                      `json:"omittedFilesCommittedInHead"`
	OmittedFilesPublishedOnRemote bool                      `json:"omittedFilesPublishedOnRemote"`
	ArtifactCompletenessReason    string                    `json:"artifactCompletenessReason"`
	UnretrievableArtifacts        []string                  `json:"unretrievableArtifacts"`
	PatchBaseCommit               string                    `json:"patchBaseCommit"`
	PatchBasePublishedOnRemote    bool                      `json:"patchBasePublishedOnRemote"`
	PatchBasePublishedRef         string                    `json:"patchBasePublishedRef"`
	PatchSelfContainedPaths       []string                  `json:"patchSelfContainedPaths"`
	PatchDeltaPaths               []string                  `json:"patchDeltaPaths"`
	Checks                        []domain.DeliveryCheck    `json:"checks"`
	AppliedRules                  []domain.CollabRuleRef    `json:"appliedRules"`
}

// POST /api/collab/topics/:id/loop-events
// Authoritative, idempotent, monotonic ingestion endpoint for Companion loop state & verified receipts.
func (h *collabHandlers) ingestLoopEvent(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	var in loopEventInput
	if err := c.ShouldBindJSON(&in); err != nil {
		collabError(c, 400, err)
		return
	}
	in.EventID = strings.TrimSpace(in.EventID)
	if in.EventID == "" {
		in.EventID = "evt_" + uuid.NewString()
	}
	in.DeviceID = strings.TrimSpace(in.DeviceID)
	if in.DeviceID != "" {
		if dev, found, err := h.repo.GetCollabDevice(in.DeviceID); err == nil && found {
			if authRequired() && !h.isPlatformAdmin(c.Request) {
				if u, uOK := h.requestUser(c.Request, true); !uOK || u == nil || (dev.OwnerUserID != 0 && dev.OwnerUserID != u.ID) {
					collabError(c, 403, errors.New("无权以该设备身份上报执行事件"))
					return
				}
			}
			if in.DeviceName == "" {
				in.DeviceName = dev.Name
			}
		}
	}

	actor := h.actor(c)
	var ignoredReason string
	var createdCandidate *domain.DeliveryCandidate
	var updatedRun domain.CollabDispatchRun
	var updatedTopic domain.CollabTopic
	var notifyKey, notifyType, notifyMsg string
	var nextIssueStatus string

	err := withCollabWrite(h.repo, t, func(tx *repo.Store, fresh domain.CollabTopic) error {
		// Reject stale or unbound device after authorized binding/handoff (even if it claims a higher round).
		if fresh.ExecutorDeviceID != "" && in.DeviceID != "" && in.DeviceID != fresh.ExecutorDeviceID {
			ignoredReason = "stale_device"
			return nil
		}
		// Reject stale round so out-of-order/late deliveries never overwrite newer work.
		if in.Round > 0 && fresh.ActiveRound > 0 && in.Round < fresh.ActiveRound {
			ignoredReason = "stale_round"
			return nil
		}
		// Reject late events after a topic has been business-accepted and resolved so
		// linked issue status and candidates cannot drift back to in_review.
		if strings.EqualFold(strings.TrimSpace(fresh.Status), "resolved") {
			ignoredReason = "topic_resolved"
			return nil
		}
		entries, err := tx.ListCollabEntries(t.ID)
		if err != nil {
			return err
		}
		// Idempotency check by eventId across existing entries.
		eventMarker := `"eventId":"` + in.EventID + `"`
		entryExists := false
		for _, e := range entries {
			if strings.Contains(e.MetaJSON, eventMarker) {
				entryExists = true
				break
			}
		}
		if fresh.ExecutorDeviceID == "" && in.DeviceID != "" {
			fresh.ExecutorDeviceID = in.DeviceID
			fresh.ExecutorDeviceName = nonEmptyStr(in.DeviceName, in.DeviceID)
		}
		if in.Round > fresh.ActiveRound {
			fresh.ActiveRound = in.Round
		}
		if fresh.ActiveRound == 0 {
			fresh.ActiveRound = 1
		}
		round := in.Round
		if round == 0 {
			round = fresh.ActiveRound
		}

		// Upsert authoritative dispatch run.
		var run domain.CollabDispatchRun
		foundRun := false
		if in.LeaseID != "" || in.RunID != "" {
			run, foundRun, _ = tx.FindCollabDispatchRunByLeaseOrInstance(t.ID, in.RunID, in.LeaseID)
		}
		if !foundRun {
			if latest, ok, _ := tx.LatestCollabDispatchRun(t.ID); ok && (latest.Round == round || (latest.LeaseID == "" && isActiveCollabRun(latest.Status))) {
				run = latest
				foundRun = true
			}
		}
		normStatus := strings.ToLower(strings.TrimSpace(in.Status))
		if normStatus == "review" {
			if in.RequireHumanAcceptance {
				normStatus = "waiting_human"
			} else {
				normStatus = "done"
			}
		} else if normStatus == "waiting_input" {
			normStatus = "waiting_human"
		}
		verdict := normStatus
		if normStatus == "done" {
			verdict = "passed"
		}
		if foundRun && strings.EqualFold(strings.TrimSpace(run.Status), "cancelled") && normStatus != "cancelled" &&
			(round <= run.Round || (in.RunID != "" && in.RunID == run.InstanceID)) {
			ignoredReason = "run_cancelled"
			return nil
		}
		adoptedCV := in.ContextVersion
		if adoptedCV <= 0 {
			if foundRun && run.AdoptedContextVersion > 0 {
				adoptedCV = run.AdoptedContextVersion
			} else if foundRun && run.ContextVersion > 0 {
				adoptedCV = run.ContextVersion
			} else {
				adoptedCV = max(1, fresh.ContextVersion)
			}
		}
		if !foundRun {
			lastAttempt, _ := tx.MaxCollabDispatchAttempt(t.ID)
			run = domain.CollabDispatchRun{
				ID:                    "cdr_" + uuid.NewString(),
				RequestID:             nonEmptyStr(in.LeaseID, in.EventID),
				TopicID:               t.ID,
				TargetDevice:          nonEmptyStr(in.DeviceID, fresh.ExecutorDeviceID),
				TargetDeviceName:      nonEmptyStr(in.DeviceName, fresh.ExecutorDeviceName),
				InstanceID:            in.RunID,
				LeaseID:               in.LeaseID,
				ThreadID:              in.ThreadID,
				Round:                 round,
				Attempt:               max(in.Attempt, lastAttempt+1),
				Status:                nonEmptyStr(normStatus, "running"),
				Verdict:               nonEmptyStr(verdict, "running"),
				BuilderModel:          nonEmptyStr(in.Tool, fresh.ExecutorTool),
				BuilderFamily:         inferModelFamily(nonEmptyStr(in.Tool, fresh.ExecutorTool)),
				ContextVersion:        adoptedCV,
				AdoptedContextVersion: in.ContextVersion,
				RuleRefs:              in.AppliedRules,
				LinkedIssueID:         fresh.LinkedIssueID,
				Summary:               in.Summary,
				LastError:             in.Error,
				CreatedBy:             actor,
			}
			run, err = tx.CreateCollabDispatchRun(run)
			if err != nil {
				return err
			}
		} else {
			if in.RunID != "" {
				run.InstanceID = in.RunID
			}
			if in.LeaseID != "" {
				run.LeaseID = in.LeaseID
			}
			if in.ThreadID != "" {
				run.ThreadID = in.ThreadID
			}
			if in.DeviceID != "" {
				run.TargetDevice = in.DeviceID
				run.TargetDeviceName = nonEmptyStr(in.DeviceName, run.TargetDeviceName)
			}
			if in.Attempt > run.Attempt {
				run.Attempt = in.Attempt
			}
			if in.ContextVersion > 0 {
				run.AdoptedContextVersion = in.ContextVersion
			}
			if len(in.AppliedRules) > 0 && len(run.RuleRefs) == 0 {
				run.RuleRefs = in.AppliedRules
			}
			if normStatus != "" {
				run.Status = normStatus
				run.Verdict = verdict
			}
			if in.Summary != "" {
				run.Summary = in.Summary
			}
			if in.Error != "" {
				run.LastError = in.Error
			} else if normStatus == "done" {
				run.LastError = ""
			}
		}

		// Verified loop outcome -> fix_receipt + DeliveryCandidate in the same lock boundary.
		if (in.Kind == "outcome" || in.Status == "review" || in.Status == "done") && in.Status != "failed" && in.Status != "cancelled" {
			if !entryExists {
				metaObj := map[string]any{
					"schemaVersion":  1,
					"eventId":        in.EventID,
					"runId":          in.RunID,
					"leaseId":        in.LeaseID,
					"round":          round,
					"source":         nonEmptyStr(in.Source, "loop"),
					"status":         "review",
					"contextVersion": in.ContextVersion,
					"files":          in.Files,
					"checks":         in.Checks,
					"appliedRules":   in.AppliedRules,
				}
				metaRaw, _ := json.Marshal(metaObj)
				var body strings.Builder
				body.WriteString(nonEmptyStr(in.Detail, in.Summary))
				if len(in.Files) > 0 {
					body.WriteString("\n\n改动文件")
					for _, f := range in.Files {
						fmt.Fprintf(&body, "\n- %s %q", nonEmptyStr(f.Change, "modified"), f.Path)
					}
				}
				if _, err := tx.CreateCollabEntry(domain.CollabEntry{
					ID:           "ce_" + uuid.NewString(),
					TopicID:      t.ID,
					Kind:         "fix_receipt",
					AuthorKind:   "ai",
					AuthorName:   nonEmptyStr(actor, "agent"),
					AgentName:    nonEmptyStr(in.Tool, fresh.ExecutorTool),
					CommitSHA:    in.CommitOrRef,
					Summary:      nonEmptyStr(in.Summary, fmt.Sprintf("第 %d 轮执行完成", round)),
					BodyMarkdown: body.String(),
					MetaJSON:     string(metaRaw),
					Items:        []domain.CollabAuditItem{},
				}); err != nil {
					return err
				}
			}
			// Check whether candidate already exists for this eventId (replay safe!).
			candReqID := "evt:" + in.EventID
			existingCount := 0
			var prevActive *domain.CollabEntry
			var prevActiveCand domain.DeliveryCandidate
			var replayedCand *domain.DeliveryCandidate
			for i := range entries {
				e := &entries[i]
				if e.Kind != domain.CollabEntryKindDeliveryCandidate {
					continue
				}
				var old domain.DeliveryCandidate
				if json.Unmarshal([]byte(e.MetaJSON), &old) != nil {
					continue
				}
				existingCount++
				if old.RequestID == candReqID || (old.EventID != "" && old.EventID == in.EventID) {
					replayedCand = &old
					break
				}
				if old.InvalidatedByCandidateID == "" {
					prevActive = e
					prevActiveCand = old
				}
			}
			if replayedCand != nil {
				createdCandidate = replayedCand
			} else if in.Source == "loop" || in.Source == "" {
				hasPassedCheck := false
				hasFailedCheck := false
				for _, ck := range in.Checks {
					if ck.Status == "passed" {
						hasPassedCheck = true
					}
					if ck.Status == "failed" {
						hasFailedCheck = true
					}
				}
				rawRef := strings.TrimSpace(in.CommitOrRef)
				baseRef := strings.TrimSpace(in.BaselineCommit)
				refSameAsBase := rawRef != "" && baseRef != "" && (strings.EqualFold(rawRef, baseRef) || strings.HasPrefix(baseRef, rawRef) || strings.HasPrefix(rawRef, baseRef))
				refChanged := rawRef != "" && !strings.HasPrefix(rawRef, "loop:") && !refSameAsBase && (in.CommitChanged == nil || *in.CommitChanged)
				if in.CommitChanged == nil && baseRef == "" && rawRef != "" && fresh.HeadCommitSHA != "" && strings.EqualFold(rawRef, strings.TrimSpace(fresh.HeadCommitSHA)) {
					refChanged = false
				}
				hasNonDeletedFile := false
				dFiles := make([]domain.DeliverableFile, 0, len(in.Files))
				for _, f := range in.Files {
					dFiles = append(dFiles, domain.DeliverableFile{Path: f.Path, Change: f.Change})
					if f.Change == "deleted" || strings.TrimSpace(f.Path) == "" {
						continue
					}
					hasNonDeletedFile = true
				}
				missingFiles := appendUniqueFold(nil, in.MissingFiles...)
				violatingFiles := appendUniqueFold(nil, in.ViolatingFiles...)
				deliverableIssues := appendUniqueFold(nil, in.DeliverableIssues...)
				deliveryKind := strings.TrimSpace(in.DeliveryKind)
				sourcesForCheck, _ := tx.ListCollabSources(t.ID)
				contract, _ := effectiveTopicDeliverableContract(fresh, entries, sourcesForCheck)
				topicGoalText := strings.TrimSpace(fresh.Title + "\n" + fresh.DocMarkdown + "\n" + fresh.AcceptanceCriteria)
				textAnswerContent := strings.TrimSpace(nonEmptyStr(in.Detail, in.Summary))
				if strings.TrimSpace(in.Summary) != "" && strings.TrimSpace(in.Detail) != "" && !strings.Contains(in.Detail, in.Summary) {
					textAnswerContent = strings.TrimSpace(in.Summary + "\n" + in.Detail)
				}
				if (deliveryKind != "text_answer" || hasNonDeletedFile) && adoptedCV >= max(1, fresh.ContextVersion) && (in.CommitChanged != nil || baseRef != "" || hasNonDeletedFile || contract.HasConstraints()) {
					mf, vf, issues := domain.ValidateDeliverables(contract, dFiles, topicSourceExcludeNames(sourcesForCheck))
					missingFiles = appendUniqueFold(missingFiles, mf...)
					violatingFiles = appendUniqueFold(violatingFiles, vf...)
					deliverableIssues = appendUniqueFold(deliverableIssues, issues...)
				}
				if deliveryKind == "text_answer" {
					isTextGoal := !contract.RequiresArtifactFiles() && domain.IsTextOnlyDeliveryGoal(topicGoalText, contract.ExpectedFiles)
					if contract.RequiresArtifactFiles() || !isTextGoal || !domain.HasSubstantiveTextAnswer(textAnswerContent) || len(violatingFiles) > 0 || len(deliverableIssues) > 0 {
						deliveryKind = "artifact"
					}
				}
				curHead := strings.TrimSpace(in.HeadCommit)
				publishedRef := strings.TrimSpace(in.PublishedRef)
				headPublished := in.ArtifactProofChecked && (in.HeadPublishedOnRemote || in.OmittedFilesPublishedOnRemote) && curHead != ""
				if headPublished {
					if checked, present, liveRef := verifyCommitReachableInBoundLocalRepo(tx, fresh, nonEmptyStr(strings.TrimSpace(in.RepositoryID), strings.TrimSpace(fresh.RepositoryID)), strings.TrimSpace(in.RepoOrigin), curHead); checked {
						if !present {
							headPublished = false
							publishedRef = ""
						} else if publishedRef == "" && liveRef != "" {
							publishedRef = liveRef
						}
					}
				}
				prevUnresolved := prevActiveCand.ID != "" &&
					prevActiveCand.SourceKind == "loop_verified" &&
					!prevActiveCand.ArtifactsComplete &&
					(prevActiveCand.ArtifactsOmittedCount > 0 || len(prevActiveCand.RemoteDependencies) > 0 || len(prevActiveCand.UnretrievableArtifacts) > 0)
				prevWithdrawnPaths := []string(nil)
				if prevActiveCand.ID != "" && prevActiveCand.SourceKind == "loop_verified" {
					if missingDeps, withdrawn := verifyCandidateRemoteDependencies(tx, fresh, prevActiveCand); withdrawn {
						prevUnresolved = true
						prevWithdrawnPaths = missingDeps
					}
				}
				// Always collect active remote dependencies from prevActiveCand (EVEN when prevActiveCand
				// is currently complete & published!) so V3+ inherits per-path source commits and catches
				// post-V3 shared-branch withdrawal (late / between).
				prevDeps := candidateEffectiveRemoteDeps(prevActiveCand)
				if len(prevDeps) == 0 && prevUnresolved && prevActiveCand.ArtifactsOmittedCount > 0 {
					resolvedLater := map[string]bool{}
					var histCands []domain.DeliveryCandidate
					for i := range entries {
						if entries[i].Kind != domain.CollabEntryKindDeliveryCandidate {
							continue
						}
						var hc domain.DeliveryCandidate
						if json.Unmarshal([]byte(entries[i].MetaJSON), &hc) == nil {
							histCands = append(histCands, hc)
						}
					}
					seenHist := map[string]bool{}
					for i := len(histCands) - 1; i >= 0; i-- {
						hc := histCands[i]
						for _, a := range hc.Artifacts {
							p := strings.TrimSpace(a.Path)
							if p != "" && (a.Change == "deleted" || strings.TrimSpace(a.URL) != "") {
								resolvedLater[strings.ToLower(p)] = true
							}
						}
						for _, d := range candidateEffectiveRemoteDeps(hc) {
							k := strings.ToLower(strings.TrimSpace(d.Path))
							if k == "" || resolvedLater[k] || seenHist[k] {
								continue
							}
							seenHist[k] = true
							prevDeps = append(prevDeps, d)
						}
					}
				}
				var prevMissingPaths []string
				for _, d := range prevDeps {
					prevMissingPaths = appendUniqueFold(prevMissingPaths, d.Path)
				}
				if len(prevWithdrawnPaths) > 0 {
					prevMissingPaths = appendUniqueFold(prevMissingPaths, prevWithdrawnPaths...)
				}
				prevHead := strings.TrimSpace(prevActiveCand.HeadCommit)
				curDescendsFromPrev := false
				if prevHead != "" && curHead != "" {
					if strings.EqualFold(curHead, prevHead) {
						curDescendsFromPrev = true
					} else {
						for _, anc := range in.AncestorCommits {
							if strings.EqualFold(strings.TrimSpace(anc), prevHead) {
								curDescendsFromPrev = true
								break
							}
						}
					}
				}
				prevCommittedOrDeps := prevActiveCand.OmittedFilesCommittedInHead || len(prevDeps) > 0
				prevNeededRemotePublish := prevUnresolved || (len(prevDeps) > 0 && !prevActiveCand.OmittedFilesPublishedOnRemote)
				repairedPriorDelivery := in.ArtifactProofChecked &&
					prevNeededRemotePublish &&
					prevCommittedOrDeps &&
					headPublished &&
					curDescendsFromPrev &&
					!hasNonDeletedFile && !refChanged &&
					len(missingFiles) == 0 && len(violatingFiles) == 0 && len(deliverableIssues) == 0 &&
					hasPassedCheck && !hasFailedCheck

				hasArtifact := false
				if deliveryKind == "text_answer" {
					hasArtifact = domain.HasSubstantiveTextAnswer(textAnswerContent)
				} else if repairedPriorDelivery {
					hasArtifact = true
				} else {
					hasArtifact = (refChanged || hasNonDeletedFile) && len(missingFiles) == 0 && len(violatingFiles) == 0 && len(deliverableIssues) == 0 && !(!hasNonDeletedFile && !refChanged && domain.LooksLikeNoChangesOutput(in.Summary))
				}
				commitRef := ""
				if refChanged {
					commitRef = rawRef
				} else if repairedPriorDelivery && curHead != "" {
					if len(curHead) > 8 {
						commitRef = curHead[:8]
					} else {
						commitRef = curHead
					}
				} else if hasNonDeletedFile {
					for _, f := range in.Files {
						if f.Change != "deleted" && strings.TrimSpace(f.Path) != "" {
							commitRef = f.Path
							break
						}
					}
				}
				if repairedPriorDelivery && strings.TrimSpace(prevActiveCand.BaselineCommit) != "" {
					baseRef = strings.TrimSpace(prevActiveCand.BaselineCommit)
				}
				evidenceComplete := hasArtifact && hasPassedCheck && !hasFailedCheck
				verStatus := domain.VerificationUnverified
				if hasFailedCheck {
					verStatus = domain.VerificationFailed
				} else if in.Source == "loop" && evidenceComplete {
					verStatus = domain.VerificationPassed
				}
				targetEnv := nonEmptyStr(strings.TrimSpace(in.TargetEnv), domain.DeliveryEnvLocalSample)
				if !domain.IsValidDeliveryEnv(targetEnv) {
					targetEnv = domain.DeliveryEnvLocalSample
				}
				reqEnv := strings.TrimSpace(in.RequiredTargetEnv)
				if reqEnv != "" && !domain.IsValidDeliveryEnv(reqEnv) {
					reqEnv = ""
				}
				rulesUsed := in.AppliedRules
				if rulesUsed == nil {
					rulesUsed = run.RuleRefs
				}
				adoptedDecRev := in.DecisionRevision
				hasDecRev := in.HasDecisionRevision || in.DecisionRevision > 0
				if !hasDecRev && foundRun && !run.CreatedAt.IsZero() {
					adoptedDecRev = formalDecisionRevisionAt(entries, run.CreatedAt)
					hasDecRev = true
				}
				candFiles := in.Files
				artifactsTotal := 0
				artifactsDownloadable := 0
				anyFileHasRealMeta := false
				patchDownloadURL := ""
				patchCoveredPaths := make([]string, 0)
				patchDeltaPaths := make([]string, 0)
				omittedFilePaths := make([]string, 0)
				inFileByPath := make(map[string]domain.DeliveryArtifact, len(in.Files))
				prevDepByPath := make(map[string]domain.DeliveryRemoteDependency, len(prevDeps))
				for _, pd := range prevDeps {
					if k := strings.ToLower(strings.TrimSpace(pd.Path)); k != "" {
						prevDepByPath[k] = pd
					}
				}
				for _, af := range in.Files {
					if p := strings.TrimSpace(af.Path); p != "" && af.Change != "patch" {
						inFileByPath[p] = af
					}
					if af.Change == "patch" {
						if patchDownloadURL == "" && strings.TrimSpace(af.URL) != "" {
							patchDownloadURL = strings.TrimSpace(af.URL)
						}
						continue
					}
					if af.Change == "deleted" {
						continue
					}
					artifactsTotal++
					if af.SizeBytes > 0 {
						anyFileHasRealMeta = true
					}
					if strings.TrimSpace(af.URL) != "" {
						artifactsDownloadable++
					} else if p := strings.TrimSpace(af.Path); p != "" {
						omittedFilePaths = append(omittedFilePaths, p)
					}
				}
				if patchDownloadURL != "" {
					if len(in.PatchSelfContainedPaths) > 0 || len(in.PatchDeltaPaths) > 0 {
						for _, p := range in.PatchSelfContainedPaths {
							if p = strings.TrimSpace(p); p != "" {
								patchCoveredPaths = appendUniqueFold(patchCoveredPaths, p)
							}
						}
						for _, p := range in.PatchDeltaPaths {
							if p = strings.TrimSpace(p); p == "" {
								continue
							}
							if af, ok := inFileByPath[p]; ok && strings.TrimSpace(af.URL) != "" {
								continue
							}
							patchDeltaPaths = appendUniqueFold(patchDeltaPaths, p)
						}
					} else {
						// Fallback for legacy Companion / HTTP payloads without explicit delta classification:
						// ONLY brand-new files ("added" and not already a prior remote dep) are self-contained;
						// modifications to existing/prior files produce incremental patches requiring the base file!
						for _, af := range in.Files {
							if af.Change == "patch" || af.Change == "deleted" || strings.TrimSpace(af.URL) != "" {
								continue
							}
							p := strings.TrimSpace(af.Path)
							if p == "" {
								continue
							}
							_, wasPrevDep := prevDepByPath[strings.ToLower(p)]
							if strings.EqualFold(strings.TrimSpace(af.Change), "added") && !wasPrevDep {
								patchCoveredPaths = appendUniqueFold(patchCoveredPaths, p)
							} else {
								patchDeltaPaths = appendUniqueFold(patchDeltaPaths, p)
							}
						}
					}
				}
				patchCoveredSet := make(map[string]bool, len(patchCoveredPaths))
				for _, p := range patchCoveredPaths {
					patchCoveredSet[strings.ToLower(strings.TrimSpace(p))] = true
				}
				patchDeltaSet := make(map[string]bool, len(patchDeltaPaths))
				for _, p := range patchDeltaPaths {
					patchDeltaSet[strings.ToLower(strings.TrimSpace(p))] = true
				}
				patchBaseCommit := strings.TrimSpace(in.PatchBaseCommit)
				if patchBaseCommit == "" && len(patchDeltaPaths) > 0 {
					if baseRef != "" {
						for _, anc := range in.AncestorCommits {
							anc = strings.TrimSpace(anc)
							if anc != "" && (strings.EqualFold(anc, baseRef) || strings.HasPrefix(strings.ToLower(anc), strings.ToLower(baseRef))) {
								patchBaseCommit = anc
								break
							}
						}
						if patchBaseCommit == "" && prevHead != "" && (strings.EqualFold(prevHead, baseRef) || strings.HasPrefix(strings.ToLower(prevHead), strings.ToLower(baseRef))) {
							patchBaseCommit = prevHead
						}
					}
					if patchBaseCommit == "" && prevHead != "" && !strings.EqualFold(prevHead, curHead) {
						patchBaseCommit = prevHead
					}
					if patchBaseCommit == "" && len(in.AncestorCommits) >= 2 {
						patchBaseCommit = strings.TrimSpace(in.AncestorCommits[1])
					}
					if patchBaseCommit == "" && prevHead != "" {
						patchBaseCommit = prevHead
					}
					if patchBaseCommit == "" {
						patchBaseCommit = baseRef
					}
				}
				artifactsOmitted := max(0, artifactsTotal-artifactsDownloadable)
				isSyntheticMetaOnly := !in.ArtifactProofChecked && artifactsDownloadable == 0 && len(in.UnretrievableArtifacts) == 0 && !anyFileHasRealMeta && curHead == ""
				omittedCommittedInHead := false
				omittedPublishedOnRemote := false
				completenessReason := ""
				artifactsComplete := true
				var unretrievableArtifacts []string
				var remoteArtifactPaths []string
				var remoteDependencies []domain.DeliveryRemoteDependency
				upsertRemoteDep := func(d domain.DeliveryRemoteDependency) {
					p := strings.TrimSpace(d.Path)
					if p == "" {
						return
					}
					d.Path = p
					for i := range remoteDependencies {
						if strings.EqualFold(remoteDependencies[i].Path, p) {
							remoteDependencies[i] = d
							return
						}
					}
					remoteDependencies = append(remoteDependencies, d)
					remoteArtifactPaths = appendUniqueFold(remoteArtifactPaths, p)
				}
				if repairedPriorDelivery {
					candFiles = append([]domain.DeliveryArtifact(nil), prevActiveCand.Artifacts...)
					artifactsTotal = max(prevActiveCand.ArtifactsTotal, len(prevMissingPaths))
					artifactsDownloadable = prevActiveCand.ArtifactsDownloadable
					artifactsOmitted = max(prevActiveCand.ArtifactsOmittedCount, len(prevMissingPaths))
					omittedCommittedInHead = true
					omittedPublishedOnRemote = true
					artifactsComplete = true
					completenessReason = ""
					unretrievableArtifacts = nil
					for _, p := range prevMissingPaths {
						upsertRemoteDep(domain.DeliveryRemoteDependency{
							Path:         p,
							RepositoryID: nonEmptyStr(strings.TrimSpace(in.RepositoryID), strings.TrimSpace(fresh.RepositoryID)),
							RepoOrigin:   strings.TrimSpace(in.RepoOrigin),
							HeadCommit:   curHead,
							PublishedRef: publishedRef,
						})
					}
				} else if artifactsOmitted > 0 && patchDownloadURL == "" && !isSyntheticMetaOnly {
					for _, p := range omittedFilePaths {
						upsertRemoteDep(domain.DeliveryRemoteDependency{
							Path:         p,
							RepositoryID: nonEmptyStr(strings.TrimSpace(in.RepositoryID), strings.TrimSpace(fresh.RepositoryID)),
							RepoOrigin:   strings.TrimSpace(in.RepoOrigin),
							HeadCommit:   curHead,
							PublishedRef: publishedRef,
						})
					}
					if !in.ArtifactProofChecked {
						// Legacy Companion (pre-f71eff00 / 9360d8bf): never infer completeness from missing proof fields
						// (covers old-single 0/1 oversized files, old-large45, and old-published45).
						artifactsComplete = false
						completenessReason = "legacy_companion_unverified"
						unretrievableArtifacts = omittedFilePaths
					} else {
						omittedCommittedInHead = in.OmittedFilesCommittedInHead && curHead != "" && strings.TrimSpace(in.ArtifactCompletenessReason) != "uncommitted_files"
						omittedPublishedOnRemote = omittedCommittedInHead && in.OmittedFilesPublishedOnRemote
						// Server-side defense-in-depth: if the project's bound repo is locally accessible on disk,
						// independently verify that the delivered full commit is reachable from a live branch/tag ref.
						if omittedPublishedOnRemote {
							if checked, present, liveRef := verifyCommitReachableInBoundLocalRepo(tx, fresh, nonEmptyStr(strings.TrimSpace(in.RepositoryID), strings.TrimSpace(fresh.RepositoryID)), strings.TrimSpace(in.RepoOrigin), curHead); checked {
								if !present {
									omittedPublishedOnRemote = false
									publishedRef = ""
								} else if publishedRef == "" && liveRef != "" {
									publishedRef = liveRef
								}
							}
						}
						if omittedPublishedOnRemote {
							artifactsComplete = true
						} else {
							artifactsComplete = false
							if !omittedCommittedInHead {
								completenessReason = "uncommitted_files"
								if len(in.UnretrievableArtifacts) > 0 {
									unretrievableArtifacts = append([]string(nil), in.UnretrievableArtifacts...)
								} else {
									unretrievableArtifacts = omittedFilePaths
								}
							} else {
								completenessReason = "unpushed_commit"
								if len(in.UnretrievableArtifacts) > 0 {
									unretrievableArtifacts = append([]string(nil), in.UnretrievableArtifacts...)
								} else {
									unretrievableArtifacts = omittedFilePaths
								}
							}
						}
					}
				} else if len(in.UnretrievableArtifacts) > 0 {
					artifactsComplete = false
					completenessReason = nonEmptyStr(strings.TrimSpace(in.ArtifactCompletenessReason), "uncommitted_files")
					unretrievableArtifacts = append([]string(nil), in.UnretrievableArtifacts...)
				}

				// P1-1: Incremental delta patches modifying an existing omitted file ALWAYS require a
				// recipient-retrievable base (either curHead published on remote, or patchBaseCommit
				// live and reachable on the shared remote) so missing/unpushed/withdrawn bases block 422!
				if !repairedPriorDelivery && !isSyntheticMetaOnly && len(patchDeltaPaths) > 0 {
					effRepoID := nonEmptyStr(strings.TrimSpace(in.RepositoryID), strings.TrimSpace(fresh.RepositoryID))
					effOrigin := strings.TrimSpace(in.RepoOrigin)
					var deltaMissing []string
					deltaAnyPublished := false
					for _, p := range patchDeltaPaths {
						if headPublished {
							upsertRemoteDep(domain.DeliveryRemoteDependency{
								Path:         p,
								RepositoryID: effRepoID,
								RepoOrigin:   effOrigin,
								HeadCommit:   curHead,
								PublishedRef: publishedRef,
							})
							deltaAnyPublished = true
							continue
						}
						depCommit := patchBaseCommit
						depRef := strings.TrimSpace(in.PatchBasePublishedRef)
						prevDep, hadPrevDep := prevDepByPath[strings.ToLower(p)]
						if hadPrevDep {
							if depCommit == "" {
								depCommit = strings.TrimSpace(prevDep.HeadCommit)
							}
							if depRef == "" {
								depRef = strings.TrimSpace(prevDep.PublishedRef)
							}
						}
						baseAlive := false
						if depCommit != "" {
							checked, present, liveRef := verifyCommitReachableInBoundLocalRepo(tx, fresh, effRepoID, effOrigin, depCommit)
							if checked {
								baseAlive = present
								if present && depRef == "" && liveRef != "" {
									depRef = liveRef
								}
							} else if in.ArtifactProofChecked && len(in.PatchDeltaPaths) > 0 {
								baseAlive = in.PatchBasePublishedOnRemote
							} else if hadPrevDep {
								baseAlive = !prevUnresolved && prevActiveCand.ArtifactsComplete && prevActiveCand.OmittedFilesPublishedOnRemote && strings.TrimSpace(prevDep.HeadCommit) != ""
							} else if in.ArtifactProofChecked {
								baseAlive = in.PatchBasePublishedOnRemote
							}
						}
						upsertRemoteDep(domain.DeliveryRemoteDependency{
							Path:         p,
							RepositoryID: effRepoID,
							RepoOrigin:   effOrigin,
							HeadCommit:   depCommit,
							PublishedRef: depRef,
						})
						if baseAlive {
							deltaAnyPublished = true
						} else {
							deltaMissing = appendUniqueFold(deltaMissing, p)
						}
					}
					if len(deltaMissing) > 0 {
						artifactsComplete = false
						omittedPublishedOnRemote = false
						unretrievableArtifacts = appendUniqueFold(unretrievableArtifacts, deltaMissing...)
						if completenessReason == "" {
							completenessReason = "unpushed_commit"
						}
					} else if deltaAnyPublished && artifactsComplete {
						if headPublished {
							omittedCommittedInHead = true
						}
						omittedPublishedOnRemote = true
					}
				}

				// P1-1: Carry forward remote-dependent artifacts across ALL rounds (even when V2 was
				// published & alive when V3 was delivered!), keeping per-path source commits so post-V3
				// or post-review branch withdrawal (late / between) still blocks with 422!
				carriedPriorPublished := false
				if !repairedPriorDelivery && (prevUnresolved || len(prevDeps) > 0) {
					if len(prevDeps) == 0 && prevUnresolved && prevActiveCand.ArtifactsOmittedCount > 0 {
						// Safety invariant: if a prior candidate had omitted files whose paths couldn't
						// be recovered, NEVER treat an empty path list as complete unless the new commit
						// is verified published and descends from prevHead.
						if !(in.ArtifactProofChecked && prevCommittedOrDeps && headPublished && curDescendsFromPrev) {
							artifactsTotal += prevActiveCand.ArtifactsOmittedCount
							artifactsOmitted += prevActiveCand.ArtifactsOmittedCount
							artifactsComplete = false
							omittedPublishedOnRemote = false
							if completenessReason == "" {
								if prevCommittedOrDeps && curDescendsFromPrev {
									omittedCommittedInHead = true
									completenessReason = "unpushed_commit"
								} else {
									completenessReason = nonEmptyStr(prevActiveCand.ArtifactCompletenessReason, "unpushed_commit")
								}
							}
						} else {
							carriedPriorPublished = true
							artifactsTotal += prevActiveCand.ArtifactsOmittedCount
							artifactsOmitted += prevActiveCand.ArtifactsOmittedCount
							omittedCommittedInHead = true
							omittedPublishedOnRemote = true
						}
					} else if len(prevDeps) > 0 {
						unretSet := make(map[string]bool, len(unretrievableArtifacts))
						for _, u := range unretrievableArtifacts {
							unretSet[strings.TrimSpace(u)] = true
						}
						var stillMissing []string
						var newlyPublishedRemote []string
						for _, dep := range prevDeps {
							p := strings.TrimSpace(dep.Path)
							if p == "" {
								continue
							}
							if af, ok := inFileByPath[p]; ok {
								if af.Change == "deleted" || strings.TrimSpace(af.URL) != "" {
									continue
								}
								if patchDeltaSet[strings.ToLower(p)] {
									// Already evaluated & recorded with its exact required base/head commit above.
									continue
								}
								if patchDownloadURL != "" && patchCoveredSet[strings.ToLower(p)] {
									// Truly self-contained addition recreated from /dev/null by changes.patch.
									continue
								}
								if artifactsComplete && !unretSet[p] {
									if patchDownloadURL == "" {
										upsertRemoteDep(domain.DeliveryRemoteDependency{
											Path:         p,
											RepositoryID: nonEmptyStr(strings.TrimSpace(in.RepositoryID), nonEmptyStr(dep.RepositoryID, strings.TrimSpace(fresh.RepositoryID))),
											RepoOrigin:   nonEmptyStr(strings.TrimSpace(in.RepoOrigin), dep.RepoOrigin),
											HeadCommit:   curHead,
											PublishedRef: publishedRef,
										})
									}
									continue
								}
								stillMissing = append(stillMissing, p)
								upsertRemoteDep(domain.DeliveryRemoteDependency{
									Path:         p,
									RepositoryID: nonEmptyStr(strings.TrimSpace(in.RepositoryID), nonEmptyStr(dep.RepositoryID, strings.TrimSpace(fresh.RepositoryID))),
									RepoOrigin:   nonEmptyStr(strings.TrimSpace(in.RepoOrigin), dep.RepoOrigin),
									HeadCommit:   curHead,
									PublishedRef: publishedRef,
								})
								continue
							}
							// File was NOT modified in the current round (e.g. V3 only updated redelivery.txt).
							if in.ArtifactProofChecked && prevCommittedOrDeps && headPublished && curDescendsFromPrev && !unretSet[p] {
								upsertRemoteDep(domain.DeliveryRemoteDependency{
									Path:         p,
									RepositoryID: nonEmptyStr(strings.TrimSpace(in.RepositoryID), nonEmptyStr(dep.RepositoryID, strings.TrimSpace(fresh.RepositoryID))),
									RepoOrigin:   nonEmptyStr(strings.TrimSpace(in.RepoOrigin), dep.RepoOrigin),
									HeadCommit:   curHead,
									PublishedRef: publishedRef,
								})
								if prevUnresolved {
									newlyPublishedRemote = appendUniqueFold(newlyPublishedRemote, p)
								}
								continue
							}
							// Check whether the prior round's source commit is still live on the shared remote.
							depAlive := false
							depCommit := strings.TrimSpace(dep.HeadCommit)
							if depCommit != "" && !prevUnresolved {
								checked, present := verifyCommitExistsInBoundLocalRepo(tx, fresh, nonEmptyStr(dep.RepositoryID, nonEmptyStr(prevActiveCand.RepositoryID, fresh.RepositoryID)), nonEmptyStr(dep.RepoOrigin, prevActiveCand.RepoOrigin), depCommit)
								depAlive = (checked && present) || (!checked && prevActiveCand.ArtifactsComplete && prevActiveCand.OmittedFilesPublishedOnRemote)
							}
							upsertRemoteDep(dep)
							if !depAlive {
								stillMissing = append(stillMissing, p)
							}
						}
						if len(stillMissing) > 0 {
							addedMissing := 0
							for _, p := range stillMissing {
								if _, inCur := inFileByPath[p]; !inCur {
									addedMissing++
								}
							}
							artifactsTotal += addedMissing
							artifactsOmitted += addedMissing
							artifactsComplete = false
							omittedPublishedOnRemote = false
							unretrievableArtifacts = appendUniqueFold(unretrievableArtifacts, stillMissing...)
							if completenessReason == "" {
								if !in.ArtifactProofChecked {
									completenessReason = "legacy_companion_unverified"
								} else if prevCommittedOrDeps && curDescendsFromPrev {
									omittedCommittedInHead = true
									completenessReason = "unpushed_commit"
								} else {
									completenessReason = nonEmptyStr(prevActiveCand.ArtifactCompletenessReason, "uncommitted_files")
								}
							}
						} else if prevCommittedOrDeps && headPublished && curDescendsFromPrev && len(newlyPublishedRemote) > 0 {
							carriedPriorPublished = true
							addedPublished := 0
							for _, p := range newlyPublishedRemote {
								if _, inCur := inFileByPath[strings.TrimSpace(p)]; !inCur {
									addedPublished++
								}
							}
							if addedPublished > 0 {
								artifactsTotal += addedPublished
								artifactsOmitted += addedPublished
							}
							omittedCommittedInHead = true
							omittedPublishedOnRemote = true
						}
					}
				}

				gitFetchHint := ""
				if artifactsComplete {
					b := strings.TrimSpace(in.Branch)
					hintCommit := ""
					hintRef := ""
					if headPublished && curHead != "" {
						hintCommit = curHead
						hintRef = publishedRef
					} else if len(remoteDependencies) > 0 {
						for _, dep := range remoteDependencies {
							if dc := strings.TrimSpace(dep.HeadCommit); dc != "" {
								hintCommit = dc
								hintRef = strings.TrimSpace(dep.PublishedRef)
								break
							}
						}
					}
					if hintCommit != "" {
						if strings.HasPrefix(hintRef, "refs/tags/") {
							gitFetchHint = fmt.Sprintf("git fetch origin %s:%s && git checkout %s", hintRef, hintRef, hintCommit)
						} else if strings.HasPrefix(hintRef, "refs/heads/") {
							pubBranch := strings.TrimPrefix(hintRef, "refs/heads/")
							gitFetchHint = fmt.Sprintf("git fetch origin %s && git checkout %s", pubBranch, hintCommit)
						} else if b != "" && b != "HEAD" {
							gitFetchHint = fmt.Sprintf("git fetch origin %s && git checkout %s", b, hintCommit)
						} else {
							gitFetchHint = fmt.Sprintf("git fetch && git checkout %s", hintCommit)
						}
					} else if headPublished && b != "" && b != "HEAD" {
						gitFetchHint = fmt.Sprintf("git fetch && git checkout %s", b)
					}
				}
				evSummary := nonEmptyStr(in.Summary, "已由后台 Loop 验证完成")
				if repairedPriorDelivery {
					shortHead := curHead
					if len(shortHead) > 8 {
						shortHead = shortHead[:8]
					}
					evSummary += fmt.Sprintf("（已补推先前提交 %s 至共享仓库，先前未同步的 %d 个文件现已可通过 Git 完整获取）", shortHead, artifactsOmitted)
				} else if !artifactsComplete && (artifactsOmitted > 0 || len(unretrievableArtifacts) > 0) && !isSyntheticMetaOnly {
					evSummary += "（" + formatIncompleteArtifactsMessage(domain.DeliveryCandidate{
						ArtifactsDownloadable:       artifactsDownloadable,
						ArtifactsTotal:              artifactsTotal,
						ArtifactsOmittedCount:       artifactsOmitted,
						OmittedFilesCommittedInHead: omittedCommittedInHead,
						ArtifactCompletenessReason:  completenessReason,
						UnretrievableArtifacts:      unretrievableArtifacts,
						PatchDownloadURL:            patchDownloadURL,
						HeadCommit:                  curHead,
					}, "复核或签收") + "）"
				} else if artifactsOmitted > 0 && !isSyntheticMetaOnly {
					if patchDownloadURL != "" {
						evSummary += fmt.Sprintf("（验证证据齐全；单独上传 %d/%d 个改动文件，其余 %d 个已随完整变更补丁附带下载）", artifactsDownloadable, artifactsTotal, artifactsOmitted)
					} else if artifactsComplete && omittedPublishedOnRemote {
						shortHead := curHead
						if len(shortHead) > 8 {
							shortHead = shortHead[:8]
						}
						if carriedPriorPublished {
							evSummary += fmt.Sprintf("（验证证据齐全；先前未同步的 %d 个文件已随提交 %s 推送至共享仓库，可按精确提交通过 Git 获取）", artifactsOmitted, shortHead)
						} else {
							evSummary += fmt.Sprintf("（验证证据齐全；单独上传 %d/%d 个改动文件，其余 %d 个已核对推送至共享仓库提交 %s，可按精确提交通过 Git 获取）", artifactsDownloadable, artifactsTotal, artifactsOmitted, shortHead)
						}
					}
				}
				cand := domain.DeliveryCandidate{
					ID:                            "dc_" + uuid.NewString(),
					RequestID:                     candReqID,
					RecordedBy:                    actor,
					RunID:                         in.RunID,
					LeaseID:                       in.LeaseID,
					Round:                         round,
					EventID:                       in.EventID,
					RepositoryID:                  strings.TrimSpace(in.RepositoryID),
					RepoOrigin:                    strings.TrimSpace(in.RepoOrigin),
					WorktreeID:                    strings.TrimSpace(in.WorktreeID),
					Branch:                        strings.TrimSpace(in.Branch),
					ExpectedBranch:                strings.TrimSpace(in.ExpectedBranch),
					HeadCommit:                    curHead,
					AncestorCommits:               in.AncestorCommits,
					ContextVersion:                adoptedCV,
					DecisionRevision:              adoptedDecRev,
					HasDecisionRevision:           hasDecRev,
					DeliveryKind:                  deliveryKind,
					MissingFiles:                  missingFiles,
					ViolatingFiles:                violatingFiles,
					DeliverableIssues:             deliverableIssues,
					BaselineCommit:                baseRef,
					SourceKind:                    "loop_verified",
					EvidenceComplete:              evidenceComplete,
					ArtifactsComplete:             artifactsComplete,
					ArtifactsDownloadable:         artifactsDownloadable,
					ArtifactsTotal:                artifactsTotal,
					ArtifactsOmittedCount:         artifactsOmitted,
					OmittedFilesCommittedInHead:   omittedCommittedInHead,
					OmittedFilesPublishedOnRemote: omittedPublishedOnRemote,
					PublishedRef:                  publishedRef,
					ArtifactCompletenessReason:    completenessReason,
					RemoteArtifactPaths:           remoteArtifactPaths,
					RemoteDependencies:            remoteDependencies,
					UnretrievableArtifacts:        unretrievableArtifacts,
					PatchDownloadURL:              patchDownloadURL,
					PatchCoveredPaths:             patchCoveredPaths,
					PatchDeltaPaths:               patchDeltaPaths,
					PatchBaseCommit:               patchBaseCommit,
					GitFetchHint:                  gitFetchHint,
					Artifacts:                     candFiles,
					Checks:                        in.Checks,
					AppliedRules:                  rulesUsed,
					VersionLabel:          fmt.Sprintf("V%d", existingCount+1),
					CommitOrRef:           commitRef,
					TargetEnv:             targetEnv,
					RequiredTargetEnv:     reqEnv,
					VerificationStatus:    verStatus,
					EvidenceSummary:       evSummary,
					OwnerName: func() string {
						if sn := strings.TrimSpace(fresh.SignerName); sn != "" {
							return sn
						}
						if fresh.SignerUserID > 0 {
							if sn := strings.TrimSpace(h.lookupUserDisplayName(fresh.SignerUserID)); sn != "" {
								return sn
							}
						}
						return nonEmptyStr(fresh.CreatedBy, fresh.UpdatedBy)
					}(),
					SupersedesCandidateID: prevActiveCand.ID,
					CreatedBy:             nonEmptyStr(in.Tool, actor),
					CreatedAt:             time.Now().UTC(),
				}
				if provErr := h.deliveryProvenanceMismatchReason(tx, fresh, cand); provErr != "" {
					cand.DeliverableIssues = appendUniqueFold(cand.DeliverableIssues, provErr)
					cand.EvidenceComplete = false
					cand.VerificationStatus = domain.VerificationFailed
					evidenceComplete = false
				}
				roundStartMeta := ""
				if round > 0 {
					if scs, _ := tx.ListCollabCommandsByFilter(t.ID, nil, "start", round, 1); len(scs) > 0 {
						roundStartMeta = scs[0].MetaJSON
					}
				}
				if roundInstr := activeCycleReopenInstruction(tx, fresh, entries, round, roundStartMeta); isTestAdditionRequested(roundInstr) && !hasTestChangeOrCheck(in.Files, in.Checks) {
					cand.EvidenceSummary += "（待补项提示：本轮要求新增或补充测试，但回执未包含测试文件改动或通过的测试验证证据，请确认后再签收）"
				}
				summary := fmt.Sprintf("%s · %s · %s", cand.VersionLabel, cand.TargetEnv, cand.VerificationStatus)
				if err := appendDeliveryEntry(tx, domain.CollabEntry{
					ID:            cand.ID,
					TopicID:       t.ID,
					ParentEntryID: cand.SupersedesCandidateID,
					Kind:          domain.CollabEntryKindDeliveryCandidate,
					AuthorName:    cand.CreatedBy,
					CommitSHA:     cand.CommitOrRef,
					Summary:       summary,
					BodyMarkdown:  fmt.Sprintf("### %s\n\n版本：%s\n\n%s", summary, cand.CommitOrRef, cand.EvidenceSummary),
				}, cand); err != nil {
					return err
				}
				if prevActive != nil {
					prevActiveCand.InvalidatedByCandidateID = cand.ID
					prevActiveCand.InvalidationReason = fmt.Sprintf("已被 %s 替换", cand.VersionLabel)
					if raw, mErr := json.Marshal(prevActiveCand); mErr == nil {
						prevActive.MetaJSON = string(raw)
						_, _ = tx.UpdateCollabEntry(*prevActive)
					}
				}
				createdCandidate = &cand
				reqDrift := requirementDriftReason(fresh, entries, cand)
				if reqDrift != "" {
					// Requirements changed while this round was running; preserve old artifact as history
					// and automatically queue a single idempotent re-verification/rework against the latest version.
					curFormalRev, _ := formalDecisionRevision(entries)
					reverifyReqID := fmt.Sprintf("reverify:%s:cv%d:dr%d", cand.ID, max(1, fresh.ContextVersion), curFormalRev)
					if fresh.ExecutorDeviceID != "" {
						if _, dup, _ := tx.FindCollabCommandByRequest(t.ID, reverifyReqID); !dup {
							reverifyExtra := activeCycleReopenInstruction(tx, fresh, entries, round, roundStartMeta)
							frozenNext, budgetErr := h.validateMandatoryRulesForCommand(fresh, entries, sourcesForCheck, reverifyExtra, "")
							cmdMetaMap := map[string]any{
								"contextVersion":      frozenNext.ContextVersion,
								"decisionRevision":    frozenNext.DecisionRevision,
								"hasDecisionRevision": true,
								"ruleRefs":            frozenNext.Rules,
								"rulesMarkdown":       frozenNext.RulesMarkdown,
								"hasRules":            true,
								"basePromptMarkdown":  frozenNext.BasePromptMarkdown,
								"verifyCmd":           fresh.VerifyCmd,
								"hasVerifyCmd":        true,
								"maxAttempts":         fresh.MaxAttempts,
								"maxDurationSec":      fresh.MaxDurationSec,
								"repositoryId":        fresh.RepositoryID,
								"baseBranch":          fresh.BaseBranch,
								"headCommitSha":       fresh.HeadCommitSHA,
								"boundWorkspaceId":    fresh.BoundWorkspaceID,
								"reverifyFor":         cand.ID,
							}
							if reverifyExtra != "" {
								cmdMetaMap["reopenReason"] = reverifyExtra
								cmdMetaMap["round"] = round
							}
							applyContractMeta(cmdMetaMap, frozenNext.DeliverableContract)
							cmdMeta, _ := json.Marshal(cmdMetaMap)
							reverifyPrompt := fmt.Sprintf("上一轮（%s）按旧要求生成，执行期间需求已更新（%s）。请先按最新要求与验证条件核对现有成果；若未满足请继续修改并重新验证。", cand.VersionLabel, reqDrift)
							reverifyStatus := "queued"
							reverifyReject := ""
							if budgetErr != nil {
								reverifyStatus = "waiting_rule_fix"
								reverifyReject = waitingRuleFixReason("continue", budgetErr.message)
								run.Status = "waiting_rule_fix"
								run.Verdict = "waiting_rule_fix"
								run.LastError = reverifyReject
								_, _ = tx.UpdateCollabDispatchRun(run)
							}
							_, _ = tx.CreateCollabCommand(domain.CollabCommand{
								ID:              "cmd_" + uuid.NewString(),
								TopicID:         t.ID,
								RequestID:       reverifyReqID,
								Kind:            "continue",
								Status:          reverifyStatus,
								RejectReason:    reverifyReject,
								TargetDeviceID:  fresh.ExecutorDeviceID,
								TargetRunID:     run.ID,
								TargetRound:     round,
								CandidateID:     cand.ID,
								ParentEntryID:   cand.ID,
								Tool:            nonEmptyStr(fresh.ExecutorTool, nonEmptyStr(in.Tool, "codex")),
								PayloadMarkdown: reverifyPrompt,
								MetaJSON:        string(cmdMeta),
								CreatedBy:       "system",
							})
						}
					}
					nextIssueStatus = "in_progress"
				} else if evidenceComplete {
					notifyKey = "cand:" + in.EventID
					notifyType = "ready_for_acceptance"
					notifyMsg = fmt.Sprintf("【待验收】%s — %s 已就绪（%s）。", fresh.Title, cand.VersionLabel, cand.EvidenceSummary)
					nextIssueStatus = "in_review"
				} else {
					notifyKey = "incomplete:" + in.EventID
					notifyType = "waiting"
					notifyMsg = fmt.Sprintf("【证据待补齐】%s — %s 缺少%s，暂不能验收。", fresh.Title, cand.VersionLabel, strings.Join(missingLoopEvidence(cand), "、"))
					nextIssueStatus = "in_progress"
				}
			}
			if createdCandidate != nil {
				run.CandidateID = createdCandidate.ID
			}
		}

		envBlockedEvt := isStrictEnvBlockedLoopEvent(in, normStatus)
		if envBlockedEvt {
			normStatus = "env_blocked"
			verdict = "env_blocked"
		}
		if normStatus == "running" || (in.Kind == "outcome" && normStatus != "failed" && normStatus != "cancelled") || normStatus == "cancelled" {
			updateEnvBlockEntriesStatus(tx, entries, round, "resolved")
		}
		// Environment / CLI init failure -> route strictly to executor/device owner (NEVER business initiator!).
		if envBlockedEvt {
			ownerUID, ownerName, devLabel := h.resolveEnvBlockOwner(tx, fresh, nonEmptyStr(in.DeviceID, fresh.ExecutorDeviceID), in.DeviceName)
			summaryText := nonEmptyStr(strings.TrimSpace(in.Summary), nonEmptyStr(strings.TrimSpace(in.Error), "执行环境初始化失败，请检查本机环境后重新检查并继续"))
			diagText := nonEmptyStr(strings.TrimSpace(in.Diagnostic), strings.TrimSpace(in.Error))
			run.Status = "env_blocked"
			run.Verdict = "env_blocked"
			run.Summary = summaryText
			run.LastError = summaryText
			if !entryExists {
				blk := CollabEnvBlock{
					EventID:     in.EventID,
					RunID:       in.RunID,
					Round:       round,
					Attempt:     in.Attempt,
					Reason:      nonEmptyStr(strings.TrimSpace(in.Reason), "env_blocked"),
					ErrorClass:  strings.TrimSpace(in.ErrorClass),
					Summary:     summaryText,
					Diagnostic:  diagText,
					DeviceID:    nonEmptyStr(in.DeviceID, fresh.ExecutorDeviceID),
					DeviceName:  devLabel,
					Tool:        nonEmptyStr(in.Tool, fresh.ExecutorTool),
					OwnerUserID: ownerUID,
					OwnerName:   ownerName,
					Status:      "open",
					CreatedAt:   time.Now().UTC().Format(time.RFC3339),
				}
				metaObj := map[string]any{
					"kind":        "env_blocked",
					"eventId":     blk.EventID,
					"runId":       blk.RunID,
					"round":       blk.Round,
					"attempt":     blk.Attempt,
					"reason":      blk.Reason,
					"errorClass":  blk.ErrorClass,
					"summary":     blk.Summary,
					"diagnostic":  blk.Diagnostic,
					"deviceId":    blk.DeviceID,
					"deviceName":  blk.DeviceName,
					"tool":        blk.Tool,
					"ownerUserId": blk.OwnerUserID,
					"ownerName":   blk.OwnerName,
					"status":      blk.Status,
					"createdAt":   blk.CreatedAt,
				}
				rawMeta, _ := json.Marshal(metaObj)
				body := summaryText
				if diagText != "" {
					body += "\n\n```\n" + diagText + "\n```"
				}
				if _, err := tx.CreateCollabEntry(domain.CollabEntry{
					ID:           "ce_" + uuid.NewString(),
					TopicID:      t.ID,
					Kind:         "orchestrator_note",
					AuthorKind:   "system",
					AuthorName:   "执行环境诊断",
					AgentName:    nonEmptyStr(in.Tool, fresh.ExecutorTool),
					Summary:      summaryText,
					BodyMarkdown: body,
					MetaJSON:     string(rawMeta),
					Items:        []domain.CollabAuditItem{},
				}); err != nil {
					return err
				}
			}
			notifyKey = "env:" + in.EventID
			notifyType = "env_blocked"
			notifyMsg = fmt.Sprintf("【执行环境受阻】%s — %s（请 %s 检查并恢复后继续）", fresh.Title, summaryText, nonEmptyStr(ownerName, "执行负责人"))
			nextIssueStatus = "blocked"
		}

		// Blocking question -> structured CollabBlockingQuestion entry (skipped for strict env_blocked events).
		if !envBlockedEvt && in.Question != "" && (in.Kind == "question" || normStatus == "waiting_human") && normStatus != "cancelled" {
			qid := nonEmptyStr(strings.TrimSpace(in.QuestionID), "q_"+in.EventID)
			promptText := strings.TrimSpace(in.Question)
			qExists := false
			for _, e := range entries {
				if e.Stance != "question" || strings.TrimSpace(e.MetaJSON) == "" {
					continue
				}
				var existing domain.CollabBlockingQuestion
				if json.Unmarshal([]byte(e.MetaJSON), &existing) != nil || existing.QuestionID != qid {
					continue
				}
				if existing.Status == "resolved" && existing.Prompt != "" && existing.Prompt != promptText && existing.EventID != in.EventID {
					// Defense against legacy clients reusing a resolved questionId for a brand-new question.
					qid = qid + "_" + in.EventID
					break
				}
				qExists = true
				break
			}
			if !qExists {
				qAssignee := nonEmptyStr(strings.TrimSpace(in.Assignee), nonEmptyStr(fresh.UpdatedBy, fresh.CreatedBy))
				qAssigneeUID := lookupUserIDByNameIn(tx, qAssignee)
				var allowedUIDs []int64
				if isEnvBlockedReason(in.Reason) || strings.EqualFold(strings.TrimSpace(in.FailureKind), "env_blocked") {
					ownerUID, ownerName, _ := h.resolveEnvBlockOwner(tx, fresh, nonEmptyStr(in.DeviceID, fresh.ExecutorDeviceID), in.DeviceName)
					if ownerName != "" {
						qAssignee = ownerName
					}
					if ownerUID > 0 {
						qAssigneeUID = ownerUID
						allowedUIDs = []int64{ownerUID}
					}
				}
				q := domain.CollabBlockingQuestion{
					EventID:             in.EventID,
					QuestionID:          qid,
					RunID:               in.RunID,
					LeaseID:             in.LeaseID,
					Round:               round,
					ContextVersion:      in.ContextVersion,
					DecisionRevision:    in.DecisionRevision,
					HasDecisionRevision: in.HasDecisionRevision,
					Reason:              nonEmptyStr(in.Reason, "decision_required"),
					WorkspaceDigest:     strings.TrimSpace(in.WorkspaceDigest),
					BusinessTreeSHA:     strings.TrimSpace(in.BusinessTreeSHA),
					ChangedFiles:        nonNilStrings(in.ChangedFiles),
					Prompt:              strings.TrimSpace(in.Question),
					Options:        in.Options,
					Impact:         strings.TrimSpace(in.Impact),
					Assignee:       qAssignee,
					AssigneeUserID: qAssigneeUID,
					AllowedUserIDs: allowedUIDs,
					Status:         "open",
				}
				raw, _ := json.Marshal(q)
				if _, err := tx.CreateCollabEntry(domain.CollabEntry{
					ID:           "ce_" + uuid.NewString(),
					TopicID:      t.ID,
					Kind:         "comment",
					Stance:       "question",
					AuthorKind:   "ai",
					AuthorName:   nonEmptyStr(in.Tool, "agent"),
					AgentName:    in.Tool,
					Summary:      q.Prompt,
					BodyMarkdown: q.Prompt,
					MetaJSON:     string(raw),
					Items:        []domain.CollabAuditItem{},
				}); err != nil {
					return err
				}
				notifyKey = "q:" + qid
				notifyType = "waiting"
				notifyMsg = fmt.Sprintf("【需要确认】%s — %s（负责人：%s）", fresh.Title, q.Prompt, q.Assignee)
				nextIssueStatus = "blocked"
			}
		}

		if normStatus == "cancelled" {
			closeBlockingQuestionsForCancel(tx, entries, round)
			cancelPendingReplyCommands(tx, t.ID, round)
			canceller := formatCancellerLabel(actor, in.DeviceName)
			cancelSummary := fmt.Sprintf("已由 %s 取消第 %d 轮任务；如需继续请重新开始。", canceller, round)
			run.Summary = cancelSummary
			if !entryExists {
				metaRaw, _ := json.Marshal(map[string]any{
					"eventId":     in.EventID,
					"cancelledBy": actor,
					"deviceName":  in.DeviceName,
					"round":       round,
					"reason":      nonEmptyStr(in.Reason, "cancelled"),
				})
				_, _ = tx.CreateCollabEntry(domain.CollabEntry{
					ID:           "ce_" + uuid.NewString(),
					TopicID:      t.ID,
					Kind:         "orchestrator_note",
					AuthorKind:   "ai",
					AuthorName:   nonEmptyStr(canceller, "system"),
					Summary:      cancelSummary,
					BodyMarkdown: nonEmptyStr(strings.TrimSpace(in.Summary), cancelSummary),
					MetaJSON:     string(metaRaw),
					Items:        []domain.CollabAuditItem{},
				})
			}
			notifyKey = "cancel:" + in.EventID
			notifyType = "cancelled"
			notifyMsg = fmt.Sprintf("【任务已取消】%s — %s", fresh.Title, cancelSummary)
			nextIssueStatus = "cancelled"
		}
		if normStatus == "failed" {
			notifyKey = "fail:" + in.EventID
			notifyType = "failed"
			notifyMsg = fmt.Sprintf("【执行失败】%s — %s", fresh.Title, nonEmptyStr(in.Error, in.Summary))
			nextIssueStatus = "blocked"
			if staleCmds, cErr := tx.ListCollabCommandsByFilter(t.ID, []string{"claimed"}, "", 0, 50); cErr == nil {
				for _, cm := range staleCmds {
					if cm.Kind != "cancel" && (cm.TargetRound == 0 || cm.TargetRound <= run.Round) {
						cm.Status = "rejected"
						cm.RejectReason = nonEmptyStr(strings.TrimSpace(in.Error), "执行失败")
						_, _ = tx.UpdateCollabCommand(cm)
					}
				}
			}
		}
		if normStatus == "running" {
			nextIssueStatus = "in_progress"
		}

		run, err = tx.UpdateCollabDispatchRun(run)
		if err != nil {
			return err
		}
		if run.ID != "" {
			fresh.ActiveRunID = run.ID
		}
		_ = tx.SaveCollabTopicMetadata(fresh)
		updatedRun = run
		updatedTopic = fresh
		return nil
	})
	if err != nil {
		writeDeliveryResult(c, nil, err)
		return
	}
	if ignoredReason != "" {
		c.JSON(200, gin.H{"ok": true, "ignored": true, "reason": ignoredReason})
		return
	}
	if nextIssueStatus != "" && updatedTopic.Status != "resolved" {
		h.updateLinkedIssueStatus(updatedTopic, nextIssueStatus)
	}
	defaultEventHub.publish("collab_changed", updatedTopic.ProjectID, updatedTopic.ID)
	notified, notifConfigured := 0, h.hasNotificationChannel(updatedTopic.ProjectID)
	if notifyKey != "" {
		notifyMetaJSON := ""
		if notifyType == "ready_for_acceptance" && createdCandidate != nil {
			if rawMeta, mErr := json.Marshal(struct {
				CandidateID       string `json:"candidateId,omitempty"`
				EventID           string `json:"eventId,omitempty"`
				Round             int    `json:"round,omitempty"`
				Stage             string `json:"stage,omitempty"`
				TargetEnv         string `json:"targetEnv,omitempty"`
				RequiredTargetEnv string `json:"requiredTargetEnv,omitempty"`
			}{
				CandidateID:       createdCandidate.ID,
				EventID:           in.EventID,
				Round:             createdCandidate.Round,
				Stage:             createdCandidate.VersionLabel,
				TargetEnv:         createdCandidate.TargetEnv,
				RequiredTargetEnv: createdCandidate.RequiredTargetEnv,
			}); mErr == nil {
				notifyMetaJSON = string(rawMeta)
			}
		}
		notified, notifConfigured = h.enqueueCollabNotificationWithMeta(updatedTopic, notifyKey, notifyType, notifyMsg, notifyMetaJSON)
	}
	c.JSON(200, gin.H{
		"ok":                     true,
		"run":                    updatedRun,
		"candidate":              createdCandidate,
		"notificationsQueued":    notified,
		"notificationConfigured": notifConfigured,
	})
}

// GET /api/collab/topics/:id/rules
func (h *collabHandlers) listTopicRules(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	rules, conflicts, omittedMandatory, truncatedMandatory := h.resolveEffectiveRulesDetailed(t, c.Query("q"), 10)
	resp := gin.H{"ok": true, "rules": rules, "conflicts": conflicts}
	if len(omittedMandatory) > 0 {
		resp["omittedMandatoryRules"] = omittedMandatory
	}
	if len(truncatedMandatory) > 0 {
		resp["truncatedMandatoryRules"] = truncatedMandatory
	}
	c.JSON(200, resp)
}

// POST /api/collab/topics/:id/rules/promote
// Promotes a saved decision or acceptance receipt into the scoped shared KB.
// Never promotes an unsaved editor draft.
func (h *collabHandlers) promoteTopicRule(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	var in struct {
		SourceEntryID   string `json:"sourceEntryId"`
		Scope           string `json:"scope"` // project | org
		Title           string `json:"title"`
		Content         string `json:"content"`
		AcceptanceCheck string `json:"acceptanceCheck"`
		Mandatory       bool   `json:"mandatory"`
		ExpiresAt       string `json:"expiresAt"`
		Approve         *bool  `json:"approve"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		collabError(c, 400, err)
		return
	}
	scope := strings.ToLower(strings.TrimSpace(in.Scope))
	if scope == "" {
		scope = "project"
	}
	if scope != "project" && scope != "org" {
		collabError(c, 400, errors.New("scope must be project or org"))
		return
	}
	if scope == "project" && strings.TrimSpace(t.ProjectID) == "" {
		collabError(c, 400, errors.New("未归属项目的历史议题不能直接固化为项目规则"))
		return
	}
	if scope == "org" && !h.isOrgOrPlatformAdmin(c, t.ProjectID) {
		collabError(c, 403, errors.New("只有组织管理员或平台管理员可以批准组织级规则"))
		return
	}
	entries, err := h.repo.ListCollabEntries(t.ID)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	isReturnedReceipt := func(e domain.CollabEntry) bool {
		if e.Kind != domain.CollabEntryKindAcceptanceReceipt || strings.TrimSpace(e.MetaJSON) == "" {
			return false
		}
		var rec domain.AcceptanceReceipt
		return json.Unmarshal([]byte(e.MetaJSON), &rec) == nil && rec.Stage == domain.AcceptanceStageReturned
	}
	acceptanceBusinessNote := func(e domain.CollabEntry) string {
		if e.Kind != domain.CollabEntryKindAcceptanceReceipt || strings.TrimSpace(e.MetaJSON) == "" {
			return ""
		}
		var rec domain.AcceptanceReceipt
		if json.Unmarshal([]byte(e.MetaJSON), &rec) != nil || rec.Stage == domain.AcceptanceStageReturned {
			return ""
		}
		note := strings.TrimSpace(rec.Note)
		if note == "" {
			return ""
		}
		lower := strings.ToLower(note)
		switch lower {
		case "ok", "lgtm", "pass", "passed", "approved", "confirm", "confirmed", "done", "yes",
			"通过", "确认", "确认完成", "同意", "已验收", "验收通过", "没问题", "可以", "好的", "完成",
			"business_accepted", "tech_ready":
			return ""
		}
		if strings.HasPrefix(lower, "business_accepted") || strings.HasPrefix(lower, "tech_ready") {
			return ""
		}
		if len([]rune(note)) < 4 {
			return ""
		}
		return note
	}
	customContent := strings.TrimSpace(in.Content)
	isValidAcceptedReceipt := func(e domain.CollabEntry) bool {
		if e.Kind != domain.CollabEntryKindAcceptanceReceipt || strings.TrimSpace(e.MetaJSON) == "" {
			return false
		}
		var rec domain.AcceptanceReceipt
		return json.Unmarshal([]byte(e.MetaJSON), &rec) == nil && rec.Stage != domain.AcceptanceStageReturned
	}
	var src *domain.CollabEntry
	if id := strings.TrimSpace(in.SourceEntryID); id != "" {
		for i := range entries {
			if entries[i].ID == id {
				src = &entries[i]
				break
			}
		}
		if src == nil {
			collabError(c, 404, errors.New("未找到指定的来源条目，不能固化未保存草稿"))
			return
		}
		if src.Stance != "decision" && src.Kind != domain.CollabEntryKindAcceptanceReceipt {
			collabError(c, 400, errors.New("只能从已保存的正式决议或包含业务结论的验收记录固化为可复用规则"))
			return
		}
		if isReturnedReceipt(*src) {
			collabError(c, 400, errors.New("已退回的交付记录不能当成已验收结论固化为团队规则"))
			return
		}
		if src.Kind == domain.CollabEntryKindAcceptanceReceipt && acceptanceBusinessNote(*src) == "" && customContent == "" {
			collabError(c, 400, errors.New("普通签收凭条仅记录版本与签收人，不包含可复用的业务规则；请选择具体的正式决议"))
			return
		}
	} else {
		// Priority 1: latest formal decision (never pick single-task blocking replies or boilerplate receipts over it).
		for i := len(entries) - 1; i >= 0; i-- {
			if entries[i].Stance == "decision" && !isSingleTaskDecisionEntry(entries[i]) && strings.TrimSpace(nonEmptyStr(entries[i].BodyMarkdown, entries[i].Summary)) != "" {
				src = &entries[i]
				break
			}
		}
		// Priority 2: latest non-returned acceptance receipt carrying a substantive business note.
		if src == nil {
			for i := len(entries) - 1; i >= 0; i-- {
				if acceptanceBusinessNote(entries[i]) != "" {
					src = &entries[i]
					break
				}
			}
		}
		// Priority 3: when caller supplies explicit curated rule content, allow any non-returned acceptance receipt
		// (e.g., signed-off delivery whose receipt note was brief like "同意上线") without requiring a post-signoff
		// decision entry that would invalidate completed formal reviews.
		if src == nil && customContent != "" {
			for i := len(entries) - 1; i >= 0; i-- {
				if isValidAcceptedReceipt(entries[i]) {
					src = &entries[i]
					break
				}
			}
		}
		if src == nil {
			collabError(c, 400, errors.New("当前议题尚无包含业务规则的正式决议，普通签收凭条与草稿不能直接固化"))
			return
		}
	}
	content := customContent
	if content == "" {
		content = strings.TrimSpace(nonEmptyStr(src.BodyMarkdown, src.Summary))
		if src.Kind == domain.CollabEntryKindAcceptanceReceipt {
			content = acceptanceBusinessNote(*src)
		}
	}
	if content == "" {
		collabError(c, 400, errors.New("来源决议内容为空"))
		return
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		if src.Kind == domain.CollabEntryKindAcceptanceReceipt {
			title = truncateText(content, 48)
		} else {
			title = nonEmptyStr(strings.TrimSpace(src.Summary), truncateText(content, 48))
		}
	}
	sourceKind := "decision"
	if src.Kind == domain.CollabEntryKindAcceptanceReceipt {
		sourceKind = "acceptance"
	}
	actor := h.actor(c)
	tid := defaultTenantStore.projectTenant(t.ProjectID)
	projName := ""
	if p, found := h.repo.Project(t.ProjectID); found {
		projName = p.Name
	}
	approve := false
	if in.Approve != nil {
		approve = *in.Approve
	}
	if approve && scope == "org" && !h.isOrgOrPlatformAdmin(c, t.ProjectID) {
		approve = false
	}
	approvalStatus := "draft"
	verified := false
	approvedBy, approvedAt := "", ""
	if approve {
		approvalStatus = "approved"
		verified = true
		approvedBy = actor
		approvedAt = time.Now().UTC().Format(time.RFC3339)
	}
	item, err := defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID:          tid,
		Title:             title,
		Summary:           truncateText(content, 160),
		Content:           content,
		SourceType:        "collab_rule",
		SourceProjectID:   t.ProjectID,
		SourceProjectName: projName,
		SourceTopicID:     t.ID,
		SourceEntryID:     src.ID,
		SourceKind:        sourceKind,
		Scope:             scope,
		AcceptanceCheck:   strings.TrimSpace(in.AcceptanceCheck),
		Mandatory:         in.Mandatory,
		ExpiresAt:         strings.TrimSpace(in.ExpiresAt),
		ApprovalStatus:    approvalStatus,
		VerifiedByHuman:   verified,
		VerifiedBy:        approvedBy,
		ApprovedBy:        approvedBy,
		ApprovedAt:        approvedAt,
		Tags:              []string{"collab-rule", scope, t.ID},
		Author:            actor,
		DedupKey:          fmt.Sprintf("%s:%s:%s:%s", t.ProjectID, scope, t.ID, src.ID),
	})
	if err != nil {
		collabError(c, 500, err)
		return
	}
	c.JSON(201, gin.H{"ok": true, "item": item})
}

func findPendingReplyOrContinue(cmds []domain.CollabCommand, activeRound int) *domain.CollabCommand {
	for i := len(cmds) - 1; i >= 0; i-- {
		cm := cmds[i]
		if cm.Kind != "reply" && cm.Kind != "continue" {
			continue
		}
		if cm.Status != "queued" && cm.Status != "claimed" && cm.Status != "awaiting_stop" && cm.Status != "waiting_rule_fix" && cm.Status != "waiting_catalog" {
			continue
		}
		if cm.Kind == "reply" && cm.TargetRound > 0 && activeRound > 0 && cm.TargetRound != activeRound {
			continue
		}
		cp := cm
		return &cp
	}
	return nil
}

type collabTakeoverRequest struct {
	ID                     string                      `json:"id"`
	RequestID              string                      `json:"requestId"`
	AcceptRequestID        string                      `json:"acceptRequestId,omitempty"`
	Status                 string                      `json:"status"` // open | accepted | cancelled
	RequestedBy            string                      `json:"requestedBy"`
	RequestedByUserID      int64                       `json:"requestedByUserId"`
	AssigneeUserID         int64                       `json:"assigneeUserId"` // 0 = project owner / duty writer
	AssigneeName           string                      `json:"assigneeName"`
	Note                   string                      `json:"note,omitempty"`
	TaskRequirement        string                      `json:"taskRequirement,omitempty"`
	PrivateNote            string                      `json:"privateNote,omitempty"`
	RequestedTool          string                      `json:"requestedTool,omitempty"`
	ToolExplicit           bool                        `json:"toolExplicit,omitempty"`
	CreatedAt              string                      `json:"createdAt"`
	AcceptedBy             string                      `json:"acceptedBy,omitempty"`
	AcceptedByUserID       int64                       `json:"acceptedByUserId,omitempty"`
	AcceptedDeviceID       string                      `json:"acceptedDeviceId,omitempty"`
	AcceptedAt             string                      `json:"acceptedAt,omitempty"`
	RunID                  string                      `json:"runId,omitempty"`
	HasDeliverableContract bool                        `json:"hasDeliverableContract,omitempty"`
	DeliverableContract    *domain.DeliverableContract `json:"deliverableContract,omitempty"`
	BaseContractKey        string                      `json:"baseContractKey,omitempty"`
	HasExpectedFiles       bool                        `json:"hasExpectedFiles,omitempty"`
	ExpectedFiles          []string                    `json:"expectedFiles,omitempty"`
	ContextVersion         int                         `json:"contextVersion,omitempty"`
}

type collabTakeoverCandidate struct {
	UserID          int64  `json:"userId"`
	Name            string `json:"name"`
	LoginName       string `json:"loginName,omitempty"`
	IsOwner         bool   `json:"isOwner,omitempty"`
	HasOnlineDevice bool   `json:"hasOnlineDevice,omitempty"`
}

func latestTakeoverRequest(entries []domain.CollabEntry) (*domain.CollabEntry, *collabTakeoverRequest) {
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Kind != "takeover_request" || strings.TrimSpace(entries[i].MetaJSON) == "" {
			continue
		}
		var req collabTakeoverRequest
		if json.Unmarshal([]byte(entries[i].MetaJSON), &req) == nil && req.ID != "" {
			eCopy := entries[i]
			return &eCopy, &req
		}
	}
	return nil, nil
}

func closeOpenTakeoverOnDispatchLocked(tx *repo.Store, entries []domain.CollabEntry, actor string, actorUID int64, deviceID, runID, acceptReqID string) string {
	entry, req := latestTakeoverRequest(entries)
	if entry == nil || req == nil || req.Status != "open" {
		return ""
	}
	if strings.TrimSpace(req.PrivateNote) != "" {
		_, _ = tx.UpsertCollabPrivateNote(domain.CollabPrivateNote{
			ID:              "cpn_" + uuid.NewString(),
			TopicID:         entry.TopicID,
			RequestID:       req.ID,
			SenderUserID:    req.RequestedByUserID,
			RecipientUserID: req.AssigneeUserID,
			Body:            strings.TrimSpace(req.PrivateNote),
		})
		req.PrivateNote = ""
	}
	if req.AssigneeUserID == 0 && actorUID > 0 {
		if existingNote := resolveTakeoverPrivateNote(tx, req); existingNote != "" {
			_, _ = tx.UpsertCollabPrivateNote(domain.CollabPrivateNote{
				ID:              "cpn_" + uuid.NewString(),
				TopicID:         entry.TopicID,
				RequestID:       req.ID,
				SenderUserID:    req.RequestedByUserID,
				RecipientUserID: actorUID,
				Body:            existingNote,
			})
		}
	}
	entry.BodyMarkdown = stripLegacyPrivateNoteBody(entry.BodyMarkdown)
	req.Status = "accepted"
	req.AcceptedBy = actor
	req.AcceptedByUserID = actorUID
	req.AcceptedDeviceID = deviceID
	req.AcceptedAt = time.Now().UTC().Format(time.RFC3339)
	req.AcceptRequestID = acceptReqID
	req.RunID = runID
	if raw, err := json.Marshal(req); err == nil {
		entry.MetaJSON = string(raw)
		_, _ = tx.UpdateCollabEntry(*entry)
	}
	return req.ID
}

func (h *collabHandlers) projectTakeoverCandidates(c *gin.Context, t domain.CollabTopic, tool string) []collabTakeoverCandidate {
	out := []collabTakeoverCandidate{}
	if h.repo == nil || strings.TrimSpace(t.ProjectID) == "" {
		return out
	}
	proj, found := h.repo.Project(t.ProjectID)
	if !found {
		return out
	}
	actorUID := int64(0)
	if c != nil {
		actorUID = h.actorUserID(c)
	}
	onlineByUser := map[int64]bool{}
	if allDevs, err := h.repo.ListCollabDevices(); err == nil {
		for _, dev := range allDevs {
			if dev.Status == "online" && dev.OwnerUserID > 0 && deviceSupportsTool(dev, tool) {
				onlineByUser[dev.OwnerUserID] = true
			}
		}
	}
	seen := map[int64]bool{}
	add := func(uid int64, isOwner bool) {
		if uid <= 0 || uid == actorUID || seen[uid] {
			return
		}
		seen[uid] = true
		u, ok := h.repo.User(uid)
		name := fmt.Sprintf("成员#%d", uid)
		login := ""
		if ok {
			name = nonEmptyStr(strings.TrimSpace(u.ChineseName), strings.TrimSpace(u.LoginName))
			if name == "" {
				name = fmt.Sprintf("成员#%d", uid)
			}
			login = strings.TrimSpace(u.LoginName)
		}
		out = append(out, collabTakeoverCandidate{
			UserID:          uid,
			Name:            name,
			LoginName:       login,
			IsOwner:         isOwner,
			HasOnlineDevice: onlineByUser[uid],
		})
	}
	if proj.OwnerID > 0 {
		add(proj.OwnerID, true)
	}
	for _, m := range proj.Members {
		if strings.EqualFold(strings.TrimSpace(m.Role), "viewer") {
			continue
		}
		add(m.UserID, m.UserID == proj.OwnerID)
	}
	slices.SortFunc(out, func(a, b collabTakeoverCandidate) int {
		if a.IsOwner != b.IsOwner {
			if a.IsOwner {
				return -1
			}
			return 1
		}
		if a.HasOnlineDevice != b.HasOnlineDevice {
			if a.HasOnlineDevice {
				return -1
			}
			return 1
		}
		if a.UserID < b.UserID {
			return -1
		}
		if a.UserID > b.UserID {
			return 1
		}
		return 0
	})
	return out
}

type requestTakeoverInput struct {
	RequestID       string `json:"requestId"`
	AssigneeUserID  int64  `json:"assigneeUserId"`
	OpenToTeam      bool   `json:"openToTeam"`
	Note            string `json:"note"`
	TaskRequirement string `json:"taskRequirement"`
	PrivateNote     string `json:"privateNote"`
	HandoffMessage  string `json:"handoffMessage"`
	NoteIsPrivate   bool   `json:"noteIsPrivate"`
	RequestedTool   string `json:"requestedTool"`
	Tool            string `json:"tool"`
	ToolExplicit    bool   `json:"toolExplicit"`
}

// POST /api/collab/topics/:id/request-takeover
// Allows a browser-only project writer without an authorized device to request
// a colleague or the project owner/duty writer to take over, without exposing
// or auto-triggering anyone's private device.
func (h *collabHandlers) requestTakeover(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	var in requestTakeoverInput
	if err := c.ShouldBindJSON(&in); err != nil {
		collabError(c, 400, err)
		return
	}
	h.requestTakeoverTopic(c, t, in)
}

func (h *collabHandlers) requestTakeoverTopic(c *gin.Context, t domain.CollabTopic, in requestTakeoverInput) {
	if !validCollabInput(c, in.Note) || !validCollabInput(c, in.TaskRequirement) || !validCollabInput(c, in.PrivateNote) || !validCollabInput(c, in.HandoffMessage) {
		return
	}
	reqTool := strings.ToLower(strings.TrimSpace(nonEmptyStr(in.RequestedTool, in.Tool)))
	if reqTool != "" && reqTool != "codex" && reqTool != "claude" {
		collabError(c, 400, errors.New("requestedTool must be codex or claude"))
		return
	}
	toolExplicit := in.ToolExplicit
	if !toolExplicit && strings.TrimSpace(in.RequestedTool) != "" {
		toolExplicit = true
	}
	if !toolExplicit {
		reqTool = ""
	}
	reqID := strings.TrimSpace(in.RequestID)
	if reqID == "" {
		reqID = "to_" + uuid.NewString()
	}
	actor := h.actor(c)
	actorUID := h.actorUserID(c)
	isOwnerOrAdmin := h.isProjectOwnerOrAdmin(c, t.ProjectID)
	assigneeUID := in.AssigneeUserID
	assigneeName := "项目负责人 / 值班人"
	if assigneeUID > 0 {
		if assigneeUID == actorUID && actorUID > 0 {
			collabError(c, 400, errors.New("不能把接手请求指派给自己"))
			return
		}
		if t.ProjectID != "" && authRequired() {
			allowed := h.projectMemberWrites(t.ProjectID, assigneeUID)
			if !allowed {
				if u, uOK := h.repo.User(assigneeUID); uOK && strings.TrimSpace(u.LoginName) != "" && h.repo.IsPlatformAdmin(u.LoginName) {
					allowed = true
				}
			}
			if !allowed {
				collabError(c, 403, errors.New("目标成员无权在该项目执行任务，请选择有写权限的成员或项目负责人"))
				return
			}
		}
		if u, uOK := h.repo.User(assigneeUID); uOK {
			assigneeName = nonEmptyStr(strings.TrimSpace(u.ChineseName), strings.TrimSpace(u.LoginName))
		}
		if assigneeName == "" {
			assigneeName = fmt.Sprintf("成员#%d", assigneeUID)
		}
	} else if in.OpenToTeam {
		assigneeUID = 0
		assigneeName = "项目值班人（任意有权限同事）"
	} else if t.ProjectID != "" {
		if proj, found := h.repo.Project(t.ProjectID); found && proj.OwnerID > 0 && proj.OwnerID != actorUID {
			assigneeUID = proj.OwnerID
			if u, uOK := h.repo.User(proj.OwnerID); uOK {
				assigneeName = nonEmptyStr(strings.TrimSpace(u.ChineseName), strings.TrimSpace(u.LoginName))
			}
			if assigneeName == "" {
				assigneeName = "项目负责人"
			}
		}
	}
	rawNote := strings.TrimSpace(in.Note)
	taskReq := strings.TrimSpace(in.TaskRequirement)
	if taskReq == "" && !in.NoteIsPrivate {
		taskReq = rawNote
	}
	privNote := nonEmptyStr(strings.TrimSpace(in.PrivateNote), strings.TrimSpace(in.HandoffMessage))
	if in.NoteIsPrivate && privNote == "" {
		privNote = rawNote
	}
	note := taskReq
	if !in.NoteIsPrivate {
		note = nonEmptyStr(rawNote, taskReq)
	}
	canHandoff := h.canHandoffTopic(c, t)
	var savedReq collabTakeoverRequest
	var savedPrivNote string
	var cancelledReqID string
	var updated domain.CollabTopic
	replay := false
	err := withCollabWrite(h.repo, t, func(tx *repo.Store, fresh domain.CollabTopic) error {
		if fresh.Status == "resolved" {
			return &deliveryError{status: 409, code: "topic_resolved", message: "该议题已验收完成，无需请求接手"}
		}
		if latest, rOK, _ := tx.LatestCollabDispatchRun(t.ID); rOK && isActiveCollabRun(latest.Status) {
			return &deliveryError{status: 409, code: "already_active", message: "当前议题已有进行中的执行，无需重复请求接手"}
		}
		entries, err := tx.ListCollabEntries(t.ID)
		if err != nil {
			return err
		}
		sources, _ := tx.ListCollabSources(t.ID)
		applyTakeoverContract := func(req *collabTakeoverRequest, baseEntries []domain.CollabEntry) error {
			if taskReq == "" {
				req.HasDeliverableContract = false
				req.DeliverableContract = nil
				req.BaseContractKey = ""
				req.HasExpectedFiles = false
				req.ExpectedFiles = nil
				return nil
			}
			baseContract := topicDeliverableContract(fresh, sources)
			prevContract, _ := effectiveTopicDeliverableContract(fresh, baseEntries, sources)
			directive := domain.ParseDeliverableDirective(taskReq, topicSourceExcludeNames(sources))
			if directive.Conflict != "" {
				return &deliveryError{status: 409, code: "deliverable_conflict", message: directive.Conflict}
			}
			nextContract := domain.ApplyDeliverableContract(prevContract, directive, "takeover_request", max(1, fresh.ContextVersion))
			if !domain.EqualDeliverableContracts(prevContract, nextContract) {
				if fresh.ContextVersion <= 0 {
					fresh.ContextVersion = 1
				}
				fresh.ContextVersion++
				nextContract.ContextVersion = fresh.ContextVersion
				if domain.VerifyCmdReferencesObsoleteTarget(fresh.VerifyCmd, prevContract.ExpectedFiles, nextContract.ExpectedFiles, directive) {
					fresh.VerifyCmd = ""
				}
				if sErr := tx.SaveCollabTopicMetadata(fresh); sErr != nil {
					return sErr
				}
				cp := nextContract
				req.HasDeliverableContract = true
				req.DeliverableContract = &cp
				req.BaseContractKey = baseContract.ContractKey()
				req.HasExpectedFiles = true
				req.ExpectedFiles = nonNilStrings(nextContract.ExpectedFiles)
				req.ContextVersion = fresh.ContextVersion
			}
			return nil
		}
		formatTakeoverBody := func() string {
			body := fmt.Sprintf("请求 **%s** 接手处理本议题。", assigneeName)
			if toolExplicit && reqTool != "" {
				toolLabel := "Codex"
				if reqTool == "claude" {
					toolLabel = "Claude Code"
				}
				body += "\n\n指定工具：" + toolLabel
			}
			if taskReq != "" {
				body += "\n\n补充任务要求（AI 执行与验收会带入）：" + taskReq
			}
			if strings.TrimSpace(fresh.AcceptanceCriteria) != "" {
				body += "\n\n验收条件：" + strings.TrimSpace(fresh.AcceptanceCriteria)
			}
			return body
		}
		if curEntry, curReq := latestTakeoverRequest(entries); curEntry != nil && curReq != nil && curReq.Status == "open" {
			canModify := !authRequired() || isOwnerOrAdmin || (actorUID > 0 && (curReq.RequestedByUserID == actorUID || curReq.AssigneeUserID == actorUID))
			curPriv := resolveTakeoverPrivateNote(tx, curReq)
			if curReq.RequestID == reqID {
				savedReq = *redactedTakeoverCopy(curReq)
				savedPrivNote = curPriv
				replay = true
				updated = fresh
				return nil
			}
			if curReq.AssigneeUserID == assigneeUID {
				if taskReq == curReq.TaskRequirement && privNote == curPriv && reqTool == curReq.RequestedTool && toolExplicit == curReq.ToolExplicit {
					savedReq = *redactedTakeoverCopy(curReq)
					savedPrivNote = curPriv
					replay = true
					updated = fresh
					return nil
				}
				if !canModify {
					return &deliveryError{status: 403, code: "takeover_assigned_to_other", message: fmt.Sprintf("该请求已指派给 %s，仅发起人、被指派人、项目负责人或管理员可修改", nonEmptyStr(curReq.AssigneeName, "同事"))}
				}
				curReq.Note = note
				curReq.TaskRequirement = taskReq
				curReq.PrivateNote = ""
				curReq.RequestedTool = reqTool
				curReq.ToolExplicit = toolExplicit
				if cErr := applyTakeoverContract(curReq, entries); cErr != nil {
					return cErr
				}
				if privNote != "" {
					if _, nErr := tx.UpsertCollabPrivateNote(domain.CollabPrivateNote{
						ID:              "cpn_" + uuid.NewString(),
						TopicID:         t.ID,
						RequestID:       curReq.ID,
						SenderUserID:    curReq.RequestedByUserID,
						RecipientUserID: curReq.AssigneeUserID,
						Body:            privNote,
					}); nErr != nil {
						return nErr
					}
					savedPrivNote = privNote
				} else {
					savedPrivNote = curPriv
				}
				raw, mErr := json.Marshal(curReq)
				if mErr != nil {
					return mErr
				}
				curEntry.MetaJSON = string(raw)
				curEntry.BodyMarkdown = formatTakeoverBody()
				if _, uErr := tx.UpdateCollabEntry(*curEntry); uErr != nil {
					return uErr
				}
				savedReq = *curReq
				replay = true
				updated = fresh
				return nil
			}
			if !canModify {
				return &deliveryError{status: 403, code: "takeover_assigned_to_other", message: fmt.Sprintf("该请求已指派给 %s，仅发起人、被指派人、项目负责人或管理员可改派", nonEmptyStr(curReq.AssigneeName, "同事"))}
			}
			// Preserve any legacy private note strictly for its original recipient before stripping entry metadata.
			if strings.TrimSpace(curReq.PrivateNote) != "" {
				_, _ = tx.UpsertCollabPrivateNote(domain.CollabPrivateNote{
					ID:              "cpn_" + uuid.NewString(),
					TopicID:         t.ID,
					RequestID:       curReq.ID,
					SenderUserID:    curReq.RequestedByUserID,
					RecipientUserID: curReq.AssigneeUserID,
					Body:            strings.TrimSpace(curReq.PrivateNote),
				})
				curReq.PrivateNote = ""
			}
			cancelledReqID = curReq.ID
			curReq.Status = "cancelled"
			if raw, mErr := json.Marshal(curReq); mErr == nil {
				curEntry.MetaJSON = string(raw)
				curEntry.BodyMarkdown = stripLegacyPrivateNoteBody(curEntry.BodyMarkdown)
				_, _ = tx.UpdateCollabEntry(*curEntry)
				for i := len(entries) - 1; i >= 0; i-- {
					if entries[i].ID == curEntry.ID {
						entries[i].MetaJSON = string(raw)
						entries[i].BodyMarkdown = curEntry.BodyMarkdown
						break
					}
				}
			}
		}
		savedReq = collabTakeoverRequest{
			ID:                "to_" + uuid.NewString(),
			RequestID:         reqID,
			Status:            "open",
			RequestedBy:       nonEmptyStr(actor, "成员"),
			RequestedByUserID: actorUID,
			AssigneeUserID:    assigneeUID,
			AssigneeName:      assigneeName,
			Note:              note,
			TaskRequirement:   taskReq,
			PrivateNote:       "",
			RequestedTool:     reqTool,
			ToolExplicit:      toolExplicit,
			CreatedAt:         time.Now().UTC().Format(time.RFC3339),
		}
		if cErr := applyTakeoverContract(&savedReq, entries); cErr != nil {
			return cErr
		}
		raw, err := json.Marshal(savedReq)
		if err != nil {
			return err
		}
		if _, err := tx.CreateCollabEntry(domain.CollabEntry{
			ID:           "ce_" + uuid.NewString(),
			TopicID:      t.ID,
			Kind:         "takeover_request",
			AuthorKind:   "human",
			AuthorName:   nonEmptyStr(actor, "成员"),
			Summary:      fmt.Sprintf("请 %s 接手处理", assigneeName),
			BodyMarkdown: formatTakeoverBody(),
			MetaJSON:     string(raw),
			Items:        []domain.CollabAuditItem{},
		}); err != nil {
			return err
		}
		// Never carry over a prior assignee's private note on reassign; only store the newly supplied note.
		if privNote != "" {
			if _, nErr := tx.UpsertCollabPrivateNote(domain.CollabPrivateNote{
				ID:              "cpn_" + uuid.NewString(),
				TopicID:         t.ID,
				RequestID:       savedReq.ID,
				SenderUserID:    actorUID,
				RecipientUserID: assigneeUID,
				Body:            privNote,
			}); nErr != nil {
				return nErr
			}
			savedPrivNote = privNote
		}
		updated = fresh
		return nil
	})
	if err != nil {
		writeDeliveryResult(c, nil, err)
		return
	}
	if cancelledReqID != "" {
		h.cancelTakeoverNotifications(updated.ProjectID, cancelledReqID, "接手请求已改派，取消旧提醒")
	}
	if canViewTakeoverPrivateNote(actorUID, &savedReq, canHandoff) {
		savedReq.PrivateNote = savedPrivNote
	} else {
		savedReq.PrivateNote = ""
	}
	notified, notifConfigured := 0, h.hasNotificationChannel(updated.ProjectID)
	if !replay {
		var notifyMsg string
		if savedReq.AssigneeUserID > 0 {
			notifyMsg = fmt.Sprintf("【待接手】%s — %s 请 %s 接手处理", updated.Title, savedReq.RequestedBy, savedReq.AssigneeName)
		} else {
			notifyMsg = fmt.Sprintf("【待接手】%s — %s 请求项目值班人接手处理", updated.Title, savedReq.RequestedBy)
		}
		if savedReq.ToolExplicit && savedReq.RequestedTool != "" {
			toolLabel := "Codex"
			if savedReq.RequestedTool == "claude" {
				toolLabel = "Claude Code"
			}
			notifyMsg += fmt.Sprintf("（指定工具：%s）", toolLabel)
		}
		// Never include privateNote in project-channel notifications.
		notified, notifConfigured = h.enqueueCollabNotification(updated, "takeover:"+savedReq.ID, "waiting", notifyMsg)
		defaultEventHub.publish("collab_changed", updated.ProjectID, updated.ID)
	}
	takeoverNotif := h.takeoverNotificationSummary(updated, &savedReq)
	status := 201
	if replay {
		status = 200
	}
	c.JSON(status, gin.H{
		"ok":                     true,
		"replay":                 replay,
		"takeoverRequest":        savedReq,
		"topic":                  updated,
		"notificationsQueued":    notified,
		"notificationConfigured": notifConfigured,
		"takeoverNotification":   takeoverNotif,
	})
}

func (h *collabHandlers) cancelCollabEventNotifications(projectID, eventKey, reason string) {
	if h.repo == nil || strings.TrimSpace(projectID) == "" || strings.TrimSpace(eventKey) == "" {
		return
	}
	bots, err := h.repo.NotificationBots(projectID)
	if err != nil || len(bots) == 0 {
		return
	}
	ids := make([]string, 0, len(bots))
	for _, b := range bots {
		if strings.TrimSpace(b.ID) == "" {
			continue
		}
		ids = append(ids, domain.CollabNotificationDeliveryID(eventKey, b.ID))
	}
	_ = h.repo.CancelNotificationsByIDs(ids, reason)
}

func (h *collabHandlers) cancelTakeoverNotifications(projectID, reqID, reason string) {
	if strings.TrimSpace(reqID) == "" {
		return
	}
	h.cancelCollabEventNotifications(projectID, "takeover:"+strings.TrimSpace(reqID), reason)
}

func (h *collabHandlers) cancelQuestionNotifications(projectID, questionID, reason string) {
	if strings.TrimSpace(questionID) == "" {
		return
	}
	h.cancelCollabEventNotifications(projectID, "q:"+strings.TrimSpace(questionID), reason)
}

func (h *collabHandlers) takeoverNotificationSummary(t domain.CollabTopic, req *collabTakeoverRequest) map[string]any {
	if req == nil || strings.TrimSpace(req.ID) == "" || strings.TrimSpace(t.ProjectID) == "" || h.repo == nil {
		return nil
	}
	bots, err := h.repo.NotificationBots(t.ProjectID)
	if err != nil {
		return nil
	}
	eventKey := "takeover:" + req.ID
	configured := false
	sentCount, queuedCount, failedCount := 0, 0, 0
	var channels []string
	seenCh := map[string]bool{}
	for _, b := range bots {
		if b.Enabled && b.Target != nil && strings.TrimSpace(b.Target.ID) != "" {
			configured = true
		}
		if strings.TrimSpace(b.ID) == "" {
			continue
		}
		did := domain.CollabNotificationDeliveryID(eventKey, b.ID)
		d, dErr := h.repo.NotificationDelivery(did)
		if dErr != nil || d.SourceID != t.ID || d.ProjectID != t.ProjectID {
			continue
		}
		targetName := strings.TrimSpace(d.TargetName)
		if targetName == "" && b.Target != nil {
			targetName = strings.TrimSpace(b.Target.Name)
		}
		label := nonEmptyStr(targetName, nonEmptyStr(strings.TrimSpace(b.Name), "项目通知"))
		switch d.Status {
		case "sent":
			sentCount++
			if !seenCh[label] {
				seenCh[label] = true
				channels = append(channels, label)
			}
		case "pending", "sending":
			queuedCount++
		case "failed", "awaiting_authorization", "target_unavailable":
			failedCount++
		}
	}
	mode := "inbox_only"
	if sentCount > 0 {
		mode = "sent"
	} else if queuedCount > 0 {
		mode = "queued"
	} else if failedCount > 0 {
		mode = "failed"
	}
	return map[string]any{
		"configured":  configured,
		"sentCount":   sentCount,
		"queuedCount": queuedCount,
		"failedCount": failedCount,
		"channels":    nonNilStrings(channels),
		"mode":        mode,
	}
}

type acceptTakeoverInput struct {
	RequestID              string  `json:"requestId"`
	Tool                   string  `json:"tool"`
	DeviceID               string  `json:"deviceId"`
	BoundWorkspaceID       string  `json:"boundWorkspaceId"`
	WorktreeID             string  `json:"worktreeId"`
	RepositoryID           string  `json:"repositoryId"`
	BaseBranch             string  `json:"baseBranch"`
	ToolExplicit           bool    `json:"toolExplicit"`
	ConfirmToolSwitch      bool    `json:"confirmToolSwitch"`
	ExpectedUpdatedAt      string  `json:"expectedUpdatedAt"`
	ExpectedContextVersion int     `json:"expectedContextVersion"`
	Title                  *string `json:"title"`
	DocMarkdown            *string `json:"docMarkdown"`
	AcceptanceCriteria     *string `json:"acceptanceCriteria"`
}

func applyDispatchWorkspaceHints(tx *repo.Store, fresh *domain.CollabTopic, reqBoundWT, reqRepoID, reqBaseBranch string) error {
	if fresh == nil {
		return nil
	}
	repoOrBranchChanged := false
	if strings.TrimSpace(fresh.BoundWorkspaceID) == "" && reqBoundWT != "" {
		fresh.BoundWorkspaceID = reqBoundWT
	}
	if strings.TrimSpace(fresh.RepositoryID) == "" && reqRepoID != "" {
		if rp, ok := tx.Repository(reqRepoID); ok {
			if strings.TrimSpace(fresh.ProjectID) == "" || strings.TrimSpace(rp.ProjectID) == "" || strings.TrimSpace(rp.ProjectID) == strings.TrimSpace(fresh.ProjectID) {
				fresh.RepositoryID = reqRepoID
				repoOrBranchChanged = true
			}
		}
	}
	if strings.TrimSpace(fresh.BaseBranch) == "" && reqBaseBranch != "" {
		fresh.BaseBranch = reqBaseBranch
		repoOrBranchChanged = true
	}
	if repoOrBranchChanged {
		saved, err := tx.UpdateCollabTopic(*fresh)
		if err != nil {
			return err
		}
		*fresh = saved
	}
	return nil
}

// POST /api/collab/topics/:id/accept-takeover
// Atomically accepts an open takeover request using the accepting colleague's
// own authorized device (never auto-triggering another user's device).
func (h *collabHandlers) acceptTakeover(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	var in acceptTakeoverInput
	if err := c.ShouldBindJSON(&in); err != nil && !errors.Is(err, io.EOF) {
		collabError(c, 400, err)
		return
	}
	h.acceptTakeoverTopic(c, t, in)
}

func (h *collabHandlers) acceptTakeoverTopic(c *gin.Context, t domain.CollabTopic, in acceptTakeoverInput) {
	reqBoundWT := nonEmptyStr(strings.TrimSpace(in.BoundWorkspaceID), strings.TrimSpace(in.WorktreeID))
	reqRepoID := strings.TrimSpace(in.RepositoryID)
	reqBaseBranch := strings.TrimSpace(in.BaseBranch)
	if (in.Title != nil && !validCollabInput(c, *in.Title)) ||
		(in.DocMarkdown != nil && !validCollabInput(c, *in.DocMarkdown)) ||
		(in.AcceptanceCriteria != nil && !validCollabInput(c, *in.AcceptanceCriteria)) ||
		(reqBoundWT != "" && !validCollabInput(c, reqBoundWT)) ||
		(reqRepoID != "" && !validCollabInput(c, reqRepoID)) ||
		(reqBaseBranch != "" && !validCollabInput(c, reqBaseBranch)) {
		return
	}
	explicitReqID := strings.TrimSpace(in.RequestID)
	reqID := explicitReqID
	if reqID == "" {
		reqID = "at_" + uuid.NewString()
	}
	preEntries, _ := h.repo.ListCollabEntries(t.ID)
	_, preTR := latestTakeoverRequest(preEntries)
	reqExplicitTool := ""
	if preTR != nil && preTR.Status == "open" && preTR.ToolExplicit && strings.TrimSpace(preTR.RequestedTool) != "" {
		reqExplicitTool = strings.ToLower(strings.TrimSpace(preTR.RequestedTool))
	}
	inTool := strings.ToLower(strings.TrimSpace(in.Tool))
	if inTool != "" && inTool != "codex" && inTool != "claude" {
		collabError(c, 400, errors.New("tool must be codex or claude"))
		return
	}
	tool := inTool
	if reqExplicitTool != "" {
		if inTool == "" {
			tool = reqExplicitTool
		} else if inTool != reqExplicitTool && !in.ConfirmToolSwitch {
			writeDeliveryResult(c, nil, &deliveryError{
				status:  409,
				code:    "tool_switch_confirmation_required",
				message: fmt.Sprintf("发起人已明确指定使用 %s，当前选择为 %s；请切换回 %s，或确认更改工具后再接手", reqExplicitTool, inTool, reqExplicitTool),
				extra:   map[string]any{"requestedTool": reqExplicitTool, "selectedTool": inTool},
			})
			return
		} else {
			tool = inTool
		}
	}
	if tool == "" {
		tool = strings.TrimSpace(t.ExecutorTool)
	}
	if tool == "" {
		_, ownOnline, _ := h.eligibleDispatchDevices(c, t, "")
		tool = inferDefaultCollabTool(ownOnline)
	}
	actor := h.actor(c)
	actorUID := h.actorUserID(c)
	isOwnerOrAdmin := h.isProjectOwnerOrAdmin(c, t.ProjectID)
	isAdmin := h.isPlatformAdmin(c.Request)
	canHandoff := h.canHandoffTopic(c, t)
	// Query eligible devices before entering withCollabWrite (which holds a SQLite transaction).
	ownedCapable, ownedOnline, otherOnline := h.eligibleDispatchDevices(c, t, tool)

	var savedReq collabTakeoverRequest
	var savedPrivNote string
	var run domain.CollabDispatchRun
	var cmd domain.CollabCommand
	var updated domain.CollabTopic
	var targetDev domain.CollabDevice
	deviceOnline := false
	replay := false

	err := withCollabWrite(h.repo, t, func(tx *repo.Store, fresh domain.CollabTopic) error {
		entries, err := tx.ListCollabEntries(t.ID)
		if err != nil {
			return err
		}
		curEntry, curReq := latestTakeoverRequest(entries)
		if curEntry == nil || curReq == nil {
			return &deliveryError{status: 404, code: "takeover_not_found", message: "当前没有待接手的请求"}
		}
		if curReq.Status == "accepted" && explicitReqID != "" && curReq.AcceptRequestID == explicitReqID {
			savedReq = *curReq
			replay = true
			if r, rOK, _ := tx.LatestCollabDispatchRun(t.ID); rOK {
				run = r
			}
			if oldCmd, cOK, _ := tx.FindCollabCommandByRequest(t.ID, explicitReqID); cOK {
				cmd = oldCmd
			}
			updated = fresh
			return nil
		}
		if curReq.Status != "open" {
			return &deliveryError{status: 409, code: "takeover_already_accepted", message: fmt.Sprintf("该请求已由 %s 接手", nonEmptyStr(curReq.AcceptedBy, "其他同事"))}
		}
		if latest, rOK, _ := tx.LatestCollabDispatchRun(t.ID); rOK && isActiveCollabRun(latest.Status) {
			return &deliveryError{status: 409, code: "takeover_already_accepted", message: "该议题已有进行中的执行，无需重复接手"}
		}
		if !canActOnTakeover(actorUID, isOwnerOrAdmin, curReq) {
			return &deliveryError{status: 403, code: "forbidden", message: "该请求已指派给其他同事，仅被指派人、项目负责人或管理员可接手"}
		}
		if curReq.ToolExplicit && strings.TrimSpace(curReq.RequestedTool) != "" {
			want := strings.ToLower(strings.TrimSpace(curReq.RequestedTool))
			if tool != want && !in.ConfirmToolSwitch {
				return &deliveryError{
					status:  409,
					code:    "tool_switch_confirmation_required",
					message: fmt.Sprintf("发起人已明确指定使用 %s，当前选择为 %s；请切换回 %s，或确认更改工具后再接手", want, tool, want),
					extra:   map[string]any{"requestedTool": want, "selectedTool": tool},
				}
			}
		}
		if err := checkExpectedTopicVersion(fresh, in.ExpectedUpdatedAt, in.ExpectedContextVersion); err != nil {
			return err
		}
		// Resolve device strictly BEFORE flipping takeover status so a failed lookup never locks out another colleague.
		reqDevID := strings.TrimSpace(in.DeviceID)
		if reqDevID != "" {
			dev, found, dErr := tx.GetCollabDevice(reqDevID)
			if dErr != nil {
				return dErr
			}
			if !found {
				return &deliveryError{status: 404, message: "指定的执行设备尚未注册"}
			}
			if authRequired() && !isAdmin && dev.OwnerUserID != 0 && dev.OwnerUserID != actorUID {
				return &deliveryError{status: 403, code: "forbidden", message: "接手时只能使用你本人或项目共享的执行设备"}
			}
			if len(dev.Tools) > 0 && !deviceSupportsTool(dev, tool) {
				capList := append([]domain.CollabDevice{}, ownedCapable...)
				capList = append(capList, otherOnline...)
				return &deliveryError{
					status:  409,
					code:    "tool_not_supported",
					message: fmt.Sprintf("%s 不支持 %s（仅支持 %s），请切换工具或选择其他设备", formatDeviceLabelCN(dev.Name), tool, strings.Join(dev.Tools, "/")),
					extra:   map[string]any{"devices": capList, "tool": tool, "deviceId": dev.ID},
				}
			}
			targetDev = dev
			deviceOnline = dev.Status == "online"
		} else {
			switch {
			case len(ownedCapable) == 1:
				targetDev = ownedCapable[0]
				deviceOnline = true
			case len(ownedCapable) > 1:
				return &deliveryError{status: 409, code: "device_required", message: "检测到多台可用执行设备，请选择一台用于接手", extra: map[string]any{"devices": ownedCapable, "takeover": true}}
			case len(otherOnline) > 0:
				return &deliveryError{status: 409, code: "device_required", message: "请选择一台有权限的在线执行设备用于接手", extra: map[string]any{"devices": otherOnline, "takeover": true}}
			case len(ownedOnline) > 0:
				return &deliveryError{status: 409, code: "tool_not_supported", message: fmt.Sprintf("当前在线设备不支持 %s，请切换工具或连接兼容设备", tool), extra: map[string]any{"devices": []domain.CollabDevice{}, "incompatibleDevices": ownedOnline, "tool": tool, "takeover": true}}
			default:
				return &deliveryError{status: 409, code: "no_available_device", message: "当前没有可用的执行设备，请先启动并登录你的 Companion 再接手", extra: map[string]any{"devices": []domain.CollabDevice{}, "takeover": true}}
			}
		}

		sources, err := tx.ListCollabSources(t.ID)
		if err != nil {
			return err
		}
		if in.Title != nil || in.DocMarkdown != nil || in.AcceptanceCriteria != nil {
			prevTitle, prevDoc, prevCriteria := fresh.Title, fresh.DocMarkdown, fresh.AcceptanceCriteria
			if in.Title != nil {
				if trimmed := strings.TrimSpace(*in.Title); trimmed != "" {
					fresh.Title = trimmed
				}
			}
			if in.DocMarkdown != nil {
				fresh.DocMarkdown = *in.DocMarkdown
			}
			if in.AcceptanceCriteria != nil {
				fresh.AcceptanceCriteria = *in.AcceptanceCriteria
			}
			if fresh.ContextVersion <= 0 {
				fresh.ContextVersion = 1
			}
			if fresh.DocMarkdown != prevDoc || fresh.AcceptanceCriteria != prevCriteria {
				fresh.ContextVersion++
			}
			if fresh.Title != prevTitle || fresh.DocMarkdown != prevDoc || fresh.AcceptanceCriteria != prevCriteria {
				fresh.UpdatedBy = nonEmptyStr(actor, fresh.UpdatedBy)
				savedTopic, uErr := tx.UpdateCollabTopic(fresh)
				if uErr != nil {
					return uErr
				}
				fresh = savedTopic
			}
		}
		if bindErr := validateBoundIssueBeforeRunLocked(tx, &fresh); bindErr != nil {
			return bindErr
		}
		if err := applyDispatchWorkspaceHints(tx, &fresh, reqBoundWT, reqRepoID, reqBaseBranch); err != nil {
			return err
		}
		acceptReopenExtra := activeCycleReopenInstruction(tx, fresh, entries, fresh.ActiveRound, "")
		frozen, budgetErr := h.validateMandatoryRulesForCommand(fresh, entries, sources, acceptReopenExtra, "")
		if budgetErr != nil {
			return budgetErr
		}
		fresh.ActiveRound++
		if fresh.ActiveRound > 1 {
			supersedeStaleBlockingQuestions(tx, entries, fresh.ActiveRound)
		}
		fresh.Status = "active"
		if fresh.AssigneeUserID == 0 && actorUID > 0 {
			fresh.AssigneeUserID = actorUID
			fresh.AssigneeName = nonEmptyStr(actor, fresh.AssigneeName)
		}
		fresh.ExecutorTool = tool
		fresh.ExecutorDeviceID = targetDev.ID
		fresh.ExecutorDeviceName = targetDev.Name
		runStatus := "queued"
		if !deviceOnline {
			runStatus = "queued_for_device"
		}
		lastAttempt, err := tx.MaxCollabDispatchAttempt(t.ID)
		if err != nil {
			return err
		}
		ruleRefsJSON, _ := json.Marshal(frozen.Rules)
		run, err = tx.CreateCollabDispatchRun(domain.CollabDispatchRun{
			ID:               "cdr_" + uuid.NewString(),
			RequestID:        reqID,
			TopicID:          t.ID,
			TargetDevice:     targetDev.ID,
			TargetDeviceName: targetDev.Name,
			Round:            fresh.ActiveRound,
			Attempt:          lastAttempt + 1,
			Status:           runStatus,
			Verdict:          runStatus,
			BuilderModel:     tool,
			BuilderFamily:    inferModelFamily(tool),
			ContextVersion:   frozen.ContextVersion,
			RuleRefsJSON:     string(ruleRefsJSON),
			RuleRefs:         frozen.Rules,
			LinkedIssueID:    fresh.LinkedIssueID,
			CreatedBy:        actor,
		})
		if err != nil {
			return err
		}
		fresh.ActiveRunID = run.ID
		if err := tx.SaveCollabTopicMetadata(fresh); err != nil {
			return err
		}
		metaMap := map[string]any{
			"contextVersion":      frozen.ContextVersion,
			"decisionRevision":    frozen.DecisionRevision,
			"hasDecisionRevision": true,
			"snapshotHash":        frozen.SnapshotHash,
			"ruleRefs":            frozen.Rules,
			"rulesMarkdown":       frozen.RulesMarkdown,
			"hasRules":            true,
			"basePromptMarkdown":  frozen.BasePromptMarkdown,
			"verifyCmd":           fresh.VerifyCmd,
			"hasVerifyCmd":        true,
			"maxAttempts":         fresh.MaxAttempts,
			"maxDurationSec":      fresh.MaxDurationSec,
			"round":               fresh.ActiveRound,
			"runId":               run.ID,
			"linkedIssueId":       fresh.LinkedIssueID,
			"repositoryId":        fresh.RepositoryID,
			"baseBranch":          fresh.BaseBranch,
			"headCommitSha":       fresh.HeadCommitSHA,
			"boundWorkspaceId":    fresh.BoundWorkspaceID,
			"takeoverAcceptedBy":  actor,
		}
		applyContractMeta(metaMap, frozen.DeliverableContract)
		metaRaw, _ := json.Marshal(metaMap)
		cmd, err = tx.CreateCollabCommand(domain.CollabCommand{
			ID:              "cmd_" + uuid.NewString(),
			TopicID:         t.ID,
			RequestID:       reqID,
			Kind:            "start",
			Status:          "queued",
			TargetDeviceID:  targetDev.ID,
			TargetRunID:     run.ID,
			TargetRound:     fresh.ActiveRound,
			Tool:            tool,
			PayloadMarkdown: frozen.PromptMarkdown,
			MetaJSON:        string(metaRaw),
			CreatedBy:       actor,
			CreatedByUserID: actorUID,
		})
		if err != nil {
			return err
		}
		savedPrivNote = resolveTakeoverPrivateNote(tx, curReq)
		if strings.TrimSpace(curReq.PrivateNote) != "" {
			_, _ = tx.UpsertCollabPrivateNote(domain.CollabPrivateNote{
				ID:              "cpn_" + uuid.NewString(),
				TopicID:         t.ID,
				RequestID:       curReq.ID,
				SenderUserID:    curReq.RequestedByUserID,
				RecipientUserID: curReq.AssigneeUserID,
				Body:            strings.TrimSpace(curReq.PrivateNote),
			})
			curReq.PrivateNote = ""
		}
		if curReq.AssigneeUserID == 0 && actorUID > 0 && savedPrivNote != "" {
			_, _ = tx.UpsertCollabPrivateNote(domain.CollabPrivateNote{
				ID:              "cpn_" + uuid.NewString(),
				TopicID:         t.ID,
				RequestID:       curReq.ID,
				SenderUserID:    curReq.RequestedByUserID,
				RecipientUserID: actorUID,
				Body:            savedPrivNote,
			})
		}
		curReq.Status = "accepted"
		curReq.AcceptedBy = nonEmptyStr(actor, "同事")
		curReq.AcceptedByUserID = actorUID
		curReq.AcceptedDeviceID = targetDev.ID
		curReq.AcceptedAt = time.Now().UTC().Format(time.RFC3339)
		curReq.AcceptRequestID = reqID
		curReq.RunID = run.ID
		rawReq, _ := json.Marshal(curReq)
		curEntry.MetaJSON = string(rawReq)
		curEntry.BodyMarkdown = stripLegacyPrivateNoteBody(curEntry.BodyMarkdown)
		if _, err := tx.UpdateCollabEntry(*curEntry); err != nil {
			return err
		}
		_, _ = tx.CreateCollabEntry(domain.CollabEntry{
			ID:           "ce_" + uuid.NewString(),
			TopicID:      t.ID,
			Kind:         "orchestrator_note",
			AuthorKind:   "human",
			AuthorName:   nonEmptyStr(actor, "同事"),
			Summary:      fmt.Sprintf("%s 已接手并交给 %s 开始处理", nonEmptyStr(actor, "同事"), formatDeviceLabelCN(targetDev.Name)),
			BodyMarkdown: fmt.Sprintf("已由 %s 接手，并派发至 `%s`（R%d）。", nonEmptyStr(actor, "同事"), nonEmptyStr(targetDev.Name, targetDev.ID), fresh.ActiveRound),
			Items:        []domain.CollabAuditItem{},
		})
		savedReq = *curReq
		updated = fresh
		return nil
	})
	if err != nil {
		writeDeliveryResult(c, nil, err)
		return
	}
	if canViewTakeoverPrivateNote(actorUID, &savedReq, canHandoff) {
		savedReq.PrivateNote = savedPrivNote
	} else {
		savedReq.PrivateNote = ""
	}
	if replay {
		c.JSON(200, gin.H{"ok": true, "replay": true, "takeoverRequest": savedReq, "run": run, "command": cmd, "topic": updated})
		return
	}
	if savedReq.ID != "" {
		h.cancelTakeoverNotifications(updated.ProjectID, savedReq.ID, "接手请求已认领，取消待接手提醒")
	}
	linkedIssue := h.ensureLinkedIssue(updated)
	h.updateLinkedIssueStatus(updated, "in_progress")
	defaultEventHub.publish("collab_changed", updated.ProjectID, updated.ID)
	c.JSON(201, gin.H{
		"ok":               true,
		"takeoverRequest":  savedReq,
		"run":              run,
		"command":          cmd,
		"topic":            updated,
		"linkedIssue":      linkedIssue,
		"targetDeviceId":   targetDev.ID,
		"targetDeviceName": targetDev.Name,
		"deviceOnline":     deviceOnline,
	})
}

// GET /api/collab/inbox
// Strictly read-only. Prioritizes topics that actually require human attention ("需要我处理").
func (h *collabHandlers) inbox(c *gin.Context) {
	topics, err := h.repo.ListCollabTopics(c.Query("projectId"))
	if err != nil {
		collabError(c, 500, err)
		return
	}
	topics = h.readableTopics(c, topics)
	actorUID := h.actorUserID(c)
	actorName := strings.TrimSpace(h.actor(c))
	actorLogin := ""
	if u, ok := h.requestUser(c.Request, true); ok && u != nil {
		actorLogin = strings.TrimSpace(u.LoginName)
	}
	isAdmin := h.isPlatformAdmin(c.Request)
	matchesActor := func(uid int64, name string) bool {
		if uid > 0 && uid == actorUID {
			return true
		}
		n := strings.TrimSpace(name)
		if n == "" {
			return false
		}
		return (actorName != "" && strings.EqualFold(n, actorName)) || (actorLogin != "" && strings.EqualFold(n, actorLogin))
	}
	projCache := map[string]domain.Project{}
	userNameCache := map[int64]string{}
	lookupUserName := func(uid int64) string {
		if uid <= 0 {
			return ""
		}
		if v, ok := userNameCache[uid]; ok {
			return v
		}
		v := ""
		if u, ok := h.repo.User(uid); ok {
			v = nonEmptyStr(strings.TrimSpace(u.ChineseName), strings.TrimSpace(u.LoginName))
		}
		userNameCache[uid] = v
		return v
	}
	type inboxItem struct {
		TopicID                string                       `json:"topicId"`
		ProjectID              string                       `json:"projectId"`
		ProjectName            string                       `json:"projectName,omitempty"`
		Title                  string                       `json:"title"`
		Description            string                       `json:"description,omitempty"`
		LinkedIssueID          string                       `json:"linkedIssueId,omitempty"`
		IssueKey               string                       `json:"issueKey,omitempty"`
		Category               string                       `json:"category"` // stop_unconfirmed | needs_reply | waiting_review | ready_for_acceptance | takeover_requested | failed | needs_reverify | waiting_takeover | queued_for_device | running | returned | completed
		State                  string                       `json:"state,omitempty"`
		StateLabel             string                       `json:"stateLabel,omitempty"`
		Headline               string                       `json:"headline"`
		PrimaryAction          string                       `json:"primaryAction"`
		URL                    string                       `json:"url"`
		Focus                  string                       `json:"focus,omitempty"`
		Round                  int                          `json:"round,omitempty"`
		CandidateID            string                       `json:"candidateId,omitempty"`
		ContextVersion         int                          `json:"contextVersion,omitempty"`
		DecisionRevision       int                          `json:"decisionRevision,omitempty"`
		TopicUpdatedAt         time.Time                    `json:"topicUpdatedAt,omitempty"`
		AssigneeName           string                       `json:"assigneeName,omitempty"`
		AssigneeUserID         int64                        `json:"assigneeUserId,omitempty"`
		ReviewerUserID         int64                        `json:"reviewerUserId,omitempty"`
		ReviewerName           string                       `json:"reviewerName,omitempty"`
		SignerUserID           int64                        `json:"signerUserId,omitempty"`
		SignerName             string                       `json:"signerName,omitempty"`
		NextActor              string                       `json:"nextActor,omitempty"`
		NextActorUserID        int64                        `json:"nextActorUserId,omitempty"`
		OwnerName              string                       `json:"ownerName,omitempty"`
		VersionLabel           string                       `json:"versionLabel,omitempty"`
		RequestedBy            string                       `json:"requestedBy,omitempty"`
		AcceptedBy             string                       `json:"acceptedBy,omitempty"`
		ForMe                  bool                         `json:"forMe"`
		Scope                  string                       `json:"scope,omitempty"` // mine | team
		AllowedActions         []string                     `json:"allowedActions,omitempty"`
		ExecutionTarget        *CollabExecutionTargetView   `json:"executionTarget,omitempty"`
		EnvBlock               *CollabEnvBlock              `json:"envBlock,omitempty"`
		Artifact               *CollabArtifactView          `json:"artifact,omitempty"`
		Artifacts              []CollabArtifactView         `json:"artifacts,omitempty"`
		Versions               []CollabCandidateVersionView `json:"versions,omitempty"`
		Review                 *CollabFormalReviewSummary   `json:"review,omitempty"`
		Receipt                *CollabReceiptSummary        `json:"receipt,omitempty"`
		OpenQuestion           *domain.CollabBlockingQuestion `json:"openQuestion,omitempty"`
		LatestReturnNote       string                       `json:"latestReturnNote,omitempty"`
		LatestReturnBy         string                       `json:"latestReturnBy,omitempty"`
		AcceptanceCriteria     string                       `json:"acceptanceCriteria,omitempty"`
		EvidenceSummary        string                       `json:"evidenceSummary,omitempty"`
		LateFeedbackCount      int                          `json:"lateFeedbackCount,omitempty"`
		PendingLateFeedback    []CollabLateFeedbackItem     `json:"pendingLateFeedback,omitempty"`
		ArtifactsIncomplete    bool                         `json:"artifactsIncomplete,omitempty"`
		UnretrievableArtifacts []string                     `json:"unretrievableArtifacts,omitempty"`
		ProgressPct            int                          `json:"progressPct,omitempty"`
		NotificationConfigured bool                         `json:"notificationConfigured"`
	}
	summary := map[string]int{
		"needsReply":         0,
		"waitingReview":      0,
		"readyForAcceptance": 0,
		"takeoverRequested":  0,
		"stopUnconfirmed":    0,
		"executorOffline":    0,
		"envBlocked":         0,
		"failed":             0,
		"needsReverify":      0,
		"totalNeedsAction":   0,
		"mineCount":          0,
		"teamCount":          0,
	}
	needsAction := []inboxItem{}
	running := []inboxItem{}
	completed := []inboxItem{}
	addNeeds := func(item inboxItem) {
		if item.ForMe {
			item.Scope = "mine"
			summary["mineCount"]++
		} else {
			item.Scope = "team"
			summary["teamCount"]++
		}
		summary["totalNeedsAction"]++
		switch item.Category {
		case "needs_reply":
			summary["needsReply"]++
		case "waiting_review":
			summary["waitingReview"]++
		case "ready_for_acceptance":
			summary["readyForAcceptance"]++
		case "takeover_requested":
			summary["takeoverRequested"]++
		case "stop_unconfirmed":
			summary["stopUnconfirmed"]++
		case "executor_offline":
			summary["executorOffline"]++
		case "env_blocked":
			summary["envBlocked"]++
		case "failed":
			summary["failed"]++
		case "needs_reverify":
			summary["needsReverify"]++
		}
		needsAction = append(needsAction, item)
	}
	for _, t := range topics {
		entries, err := h.repo.ListCollabEntries(t.ID)
		if err != nil {
			continue
		}
		allSources, _ := h.repo.ListCollabSources(t.ID)
		proj, hasProj := projCache[t.ProjectID]
		if !hasProj && t.ProjectID != "" {
			if p, ok := h.repo.Project(t.ProjectID); ok {
				proj = p
				hasProj = true
			}
			projCache[t.ProjectID] = proj
		}
		isOwnerOrAdmin := !authRequired() || isAdmin || (hasProj && proj.OwnerID > 0 && proj.OwnerID == actorUID)
		canWrite := !authRequired() || t.ProjectID == "" || h.projectWriterAllowed(c, t.ProjectID, actorUID)
		ownerName := ""
		if hasProj && proj.OwnerID > 0 {
			ownerName = lookupUserName(proj.OwnerID)
		}
		ownerName = nonEmptyStr(ownerName, nonEmptyStr(t.UpdatedBy, t.CreatedBy))

		sheet, _ := h.buildUnifiedDeliverySheet(t, entries)
		ws := h.buildCollabWorkSummary(c, t, entries, allSources, sheet)
		attachSummary := func(item *inboxItem) {
			item.IssueKey = ws.IssueKey
			item.Description = ws.Description
			item.State = ws.State
			item.StateLabel = ws.StateLabel
			item.Round = ws.Round
			item.CandidateID = ws.CandidateID
			item.ContextVersion = ws.ContextVersion
			item.DecisionRevision = ws.DecisionRevision
			item.TopicUpdatedAt = ws.TopicUpdatedAt
			item.ReviewerUserID = ws.ReviewerUserID
			item.ReviewerName = ws.ReviewerName
			item.SignerUserID = ws.SignerUserID
			item.SignerName = ws.SignerName
			item.NextActor = ws.NextActor
			item.NextActorUserID = ws.NextActorUserID
			item.AllowedActions = ws.AllowedActions
			item.ExecutionTarget = ws.ExecutionTarget
			item.EnvBlock = ws.EnvBlock
			item.Artifact = ws.Artifact
			item.Artifacts = ws.Artifacts
			item.Versions = ws.Versions
			item.Review = ws.Review
			item.Receipt = ws.Receipt
			item.OpenQuestion = ws.OpenQuestion
			item.LatestReturnNote = ws.LatestReturnNote
			item.LatestReturnBy = ws.LatestReturnBy
			item.AcceptanceCriteria = ws.AcceptanceCriteria
			item.EvidenceSummary = ws.EvidenceSummary
			item.LateFeedbackCount = ws.LateFeedbackCount
			item.PendingLateFeedback = ws.PendingLateFeedback
			item.ArtifactsIncomplete = ws.ArtifactsIncomplete
			item.UnretrievableArtifacts = ws.UnretrievableArtifacts
			item.ProgressPct = ws.ProgressPct
			if ws.Receipt != nil && ws.Receipt.AcceptedBy != "" {
				item.AcceptedBy = ws.Receipt.AcceptedBy
			}
			if item.VersionLabel == "" {
				item.VersionLabel = ws.VersionLabel
			}
			if item.RequestedBy == "" {
				item.RequestedBy = ws.RequestedBy
			}
		}

		if t.Status == "resolved" || ws.State == "completed" {
			item := inboxItem{
				TopicID: t.ID, ProjectID: t.ProjectID, ProjectName: nonEmptyStr(proj.Name, t.ProjectID),
				Title: t.Title, LinkedIssueID: t.LinkedIssueID, OwnerName: ownerName,
				Category: "completed", Headline: ws.Headline, PrimaryAction: nonEmptyStr(ws.PrimaryAction, "下载结果"),
				URL: "/#collab:" + t.ID, Focus: "result", NotificationConfigured: h.hasNotificationChannel(t.ProjectID),
			}
			attachSummary(&item)
			completed = append(completed, item)
			continue
		}

		latest, hasRun, _ := h.repo.LatestCollabDispatchRun(t.ID)
		stopState, stopReason := "", ""
		if hasRun && (latest.Status == "stopping_old_device" || latest.Status == "stop_unconfirmed") {
			allCmds := listHandoffStateCommands(h.repo, t.ID)
			stopState, stopReason, _ = computeHandoffStopState(h.repo, latest, allCmds)
		}
		rawCmds, _ := h.repo.ListPendingCollabCommandsForTopics([]string{t.ID})
		cmds := make([]domain.CollabCommand, 0, len(rawCmds))
		hasPendingReply := false
		for _, cm := range rawCmds {
			if cm.Kind != "cancel" {
				cmds = append(cmds, cm)
				if cm.Kind == "reply" {
					hasPendingReply = true
				}
			}
		}
		execDevID := strings.TrimSpace(t.ExecutorDeviceID)
		execDevName := strings.TrimSpace(t.ExecutorDeviceName)
		if execDevID == "" && hasRun && strings.TrimSpace(latest.TargetDevice) != "" {
			execDevID = strings.TrimSpace(latest.TargetDevice)
			execDevName = nonEmptyStr(execDevName, latest.TargetDeviceName)
		}
		if execDevID == "" {
			for i := len(cmds) - 1; i >= 0; i-- {
				if strings.TrimSpace(cmds[i].TargetDeviceID) != "" {
					execDevID = strings.TrimSpace(cmds[i].TargetDeviceID)
					break
				}
			}
		}
		execOffline := false
		if execDevID != "" {
			if ed, ok, _ := h.repo.GetCollabDevice(execDevID); ok && ed.Status != "online" {
				execOffline = true
				execDevName = nonEmptyStr(execDevName, ed.Name)
			}
		}
		execOfflineSwitchable := false
		if execOffline && canWrite && (len(cmds) > 0 || (hasRun && (latest.Status == "queued" || latest.Status == "queued_for_device" || latest.Status == "running" || latest.Status == "verifying"))) {
			activeTool := strings.TrimSpace(t.ExecutorTool)
			if activeTool == "" && hasRun {
				activeTool = strings.TrimSpace(latest.BuilderModel)
			}
			ownCap, _, othCap := h.eligibleDispatchDevices(c, t, activeTool)
			for _, d := range ownCap {
				if d.ID != "" && d.ID != execDevID {
					execOfflineSwitchable = true
					break
				}
			}
			if !execOfflineSwitchable {
				for _, d := range othCap {
					if d.ID != "" && d.ID != execDevID {
						execOfflineSwitchable = true
						break
					}
				}
			}
		}
		questions := extractBlockingQuestionsForRound(entries, t.ActiveRound)
		var openQ *domain.CollabBlockingQuestion
		if !(hasRun && strings.EqualFold(strings.TrimSpace(latest.Status), "cancelled")) {
			for i := len(questions) - 1; i >= 0; i-- {
				if questions[i].Status == "open" {
					openQ = &questions[i]
					break
				}
			}
		}
		trEntry, latestTR := latestTakeoverRequest(entries)
		var openTR *collabTakeoverRequest
		if isOpenTakeoverActive(trEntry, latestTR, latest, hasRun) {
			openTR = latestTR
		}
		base := inboxItem{
			TopicID: t.ID, ProjectID: t.ProjectID, ProjectName: nonEmptyStr(proj.Name, t.ProjectID),
			Title: t.Title, LinkedIssueID: t.LinkedIssueID, OwnerName: ownerName,
			URL: "/#collab:" + t.ID, NotificationConfigured: h.hasNotificationChannel(t.ProjectID),
		}
		attachSummary(&base)
		switch {
		case hasRun && (latest.Status == "stop_unconfirmed" || (latest.Status == "stopping_old_device" && stopState == "stop_unconfirmed")):
			base.Category = "stop_unconfirmed"
			base.Headline = nonEmptyStr(stopReason, "原设备未确认停止，请核对旧端产物后再决定是否强制接管")
			base.PrimaryAction = "查看并确认接管"
			base.AssigneeName = nonEmptyStr(latest.CreatedBy, ownerName)
			base.ForMe = canWrite && (isOwnerOrAdmin || matchesActor(0, latest.CreatedBy) || matchesActor(0, t.CreatedBy))
			addNeeds(base)
		case ws.State == "env_blocked":
			base.Category = "env_blocked"
			base.Headline = ws.Headline
			base.PrimaryAction = ws.PrimaryAction
			base.AssigneeName = ws.NextActor
			base.AssigneeUserID = ws.NextActorUserID
			base.ForMe = ws.ForMe
			base.EnvBlock = ws.EnvBlock
			if base.ForMe {
				addNeeds(base)
			} else {
				running = append(running, base)
			}
		case openQ != nil:
			base.Category = "needs_reply"
			base.Headline = openQ.Prompt
			base.PrimaryAction = "答复并继续"
			base.Focus = "questions"
			base.AssigneeName = nonEmptyStr(openQ.Assignee, nonEmptyStr(t.CreatedBy, ownerName))
			forMe := false
			if !authRequired() {
				forMe = true
			} else if len(openQ.AllowedUserIDs) > 0 {
				forMe = slices.Contains(openQ.AllowedUserIDs, actorUID)
			} else if strings.TrimSpace(openQ.Assignee) != "" {
				forMe = matchesActor(0, openQ.Assignee)
			} else {
				forMe = isOwnerOrAdmin || matchesActor(0, t.CreatedBy)
			}
			base.ForMe = canWrite && forMe
			addNeeds(base)
		case ws.State == "waiting_review":
			base.Category = "waiting_review"
			base.VersionLabel = ws.VersionLabel
			base.Headline = ws.Headline
			base.PrimaryAction = ws.PrimaryAction
			base.Focus = "result"
			base.AssigneeName = ws.ReviewerName
			base.AssigneeUserID = ws.ReviewerUserID
			base.ForMe = ws.ForMe
			addNeeds(base)
		case ws.State == "waiting_signoff":
			base.Category = "ready_for_acceptance"
			base.VersionLabel = ws.VersionLabel
			base.Headline = ws.Headline
			base.PrimaryAction = ws.PrimaryAction
			base.Focus = "result"
			base.AssigneeName = nonEmptyStr(ws.SignerName, nonEmptyStr(t.CreatedBy, nonEmptyStr(t.UpdatedBy, ownerName)))
			base.ForMe = ws.ForMe
			addNeeds(base)
		case openTR != nil:
			base.AssigneeName = openTR.AssigneeName
			base.AssigneeUserID = openTR.AssigneeUserID
			base.RequestedBy = openTR.RequestedBy
			base.Focus = "takeover"
			if openTR.RequestedByUserID > 0 && openTR.RequestedByUserID == actorUID {
				base.Category = "waiting_takeover"
				base.Headline = fmt.Sprintf("等 %s 接手", nonEmptyStr(openTR.AssigneeName, "同事"))
				base.PrimaryAction = "查看议题"
				running = append(running, base)
			} else {
				base.Category = "takeover_requested"
				forMe := canWrite && (openTR.AssigneeUserID == 0 || openTR.AssigneeUserID == actorUID || isOwnerOrAdmin)
				detailHint := nonEmptyStr(truncateText(openTR.Note, 60), truncateText(t.AcceptanceCriteria, 60))
				if forMe {
					base.Headline = fmt.Sprintf("%s请你接手", nonEmptyStr(openTR.RequestedBy, "同事"))
				} else {
					base.Headline = fmt.Sprintf("%s 请求 %s 接手", nonEmptyStr(openTR.RequestedBy, "同事"), nonEmptyStr(openTR.AssigneeName, "同事"))
				}
				if detailHint != "" {
					base.Headline += " · " + detailHint
				}
				base.PrimaryAction = "接手并开始"
				base.ForMe = forMe
				addNeeds(base)
			}
		case hasRun && latest.Status == "failed":
			base.Category = "failed"
			base.Headline = nonEmptyStr(latest.LastError, "执行失败，请检查并重试")
			base.PrimaryAction = "查看详情"
			base.AssigneeName = nonEmptyStr(latest.CreatedBy, ownerName)
			base.ForMe = canWrite && (!authRequired() || matchesActor(0, latest.CreatedBy) || matchesActor(0, t.CreatedBy) || isOwnerOrAdmin)
			addNeeds(base)
		case hasRun && (latest.Status == "queued" || latest.Status == "queued_for_device") && len(cmds) == 0 && isRunOrphanedByRejection(h.repo, t.ID, latest.ID):
			base.Category = "failed"
			base.Headline = nonEmptyStr(latest.LastError, formatDeviceLabelCN(t.ExecutorDeviceName)+" 拒绝了任务，请检查并重试")
			base.PrimaryAction = "查看详情"
			base.AssigneeName = nonEmptyStr(latest.CreatedBy, ownerName)
			base.ForMe = canWrite && (!authRequired() || matchesActor(0, latest.CreatedBy) || matchesActor(0, t.CreatedBy) || isOwnerOrAdmin)
			addNeeds(base)
		case hasRun && latest.Status == "stopping_old_device":
			base.Category = "running"
			base.Headline = "正在停止原设备，尚未接手"
			base.PrimaryAction = "查看进展"
			running = append(running, base)
		case execOfflineSwitchable:
			base.Category = "executor_offline"
			devLabel := formatDeviceLabelCN(nonEmptyStr(execDevName, execDevID))
			if hasPendingReply {
				base.Headline = "答复已保存，原电脑离线 · 可换机"
			} else if hasRun && (latest.Status == "running" || latest.Status == "verifying") {
				base.Headline = fmt.Sprintf("%s 运行中离线 · 可换机（需确认停止）", devLabel)
			} else {
				base.Headline = fmt.Sprintf("%s 已离线 · 可换机", devLabel)
			}
			base.PrimaryAction = "切换设备"
			base.Focus = "device"
			base.AssigneeName = nonEmptyStr(actorName, ownerName)
			base.ForMe = true
			addNeeds(base)
		case ws.State == "returned":
			base.Category = "returned"
			base.Headline = ws.Headline
			base.PrimaryAction = "查看进展"
			running = append(running, base)
		case len(cmds) > 0:
			base.Category = "queued_for_device"
			if execOffline && hasPendingReply {
				base.Headline = "答复已保存，原电脑离线，等待恢复或转交其他设备"
				base.PrimaryAction = "查看进展"
			} else if execOffline {
				base.Headline = fmt.Sprintf("%s 已离线，等待恢复或转交其他设备", formatDeviceLabelCN(t.ExecutorDeviceName))
				base.PrimaryAction = "查看修改要求"
			} else {
				base.Headline = fmt.Sprintf("等待执行设备（%s）接收指令", nonEmptyStr(t.ExecutorDeviceName, "未绑定"))
				base.PrimaryAction = "查看修改要求"
			}
			running = append(running, base)
		case hasRun && (latest.Status == "running" || latest.Status == "verifying"):
			base.Category = "running"
			base.Headline = fmt.Sprintf("%s 正在执行第 %d 轮", nonEmptyStr(latest.BuilderModel, "AI"), max(1, latest.Round))
			base.PrimaryAction = "查看进展"
			running = append(running, base)
		case hasRun && (latest.Status == "queued" || latest.Status == "queued_for_device"):
			base.Category = "queued_for_device"
			if execOffline {
				base.Headline = fmt.Sprintf("%s 已离线，等待恢复或转交其他设备", formatDeviceLabelCN(t.ExecutorDeviceName))
			} else {
				base.Headline = fmt.Sprintf("等待执行设备（%s）接收指令", nonEmptyStr(t.ExecutorDeviceName, "未绑定"))
			}
			base.PrimaryAction = "查看进展"
			running = append(running, base)
		case sheet.CurrentCandidate != nil && (sheet.CurrentCandidate.Stale || sheet.CurrentCandidate.NeedsReverify) && sheet.CurrentCandidate.VerificationStatus == domain.VerificationPassed && len(sheet.CurrentCandidate.DeliverableIssues) == 0:
			base.Category = "needs_reverify"
			base.VersionLabel = sheet.CurrentCandidate.VersionLabel
			base.Headline = nonEmptyStr(sheet.CurrentCandidate.ReverifyReason, "需求或执行目标已更新，需按新要求复验")
			base.PrimaryAction = "查看结果"
			base.Focus = "result"
			base.ForMe = canWrite && (!authRequired() || matchesActor(0, t.CreatedBy) || isOwnerOrAdmin)
			addNeeds(base)
		case sheet.CurrentCandidate != nil && sheet.CurrentCandidate.SourceKind == "loop_verified" && !sheet.CurrentCandidate.EvidenceComplete:
			base.Category = "failed"
			base.VersionLabel = sheet.CurrentCandidate.VersionLabel
			base.Headline = fmt.Sprintf("%s 证据待补齐 · 缺少%s", sheet.CurrentCandidate.VersionLabel, strings.Join(missingLoopEvidence(sheet.CurrentCandidate.DeliveryCandidate), "、"))
			base.PrimaryAction = "查看结果"
			base.Focus = "result"
			base.ForMe = canWrite && (!authRequired() || matchesActor(0, t.CreatedBy) || isOwnerOrAdmin)
			addNeeds(base)
		case sheet.CurrentCandidate != nil && (sheet.CurrentCandidate.Stale || sheet.CurrentCandidate.NeedsReverify):
			base.Category = "needs_reverify"
			base.VersionLabel = sheet.CurrentCandidate.VersionLabel
			base.Headline = nonEmptyStr(sheet.CurrentCandidate.ReverifyReason, "需求已更新，需按新要求复验")
			base.PrimaryAction = "查看结果"
			base.Focus = "result"
			base.ForMe = canWrite && (!authRequired() || matchesActor(0, t.CreatedBy) || isOwnerOrAdmin)
			addNeeds(base)
		}
	}
	slices.SortFunc(completed, func(a, b inboxItem) int {
		if b.TopicUpdatedAt.After(a.TopicUpdatedAt) {
			return 1
		}
		if a.TopicUpdatedAt.After(b.TopicUpdatedAt) {
			return -1
		}
		return strings.Compare(b.TopicID, a.TopicID)
	})
	if len(completed) > 10 {
		completed = completed[:10]
	}
	c.JSON(200, gin.H{"ok": true, "needsAction": needsAction, "running": running, "completed": completed, "summary": summary})
}

// GET /api/collab/topics/by-source
// Strictly read-only lookup mapping group-message sourceRef markers back to
// their existing topic and live stage so repeat clicks never trigger re-runs.
func (h *collabHandlers) topicsBySource(c *gin.Context) {
	projectID := strings.TrimSpace(c.Query("projectId"))
	exactRef := strings.TrimSpace(c.Query("sourceRef"))
	prefix := strings.TrimSpace(c.Query("prefix"))
	if exactRef == "" && prefix == "" {
		c.JSON(200, gin.H{"ok": true, "items": []any{}})
		return
	}
	topics, err := h.repo.ListCollabTopics(projectID)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	topics = h.readableTopics(c, topics)
	type sourceItem struct {
		SourceRef               string                    `json:"sourceRef"`
		Topic                   domain.CollabTopic        `json:"topic"`
		Stage                   string                    `json:"stage"`
		StageLabel              string                    `json:"stageLabel"`
		CurrentCandidateVersion string                    `json:"currentCandidateVersion,omitempty"`
		TakeoverRequest         *collabTakeoverRequest    `json:"takeoverRequest,omitempty"`
		LatestRun               *domain.CollabDispatchRun `json:"latestRun,omitempty"`
		HasOpenQuestion         bool                      `json:"hasOpenQuestion"`
		ExecutorOffline         bool                      `json:"executorOffline"`
		Conflict                bool                      `json:"conflict,omitempty"`
		ConflictCount           int                       `json:"conflictCount,omitempty"`
		ConflictTopicIDs        []string                  `json:"conflictTopicIds,omitempty"`
	}
	readableByID := make(map[string]domain.CollabTopic, len(topics))
	for _, t := range topics {
		readableByID[t.ID] = t
	}
	type resolvedRef struct {
		ref         string
		topic       domain.CollabTopic
		conflictIDs []string
	}
	resolved := []resolvedRef{}
	boundKey := map[string]bool{}
	// 1. Authoritative independent bindings (survive full docMarkdown rewrites & cannot be hijacked by copy-paste).
	if bindings, bErr := h.repo.ListCollabSourceBindings(projectID, exactRef, prefix); bErr == nil {
		for _, b := range bindings {
			t, ok := readableByID[b.TopicID]
			if !ok {
				continue
			}
			key := b.ProjectID + "\x00" + b.SourceRef
			if boundKey[key] {
				continue
			}
			boundKey[key] = true
			resolved = append(resolved, resolvedRef{ref: b.SourceRef, topic: t})
		}
	}
	// 2. Fallback scan for legacy topics lacking an independent binding (read-only; records historical duplicates).
	legacyByKey := map[string][]domain.CollabTopic{}
	legacyRefByKey := map[string]string{}
	var legacyOrder []string
	for _, t := range topics {
		var matchedRefs []string
		if exactRef != "" {
			if t.SourceRef == exactRef || strings.Contains(t.DocMarkdown, "`"+exactRef+"`") {
				matchedRefs = []string{exactRef}
			}
		} else if prefix != "" {
			if t.SourceRef != "" && strings.HasPrefix(t.SourceRef, prefix) {
				matchedRefs = append(matchedRefs, t.SourceRef)
			}
			for _, m := range collabSourceRefRe.FindAllStringSubmatch(t.DocMarkdown, -1) {
				if len(m) >= 2 && strings.HasPrefix(m[1], prefix) && !slices.Contains(matchedRefs, m[1]) {
					matchedRefs = append(matchedRefs, m[1])
				}
			}
		}
		for _, r := range matchedRefs {
			key := t.ProjectID + "\x00" + r
			if boundKey[key] {
				continue
			}
			if _, exists := legacyByKey[key]; !exists {
				legacyOrder = append(legacyOrder, key)
				legacyRefByKey[key] = r
			}
			legacyByKey[key] = append(legacyByKey[key], t)
		}
	}
	for _, key := range legacyOrder {
		list := legacyByKey[key]
		if len(list) == 0 {
			continue
		}
		slices.SortFunc(list, func(a, b domain.CollabTopic) int {
			if !a.CreatedAt.Equal(b.CreatedAt) {
				if a.CreatedAt.Before(b.CreatedAt) {
					return -1
				}
				return 1
			}
			return strings.Compare(a.ID, b.ID)
		})
		var conflictIDs []string
		if len(list) > 1 {
			for _, lt := range list {
				conflictIDs = append(conflictIDs, lt.ID)
			}
		}
		resolved = append(resolved, resolvedRef{ref: legacyRefByKey[key], topic: list[0], conflictIDs: conflictIDs})
	}
	items := []sourceItem{}
	for _, rr := range resolved {
		if len(items) >= 200 {
			break
		}
		t := rr.topic
		entries, _ := h.repo.ListCollabEntries(t.ID)
		sheet, _ := h.buildUnifiedDeliverySheet(t, entries)
		latest, hasRun, _ := h.repo.LatestCollabDispatchRun(t.ID)
		stopState := ""
		if hasRun && (latest.Status == "stopping_old_device" || latest.Status == "stop_unconfirmed") {
			allCmds := listHandoffStateCommands(h.repo, t.ID)
			stopState, _, _ = computeHandoffStopState(h.repo, latest, allCmds)
		}
		rawCmds, _ := h.repo.ListPendingCollabCommandsForTopics([]string{t.ID})
		hasPendingCmd := false
		for _, cm := range rawCmds {
			if cm.Kind != "cancel" {
				hasPendingCmd = true
				break
			}
		}
		questions := extractBlockingQuestionsForRound(entries, t.ActiveRound)
		hasOpenQ := false
		for i := len(questions) - 1; i >= 0; i-- {
			if questions[i].Status == "open" {
				hasOpenQ = true
				break
			}
		}
		trEntry, latestTR := latestTakeoverRequest(entries)
		var openTR *collabTakeoverRequest
		if isOpenTakeoverActive(trEntry, latestTR, latest, hasRun) {
			openTR = latestTR
		}
		execOffline := false
		if t.ExecutorDeviceID != "" {
			if ed, ok, _ := h.repo.GetCollabDevice(t.ExecutorDeviceID); ok && ed.Status != "online" {
				execOffline = true
			}
		}
		stage, stageLabel := "draft", "草稿"
		switch {
		case t.Status == "resolved":
			stage, stageLabel = "resolved", "查看已完成结果"
		case hasRun && (latest.Status == "stop_unconfirmed" || (latest.Status == "stopping_old_device" && stopState == "stop_unconfirmed")):
			stage, stageLabel = "stop_unconfirmed", "待确认停止"
		case hasOpenQ:
			stage, stageLabel = "needs_reply", "待答复"
		case sheet.CurrentCandidate != nil && sheet.CurrentCandidate.LatestStage != domain.AcceptanceStageReturned &&
			(sheet.CurrentCandidate.LatestStage != domain.AcceptanceStageBusinessAccepted || sheet.DeliveryStage == "awaiting_target_env") &&
			sheet.CurrentCandidate.VerificationStatus != domain.VerificationFailed &&
			!sheet.CurrentCandidate.Stale && !sheet.CurrentCandidate.NeedsReverify:
			stage, stageLabel = "ready_for_acceptance", "待验收"
		case openTR != nil:
			stage = "waiting_takeover"
			stageLabel = fmt.Sprintf("等 %s 接手", nonEmptyStr(openTR.AssigneeName, "同事"))
		case hasPendingCmd || (hasRun && isActiveCollabRun(latest.Status)):
			stage, stageLabel = "running", "处理中"
		case hasRun && latest.Status == "env_blocked":
			stage, stageLabel = "env_blocked", "执行环境受阻"
		case hasRun && latest.Status == "failed":
			stage, stageLabel = "failed", "处理失败"
		}
		candVer := ""
		if sheet.CurrentCandidate != nil {
			candVer = sheet.CurrentCandidate.VersionLabel
		}
		var runPtr *domain.CollabDispatchRun
		if hasRun {
			cp := latest
			runPtr = &cp
		}
		item := sourceItem{
			SourceRef:               rr.ref,
			Topic:                   t,
			Stage:                   stage,
			StageLabel:              stageLabel,
			CurrentCandidateVersion: candVer,
			TakeoverRequest:         redactedTakeoverCopy(latestTR),
			LatestRun:               runPtr,
			HasOpenQuestion:         hasOpenQ,
			ExecutorOffline:         execOffline,
		}
		if len(rr.conflictIDs) > 1 {
			item.Conflict = true
			item.ConflictCount = len(rr.conflictIDs)
			item.ConflictTopicIDs = rr.conflictIDs
		}
		items = append(items, item)
	}
	c.JSON(200, gin.H{"ok": true, "items": items})
}

func isEnvBlockedReason(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "env_blocked", "tool_init_failed", "missing_tool", "missing_verify_tool",
		"readonly_filesystem", "state_db_unwritable", "permission_denied", "cli_unconfigured",
		"worktree_branch_mismatch", "worktree_identity_mismatch", "worktree_origin_mismatch",
		"worktree_local_only", "worktree_handoff_mismatch", "worktree_history_changed":
		return true
	}
	return false
}

func isStrictEnvBlockedLoopEvent(in loopEventInput, normStatus string) bool {
	if strings.EqualFold(strings.TrimSpace(in.Kind), "env_blocked") || normStatus == "env_blocked" {
		return true
	}
	fk := strings.ToLower(strings.TrimSpace(in.FailureKind))
	if (fk == "env_blocked" || fk == "tool_init_failed") && strings.TrimSpace(in.Question) == "" {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(in.Reason)) {
	case "env_blocked", "tool_init_failed", "readonly_filesystem", "state_db_unwritable", "permission_denied", "cli_unconfigured":
		return true
	case "missing_tool", "missing_verify_tool":
		return strings.TrimSpace(in.Question) == ""
	}
	return false
}

func (h *collabHandlers) resolveEnvBlockOwner(tx *repo.Store, fresh domain.CollabTopic, devID, fallbackDevName string) (ownerUID int64, ownerName, devName string) {
	devName = strings.TrimSpace(nonEmptyStr(fallbackDevName, fresh.ExecutorDeviceName))
	if devID != "" && tx != nil {
		if dev, found, err := tx.GetCollabDevice(devID); err == nil && found {
			devName = nonEmptyStr(devName, dev.Name)
			if dev.OwnerUserID > 0 {
				ownerUID = dev.OwnerUserID
				ownerName = strings.TrimSpace(dev.OwnerName)
				if ownerName == "" {
					if u, ok := tx.User(dev.OwnerUserID); ok {
						ownerName = nonEmptyStr(strings.TrimSpace(u.ChineseName), strings.TrimSpace(u.LoginName))
					}
				}
			}
		}
	}
	if ownerUID == 0 && fresh.AssigneeUserID > 0 {
		ownerUID = fresh.AssigneeUserID
		ownerName = nonEmptyStr(ownerName, strings.TrimSpace(fresh.AssigneeName))
		if ownerName == "" && tx != nil {
			if u, ok := tx.User(fresh.AssigneeUserID); ok {
				ownerName = nonEmptyStr(strings.TrimSpace(u.ChineseName), strings.TrimSpace(u.LoginName))
			}
		}
	}
	if ownerName == "" && strings.TrimSpace(fresh.AssigneeName) != "" {
		ownerName = strings.TrimSpace(fresh.AssigneeName)
	}
	if ownerUID == 0 && fresh.ProjectID != "" && tx != nil {
		if proj, ok := tx.Project(fresh.ProjectID); ok && proj.OwnerID > 0 {
			ownerUID = proj.OwnerID
			if u, uOK := tx.User(proj.OwnerID); uOK {
				ownerName = nonEmptyStr(ownerName, nonEmptyStr(strings.TrimSpace(u.ChineseName), strings.TrimSpace(u.LoginName)))
			}
		}
	}
	return ownerUID, ownerName, devName
}

func extractLatestEnvBlock(entries []domain.CollabEntry, activeRound int) *CollabEnvBlock {
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		if e.Kind != "orchestrator_note" || !strings.Contains(e.MetaJSON, `"kind":"env_blocked"`) {
			continue
		}
		var blk CollabEnvBlock
		if json.Unmarshal([]byte(e.MetaJSON), &blk) != nil {
			continue
		}
		if blk.Round > 0 && activeRound > 0 && blk.Round < activeRound {
			continue
		}
		if blk.Status == "resolved" {
			return nil
		}
		if blk.Status == "" {
			blk.Status = "open"
		}
		return &blk
	}
	return nil
}

func updateEnvBlockEntriesStatus(tx *repo.Store, entries []domain.CollabEntry, round int, nextStatus string) {
	if tx == nil {
		return
	}
	nowRFC := time.Now().UTC().Format(time.RFC3339)
	for i := range entries {
		e := entries[i]
		if e.Kind != "orchestrator_note" || !strings.Contains(e.MetaJSON, `"kind":"env_blocked"`) {
			continue
		}
		var rawMap map[string]any
		if json.Unmarshal([]byte(e.MetaJSON), &rawMap) != nil {
			continue
		}
		st, _ := rawMap["status"].(string)
		if st == "resolved" || st == nextStatus {
			continue
		}
		if rVal, ok := rawMap["round"].(float64); ok && round > 0 && int(rVal) > round {
			continue
		}
		rawMap["status"] = nextStatus
		if nextStatus == "resolved" {
			rawMap["resolvedAt"] = nowRFC
		}
		if encoded, err := json.Marshal(rawMap); err == nil {
			e.MetaJSON = string(encoded)
			_, _ = tx.UpdateCollabEntry(e)
		}
	}
}

func closeEnvBlockingQuestionsForRecheck(tx *repo.Store, entries []domain.CollabEntry, round int) {
	if tx == nil {
		return
	}
	for i := range entries {
		e := entries[i]
		if e.Stance != "question" || strings.TrimSpace(e.MetaJSON) == "" {
			continue
		}
		var q domain.CollabBlockingQuestion
		if json.Unmarshal([]byte(e.MetaJSON), &q) != nil {
			continue
		}
		if q.Status != "open" || !isEnvBlockedReason(q.Reason) {
			continue
		}
		if round > 0 && q.Round > 0 && q.Round > round {
			continue
		}
		q.Status = "resolved"
		q.AppliedAt = time.Now().UTC().Format(time.RFC3339)
		if encoded, err := json.Marshal(q); err == nil {
			e.MetaJSON = string(encoded)
			_, _ = tx.UpdateCollabEntry(e)
		}
	}
}

func (h *collabHandlers) preferredUserDisplayName(uid int64, stored string) string {
	cur := strings.TrimSpace(stored)
	if uid <= 0 || h == nil || h.repo == nil {
		return cur
	}
	u, ok := h.repo.User(uid)
	if !ok {
		return cur
	}
	cn := strings.TrimSpace(u.ChineseName)
	ln := strings.TrimSpace(u.LoginName)
	if cn != "" && (cur == "" || strings.EqualFold(cur, ln)) {
		return cn
	}
	return nonEmptyStr(cur, ln)
}

func toDomainTopicEnvBlock(blk *CollabEnvBlock) *domain.CollabTopicEnvBlock {
	if blk == nil {
		return nil
	}
	return &domain.CollabTopicEnvBlock{
		EventID:     blk.EventID,
		RunID:       blk.RunID,
		Round:       blk.Round,
		Attempt:     blk.Attempt,
		Reason:      blk.Reason,
		ErrorClass:  blk.ErrorClass,
		Summary:     blk.Summary,
		Diagnostic:  blk.Diagnostic,
		DeviceID:    blk.DeviceID,
		DeviceName:  blk.DeviceName,
		Tool:        blk.Tool,
		OwnerUserID: blk.OwnerUserID,
		OwnerName:   blk.OwnerName,
		Status:      blk.Status,
		CanRecheck:  blk.CanRecheck,
		CreatedAt:   blk.CreatedAt,
		ResolvedAt:  blk.ResolvedAt,
	}
}

// enrichTopicListSummaries attaches authoritative server workSummary / envBlock /
// candidate metadata to each item returned by GET /api/collab/topics so DeskHome
// and Companion stay 100% consistent with GET /api/collab/topics/:id and /inbox.
func (h *collabHandlers) enrichTopicListSummaries(c *gin.Context, topics []domain.CollabTopic) {
	if h == nil || h.repo == nil || len(topics) == 0 {
		return
	}
	for i := range topics {
		t := &topics[i]
		if t.AssigneeUserID > 0 {
			t.AssigneeName = h.preferredUserDisplayName(t.AssigneeUserID, t.AssigneeName)
		}
		if t.ReviewerUserID > 0 {
			t.ReviewerName = h.preferredUserDisplayName(t.ReviewerUserID, t.ReviewerName)
		}
		if t.SignerUserID > 0 {
			t.SignerName = h.preferredUserDisplayName(t.SignerUserID, t.SignerName)
		}
		entries, err := h.repo.ListCollabEntries(t.ID)
		if err != nil {
			continue
		}
		allSources, _ := h.repo.ListCollabSources(t.ID)
		sheet, err := h.buildUnifiedDeliverySheet(*t, entries)
		if err != nil {
			continue
		}
		ws := h.buildCollabWorkSummary(c, *t, entries, allSources, sheet)
		hasCand := sheet.CurrentCandidate != nil
		t.DeliveryStage = sheet.DeliveryStage
		t.HasCandidate = hasCand
		envBlk := toDomainTopicEnvBlock(ws.EnvBlock)
		if envBlk != nil && envBlk.OwnerUserID > 0 {
			envBlk.OwnerName = h.preferredUserDisplayName(envBlk.OwnerUserID, envBlk.OwnerName)
		}
		nextActor := ws.NextActor
		if ws.NextActorUserID > 0 {
			nextActor = h.preferredUserDisplayName(ws.NextActorUserID, nextActor)
		}
		summary := &domain.CollabTopicWorkSummary{
			State:           ws.State,
			StateLabel:      ws.StateLabel,
			Headline:        ws.Headline,
			PrimaryAction:   ws.PrimaryAction,
			NextActor:       nextActor,
			NextActorUserID: ws.NextActorUserID,
			AssigneeUserID:  ws.AssigneeUserID,
			AssigneeName:    h.preferredUserDisplayName(ws.AssigneeUserID, ws.AssigneeName),
			ReviewerUserID:  ws.ReviewerUserID,
			ReviewerName:    h.preferredUserDisplayName(ws.ReviewerUserID, ws.ReviewerName),
			SignerUserID:    ws.SignerUserID,
			SignerName:      h.preferredUserDisplayName(ws.SignerUserID, ws.SignerName),
			ForMe:           ws.ForMe,
			Round:           ws.Round,
			CandidateID:     ws.CandidateID,
			VersionLabel:    ws.VersionLabel,
			HasCandidate:    hasCand,
			DeliveryStage:   sheet.DeliveryStage,
			AllowedActions:  ws.AllowedActions,
			EnvBlock:        envBlk,
			ProgressPct:     ws.ProgressPct,
		}
		t.WorkSummary = summary
		if envBlk != nil {
			t.EnvBlock = envBlk
		}
	}
}
