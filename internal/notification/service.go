package notification

import (
	"agentflow/internal/botinteraction"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
)

type sessionEntry struct {
	chats      []domain.BotChat
	at         time.Time
	botID      string
	credential [32]byte
}

type Service struct {
	sessionMu      sync.Mutex
	sessions       map[string]sessionEntry
	Store          *repo.Store
	Provider       Provider
	FeishuWebhook  *FeishuWebhookProvider
	FeishuApp      *FeishuAppProvider
	FeishuWS       *FeishuWSManager
	OnFeishuEvent  FeishuEventHandler
	GenerateReport ReportGenerator
	Interactions   *botinteraction.Service
	PublicURL      string
}

func New(s *repo.Store) *Service {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("AGENTFLOW_PUBLIC_URL")), "/")
	if base == "" {
		base = strings.TrimRight(strings.TrimSpace(os.Getenv("WEBUDDY_PUBLIC_URL")), "/")
	}
	feishuApp := NewFeishuAppProvider()
	return &Service{
		Store:         s,
		Provider:      NewCLIProvider(),
		FeishuWebhook: NewFeishuWebhookProvider(),
		FeishuApp:     feishuApp,
		FeishuWS:      NewFeishuWSManager(s, feishuApp),
		PublicURL:     base,
		Interactions:  botinteraction.New(s),
	}
}

func (s *Service) SyncFeishuWS() {
	if s != nil && s.FeishuWS != nil {
		s.FeishuWS.Sync()
	}
}

func (s *Service) FeishuWSStatus() []FeishuWSBotStatus {
	if s == nil || s.FeishuWS == nil {
		return nil
	}
	return s.FeishuWS.Status()
}
func (s *Service) secret(bot domain.NotificationBot) (string, error) {
	secret, err := s.Store.BotCredential(bot.ID)
	if err != nil || secret == "" {
		return "", errors.New("机器人凭据不可用，请重新填写 Secret")
	}
	return secret, nil
}
func (s *Service) Sessions(ctx context.Context, bot domain.NotificationBot) ([]domain.BotChat, error) {
	if bot.NormalizedProvider() == domain.BotProviderFeishuWebhook {
		name := strings.TrimSpace(bot.Name)
		if name == "" {
			name = "飞书群 Webhook"
		}
		if s.Store != nil {
			_ = s.Store.SetNotificationBotHealth(bot.ID, "ready")
		}
		return []domain.BotChat{{ID: "webhook", Name: name, Type: "group"}}, nil
	}
	secret, err := s.secret(bot)
	if err != nil {
		return nil, err
	}
	return s.refreshSessions(ctx, bot, secret)
}

func (s *Service) refreshSessions(ctx context.Context, bot domain.NotificationBot, secret string) ([]domain.BotChat, error) {
	var (
		chats []domain.BotChat
		err   error
	)
	if bot.NormalizedProvider() == domain.BotProviderFeishuApp {
		if s.FeishuApp == nil {
			s.FeishuApp = NewFeishuAppProvider()
		}
		chats, err = s.FeishuApp.Sessions(ctx, bot.BotID, secret)
	} else {
		chats, err = s.Provider.Sessions(ctx, bot.BotID, secret)
	}
	health := "ready"
	if err != nil {
		health = "error"
		var pe *ProviderError
		if errors.As(err, &pe) && (pe.Code == 850003 || pe.Code == 853004) {
			health = "awaiting_authorization"
		}
	}
	if updateErr := s.Store.SetNotificationBotHealth(bot.ID, health); updateErr != nil && err == nil {
		return nil, updateErr
	}
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	if err != nil {
		delete(s.sessions, bot.ID)
		return chats, err
	}
	if s.sessions == nil {
		s.sessions = make(map[string]sessionEntry)
	}
	s.sessions[bot.ID] = sessionEntry{chats: append([]domain.BotChat(nil), chats...), at: time.Now(), botID: bot.BotID, credential: sha256.Sum256([]byte(secret))}
	return chats, nil
}

func (s *Service) sendSessions(ctx context.Context, bot domain.NotificationBot, secret string) ([]domain.BotChat, error) {
	s.sessionMu.Lock()
	cached, ok := s.sessions[bot.ID]
	s.sessionMu.Unlock()
	if ok && cached.botID == bot.BotID && cached.credential == sha256.Sum256([]byte(secret)) && time.Since(cached.at) < time.Minute {
		return cached.chats, nil
	}
	return s.refreshSessions(ctx, bot, secret)
}

var errNotificationExpired = errors.New("节点已无需人工处理")

type collabStaleError struct {
	reason string
}

func (e *collabStaleError) Error() string { return e.reason }

func (s *Service) Send(ctx context.Context, bot domain.NotificationBot, targetID, content string) error {
	return s.send(ctx, bot, targetID, content, nil)
}
func (s *Service) send(ctx context.Context, bot domain.NotificationBot, targetID, content string, beforeSend func() error, delivery ...domain.NotificationDelivery) (err error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if !bot.Enabled {
		return errors.New("机器人已停用")
	}
	switch bot.NormalizedProvider() {
	case domain.BotProviderFeishuWebhook:
		if beforeSend != nil {
			if err := beforeSend(); err != nil {
				return err
			}
		}
		secret := ""
		if bot.SecretConfigured && s.Store != nil {
			if sec, sErr := s.Store.BotCredential(bot.ID); sErr == nil {
				secret = sec
			}
		}
		if s.FeishuWebhook == nil {
			s.FeishuWebhook = NewFeishuWebhookProvider()
		}
		return s.FeishuWebhook.SendWebhook(ctx, bot.WebhookURL, secret, content)
	case domain.BotProviderFeishuApp:
		secret, err := s.secret(bot)
		if err != nil {
			return err
		}
		if beforeSend != nil {
			if err := beforeSend(); err != nil {
				return err
			}
		}
		if s.FeishuApp == nil {
			s.FeishuApp = NewFeishuAppProvider()
		}
		return s.FeishuApp.Send(ctx, bot.BotID, secret, targetID, content)
	}
	secret, err := s.secret(bot)
	if err != nil {
		return err
	}
	defer func() {
		var pe *ProviderError
		if errors.As(err, &pe) && pe.Code == 404 {
			s.sessionMu.Lock()
			delete(s.sessions, bot.ID)
			s.sessionMu.Unlock()
		}
	}()
	chats, err := s.sendSessions(ctx, bot, secret)
	if err != nil {
		return err
	}
	found := false
	for _, chat := range chats {
		if chat.ID == targetID {
			found = true
		}
	}
	if !found {
		return &ProviderError{Code: 404, Message: "接收会话当前不可用，请与机器人互动后刷新列表"}
	}
	if beforeSend != nil {
		if err := beforeSend(); err != nil {
			return err
		}
	}
	if len(delivery) > 0 && bot.InteractionEnabled && s.Interactions != nil && delivery[0].NodeID != "" && delivery[0].TargetType != "" && (delivery[0].EventType == "waiting" || delivery[0].EventType == "failed") {
		detailURL := ""
		if base, err := url.Parse(s.PublicURL); err == nil && (base.Scheme == "https" || base.Scheme == "http") && base.Host != "" {
			detailURL = s.PublicURL + "/#/runs/" + url.PathEscape(delivery[0].RunID)
		}
		return s.Interactions.QueueNotificationCard(ctx, bot, delivery[0], content, detailURL)
	}
	return s.Provider.Send(ctx, bot.BotID, secret, targetID, content)
}
func (s *Service) Start(ctx context.Context) {
	if s.Interactions != nil {
		s.Interactions.Start(ctx)
	}
	if s.FeishuWS != nil && s.OnFeishuEvent != nil {
		s.FeishuWS.OnEvent = s.OnFeishuEvent
		s.FeishuWS.Start(ctx)
	}
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				for i := 0; i < 10; i++ {
					processed, err := s.ProcessOne(ctx)
					if err != nil || !processed {
						break
					}
				}
			}
		}
	}()
}

// waitingNodeStale reports whether the node a waiting notification refers to
// is no longer waiting for the same approval round (run finished, node gone,
// status changed, or a newer attempt/rework has started).
func waitingNodeStale(run domain.Run, item domain.NotificationDelivery) bool {
	node := run.Nodes[item.NodeID]
	return domain.TerminalRunStatus(run.Status) || node == nil || node.Status != "waiting_approval" || node.Attempt != item.Attempt || node.ReworkCount != item.ReworkCount
}

// collabWaitingNotificationStale reports whether a queued collaboration waiting
// notification corresponds to a takeover request or blocking question that is no
// longer open, belongs to an older round, has been superseded, or belongs to a
// resolved topic.
func (s *Service) collabWaitingNotificationStale(item domain.NotificationDelivery, topic domain.CollabTopic) (bool, string, error) {
	if s.Store == nil || item.SourceType != "collab_topic" || item.SourceID == "" || item.ID == "" || item.BotID == "" {
		return false, "", nil
	}
	topicResolved := strings.EqualFold(strings.TrimSpace(topic.Status), "resolved")
	entries, err := s.Store.ListCollabEntries(item.SourceID)
	if err != nil {
		return false, "", err
	}
	type takeoverMeta struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	latestID := ""
	var matched *takeoverMeta
	var matchedQ *domain.CollabBlockingQuestion
	for i := range entries {
		raw := strings.TrimSpace(entries[i].MetaJSON)
		if raw == "" {
			continue
		}
		if entries[i].Kind == "takeover_request" {
			var m takeoverMeta
			if json.Unmarshal([]byte(raw), &m) != nil || strings.TrimSpace(m.ID) == "" {
				continue
			}
			latestID = m.ID
			if domain.CollabNotificationDeliveryID("takeover:"+m.ID, item.BotID) == item.ID {
				cp := m
				matched = &cp
			}
			continue
		}
		if entries[i].Stance == "question" {
			var q domain.CollabBlockingQuestion
			if json.Unmarshal([]byte(raw), &q) != nil || strings.TrimSpace(q.QuestionID) == "" {
				continue
			}
			if domain.CollabNotificationDeliveryID("q:"+strings.TrimSpace(q.QuestionID), item.BotID) == item.ID {
				cp := q
				matchedQ = &cp
			}
		}
	}
	if matched != nil {
		if topicResolved {
			return true, "协作议题已验收完成，取消待接手提醒", nil
		}
		st := strings.ToLower(strings.TrimSpace(matched.Status))
		if st != "open" {
			if st == "accepted" {
				return true, "接手请求已认领，取消待接手提醒", nil
			}
			return true, "接手请求已关闭，取消待接手提醒", nil
		}
		if latestID != "" && matched.ID != latestID {
			return true, "接手请求已改派，取消旧提醒", nil
		}
		return false, "", nil
	}
	if matchedQ != nil {
		if topicResolved {
			return true, "协作议题已验收完成，取消待确认提醒", nil
		}
		if matchedQ.Round > 0 && topic.ActiveRound > 0 && matchedQ.Round < topic.ActiveRound {
			return true, "阻塞问题属于更早的执行轮次，取消旧提醒", nil
		}
		qst := strings.ToLower(strings.TrimSpace(matchedQ.Status))
		if qst != "" && qst != "open" {
			return true, "阻塞问题已答复或已关闭，取消待确认提醒", nil
		}
	}
	return false, "", nil
}

// collabAcceptanceNotificationStale checks whether a ready_for_acceptance
// collaboration notification is still actionable against structured candidate/
// receipt/run/issue records (never parsing body text).
func (s *Service) collabAcceptanceNotificationStale(item domain.NotificationDelivery, topic domain.CollabTopic) (bool, string, error) {
	if s.Store == nil || item.SourceType != "collab_topic" || item.SourceID == "" || item.ID == "" || item.BotID == "" {
		return false, "", nil
	}
	if strings.EqualFold(strings.TrimSpace(topic.Status), "resolved") {
		return true, "协作议题已验收完成，取消待验收提醒", nil
	}
	if issID := strings.TrimSpace(topic.LinkedIssueID); issID != "" {
		if iss, ok := s.Store.Issue(issID); ok {
			st := strings.ToLower(strings.TrimSpace(iss.Status))
			if st == "done" || st == "closed" || st == "cancelled" {
				return true, "关联需求已关闭或已完成，取消待验收提醒", nil
			}
		}
	}

	var noticeMeta struct {
		CandidateID       string `json:"candidateId"`
		EventID           string `json:"eventId"`
		Round             int    `json:"round"`
		Stage             string `json:"stage"`
		TargetEnv         string `json:"targetEnv"`
		RequiredTargetEnv string `json:"requiredTargetEnv"`
	}
	if raw := strings.TrimSpace(item.MetaJSON); raw != "" {
		_ = json.Unmarshal([]byte(raw), &noticeMeta)
	}

	entries, err := s.Store.ListCollabEntries(item.SourceID)
	if err != nil {
		return false, "", err
	}

	var targetCand *domain.DeliveryCandidate
	var latestCand *domain.DeliveryCandidate
	receiptsByCand := make(map[string][]domain.AcceptanceReceipt)
	for i := range entries {
		e := entries[i]
		raw := strings.TrimSpace(e.MetaJSON)
		if raw == "" {
			continue
		}
		switch e.Kind {
		case domain.CollabEntryKindDeliveryCandidate:
			var cand domain.DeliveryCandidate
			if json.Unmarshal([]byte(raw), &cand) != nil || strings.TrimSpace(cand.ID) == "" {
				continue
			}
			cp := cand
			latestCand = &cp
			if (noticeMeta.CandidateID != "" && cand.ID == noticeMeta.CandidateID) ||
				(cand.EventID != "" && domain.CollabNotificationDeliveryID("cand:"+cand.EventID, item.BotID) == item.ID) ||
				(noticeMeta.EventID != "" && cand.EventID == noticeMeta.EventID) {
				targetCand = &cp
			}
		case domain.CollabEntryKindAcceptanceReceipt:
			var rec domain.AcceptanceReceipt
			if json.Unmarshal([]byte(raw), &rec) != nil || strings.TrimSpace(rec.CandidateID) == "" {
				continue
			}
			receiptsByCand[rec.CandidateID] = append(receiptsByCand[rec.CandidateID], rec)
		}
	}

	if targetCand != nil {
		if strings.TrimSpace(targetCand.InvalidatedByCandidateID) != "" || (latestCand != nil && latestCand.ID != targetCand.ID) {
			return true, "交付已被更新候选版本替代，取消旧待验收提醒", nil
		}
		if targetCand.Round > 0 && topic.ActiveRound > 0 && targetCand.Round < topic.ActiveRound {
			return true, "交付候选属于更早的执行轮次，取消旧待验收提醒", nil
		}
		recs := receiptsByCand[targetCand.ID]
		if len(recs) > 0 {
			last := recs[len(recs)-1]
			switch strings.ToLower(strings.TrimSpace(last.Stage)) {
			case "returned":
				return true, "交付候选已退回返修，取消旧待验收提醒", nil
			case "business_accepted":
				reqEnv := strings.TrimSpace(noticeMeta.RequiredTargetEnv)
				if reqEnv == "" {
					reqEnv = strings.TrimSpace(targetCand.RequiredTargetEnv)
				}
				if reqEnv != "" {
					matchedReqEnv := false
					for _, r := range recs {
						if strings.EqualFold(strings.TrimSpace(r.Stage), "business_accepted") &&
							strings.EqualFold(strings.TrimSpace(r.Env), reqEnv) {
							matchedReqEnv = true
							break
						}
					}
					if !matchedReqEnv {
						return false, "", nil
					}
				}
				return true, "交付候选已完成验收签收，取消旧待验收提醒", nil
			}
		}
	} else if noticeMeta.CandidateID != "" && latestCand != nil && latestCand.ID != noticeMeta.CandidateID {
		return true, "交付已被更新候选版本替代，取消旧待验收提醒", nil
	} else if noticeMeta.Round > 0 && topic.ActiveRound > 0 && noticeMeta.Round < topic.ActiveRound {
		return true, "交付候选属于更早的执行轮次，取消旧待验收提醒", nil
	}

	run, hasRun, rErr := s.Store.LatestCollabDispatchRun(item.SourceID)
	if rErr != nil {
		return false, "", rErr
	}
	if hasRun {
		if strings.EqualFold(strings.TrimSpace(run.Status), "cancelled") {
			return true, "执行任务已取消，取消待验收提醒", nil
		}
		candRound := noticeMeta.Round
		if targetCand != nil && targetCand.Round > 0 {
			candRound = targetCand.Round
		}
		if candRound > 0 && run.Round > candRound {
			return true, "已进入新一轮执行，取消旧待验收提醒", nil
		}
	}
	return false, "", nil
}

func (s *Service) checkCollabDeliveryFreshness(item domain.NotificationDelivery) (stale bool, reason string, err error) {
	if item.SourceType != "collab_topic" || item.SourceID == "" {
		return false, "", nil
	}
	t, ok, tErr := s.Store.GetCollabTopic(item.SourceID)
	if tErr != nil {
		if item.EventType != "waiting" && item.EventType != "ready_for_acceptance" {
			return false, "", nil
		}
		return false, "", tErr
	}
	if !ok || (t.ProjectID != "" && t.ProjectID != item.ProjectID) {
		return true, "协作议题已删除或项目已变更", nil
	}
	if item.EventType == "waiting" {
		return s.collabWaitingNotificationStale(item, t)
	}
	if item.EventType == "ready_for_acceptance" {
		return s.collabAcceptanceNotificationStale(item, t)
	}
	return false, "", nil
}

func (s *Service) ProcessOne(ctx context.Context) (bool, error) {
	token := make([]byte, 16)
	if _, err := rand.Read(token); err != nil {
		return false, err
	}
	now := time.Now().UTC()
	item, err := s.Store.ClaimNotification(now, hex.EncodeToString(token))
	if err != nil || item == nil {
		return false, err
	}
	finish := func(status, detail string) (bool, error) {
		return true, s.Store.FinishNotification(*item, status, detail, now)
	}
	if now.Sub(item.CreatedAt) > 24*time.Hour {
		return finish("expired", "通知已超过有效期")
	}
	bot, err := s.Store.NotificationBot(item.BotID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return finish("cancelled", "机器人已删除")
	}
	if err != nil {
		return true, err
	}
	if !bot.Enabled {
		return finish("cancelled", "机器人已停用")
	}
	if bot.ProjectID != item.ProjectID {
		return finish("cancelled", "通知项目不匹配")
	}
	if item.SourceType == "schedule_job" {
		job, ok := s.Store.ScheduleJob(item.SourceID)
		if !ok || job.ProjectID != item.ProjectID {
			return finish("cancelled", "定时任务已删除或项目已变更")
		}
	}
	if item.SourceType == "assistant_task" && !s.Store.AssistantTaskExists(item.ProjectID, item.SourceID) {
		return finish("cancelled", "AI 助手任务已删除或项目已变更")
	}
	if item.SourceType == "collab_topic" && item.SourceID != "" {
		stale, reason, staleErr := s.checkCollabDeliveryFreshness(*item)
		if staleErr != nil {
			return true, staleErr
		}
		if stale {
			return finish("cancelled", reason)
		}
	}
	if item.RunID != "" {
		run, ok := s.Store.RunState(item.RunID)
		if !ok {
			return finish("expired", "运行已删除")
		}
		if item.EventType == "waiting" && item.WaitingPolicy != "event" && waitingNodeStale(run, *item) {
			return finish("expired", "节点已无需人工处理")
		}
	}
	if item.EventType == "waiting" && item.WaitingPolicy == "event" && item.RunID != "" {
		run, _ := s.Store.RunState(item.RunID)
		if waitingNodeStale(run, *item) {
			item.Content += "\n\n此消息记录进入等待的状态；当前该次等待已结束，无需按旧提醒操作。"
		}
	}
	if item.ReportState == "pending" {
		if err := s.generateReport(ctx, item); err != nil {
			return true, err
		}
		frozen, err := s.Store.FreezeNotificationReport(*item)
		if err != nil || !frozen {
			return true, err
		}
	}
	content := item.Content
	link := "请在平台运行记录中查看"
	if base, parseErr := url.Parse(s.PublicURL); parseErr == nil && (base.Scheme == "https" || base.Scheme == "http") && base.Host != "" {
		if item.SourceType == "schedule_job" {
			link = s.PublicURL + "/#/issues"
		} else if item.SourceType == "assistant_task" {
			link = s.PublicURL + "/#/dashboard"
		} else if item.SourceType == "collab_topic" && item.SourceID != "" {
			link = s.PublicURL + "/#collab:" + url.PathEscape(item.SourceID)
		} else if item.SourceType == "workspace_sync" {
			link = s.PublicURL + "/#/collaboration"
		} else {
			link = s.PublicURL + "/#/runs/" + url.PathEscape(item.RunID)
		}
	}
	content = strings.ReplaceAll(content, domain.NotificationURLMarker, link)
	if item.ContentSource == "" {
		content = strings.ReplaceAll(content, "{{url}}", link)
	}
	err = s.send(ctx, bot, item.TargetID, content, func() error {
		if item.SourceType == "collab_topic" && item.SourceID != "" && (item.EventType == "waiting" || item.EventType == "ready_for_acceptance") {
			stale, reason, staleErr := s.checkCollabDeliveryFreshness(*item)
			if staleErr != nil {
				return staleErr
			}
			if stale {
				return &collabStaleError{reason: reason}
			}
		}
		if item.EventType != "waiting" || item.WaitingPolicy == "event" || item.RunID == "" {
			return nil
		}
		run, ok := s.Store.RunState(item.RunID)
		if !ok {
			return errNotificationExpired
		}
		if waitingNodeStale(run, *item) {
			return errNotificationExpired
		}
		return nil
	}, *item)
	var csErr *collabStaleError
	if errors.As(err, &csErr) {
		return finish("cancelled", csErr.reason)
	}
	if errors.Is(err, errNotificationExpired) || errors.Is(err, botinteraction.ErrCardExpired) {
		return finish("expired", err.Error())
	}
	if err == nil {
		return finish("sent", "")
	}
	status := "pending"
	detail := "发送失败，等待重试"
	var pe *ProviderError
	if errors.As(err, &pe) {
		detail = pe.Error()
		switch pe.Code {
		case 850003, 853004:
			status = "awaiting_authorization"
		case 404:
			status = "target_unavailable"
		}
	}
	if item.Attempts >= 5 && status == "pending" {
		status = "failed"
		detail = "多次发送失败，请检查通知通道后重试"
	}
	delay := time.Duration(1<<min(item.Attempts, 6)) * 10 * time.Second
	jitter := make([]byte, 1)
	_, _ = rand.Read(jitter)
	delay += time.Duration(jitter[0]%10) * time.Second
	return true, s.Store.FinishNotification(*item, status, detail, now.Add(delay))
}
