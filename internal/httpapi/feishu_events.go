package httpapi

import (
	"agentflow/internal/auth"
	"agentflow/internal/domain"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/gin-gonic/gin"
)

var (
	feishuMentionRe              = regexp.MustCompile(`@_user_\d+\s*`)
	feishuLeadingMentionRe       = regexp.MustCompile(`^(?:@_user_\d+\s*)+`)
	feishuStructuredRefRe        = regexp.MustCompile(`^(?:wi_[0-9a-fA-F-]{4,}|ct_[0-9a-fA-F-]{4,}|[0-9a-fA-F]{8}-[0-9a-fA-F-]{4,}|[A-Za-z][A-Za-z0-9_-]{1,15}-\d+)$`)
	feishuHexShortRe             = regexp.MustCompile(`^[0-9a-fA-F]{6,12}$`)
	feishuHexLetterRe            = regexp.MustCompile(`[a-fA-F]`)
	feishuDigitsOnlyRe           = regexp.MustCompile(`^\d+$`)
	feishuRoleAssigneeRe         = regexp.MustCompile(`(?:^|[\s，,；;。\.！？!?、/\|）\)】\]])(?:质量|代码|技术|业务|最终)?(执行人|负责人|开发人|开发人员|指派人|指派给|执行|负责|开发|指派)[ \t\x{3000}]*[:：][ \t\x{3000}]*([^\s，,；;。\.！？!?、/\|（\(）\)【\[】\]]*)`)
	feishuRoleReviewerRe         = regexp.MustCompile(`(?:^|[\s，,；;。\.！？!?、/\|）\)】\]])(?:质量|代码|技术|业务|最终)?(复核人|审核人|审查人|评审人|把关人|复审人|审校人|核验人|测试负责人|测试人|测试人员|质检人|质检员|代码评审人|代码审查人|代码评审|代码审查|复核|审核|审查|评审|把关|复审|审校|核验|测试|质检|QA|qa|Qa)[ \t\x{3000}]*[:：][ \t\x{3000}]*([^\s，,；;。\.！？!?、/\|（\(）\)【\[】\]]*)`)
	feishuRoleSignerRe           = regexp.MustCompile(`(?:^|[\s，,；;。\.！？!?、/\|）\)】\]])(?:质量|代码|技术|业务|最终)?(签收人|验收人|签收|验收)[ \t\x{3000}]*[:：][ \t\x{3000}]*([^\s，,；;。\.！？!?、/\|（\(）\)【\[】\]]*)`)
	feishuCriteriaLineRe         = regexp.MustCompile(`(?m)(?:^|[\s，,；;。\.！？!?])(?:验收标准|验收条件|验收要求|验收)[ \t\x{3000}]*[:：][ \t\x{3000}]*([^\r\n]+)`)
	feishuClauseSplitRe          = regexp.MustCompile(`[，,；;。\.！？!?\r\n]+`)
	feishuAfterActionRe          = regexp.MustCompile(`(执行|开发|处理|实现|完成|复核|评审|审查|审核|把关|测试|复审)(?:通过|完成|完毕|确认)?后`)
	feishuConjRoleSplitRe        = regexp.MustCompile(`(执行|开发|处理|实现|复核|评审|审查|审核|把关|测试|复审)[ \t\x{3000}]*(?:并|再|然后|接着|最后)[ \t\x{3000}]*(请|由|让|交给|交由|找|安排)`)
	feishuSpaceActionSplitRe     = regexp.MustCompile(`([^\s，,；;。\.！？!?\r\n][ \t\x{3000}]*(?:执行|开发|复核|评审|审查|审核|把关|测试|复审))[ \t\x{3000}]+(@_user_\d+|我|本人|请|由|让|交给|交由)`)
	feishuRoleFirstDirectiveRe   = regexp.MustCompile(`^(?:再|并|然后|接着|最后|另外|改为|改由)?(?:质量|代码|技术|业务|最终)?(执行人|负责人|开发人|开发人员|执行|开发|负责|复核人|审核人|审查人|评审人|把关人|复审人|审校人|核验人|测试负责人|测试人|测试人员|质检人|质检员|代码评审人|代码审查人|代码评审|代码审查|复核|审核|审查|评审|把关|复审|审校|核验|测试|质检|QA|qa|Qa|签收人|验收人|签收|验收)(?:工作|环节|人)?[ \t\x{3000}]*(?:(?:(?:请|麻烦|劳烦|拜托)[ \t\x{3000}]*)?(?:指定给|指定由|指定为|指定成|指定|指派给|指派|安排给|安排由|安排|交给|交由|改为由|改为|改成|改由|设置为|设置成|设为|设定为|设定成|设定|配置为|配为|就定为|就定|定为|定成|选定|由|让|找|给|选|定|是|为)|(?:请|麻烦|劳烦|拜托))[ \t\x{3000}]*(.+)$`)
	feishuRoleFirstSpaceRe       = regexp.MustCompile(`^(?:再|并|然后|接着|最后|另外|改为|改由)?(?:质量|代码|技术|业务|最终)?(执行人|负责人|开发人|开发人员|执行|开发|负责|复核人|审核人|审查人|评审人|把关人|复审人|审校人|核验人|测试负责人|测试人|测试人员|质检人|质检员|代码评审人|代码审查人|代码评审|代码审查|复核|审核|审查|评审|把关|复审|审校|核验|测试|质检|QA|qa|Qa|签收人|验收人|签收|验收)[ \t\x{3000}]+(.+)$`)
	feishuRoleFirstCompactRe     = regexp.MustCompile(`^(?:再|并|然后|接着|最后|另外|改为|改由)?(?:质量|代码|技术|业务|最终)?(执行人|负责人|开发人|开发人员|复核人|审核人|审查人|评审人|把关人|复审人|审校人|核验人|测试负责人|测试人|测试人员|质检人|质检员|代码评审人|代码审查人|代码评审|代码审查|QA|qa|Qa|签收人|验收人)(.+)$`)
	feishuReplyCmdPrefixRe       = regexp.MustCompile("(?s)^(?:/reply|回复|答复)(?:[ \\t\\x{3000}]*[:：]\\s*|\\s+)(.*)$")
	feishuReplyNoGapCmdRe        = regexp.MustCompile("(?s)^(?:回复|答复)([^\\s:：].*)$")
	feishuReplyURLRefRe          = regexp.MustCompile("^(?:[>＞][ \\t\\x{3000}]*)*(?:(?:任务链接|直达任务|链接|详情|地址|见)[ \\t\\x{3000}]*[:：]?[ \\t\\x{3000}]*)?(?:\\[([^\\]]*)\\]\\()?<?https?://[^\\s<>()（）\\[\\]【】]+#(?:collab|workitem):((?:wi|ct)_[0-9a-fA-F-]+)[^\\s<>()（）\\[\\]【】，,；;。！？!]*>?\\)?")
	feishuReplyAnyURLRefRe       = regexp.MustCompile("https?://[^\\s<>()（）\\[\\]【】]+#(?:collab|workitem):((?:wi|ct)_[0-9a-fA-F-]+)[^\\s<>()（）\\[\\]【】，,；;。！？!]*")
	feishuReplyCardLineRefRe     = regexp.MustCompile("^(?:[>＞][ \\t\\x{3000}]*)*(?:(?:\\*\\*|__)?(?:任务|议题)[ \\t\\x{3000}]*[:：]?[ \\t\\x{3000}]*)?([^\\r\\n]{0,200}?)[（(\\[【][ \\t\\x{3000}]*(?:短号|编号|ID|id)[ \\t\\x{3000}]*[:：]?[ \\t\\x{3000}]*(?:`)?([#＃]?[A-Za-z0-9_-]{4,64})(?:`)?[ \\t\\x{3000}]*[）)\\]】](?:\\*\\*|__)?")
	feishuReplyLabeledRefRe      = regexp.MustCompile("^(?:[>＞][ \\t\\x{3000}]*)*(?:[（(\\[【`]\\s*)?(?:(?:(?:任务|议题)[ \\t\\x{3000}]*)?(?:短号|编号|ID|id)[ \\t\\x{3000}]*[:：]?[ \\t\\x{3000}]*|(?:任务|议题)[ \\t\\x{3000}]+)([#＃]?[^\\s，,；;。！？!?:：）)\\]】`]+)(?:[ \\t\\x{3000}]*[）)\\]】`])?")
	feishuReplyBareRefPrefixRe   = regexp.MustCompile("^(?:[>＞][ \\t\\x{3000}]*)*(?:(?:\\*\\*|__|\\*)?[ \\t\\x{3000}]*)?(?:[（(\\[【`]\\s*)?([#＃]?(?:wi_[0-9a-fA-F-]{4,}|ct_[0-9a-fA-F-]{4,}|[0-9a-fA-F]{8}-[0-9a-fA-F-]{4,}|[A-Za-z][A-Za-z0-9_-]{1,15}-\\d+|[0-9a-fA-F]{6,12}))(?:[ \\t\\x{3000}]*[）)\\]】`])?(?:\\*\\*|__|\\*)?")
	feishuIssueKeyScanRe         = regexp.MustCompile(`(?i)\b([A-Za-z][A-Za-z0-9_-]{1,15}-\d+)\b`)
	feishuCollabIDScanRe         = regexp.MustCompile(`(?i)\b((?:wi|ct)_[0-9a-fA-F-]{4,})\b`)
	feishuShortParenScanRe       = regexp.MustCompile("[（(\\[【][ \\t\\x{3000}]*(?:短号|编号|ID|id)[ \\t\\x{3000}]*[:：]?[ \\t\\x{3000}]*(?:`)?([#＃]?[A-Za-z0-9_-]{4,64})(?:`)?[ \\t\\x{3000}]*[）)\\]】]")
	feishuLabeledLineScanRe      = regexp.MustCompile("(?m)^[ \\t\\x{3000}]*(?:[>＞][ \\t\\x{3000}]*)*(?:\\*\\*|__)?(?:(?:任务|议题)[ \\t\\x{3000}]*)?(?:短号|编号|ID|id)(?:\\*\\*|__)?[ \\t\\x{3000}]*[:：][ \\t\\x{3000}]*(?:`)?([#＃]?[A-Za-z0-9_-]{4,64})(?:`)?[ \\t\\x{3000}]*$")
	feishuCardHeadingLineRe      = regexp.MustCompile(`^(?:[>＞][ \t\x{3000}]*)*#{1,4}[ \t]+[^\r\n]+$`)
	feishuCardProjectLineRe      = regexp.MustCompile(`^(?:[>＞][ \t\x{3000}]*)*(?:\*\*|__)?项目(?:\*\*|__)?[ \t\x{3000}]*[:：][ \t\x{3000}]*(?:\*\*|__)?([^\r\n*]+?)(?:\*\*|__)?[ \t\x{3000}]*$`)
	feishuCardTaskStartRe        = regexp.MustCompile(`^(?:[>＞][ \t\x{3000}]*)*(?:\*\*|__)?(?:任务|议题)(?:\*\*|__)?[ \t\x{3000}]*[:：]`)
	feishuCardMetaDivisionRe     = regexp.MustCompile(`^(?:[>＞][ \t\x{3000}]*)*(?:\*\*|__)?分工(?:\*\*|__)?[ \t\x{3000}]*[:：][ \t\x{3000}]*(?:待同事接手|执行|复核|签收|由|·)`)
	feishuCardMetaStatusRe       = regexp.MustCompile(`^(?:[>＞][ \t\x{3000}]*)*(?:\*\*|__)?状态(?:\*\*|__)?[ \t\x{3000}]*[:：][ \t\x{3000}]*(?:(?:已建单并推送|已解锁业务签收|已通知执行端|已派发至|已提交至).*|(?:已建单|已派发|已答复|已提交|已签收|已复核|已退回|已关闭|已完成|已解决|待接手|待复核|待签收|待处理|执行中|进行中|等待执行|等待复核|等待签收|等待答复)[ \t\x{3000}]*)$`)
	feishuCardMetaQuickRe        = regexp.MustCompile(`^(?:[>＞][ \t\x{3000}]*)*(?:\*\*|__)?快捷协同(?:\*\*|__)?[ \t\x{3000}]*[:：][ \t\x{3000}]*回复`)
	feishuCardMetaVersionRe      = regexp.MustCompile(`^(?:[>＞][ \t\x{3000}]*)*(?:\*\*|__)?(?:交付版本|验证状态)(?:\*\*|__)?[ \t\x{3000}]*[:：][ \t\x{3000}]*(?:V\d+|通过|未通过|待验证|已验证|失败|带例外)`)
	feishuCardMetaLinkRe         = regexp.MustCompile(`^(?:[>＞][ \t\x{3000}]*)*(?:\*\*|__)?(?:查看详情|直达任务|任务链接|链接|详情|地址)(?:\*\*|__)?[ \t\x{3000}]*[:：][ \t\x{3000}]*<?https?://`)
	feishuCopiedTaskTitleLineRe  = regexp.MustCompile(`^(?:[>＞][ \t\x{3000}]*)*(?:\*\*|__)?(?:任务|议题)(?:\*\*|__)?[ \t\x{3000}]*[:：][ \t\x{3000}]*(?:\*\*|__)?([^\r\n]+?)(?:\*\*|__)?[ \t\x{3000}]*(?:\r?\n|$)`)
	feishuTrailingParenTagRe     = regexp.MustCompile(`[ \t\x{3000}]*[（(][^（）()]{1,12}[）)]$`)
	feishuASCIILoginRe           = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]{1,23}$`)
)

type feishuHandlers struct {
	*deps
	workItems     *workItemsHandlers
	notifications *notificationHandlers
	router        http.Handler
	feishuDedupMu sync.Mutex
	feishuDedup   map[string]*feishuEventState
}

func (h *feishuHandlers) userCanAccessProjectMember(projectID string, userID int64, write bool) bool {
	if write {
		return h.projectMemberWrites(projectID, userID)
	}
	return h.projectMemberReads(projectID, userID)
}

func (h *feishuHandlers) lookupUserDisplayName(userID int64) string {
	return lookupUserDisplayNameInStore(h.repo, userID)
}

func (h *feishuHandlers) getWorkItemAsTopic(id string) (domain.WorkItem, bool) {
	if h.repo == nil {
		return domain.WorkItem{}, false
	}
	wi, ok, err := h.repo.GetWorkItem(id)
	return wi, ok && err == nil
}

type feishuEventState struct {
	inFlight  bool
	retrying  bool
	action    string
	topicID   string
	replyMD   string
	replySent bool
	attempts  int
	updatedAt time.Time
}

func (h *feishuHandlers) beginFeishuEvent(eventID string) (existing *feishuEventState, retryReply bool, skip bool) {
	eventID = strings.TrimSpace(eventID)
	if eventID == "" {
		return nil, false, false
	}
	h.feishuDedupMu.Lock()
	defer h.feishuDedupMu.Unlock()
	if h.feishuDedup == nil {
		h.feishuDedup = map[string]*feishuEventState{}
	}
	now := time.Now()
	if len(h.feishuDedup) > 512 {
		for k, st := range h.feishuDedup {
			if !st.inFlight && !st.retrying && now.Sub(st.updatedAt) > 15*time.Minute {
				delete(h.feishuDedup, k)
			}
		}
	}
	st, exists := h.feishuDedup[eventID]
	if !exists && h.repo != nil {
		if rec, found, err := h.repo.GetFeishuEventReceipt(eventID); err == nil && found {
			st = &feishuEventState{
				action:    rec.Action,
				topicID:   rec.TopicID,
				replyMD:   rec.ReplyMD,
				replySent: rec.ReplySent,
				attempts:  rec.Attempts,
				updatedAt: rec.UpdatedAt,
			}
			h.feishuDedup[eventID] = st
			exists = true
		}
	}
	if exists && st != nil {
		if st.inFlight || st.replySent {
			cp := *st
			return &cp, false, true
		}
		if strings.TrimSpace(st.replyMD) != "" {
			st.inFlight = true
			st.updatedAt = now
			cp := *st
			return &cp, true, false
		}
	}
	st = &feishuEventState{inFlight: true, updatedAt: now}
	h.feishuDedup[eventID] = st
	return nil, false, false
}

func (h *feishuHandlers) finishFeishuEvent(eventID string, bot domain.NotificationBot, messageID, chatID, action, topicID, replyMD string, replySent bool, lastErr string, drop bool) {
	h.finishFeishuEventWithReplyID(eventID, bot, messageID, "", chatID, action, topicID, replyMD, replySent, lastErr, drop)
}

func (h *feishuHandlers) finishFeishuEventWithReplyID(eventID string, bot domain.NotificationBot, messageID, replyMessageID, chatID, action, topicID, replyMD string, replySent bool, lastErr string, drop bool) {
	eventID = strings.TrimSpace(eventID)
	if eventID == "" {
		return
	}
	h.feishuDedupMu.Lock()
	if h.feishuDedup == nil {
		h.feishuDedup = map[string]*feishuEventState{}
	}
	if drop {
		delete(h.feishuDedup, eventID)
		h.feishuDedupMu.Unlock()
		return
	}
	st, ok := h.feishuDedup[eventID]
	if !ok {
		st = &feishuEventState{}
		h.feishuDedup[eventID] = st
	}
	st.inFlight = false
	st.action = action
	st.topicID = topicID
	st.replyMD = replyMD
	st.replySent = replySent
	st.attempts++
	st.updatedAt = time.Now()
	attempts := st.attempts
	h.feishuDedupMu.Unlock()

	if h.repo != nil {
		_ = h.repo.SaveFeishuEventReceipt(domain.FeishuEventReceipt{
			EventID:        eventID,
			BotID:          bot.ID,
			MessageID:      strings.TrimSpace(messageID),
			ReplyMessageID: strings.TrimSpace(replyMessageID),
			ChatID:         strings.TrimSpace(chatID),
			Action:         action,
			TopicID:        topicID,
			ReplyMD:        replyMD,
			ReplySent:      replySent,
			Attempts:       attempts,
			LastError:      strings.TrimSpace(lastErr),
		})
	}
}

func (h *feishuHandlers) scheduleFeishuReplyRetry(eventID string, bot domain.NotificationBot, messageID, chatID, action, topicID, replyMD string) {
	eventID = strings.TrimSpace(eventID)
	if eventID == "" || strings.TrimSpace(replyMD) == "" {
		return
	}
	h.feishuDedupMu.Lock()
	if h.feishuDedup == nil {
		h.feishuDedup = map[string]*feishuEventState{}
	}
	st, ok := h.feishuDedup[eventID]
	if !ok {
		initialAttempts := 0
		if h.repo != nil {
			if rec, found, err := h.repo.GetFeishuEventReceipt(eventID); err == nil && found {
				initialAttempts = rec.Attempts
				if rec.ReplySent {
					h.feishuDedup[eventID] = &feishuEventState{
						action:    rec.Action,
						topicID:   rec.TopicID,
						replyMD:   rec.ReplyMD,
						replySent: true,
						attempts:  rec.Attempts,
						updatedAt: rec.UpdatedAt,
					}
					h.feishuDedupMu.Unlock()
					return
				}
			}
		}
		st = &feishuEventState{
			action:    action,
			topicID:   topicID,
			replyMD:   replyMD,
			attempts:  initialAttempts,
			updatedAt: time.Now(),
		}
		h.feishuDedup[eventID] = st
	}
	if st.replySent || st.retrying {
		h.feishuDedupMu.Unlock()
		return
	}
	st.retrying = true
	h.feishuDedupMu.Unlock()

	go func() {
		backoffs := []time.Duration{
			750 * time.Millisecond,
			1500 * time.Millisecond,
			3 * time.Second,
			6 * time.Second,
			12 * time.Second,
			25 * time.Second,
		}
		defer func() {
			h.feishuDedupMu.Lock()
			if cur, exists := h.feishuDedup[eventID]; exists {
				cur.retrying = false
			}
			h.feishuDedupMu.Unlock()
		}()
		for _, wait := range backoffs {
			time.Sleep(wait)
			h.feishuDedupMu.Lock()
			cur, exists := h.feishuDedup[eventID]
			if !exists || cur.replySent {
				h.feishuDedupMu.Unlock()
				return
			}
			if cur.inFlight {
				h.feishuDedupMu.Unlock()
				continue
			}
			cur.inFlight = true
			cur.updatedAt = time.Now()
			h.feishuDedupMu.Unlock()

			retryCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			replyMsgID, err := h.replyFeishuEventWithID(retryCtx, bot, messageID, chatID, replyMD)
			cancel()
			if err == nil {
				h.finishFeishuEventWithReplyID(eventID, bot, messageID, replyMsgID, chatID, action, topicID, replyMD, true, "", false)
				return
			}
			log.Printf("[feishu-reply-retry] event=%s bot=%s failed: %v", eventID, bot.ID, err)
			h.finishFeishuEventWithReplyID(eventID, bot, messageID, "", chatID, action, topicID, replyMD, false, err.Error(), false)
		}
	}()
}

// recoverPendingFeishuReceipts resumes automatic redelivery for ALL recent unsent Feishu
// receipt cards persisted before a server restart using cursor-based pagination.
func (h *feishuHandlers) recoverPendingFeishuReceipts() {
	if h == nil || h.repo == nil || h.notifications == nil || h.notifications.service == nil {
		return
	}
	since := time.Now().UTC().Add(-30 * time.Minute)
	var afterCreated time.Time
	var afterID string
	const pageSize = 100
	for {
		pending, err := h.repo.ListPendingFeishuEventReceiptsPage(since, afterCreated, afterID, pageSize)
		if err != nil || len(pending) == 0 {
			return
		}
		for _, rec := range pending {
			afterCreated = rec.CreatedAt
			afterID = rec.EventID
			if rec.ReplySent || strings.TrimSpace(rec.ReplyMD) == "" {
				continue
			}
			bot, bErr := h.repo.NotificationBot(rec.BotID)
			if bErr != nil || !bot.Enabled || bot.NormalizedProvider() != domain.BotProviderFeishuApp {
				continue
			}
			h.scheduleFeishuReplyRetry(rec.EventID, bot, rec.MessageID, rec.ChatID, rec.Action, rec.TopicID, rec.ReplyMD)
		}
		if len(pending) < pageSize {
			return
		}
	}
}

type feishuEventEnvelope struct {
	Type      string `json:"type"`
	Challenge string `json:"challenge"`
	Token     string `json:"token"`
	Schema    string `json:"schema"`
	Header    struct {
		EventID   string `json:"event_id"`
		EventType string `json:"event_type"`
		Token     string `json:"token"`
		AppID     string `json:"app_id"`
	} `json:"header"`
	Event struct {
		Sender struct {
			SenderType string `json:"sender_type"`
			SenderID   struct {
				OpenID string `json:"open_id"`
				UserID string `json:"user_id"`
			} `json:"sender_id"`
		} `json:"sender"`
		Message struct {
			MessageID   string `json:"message_id"`
			RootID      string `json:"root_id"`
			ParentID    string `json:"parent_id"`
			ChatID      string `json:"chat_id"`
			ChatType    string `json:"chat_type"`
			MessageType string `json:"message_type"`
			Content     string `json:"content"`
			Mentions []feishuEventMention `json:"mentions"`
		} `json:"message"`
	} `json:"event"`
}

type feishuEventMention struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	ID   struct {
		OpenID  string `json:"open_id"`
		UserID  string `json:"user_id"`
		UnionID string `json:"union_id"`
	} `json:"id"`
}

type feishuMentionBinding struct {
	Key         string
	Name        string
	OpenID      string
	UserID      int64
	DisplayName string
	IsBot       bool
}

func (h *feishuHandlers) findFeishuBotForEvent(botParamID, appID, token, chatID string) (domain.NotificationBot, bool) {
	if h.repo == nil {
		return domain.NotificationBot{}, false
	}
	if botParamID = strings.TrimSpace(botParamID); botParamID != "" {
		if b, err := h.repo.NotificationBot(botParamID); err == nil && b.Enabled && b.NormalizedProvider() == domain.BotProviderFeishuApp {
			return b, true
		}
	}
	var fallback *domain.NotificationBot
	for _, p := range h.repo.Projects() {
		bots, err := h.repo.NotificationBots(p.ID)
		if err != nil {
			continue
		}
		for _, b := range bots {
			if !b.Enabled || b.NormalizedProvider() != domain.BotProviderFeishuApp {
				continue
			}
			matched := (appID != "" && b.BotID == appID) || (token != "" && b.VerificationToken != "" && b.VerificationToken == token)
			if !matched {
				continue
			}
			if chatID != "" && b.Target != nil && strings.TrimSpace(b.Target.ID) == chatID {
				return b, true
			}
			if fallback == nil {
				cp := b
				fallback = &cp
			}
		}
	}
	if fallback != nil {
		return *fallback, true
	}
	return domain.NotificationBot{}, false
}

// handleFeishuWSEvent handles events delivered over Feishu Open Platform official
// WebSocket Long Connection (wss://) — zero public webhook URL required.
func (h *feishuHandlers) handleFeishuWSEvent(ctx context.Context, bot domain.NotificationBot, _ string, rawPayload []byte) error {
	var env feishuEventEnvelope
	if err := json.Unmarshal(rawPayload, &env); err != nil {
		return fmt.Errorf("decode feishu ws event: %w", err)
	}
	// Resolve the most specific project-bound bot when one AppID serves multiple projects/chats.
	if resolved, ok := h.findFeishuBotForEvent("", nonEmptyStr(strings.TrimSpace(env.Header.AppID), bot.BotID), strings.TrimSpace(env.Header.Token), strings.TrimSpace(env.Event.Message.ChatID)); ok {
		bot = resolved
	}
	_, _, err := h.processFeishuEvent(ctx, bot, env)
	return err
}

// feishuEvents handles official Feishu Open Platform HTTP Event Subscription callbacks:
// 1. url_verification challenge handshake
// 2. im.message.receive_v1: full Webuddy daily coordination commands or topic creation
func (h *feishuHandlers) feishuEvents(c *gin.Context) {
	var env feishuEventEnvelope
	if err := c.ShouldBindJSON(&env); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid feishu event payload"})
		return
	}

	botParamID := strings.TrimSpace(c.Param("botId"))
	token := strings.TrimSpace(env.Header.Token)
	if token == "" {
		token = strings.TrimSpace(env.Token)
	}
	bot, hasBot := h.findFeishuBotForEvent(botParamID, strings.TrimSpace(env.Header.AppID), token, strings.TrimSpace(env.Event.Message.ChatID))
	if hasBot && bot.VerificationToken != "" && token != bot.VerificationToken {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid feishu verification token"})
		return
	}
	if authRequired() && env.Type != "url_verification" && (!hasBot || strings.TrimSpace(bot.VerificationToken) == "" || token != bot.VerificationToken) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "feishu verification token is required when auth is enabled"})
		return
	}

	// 1. Official URL verification challenge.
	if env.Type == "url_verification" && strings.TrimSpace(env.Challenge) != "" {
		c.JSON(http.StatusOK, gin.H{"challenge": env.Challenge})
		return
	}
	if !hasBot {
		c.JSON(http.StatusOK, gin.H{"ok": false, "error": "no matching enabled feishu_app bot configured"})
		return
	}

	action, topicID, err := h.processFeishuEvent(c.Request.Context(), bot, env)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	resp := gin.H{"ok": true, "action": action}
	if topicID != "" {
		resp["topicId"] = topicID
	}
	c.JSON(http.StatusOK, resp)
}

func (h *feishuHandlers) processFeishuEvent(ctx context.Context, bot domain.NotificationBot, env feishuEventEnvelope) (string, string, error) {
	eventID := strings.TrimSpace(env.Header.EventID)
	msgID := env.Event.Message.MessageID
	chatID := env.Event.Message.ChatID
	prev, retryReply, skip := h.beginFeishuEvent(eventID)
	if skip {
		tid := ""
		if prev != nil {
			tid = prev.topicID
		}
		return "deduplicated", tid, nil
	}
	if retryReply && prev != nil {
		if replyMsgID, err := h.replyFeishuEventWithID(ctx, bot, msgID, chatID, prev.replyMD); err != nil {
			h.finishFeishuEventWithReplyID(eventID, bot, msgID, "", chatID, prev.action, prev.topicID, prev.replyMD, false, err.Error(), false)
			h.scheduleFeishuReplyRetry(eventID, bot, msgID, chatID, prev.action, prev.topicID, prev.replyMD)
			return "reply_failed", prev.topicID, err
		} else {
			h.finishFeishuEventWithReplyID(eventID, bot, msgID, replyMsgID, chatID, prev.action, prev.topicID, prev.replyMD, true, "", false)
			return "reply_retried", prev.topicID, nil
		}
	}

	action, topicID, replyMD, err := h.executeFeishuEvent(ctx, bot, env)
	if err != nil {
		h.finishFeishuEventWithReplyID(eventID, bot, msgID, "", chatID, "", "", "", false, err.Error(), true)
		return action, topicID, err
	}
	if strings.TrimSpace(replyMD) == "" {
		h.finishFeishuEventWithReplyID(eventID, bot, msgID, "", chatID, action, topicID, "", true, "", false)
		return action, topicID, nil
	}
	replyMsgID, repErr := h.replyFeishuEventWithID(ctx, bot, msgID, chatID, replyMD)
	if repErr != nil {
		// Durably preserve committed action/topicID & replyMD with replySent=false and
		// schedule bounded automatic background redelivery (deduplicated against manual/Feishu replays).
		h.finishFeishuEventWithReplyID(eventID, bot, msgID, "", chatID, action, topicID, replyMD, false, repErr.Error(), false)
		h.scheduleFeishuReplyRetry(eventID, bot, msgID, chatID, action, topicID, replyMD)
		return "reply_failed", topicID, repErr
	}
	h.finishFeishuEventWithReplyID(eventID, bot, msgID, replyMsgID, chatID, action, topicID, replyMD, true, "", false)
	return action, topicID, nil
}

func (h *feishuHandlers) executeFeishuEvent(ctx context.Context, bot domain.NotificationBot, env feishuEventEnvelope) (string, string, string, error) {
	if env.Header.EventType != "im.message.receive_v1" {
		return "ignored:" + env.Header.EventType, "", "", nil
	}
	if st := strings.ToLower(strings.TrimSpace(env.Event.Sender.SenderType)); st == "app" || st == "bot" {
		return "ignored:bot_sender", "", "", nil
	}

	var textBody struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal([]byte(env.Event.Message.Content), &textBody)
	rawText := strings.TrimSpace(textBody.Text)
	if rawText == "" {
		return "ignored:empty_text", "", "", nil
	}

	hasMention := len(env.Event.Message.Mentions) > 0 || feishuMentionRe.MatchString(rawText)
	cleanText, mentionBindings := h.preprocessFeishuMentions(bot, rawText, env.Event.Message.Mentions)
	if cleanText == "" {
		cleanText = "/help"
	}

	// In group chats, only respond when @mentioned or invoked with an explicit slash command
	// so casual human-to-human chatter never accidentally spawns Webuddy topics.
	if strings.EqualFold(strings.TrimSpace(env.Event.Message.ChatType), "group") && !hasMention && !strings.HasPrefix(cleanText, "/") {
		return "ignored:group_unmentioned", "", "", nil
	}

	senderOpenID := strings.TrimSpace(env.Event.Sender.SenderID.OpenID)
	senderLabel := senderOpenID
	if senderLabel == "" {
		senderLabel = "feishu-user"
	}
	publicBase := ""
	if h.notifications != nil && h.notifications.service != nil {
		publicBase = strings.TrimRight(strings.TrimSpace(h.notifications.service.PublicURL), "/")
	}

	// Allow optional "#projectName ...", "[projectName] ...", "【projectName】...", or "＃projectName..."
	// routing override. When the user specifies an explicit project tag, it becomes a HARD scope constraint
	// for both creation AND all subsequent commands (show/reply/dispatch/approve/return/accept).
	projectID := bot.ProjectID
	explicitProject := false
	effectiveText := cleanText
	if hasTag, tag, rest := parseFeishuProjectTag(cleanText); hasTag {
		resolvedProj, ambiguous := h.resolveFeishuProject(tag)
		if len(ambiguous) > 1 {
			return "ambiguous_project", "", fmt.Sprintf("### 项目名称存在歧义，已停止操作\n标签 `#%s` 同时匹配到多个项目：%s。\n请使用更精确的项目名或项目 Key 重新发送。", tag, strings.Join(ambiguous, "、")), nil
		}
		if resolvedProj == "" {
			available := h.listFeishuAvailableProjectNames()
			hint := ""
			if len(available) > 0 {
				hint = "\n可选项目：" + strings.Join(available, "、")
			}
			return "unknown_project", "", fmt.Sprintf("### 未找到指定项目\n未匹配到项目 `%s`，已停止操作以避免影响其他项目。%s\n请修改 `#项目名` 后重新发送。", tag, hint), nil
		}
		if strings.TrimSpace(rest) == "" {
			return "empty_project_body", "", fmt.Sprintf("### 请补充具体需求内容\n已识别目标项目 **%s**（`#%s`），但需求正文为空，已停止建单。\n示例：`#%s 需求描述`", h.projectDisplayName(resolvedProj), tag, tag), nil
		}
		projectID = resolvedProj
		explicitProject = true
		effectiveText = strings.TrimSpace(rest)
	}

	lower := strings.ToLower(effectiveText)
	fields := strings.Fields(effectiveText)
	cmd := ""
	if len(fields) > 0 {
		cmd = strings.ToLower(fields[0])
	}

	// 1. /help
	if cmd == "/help" || cmd == "help" || cmd == "帮助" || cmd == "?" || cmd == "？" {
		return "help", "", h.buildFeishuHelpMarkdown(projectID, publicBase), nil
	}

	// 2. /status
	if lower == "/status" || lower == "status" || effectiveText == "进度" || effectiveText == "待办" || effectiveText == "查看进度" {
		return "status", "", h.buildFeishuProjectStatusMarkdown(projectID, publicBase), nil
	}

	// 3. /devices
	if cmd == "/devices" || cmd == "devices" || cmd == "设备" || cmd == "机器" {
		return "devices", "", h.buildFeishuDevicesMarkdown(publicBase), nil
	}

	// 4. /show <id>
	if cmd == "/show" || cmd == "详情" || cmd == "查看" {
		ref := ""
		if len(fields) >= 2 {
			ref = fields[1]
		}
		topic, errMsg := h.resolveFeishuTopic(projectID, ref, false, explicitProject)
		if errMsg != "" {
			return "show_error", "", "### 无法定位任务\n" + errMsg, nil
		}
		return "show", topic.ID, h.buildFeishuTopicDetailMarkdown(topic, publicBase), nil
	}

	// 5. /reply <id> <answer>  (supports "回复：", "回复:", "答复：", "回复...", copied multi-line cards, URLs, bold keys, and message quotes)
	quotedTopicID, hasQuoteRef := h.resolveQuotedFeishuTopicID(bot, env)
	isReplyCmd := false
	replyRest := ""
	if cmd == "/reply" || cmd == "回复" || cmd == "答复" {
		isReplyCmd = true
		replyRest = strings.TrimSpace(strings.TrimPrefix(effectiveText, fields[0]))
	} else if m := feishuReplyCmdPrefixRe.FindStringSubmatch(effectiveText); len(m) == 2 {
		isReplyCmd = true
		replyRest = strings.TrimSpace(m[1])
	} else if m := feishuReplyNoGapCmdRe.FindStringSubmatch(effectiveText); len(m) == 2 {
		candRest := strings.TrimSpace(m[1])
		parsedCand := h.parseFeishuReplyStructure(candRest)
		if quotedTopicID != "" || hasQuoteRef || parsedCand.explicit || parsedCand.malformed || len(parsedCand.cardProjects) > 0 {
			isReplyCmd = true
			replyRest = candRest
		}
	}
	if isReplyCmd {
		parsed := h.parseFeishuReplyStructure(replyRest)
		var topic domain.WorkItem
		var errMsg, answer string
		if parsed.malformed {
			return "reply_error", "", "### 回复失败\n未能识别完整的任务编号，为避免答错任务已停止提交。\n\n用法：`回复 <任务短ID> <答复内容>`", nil
		}
		replyProjectID := projectID
		replyExplicitProject := explicitProject
		if len(parsed.cardProjects) > 0 {
			resolvedCardProjID := ""
			for _, cpName := range parsed.cardProjects {
				cardProjID, ambig := h.resolveFeishuProject(cpName)
				if cardProjID == "" {
					if len(ambig) > 0 {
						return "reply_error", "", fmt.Sprintf("### 回复目标不明确，已停止提交\n复制内容中的项目「%s」匹配到多个项目（%s），请明确指定项目和任务短号。", cpName, strings.Join(ambig, "、")), nil
					}
					return "reply_error", "", fmt.Sprintf("### 回复失败\n未能识别复制内容中的项目「%s」，为避免答错项目已停止提交。", cpName), nil
				}
				if resolvedCardProjID != "" && resolvedCardProjID != cardProjID {
					return "reply_error", "", fmt.Sprintf(
						"### 回复目标冲突，已停止提交\n消息中同时出现了指向不同项目的卡片：「%s」与「%s」。请确认目标后重新发送。",
						h.projectDisplayName(resolvedCardProjID), h.projectDisplayName(cardProjID),
					), nil
				}
				resolvedCardProjID = cardProjID
			}
			if explicitProject && resolvedCardProjID != projectID {
				return "reply_error", "", fmt.Sprintf(
					"### 回复目标冲突，已停止提交\n消息指定的项目「%s」与复制卡片中的项目「%s」不一致，为避免答错项目已停止提交。",
					h.projectDisplayName(projectID), h.projectDisplayName(resolvedCardProjID),
				), nil
			}
			replyProjectID = resolvedCardProjID
			replyExplicitProject = true
		}
		if parsed.explicit && len(parsed.refs) > 0 {
			// Verify EVERY extracted reference (card short ID, issue key, URL, Markdown link label, trailing short ID)
			// resolves cleanly and agrees on the EXACT same workItem and project!
			answer = parsed.answer
			var resolved domain.WorkItem
			for idxRef, ref := range parsed.refs {
				candTopic, refErr := h.resolveFeishuTopic(replyProjectID, ref, true, replyExplicitProject)
				if refErr != "" {
					errMsg = refErr
					break
				}
				if idxRef == 0 {
					resolved = candTopic
				} else if candTopic.ID != resolved.ID {
					return "reply_error", "", fmt.Sprintf(
						"### 回复目标冲突，已停止提交\n消息中同时出现了指向不同任务的引用：「%s」（`%s`）与「%s」（`%s`）。请确认目标后重新发送。",
						resolved.Title, feishuShortID(resolved.ID), candTopic.Title, feishuShortID(candTopic.ID),
					), nil
				}
			}
			topic = resolved
			if errMsg == "" && quotedTopicID != "" && topic.ID != quotedTopicID {
				quotedTitle := quotedTopicID
				if qt, ok := h.getWorkItemAsTopic(quotedTopicID); ok && strings.TrimSpace(qt.Title) != "" {
					quotedTitle = fmt.Sprintf("「%s」（`%s`）", qt.Title, feishuShortID(qt.ID))
				}
				return "reply_error", "", fmt.Sprintf("### 回复目标冲突，已停止提交\n你引用的消息对应任务 %s，但消息中指定的编号指向任务「%s」（`%s`）。请确认目标后重新发送。", quotedTitle, topic.Title, feishuShortID(topic.ID)), nil
			}
			if errMsg == "" {
				answer = stripCopiedFeishuTopicPrefix(answer, topic)
			}
		} else if quotedTopicID != "" {
			qt, ok := h.getWorkItemAsTopic(quotedTopicID)
			if !ok {
				return "reply_error", "", "### 回复失败\n所引用消息对应的任务不存在，请改用 `回复 <任务短ID> <答复内容>`。", nil
			}
			if replyExplicitProject && qt.ProjectID != replyProjectID {
				return "reply_error", "", fmt.Sprintf(
					"### 回复目标冲突，已停止提交\n所引用消息属于项目「%s」（任务 `%s`），但消息指定了项目「%s」。请确认项目后重试。",
					h.projectDisplayName(qt.ProjectID), feishuShortID(qt.ID), h.projectDisplayName(replyProjectID),
				), nil
			}
			topic = qt
			answer = trimFeishuReplyAnswerPrefix(parsed.answer)
			if len(parsed.cardProjects) > 0 {
				answer = stripCopiedFeishuTopicPrefix(answer, topic)
			}
		} else if hasQuoteRef {
			return "reply_error", "", "### 无法确认所引用消息对应的任务\n未找到该引用消息关联的协作任务，为避免答错项目已停止提交。\n请改用：`回复 <任务短ID> <答复内容>`", nil
		} else {
			topic, errMsg = h.resolveFeishuTopic(replyProjectID, "", true, replyExplicitProject)
			answer = trimFeishuReplyAnswerPrefix(parsed.answer)
			if errMsg == "" && len(parsed.cardProjects) > 0 {
				answer = stripCopiedFeishuTopicPrefix(answer, topic)
			}
		}
		if errMsg != "" {
			return "reply_error", "", "### 回复失败\n" + errMsg + "\n\n用法：`回复 <任务短ID> <答复内容>`", nil
		}
		if strings.TrimSpace(answer) == "" {
			return "reply_error", topic.ID, "### 回复失败\n请填写具体答复内容，例如：`回复 " + feishuShortID(topic.ID) + " 保留空表头并采用分整型`", nil
		}
		qID := h.latestOpenQuestionID(topic.ID)
		if qID == "" {
			return "reply_no_open_question", topic.ID, fmt.Sprintf("### 任务「%s」当前没有待答复的阻塞问题\n%s", topic.Title, feishuTopicLinkLine(publicBase, topic.ID)), nil
		}
		code, body := h.invokeFeishuInternalAPI(ctx, bot, senderOpenID, http.MethodPost,
			"/api/v1/work-items/"+url.PathEscape(topic.ID)+"/entries",
			map[string]any{"kind": "comment", "parentEntryId": qID, "bodyMarkdown": answer},
		)
		if code >= 400 {
			return "reply_failed", topic.ID, fmt.Sprintf("### 回复提交失败（HTTP %d）\n%s\n%s", code, extractFeishuAPIError(body), feishuTopicLinkLine(publicBase, topic.ID)), nil
		}
		return "replied_question", topic.ID, fmt.Sprintf("### 已提交答复并唤醒执行端\n任务：**%s**（`%s`）\n答复：%s\n%s", topic.Title, feishuShortID(topic.ID), answer, feishuTopicLinkLine(publicBase, topic.ID)), nil
	}

	// 6. /dispatch <device> <tool> <id>
	if cmd == "/dispatch" || cmd == "派发" || cmd == "执行" {
		if len(fields) < 4 {
			return "dispatch_usage", "", "### 派发格式提示\n用法：`派发 <设备关键词> <工具> <任务短ID>`\n示例：`派发 laptop claude ab12cd34` 或 `派发 mac codex ab12cd34`\n发送 `设备` 可查看所有在线设备与可用工具。", nil
		}
		devQuery, toolName, topicRef := fields[1], strings.ToLower(strings.TrimSpace(fields[2])), fields[3]
		dev, devErr := h.resolveFeishuDevice(devQuery)
		if devErr != "" {
			return "dispatch_error", "", "### 无法匹配目标设备\n" + devErr + "\n发送 `设备` 查看在线列表。", nil
		}
		topic, topicErr := h.resolveFeishuTopic(projectID, topicRef, false, explicitProject)
		if topicErr != "" {
			return "dispatch_error", "", "### 无法定位任务\n" + topicErr, nil
		}
		code, body := h.invokeFeishuInternalAPI(ctx, bot, senderOpenID, http.MethodPost,
			"/api/v1/work-items/"+url.PathEscape(topic.ID)+"/dispatch",
			map[string]any{
				"executorTool": toolName,
				"note":         fmt.Sprintf("通过飞书派发到设备 %s (%s)", dev.Name, dev.ID),
			},
		)
		if code >= 400 {
			return "dispatch_failed", topic.ID, fmt.Sprintf("### 派发失败（HTTP %d）\n%s\n%s", code, extractFeishuAPIError(body), feishuTopicLinkLine(publicBase, topic.ID)), nil
		}
		return "dispatched", topic.ID, fmt.Sprintf("### 已派发任务到执行设备\n任务：**%s**（`%s`）\n目标设备：**%s**（`%s/%s`）\n执行工具：`%s`\n%s",
			topic.Title, feishuShortID(topic.ID), dev.Name, dev.OS, dev.Arch, toolName, feishuTopicLinkLine(publicBase, topic.ID)), nil
	}

	// 7. /approve <id> [note] (PR3 formal review approval)
	if cmd == "/approve" || cmd == "复核通过" || cmd == "通过复核" {
		rest := strings.TrimSpace(strings.TrimPrefix(effectiveText, fields[0]))
		topicRef, note := parseFeishuTopicAndRest(rest)
		topic, errMsg := h.resolveFeishuTopic(projectID, topicRef, false, explicitProject)
		if errMsg != "" {
			return "approve_error", "", "### 正式复核失败\n" + errMsg + "\n用法：`复核通过 <任务短ID> [复核意见]`", nil
		}
		candID, verLabel := h.latestCandidateID(topic.ID)
		if candID == "" {
			return "approve_no_candidate", topic.ID, fmt.Sprintf("### 正式复核失败\n任务「%s」当前尚无待复核交付候选。\n%s", topic.Title, feishuTopicLinkLine(publicBase, topic.ID)), nil
		}
		if note == "" {
			note = "通过飞书协作助手确认复核通过"
		}
		nonce, candObj, chalCode, chalBody := h.issueFeishuConfirmChallenge(ctx, bot, senderOpenID, topic.ID, candID, domain.ConfirmActionReviewApprove)
		if chalCode >= 400 {
			return "approve_failed", topic.ID, fmt.Sprintf("### 正式复核未通过（HTTP %d）\n%s\n%s", chalCode, extractFeishuAPIError(chalBody), feishuTopicLinkLine(publicBase, topic.ID)), nil
		}
		code, body := h.invokeFeishuInternalAPI(ctx, bot, senderOpenID, http.MethodPost,
			"/api/v1/work-items/"+url.PathEscape(topic.ID)+"/candidates/"+url.PathEscape(candID)+"/reviews",
			map[string]any{
				"decision":                 "approved",
				"note":                     note,
				"requestId":                "feishu-" + nonEmptyStr(env.Header.EventID, randomID()),
				"challengeNonce":           nonce,
				"expectedTreeSha":          candObj.TreeSHA,
				"expectedContextVersion":   topic.ContextVersion,
				"expectedDecisionRevision": topic.DecisionRevision,
				"expectedRound":            topic.ActiveRound,
			},
		)
		if code >= 400 {
			return "approve_failed", topic.ID, fmt.Sprintf("### 正式复核未通过（HTTP %d）\n%s\n%s", code, extractFeishuAPIError(body), feishuTopicLinkLine(publicBase, topic.ID)), nil
		}
		return "approved_review", topic.ID, fmt.Sprintf("### 正式复核已通过（%s）\n任务：**%s**（`%s`）\n意见：%s\n状态：已解锁业务签收\n%s",
			nonEmptyStr(verLabel, "当前版本"), topic.Title, feishuShortID(topic.ID), note, feishuTopicLinkLine(publicBase, topic.ID)), nil
	}

	// 8. /return <id> <reason>
	if cmd == "/return" || cmd == "退回" || cmd == "返修" {
		rest := strings.TrimSpace(strings.TrimPrefix(effectiveText, fields[0]))
		topicRef, feedback := parseFeishuTopicAndRest(rest)
		topic, errMsg := h.resolveFeishuTopic(projectID, topicRef, false, explicitProject)
		if errMsg != "" {
			return "return_error", "", "### 退回返修失败\n" + errMsg + "\n用法：`退回 <任务短ID> <退回原因与修改要求>`", nil
		}
		if strings.TrimSpace(feedback) == "" {
			return "return_error", topic.ID, "### 退回返修失败\n请填写具体修改意见，例如：`退回 " + feishuShortID(topic.ID) + " 补齐单测并修复金额精度`", nil
		}
		candID, verLabel := h.latestCandidateID(topic.ID)
		if candID == "" {
			return "return_error", topic.ID, "### 退回返修失败\n当前尚无待处理候选版本。", nil
		}
		nonce, candObj, chalCode, chalBody := h.issueFeishuConfirmChallenge(ctx, bot, senderOpenID, topic.ID, candID, domain.ConfirmActionReviewReturn)
		if chalCode >= 400 {
			return "return_failed", topic.ID, fmt.Sprintf("### 退回返修失败（HTTP %d）\n%s\n%s", chalCode, extractFeishuAPIError(chalBody), feishuTopicLinkLine(publicBase, topic.ID)), nil
		}
		code, body := h.invokeFeishuInternalAPI(ctx, bot, senderOpenID, http.MethodPost,
			"/api/v1/work-items/"+url.PathEscape(topic.ID)+"/candidates/"+url.PathEscape(candID)+"/reviews",
			map[string]any{
				"decision":                 "returned",
				"note":                     feedback,
				"requestId":                "feishu-" + nonEmptyStr(env.Header.EventID, randomID()),
				"challengeNonce":           nonce,
				"expectedTreeSha":          candObj.TreeSHA,
				"expectedContextVersion":   topic.ContextVersion,
				"expectedDecisionRevision": topic.DecisionRevision,
				"expectedRound":            topic.ActiveRound,
			},
		)
		if code >= 400 {
			return "return_failed", topic.ID, fmt.Sprintf("### 退回返修失败（HTTP %d）\n%s\n%s", code, extractFeishuAPIError(body), feishuTopicLinkLine(publicBase, topic.ID)), nil
		}
		return "returned", topic.ID, fmt.Sprintf("### 已退回返修（%s）\n任务：**%s**（`%s`）\n修改意见：%s\n状态：已通知执行端按新要求继续推进\n%s",
			nonEmptyStr(verLabel, "当前版本"), topic.Title, feishuShortID(topic.ID), feedback, feishuTopicLinkLine(publicBase, topic.ID)), nil
	}

	// 9. /accept <id> [note]
	if cmd == "/accept" || cmd == "签收" || cmd == "验收通过" {
		rest := strings.TrimSpace(strings.TrimPrefix(effectiveText, fields[0]))
		topicRef, note := parseFeishuTopicAndRest(rest)
		topic, errMsg := h.resolveFeishuTopic(projectID, topicRef, false, explicitProject)
		if errMsg != "" {
			return "accept_error", "", "### 业务签收失败\n" + errMsg + "\n用法：`签收 <任务短ID> [验收备注]`", nil
		}
		candID, verLabel := h.latestCandidateID(topic.ID)
		if candID == "" {
			return "accept_no_candidate", topic.ID, fmt.Sprintf("### 业务签收失败\n任务「%s」当前没有可签收的交付版本。\n%s", topic.Title, feishuTopicLinkLine(publicBase, topic.ID)), nil
		}
		if note == "" {
			note = "通过飞书协作助手确认业务签收"
		}
		nonce, candObj, chalCode, chalBody := h.issueFeishuConfirmChallenge(ctx, bot, senderOpenID, topic.ID, candID, domain.ConfirmActionSignoffAccept)
		if chalCode >= 400 {
			return "accept_failed", topic.ID, fmt.Sprintf("### 业务签收未放行（HTTP %d）\n%s\n%s", chalCode, extractFeishuAPIError(chalBody), feishuTopicLinkLine(publicBase, topic.ID)), nil
		}
		code, body := h.invokeFeishuInternalAPI(ctx, bot, senderOpenID, http.MethodPost,
			"/api/v1/work-items/"+url.PathEscape(topic.ID)+"/candidates/"+url.PathEscape(candID)+"/signoffs",
			map[string]any{
				"stage":                    "business_accepted",
				"note":                     note,
				"requestId":                "feishu-so-" + nonEmptyStr(env.Header.EventID, randomID()),
				"challengeNonce":           nonce,
				"expectedTreeSha":          candObj.TreeSHA,
				"expectedContextVersion":   topic.ContextVersion,
				"expectedDecisionRevision": topic.DecisionRevision,
				"expectedRound":            topic.ActiveRound,
			},
		)
		if code >= 400 {
			return "accept_failed", topic.ID, fmt.Sprintf("### 业务签收未放行（HTTP %d）\n%s\n%s", code, extractFeishuAPIError(body), feishuTopicLinkLine(publicBase, topic.ID)), nil
		}
		return "accepted", topic.ID, fmt.Sprintf("### 业务验收已签收完成（%s）\n任务：**%s**（`%s`）\n备注：%s\n%s",
			nonEmptyStr(verLabel, "当前版本"), topic.Title, feishuShortID(topic.ID), note, feishuTopicLinkLine(publicBase, topic.ID)), nil
	}

	// P1-2: When the user quotes a task that currently has an open blocking question without writing
	// an explicit command word (and without specifying a #project or explicit create prefix), NEVER
	// silently create a new unrelated topic in the default project — ask whether to reply or create.
	if quotedTopicID != "" && !explicitProject && !isExplicitFeishuCreateIntent(effectiveText) {
		if qID := h.latestOpenQuestionID(quotedTopicID); qID != "" {
			qtTitle := quotedTopicID
			if qt, ok := h.getWorkItemAsTopic(quotedTopicID); ok && strings.TrimSpace(qt.Title) != "" {
				qtTitle = qt.Title
			}
			shortRef := feishuShortID(quotedTopicID)
			defaultProjName := h.projectDisplayName(projectID)
			return "reply_confirm_needed", quotedTopicID, fmt.Sprintf(
				"### 请确认意图：回复此问题 还是 另建需求？\n你引用的任务「%s」（短号 `%s`）当前存在待答复问题，为避免在默认项目「%s」中误建新任务，系统已暂停处理：\n- **回复此问题**：请发送 `回复 %s %s`\n- **在默认项目「%s」另建需求**：请发送 `新建 %s`（或加上 `#项目名` 指定目标项目）",
				qtTitle, shortRef, defaultProjName, shortRef, effectiveText, defaultProjName, effectiveText,
			), nil
		}
	}

	// 10. Default: create a real Webuddy work-request (linked issue + collab topic + roles + takeover)
	// so every Feishu demand binds the real signer and immediately enters teammates' personal inbox.
	displayEffectiveText := renderFeishuMentionsForDisplay(effectiveText, mentionBindings)
	title := feishuFirstLineTitle(displayEffectiveText)
	docMarkdown := fmt.Sprintf("# %s\n\n> 来自飞书会话 `%s`（发送者 `%s`）\n\n%s\n", title, env.Event.Message.ChatID, senderLabel, displayEffectiveText)
	actor := h.resolveFeishuActorUser(bot, senderOpenID)
	actorUID := int64(0)
	if actor != nil {
		actorUID = actor.ID
	}
	assigneeUID, reviewerUID, signerUID, acceptanceCriteria, roleErr := h.parseFeishuInlineRoles(bot.BotID, projectID, effectiveText, actorUID, mentionBindings)
	if roleErr != "" {
		return "invalid_role", "", roleErr, nil
	}
	var createdTopic domain.WorkItem
	if h.router != nil {
		wrPayload := map[string]any{
			"projectId": projectID,
			"title":     title,
			"prompt":    docMarkdown,
			"requestId": "feishu-wr-" + nonEmptyStr(env.Header.EventID, randomID()),
		}
		if strings.TrimSpace(acceptanceCriteria) != "" {
			wrPayload["acceptanceCriteria"] = strings.TrimSpace(acceptanceCriteria)
		}
		if assigneeUID > 0 {
			wrPayload["assigneeUserId"] = assigneeUID
		}
		if reviewerUID > 0 {
			wrPayload["reviewerUserId"] = reviewerUID
		}
		if signerUID > 0 {
			wrPayload["signerUserId"] = signerUID
		}
		code, body := h.invokeFeishuInternalAPI(ctx, bot, senderOpenID, http.MethodPost, "/api/v1/work-items/smart-entry", wrPayload)
		if code >= 200 && code < 300 {
			var wrOut struct {
				WorkItem domain.WorkItem `json:"workItem"`
			}
			if json.Unmarshal(body, &wrOut) == nil && strings.TrimSpace(wrOut.WorkItem.ID) != "" {
				createdTopic = wrOut.WorkItem
			}
		} else if code >= 400 && code < 500 {
			return "create_failed", "", fmt.Sprintf("### 创建协作任务失败（HTTP %d）\n%s", code, extractFeishuAPIError(body)), nil
		}
	}
	if strings.TrimSpace(createdTopic.ID) == "" {
		now := time.Now().UTC()
		actor := h.resolveFeishuActorUser(bot, senderOpenID)
		creatorName := "飞书(" + senderLabel + ")"
		fallbackSignerUID := signerUID
		fallbackSignerName := ""
		if actor != nil {
			creatorName = nonEmptyStr(actor.ChineseName, actor.LoginName)
			if fallbackSignerUID == 0 && h.userCanAccessProjectMember(projectID, actor.ID, true) {
				fallbackSignerUID = actor.ID
				fallbackSignerName = creatorName
			}
		}
		if fallbackSignerUID > 0 && fallbackSignerName == "" {
			fallbackSignerName = h.lookupUserDisplayName(fallbackSignerUID)
		}
		wi := domain.WorkItem{
			ProjectID:          projectID,
			Title:              title,
			IntentMarkdown:     docMarkdown,
			AcceptanceCriteria: strings.TrimSpace(acceptanceCriteria),
			Kind:               domain.WorkItemKindFeature,
			Priority:           domain.WorkItemPriorityMedium,
			Status:             domain.WorkItemStatusActive,
			DeliveryStage:      domain.DeliveryStageNotStarted,
			AssigneeUserID:     assigneeUID,
			AssigneeName:       h.lookupUserDisplayName(assigneeUID),
			ReviewerUserID:     reviewerUID,
			ReviewerName:       h.lookupUserDisplayName(reviewerUID),
			SignerUserID:       fallbackSignerUID,
			SignerName:         fallbackSignerName,
			CreatedBy:          creatorName,
			UpdatedBy:          creatorName,
			CreatedAt:          now,
			UpdatedAt:          now,
		}
		saved, err := h.repo.CreateWorkItem(wi)
		if err != nil {
			return "", "", "", err
		}
		createdTopic = saved
		defaultEventHub.publish("work_item_changed", projectID, createdTopic.ID)
	}

	topicID := createdTopic.ID
	projLabel := h.projectDisplayName(projectID)
	roleParts := []string{}
	if createdTopic.AssigneeName != "" {
		roleParts = append(roleParts, "执行 "+createdTopic.AssigneeName)
	} else {
		roleParts = append(roleParts, "待同事接手")
	}
	if createdTopic.ReviewerName != "" {
		roleParts = append(roleParts, "复核 "+createdTopic.ReviewerName)
	}
	if createdTopic.SignerName != "" {
		roleParts = append(roleParts, "签收 "+createdTopic.SignerName)
	}
	replyLines := []string{
		"### 已同步到 Webuddy 协作任务",
		fmt.Sprintf("项目：**%s**", projLabel),
		fmt.Sprintf("任务：**%s**（短号 `%s`）", title, feishuShortID(topicID)),
		fmt.Sprintf("分工：%s", strings.Join(roleParts, " · ")),
		"状态：已建单并推送至项目成员待办、工作台与无限画布",
		h.buildFeishuQuickDispatchHint(feishuShortID(topicID)),
	}
	if link := feishuTopicLinkLine(publicBase, topicID); link != "" {
		replyLines = append(replyLines, link)
	}
	return "created_topic", topicID, strings.Join(replyLines, "\n"), nil
}

func feishuFirstLineTitle(text string) string {
	first := ""
	for _, line := range strings.Split(text, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			first = trimmed
			break
		}
	}
	if first == "" {
		first = strings.TrimSpace(text)
	}
	runes := []rune(first)
	if len(runes) > 48 {
		return string(runes[:46]) + "…"
	}
	return first
}

func (h *feishuHandlers) buildFeishuQuickDispatchHint(shortID string) string {
	if h.repo != nil {
		if devs, err := h.repo.ListCollabDevices(); err == nil {
			for _, d := range devs {
				if !isFeishuDeviceOnline(d) {
					continue
				}
				tools := d.Tools
				if len(tools) == 0 && strings.TrimSpace(d.ToolsJSON) != "" {
					_ = json.Unmarshal([]byte(d.ToolsJSON), &tools)
				}
				tool := "codex"
				for _, t := range tools {
					tl := strings.ToLower(strings.TrimSpace(t))
					if tl == "codex" || tl == "claude" {
						tool = tl
						break
					}
				}
				devRef := nonEmptyStr(strings.TrimSpace(d.Name), d.ID)
				return fmt.Sprintf("快捷协同：回复 `派发 %s %s %s` 可直接交由当前在线设备执行，或回复 `进度` 查看全局进展", devRef, tool, shortID)
			}
		}
	}
	return fmt.Sprintf("快捷协同：发送 `设备` 查看在线执行设备后回复 `派发 <设备名> <工具> %s`，或回复 `进度` 查看全局进展", shortID)
}

func parseFeishuProjectTag(cleanText string) (hasTag bool, tag string, rest string) {
	s := strings.TrimSpace(cleanText)
	if s == "" {
		return false, "", s
	}
	// Normalize fullwidth Chinese brackets 【...】 and fullwidth hash ＃ at the leading tag position.
	if strings.HasPrefix(s, "[") || strings.HasPrefix(s, "【") {
		openLen := 1
		closeMark := "]"
		if strings.HasPrefix(s, "【") {
			openLen = len("【")
			closeMark = "】"
		}
		end := strings.Index(s[openLen:], closeMark)
		if end <= 0 {
			return false, "", s
		}
		candidate := strings.TrimSpace(s[openLen : openLen+end])
		if candidate == "" || strings.ContainsAny(candidate, "\r\n") || feishuDigitsOnlyRe.MatchString(candidate) {
			return false, "", s
		}
		tail := strings.TrimSpace(s[openLen+end+len(closeMark):])
		if strings.HasPrefix(tail, ":") {
			tail = strings.TrimSpace(tail[1:])
		} else if strings.HasPrefix(tail, "：") {
			tail = strings.TrimSpace(strings.TrimPrefix(tail, "："))
		}
		return true, candidate, tail
	}
	if strings.HasPrefix(s, "#") || strings.HasPrefix(s, "＃") {
		after := strings.TrimPrefix(s, "#")
		if strings.HasPrefix(s, "＃") {
			after = strings.TrimPrefix(s, "＃")
		}
		if after == "" {
			return false, "", s
		}
		// Markdown heading like "# 标题" or "## 标题" is NOT a project tag.
		firstRune := []rune(after)[0]
		if unicode.IsSpace(firstRune) || firstRune == '#' || firstRune == '＃' {
			return false, "", s
		}
		cut := len(after)
		sepLen := 0
		for idx, r := range after {
			if unicode.IsSpace(r) || r == ':' || r == '：' || r == '#' || r == '＃' {
				cut = idx
				if r == ':' {
					sepLen = 1
				} else if r == '：' {
					sepLen = len("：")
				}
				break
			}
		}
		candidate := strings.TrimSpace(after[:cut])
		if candidate == "" || feishuDigitsOnlyRe.MatchString(candidate) {
			return false, "", s
		}
		tail := ""
		if cut+sepLen <= len(after) {
			tail = strings.TrimSpace(after[cut+sepLen:])
		}
		return true, candidate, tail
	}
	return false, "", s
}

func trimFeishuRoleToken(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "@")
	s = feishuTrailingParenTagRe.ReplaceAllString(s, "")
	s = strings.Trim(s, " \t\r\n\u3000。.,，；;！!？?、/|()（）[]【】\"'“”‘’`")
	s = feishuTrailingParenTagRe.ReplaceAllString(s, "")
	return strings.TrimSpace(s)
}

func (h *feishuHandlers) preprocessFeishuMentions(bot domain.NotificationBot, rawText string, mentions []feishuEventMention) (string, map[string]feishuMentionBinding) {
	bindings := make(map[string]feishuMentionBinding, len(mentions))
	if len(mentions) == 0 {
		// Legacy payloads without mentions metadata: strip ONLY leading bot @mention(s),
		// never mid-sentence @_user_2 / @_user_3 placeholders!
		return strings.TrimSpace(feishuLeadingMentionRe.ReplaceAllString(rawText, "")), bindings
	}
	out := rawText
	botName := strings.TrimSpace(bot.Name)
	for _, m := range mentions {
		key := strings.TrimSpace(m.Key)
		if key == "" {
			continue
		}
		openID := strings.TrimSpace(m.ID.OpenID)
		name := strings.TrimSpace(m.Name)
		mb := feishuMentionBinding{
			Key:    key,
			Name:   name,
			OpenID: openID,
		}
		// Resolve bound platform member by open_id first so human @mentions are NEVER mistaken for the bot.
		if h.repo != nil && openID != "" {
			if b, err := h.repo.BotUserBinding(bot.BotID, openID); err == nil && b.UserID > 0 {
				if u, ok := h.repo.User(b.UserID); ok {
					mb.UserID = u.ID
					mb.DisplayName = nonEmptyStr(strings.TrimSpace(u.ChineseName), strings.TrimSpace(u.LoginName))
				}
			}
		}
		if mb.UserID == 0 {
			isBotName := (botName != "" && strings.EqualFold(name, botName)) || strings.EqualFold(name, "webuddy")
			isLeadingBot := key == "@_user_1" && strings.HasPrefix(strings.TrimSpace(rawText), key) && (openID == "" || strings.EqualFold(openID, "ou_webuddy") || isBotName)
			if isBotName || isLeadingBot {
				mb.IsBot = true
			}
		}
		bindings[key] = mb
		if mb.IsBot {
			re := regexp.MustCompile(regexp.QuoteMeta(key) + `\s*`)
			out = re.ReplaceAllString(out, "")
		}
	}
	return strings.TrimSpace(out), bindings
}

func renderFeishuMentionsForDisplay(text string, bindings map[string]feishuMentionBinding) string {
	out := text
	for key, mb := range bindings {
		if mb.IsBot {
			continue
		}
		label := nonEmptyStr(mb.DisplayName, mb.Name)
		if label != "" {
			out = strings.ReplaceAll(out, key, "@"+label)
		}
	}
	return out
}

func splitFeishuLeadingToken(rest string) (rawToken string, tail string) {
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return "", ""
	}
	cut := len(rest)
	for i, r := range rest {
		if unicode.IsSpace(r) || r == ':' || r == '：' || r == ',' || r == '，' || r == ';' || r == '；' || r == '、' || r == '。' {
			cut = i
			break
		}
	}
	rawToken = strings.TrimSpace(rest[:cut])
	if cut >= len(rest) {
		return rawToken, ""
	}
	tail = strings.TrimLeftFunc(rest[cut:], func(r rune) bool {
		return unicode.IsSpace(r) || r == ':' || r == '：' || r == ',' || r == '，' || r == ';' || r == '；' || r == '、' || r == '。'
	})
	return rawToken, strings.TrimSpace(tail)
}

func (h *feishuHandlers) resolveQuotedFeishuTopicID(bot domain.NotificationBot, env feishuEventEnvelope) (topicID string, hasQuote bool) {
	parentID := strings.TrimSpace(env.Event.Message.ParentID)
	rootID := strings.TrimSpace(env.Event.Message.RootID)
	if parentID == "" && rootID == "" {
		return "", false
	}
	hasQuote = true
	if h.repo == nil {
		return "", hasQuote
	}
	chatID := strings.TrimSpace(env.Event.Message.ChatID)
	for _, mid := range []string{parentID, rootID} {
		if mid == "" {
			continue
		}
		if tid, ok, err := h.repo.FindFeishuTopicByMessageID(bot.ID, chatID, mid); err == nil && ok && tid != "" {
			return tid, true
		}
		if tid, ok, err := h.repo.FindFeishuTopicByMessageID("", chatID, mid); err == nil && ok && tid != "" {
			return tid, true
		}
	}
	return "", true
}

func isExplicitFeishuCreateIntent(text string) bool {
	s := strings.TrimSpace(text)
	for _, pref := range []string{"/new", "新建", "创建任务", "新建任务", "新建需求", "新需求", "提需求", "需求：", "需求:"} {
		if strings.HasPrefix(strings.ToLower(s), pref) || strings.HasPrefix(s, pref) {
			return true
		}
	}
	return false
}

func stripCopiedFeishuTopicPrefix(answer string, topic domain.WorkItem) string {
	s := strings.TrimSpace(answer)
	if s == "" {
		return ""
	}
	// Strip redundant copied "（短号 xxxxxxxx）" immediately following an issue key (e.g. "WEXAM-1（短号 af706829） 答案").
	shortID := feishuShortID(topic.ID)
	if shortID != "" {
		if loc := feishuReplyCardLineRefRe.FindStringSubmatchIndex(s); len(loc) == 6 && loc[0] == 0 {
			inner := strings.Trim(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(s[loc[4]:loc[5]]), "#"), "＃"), "`")
			if strings.EqualFold(inner, shortID) || strings.EqualFold(inner, topic.ID) {
				if trimmed := trimFeishuReplyAnswerPrefix(s[loc[1]:]); trimmed != "" {
					s = trimmed
				}
			}
		}
	}
	// Strip copied "任务：<prefix-of-topic.Title>" line without short ID (e.g. y-projectcard)
	// ONLY when the copied text is genuinely a prefix of the resolved topic title and a real answer follows.
	title := strings.TrimSpace(topic.Title)
	if title != "" {
		if loc := feishuCopiedTaskTitleLineRe.FindStringSubmatchIndex(s); len(loc) == 4 && loc[0] == 0 && loc[1] < len(s) {
			copiedTitle := strings.TrimRight(strings.TrimSpace(s[loc[2]:loc[3]]), "，,。！？!?….")
			normTitle := strings.TrimRight(title, "，,。！？!?….")
			if len([]rune(copiedTitle)) >= 4 && (strings.HasPrefix(normTitle, copiedTitle) || strings.HasPrefix(copiedTitle, normTitle)) {
				if rest := trimFeishuReplyAnswerPrefix(s[loc[1]:]); rest != "" {
					s = rest
				}
			}
		}
		// Strip copied "· <topic.Title>" after issue key / short ID (e.g. "WEXAM-1 · 学生错题重新练习，答对奖励多少星？ 每题奖励两颗星").
		trimmedDot := strings.TrimLeft(s, " \t\u3000·•-—|")
		if trimmedDot != s && strings.HasPrefix(trimmedDot, title) {
			if rest := trimFeishuReplyAnswerPrefix(strings.TrimPrefix(trimmedDot, title)); rest != "" {
				s = rest
			}
		} else if strings.HasPrefix(s, title) {
			if rest := trimFeishuReplyAnswerPrefix(strings.TrimPrefix(s, title)); rest != "" {
				s = rest
			}
		}
	}
	return strings.TrimSpace(s)
}

func trimFeishuReplyAnswerPrefix(s string) string {
	s = strings.TrimLeftFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || r == ':' || r == '：' || r == ',' || r == '，' || r == ';' || r == '；' || r == '、' || r == '。'
	})
	return strings.TrimSpace(s)
}

type feishuParsedReply struct {
	refs         []string
	cardProjects []string
	answer       string
	explicit     bool
	malformed    bool
}

func appendUniqueFeishuString(list []string, raw string) []string {
	v := strings.TrimSpace(raw)
	if v == "" {
		return list
	}
	for _, x := range list {
		if strings.EqualFold(x, v) {
			return list
		}
	}
	return append(list, v)
}

func appendUniqueFeishuRef(refs []string, raw string) []string {
	clean := strings.Trim(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(raw), "#"), "＃"), ".,，；;。！？!?()（）[]【】:：`*")
	if clean == "" {
		return refs
	}
	for _, r := range refs {
		if strings.EqualFold(r, clean) {
			return refs
		}
	}
	return append(refs, clean)
}

func isSystemFeishuCardBoilerplateLine(trimmed string) bool {
	return feishuCardMetaDivisionRe.MatchString(trimmed) ||
		feishuCardMetaStatusRe.MatchString(trimmed) ||
		feishuCardMetaQuickRe.MatchString(trimmed) ||
		feishuCardMetaVersionRe.MatchString(trimmed) ||
		feishuCardMetaLinkRe.MatchString(trimmed)
}

func (h *feishuHandlers) hasExistingIssueKey(key string) bool {
	if h.repo == nil || strings.TrimSpace(key) == "" {
		return false
	}
	if all, err := h.repo.ListWorkItems(repo.WorkItemListFilter{View: "all"}); err == nil {
		for _, t := range all {
			if ik := h.topicIssueKey(t); ik != "" && strings.EqualFold(ik, strings.TrimSpace(key)) {
				return true
			}
		}
	}
	return false
}

func (h *feishuHandlers) parseFeishuReplyStructure(rest string) feishuParsedReply {
	normalized := strings.ReplaceAll(strings.TrimSpace(rest), "\r\n", "\n")
	if normalized == "" {
		return feishuParsedReply{}
	}
	var out feishuParsedReply

	// Step 0 (Global Pre-Scan BEFORE ANY line stripping):
	// Collect EVERY explicit reference across the entire raw message so multi-card/multi-ref
	// conflicts (p-two-titles, p-two-reversetitles, p-two-space, p-two-raw, z-two, y-url2,
	// y-multikey, y-cardnumber, y-multicard) can NEVER be hidden by card stripping!
	for _, m := range feishuReplyAnyURLRefRe.FindAllStringSubmatch(normalized, -1) {
		if len(m) == 2 {
			out.explicit = true
			out.refs = appendUniqueFeishuRef(out.refs, m[1])
		}
	}
	for _, m := range feishuCollabIDScanRe.FindAllStringSubmatch(normalized, -1) {
		if len(m) == 2 {
			out.explicit = true
			out.refs = appendUniqueFeishuRef(out.refs, m[1])
		}
	}
	for _, m := range feishuShortParenScanRe.FindAllStringSubmatch(normalized, -1) {
		if len(m) == 2 {
			clean := strings.Trim(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(m[1]), "#"), "＃"), ".,，；;。！？!?()（）[]【】:：`")
			if clean == "" || !h.isExplicitFeishuTopicRef("#"+clean) {
				out.explicit = true
				out.malformed = true
				return out
			}
			out.explicit = true
			out.refs = appendUniqueFeishuRef(out.refs, clean)
		}
	}
	for _, m := range feishuLabeledLineScanRe.FindAllStringSubmatch(normalized, -1) {
		if len(m) == 2 {
			clean := strings.Trim(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(m[1]), "#"), "＃"), ".,，；;。！？!?()（）[]【】:：`")
			if clean == "" || !h.isExplicitFeishuTopicRef("#"+clean) {
				out.explicit = true
				out.malformed = true
				return out
			}
			out.explicit = true
			out.refs = appendUniqueFeishuRef(out.refs, clean)
		}
	}
	for _, m := range feishuIssueKeyScanRe.FindAllStringSubmatch(normalized, -1) {
		if len(m) == 2 && h.hasExistingIssueKey(m[1]) {
			out.explicit = true
			out.refs = appendUniqueFeishuRef(out.refs, m[1])
		}
	}

	// Step 1 (Line-Oriented Card & Reference Stripper):
	// Only strip lines that are PROVABLY part of a copied bot card or explicit reference header.
	// User business rules placed BEFORE or AFTER a copied card (e.g. "只限首答，重练不发星。",
	// "状态：错题已掌握时…", "链接：/learn/practice", "备注：…", "时间：…") are NEVER deleted!
	rawLines := strings.Split(normalized, "\n")
	lines := make([]string, len(rawLines))
	keep := make([]bool, len(rawLines))
	for i, ln := range rawLines {
		lines[i] = ln
		keep[i] = true
	}

	sawCardHeader := false

	// Helper: strip consecutive strict system bot-card boilerplate lines starting at idx.
	skipSystemBoilerplate := func(start int) int {
		k := start
		for k < len(lines) {
			tr := strings.TrimSpace(lines[k])
			if tr == "" {
				k++
				continue
			}
			if isSystemFeishuCardBoilerplateLine(tr) {
				keep[k] = false
				k++
				continue
			}
			break
		}
		return k
	}

	// Pass A: Consume explicit copied bot cards ANYWHERE in the message (preserving user lines
	// both before and after the card, and supporting 1..6 line wrapped "任务：..." titles!).
	for i := 0; i < len(lines); i++ {
		if !keep[i] {
			continue
		}
		tr := strings.TrimSpace(lines[i])
		if tr == "" {
			continue
		}
		// Markdown card heading directly preceding "项目：" or "任务："
		if feishuCardHeadingLineRe.MatchString(tr) && i+1 < len(lines) {
			nextTr := strings.TrimSpace(lines[i+1])
			if feishuCardProjectLineRe.MatchString(nextTr) || feishuCardTaskStartRe.MatchString(nextTr) {
				keep[i] = false
				sawCardHeader = true
				continue
			}
		}
		// Copied card "项目：<name>" line
		if m := feishuCardProjectLineRe.FindStringSubmatch(tr); len(m) == 2 {
			projName := strings.TrimSpace(m[1])
			nextIsCard := i == 0 || sawCardHeader
			if !nextIsCard && i+1 < len(lines) {
				for look := i + 1; look < len(lines) && look <= i+2; look++ {
					lt := strings.TrimSpace(lines[look])
					if lt == "" {
						continue
					}
					if feishuCardTaskStartRe.MatchString(lt) || feishuShortParenScanRe.MatchString(lt) || feishuReplyURLRefRe.MatchString(lt) {
						nextIsCard = true
					}
					break
				}
			}
			if !nextIsCard {
				if pid, ambig := h.resolveFeishuProject(projName); pid != "" || len(ambig) > 0 {
					nextIsCard = true
				}
			}
			if nextIsCard {
				sawCardHeader = true
				out.cardProjects = appendUniqueFeishuString(out.cardProjects, projName)
				keep[i] = false
				continue
			}
		}
		// Copied card "任务：..." / "议题：..." block (single-line or wrapped across up to 6 lines ending in （短号 ...）)
		if feishuCardTaskStartRe.MatchString(tr) {
			matchedEnd := -1
			matchedLoc := []int(nil)
			for j := i; j < len(lines) && j < i+6; j++ {
				if j > i {
					jt := strings.TrimSpace(lines[j])
					if feishuCardProjectLineRe.MatchString(jt) || feishuCardTaskStartRe.MatchString(jt) {
						break
					}
				}
				if loc := feishuShortParenScanRe.FindStringSubmatchIndex(lines[j]); len(loc) == 4 {
					matchedEnd = j
					matchedLoc = loc
					break
				}
			}
			if matchedEnd >= i {
				sawCardHeader = true
				out.explicit = true
				for k := i; k < matchedEnd; k++ {
					keep[k] = false
				}
				tail := strings.TrimSpace(lines[matchedEnd][matchedLoc[1]:])
				tail = strings.TrimLeft(tail, "*_")
				// If a second copied task line appears on the same line after space (p-two-space), also scan it.
				tail = trimFeishuReplyAnswerPrefix(tail)
				if tail == "" {
					keep[matchedEnd] = false
				} else {
					lines[matchedEnd] = tail
				}
				nextIdx := skipSystemBoilerplate(matchedEnd + 1)
				i = nextIdx - 1
				continue
			}
		}
		// Standalone labeled "短号：..." / "编号：..." line
		if feishuLabeledLineScanRe.MatchString(tr) {
			keep[i] = false
			continue
		}
		// Standalone "#collab:ct_..." URL line (e.g. p-first-url, y-sametwice, y-url2)
		if loc := feishuReplyURLRefRe.FindStringSubmatchIndex(tr); len(loc) == 6 && loc[0] == 0 {
			out.explicit = true
			if loc[2] >= 0 && loc[3] > loc[2] {
				label := tr[loc[2]:loc[3]]
				for _, m := range feishuIssueKeyScanRe.FindAllStringSubmatch(label, -1) {
					if len(m) == 2 {
						out.refs = appendUniqueFeishuRef(out.refs, m[1])
					}
				}
			}
			tail := strings.TrimSpace(tr[loc[1]:])
			if pLoc := feishuShortParenScanRe.FindStringSubmatchIndex(tail); len(pLoc) == 4 && pLoc[0] == 0 {
				tail = strings.TrimSpace(tail[pLoc[1]:])
			}
			tail = trimFeishuReplyAnswerPrefix(tail)
			if tail == "" {
				keep[i] = false
			} else {
				lines[i] = tail
			}
			if sawCardHeader {
				nextIdx := skipSystemBoilerplate(i + 1)
				i = nextIdx - 1
			}
			continue
		}
	}

	// Pass B: Leading reference tokens on the first remaining line (bare keys like WEXAM-1,
	// multiple keys like "WEXAM-1 OTHER-1", labeled "短号：xxx 答案", single-line "标题（短号 xxx） 答案",
	// or "标题\n（短号 xxx）" when the very next line is purely "（短号 xxx）").
	firstIdx := -1
	for i := 0; i < len(lines); i++ {
		if keep[i] && strings.TrimSpace(lines[i]) != "" {
			firstIdx = i
			break
		}
	}
	if firstIdx >= 0 {
		lineCur := strings.TrimSpace(lines[firstIdx])
		for iter := 0; iter < 6 && lineCur != ""; iter++ {
			// Single-line "<title or key>（短号 <id>） [answer]"
			if loc := feishuReplyCardLineRefRe.FindStringSubmatchIndex(lineCur); len(loc) == 6 && loc[0] == 0 {
				rawRef := strings.TrimSpace(lineCur[loc[4]:loc[5]])
				clean := strings.Trim(strings.TrimPrefix(strings.TrimPrefix(rawRef, "#"), "＃"), ".,，；;。！？!?()（）[]【】:：`")
				if clean == "" || !h.isExplicitFeishuTopicRef("#"+clean) {
					out.explicit = true
					out.malformed = true
					return out
				}
				out.explicit = true
				out.refs = appendUniqueFeishuRef(out.refs, clean)
				if loc[2] >= 0 && loc[3] > loc[2] {
					for _, m := range feishuIssueKeyScanRe.FindAllStringSubmatch(lineCur[loc[2]:loc[3]], -1) {
						if len(m) == 2 {
							out.refs = appendUniqueFeishuRef(out.refs, m[1])
						}
					}
				}
				lineCur = trimFeishuReplyAnswerPrefix(lineCur[loc[1]:])
				continue
			}
			ref, ans, explicit, malformed := h.extractFeishuLeadingRef(lineCur)
			if malformed {
				out.explicit = true
				out.malformed = true
				return out
			}
			if explicit && ref != "" {
				out.explicit = true
				out.refs = appendUniqueFeishuRef(out.refs, ref)
				lineCur = strings.TrimSpace(ans)
				if pLoc := feishuShortParenScanRe.FindStringSubmatchIndex(lineCur); len(pLoc) == 4 && pLoc[0] == 0 {
					lineCur = strings.TrimSpace(lineCur[pLoc[1]:])
				}
				continue
			}
			break
		}
		if lineCur == "" {
			keep[firstIdx] = false
		} else {
			lines[firstIdx] = lineCur
		}
	}

	// Reassemble remaining user lines cleanly while preserving exact line order & business rules!
	var kept []string
	for i, ln := range lines {
		if !keep[i] {
			continue
		}
		if len(kept) == 0 && strings.TrimSpace(ln) == "" {
			continue
		}
		kept = append(kept, ln)
	}
	for len(kept) > 0 && strings.TrimSpace(kept[len(kept)-1]) == "" {
		kept = kept[:len(kept)-1]
	}
	joined := strings.Join(kept, "\n")
	if out.explicit || sawCardHeader {
		out.answer = trimFeishuReplyAnswerPrefix(joined)
	} else {
		out.answer = strings.TrimSpace(joined)
	}
	return out
}

// extractFeishuLeadingRef parses task references in /reply inputs across everyday user & card copy forms:
//   - "http://host/#collab:ct_..." / "[打开](http://host/#collab:ct_...)"
//   - "任务：标题（短号 88d866cb） 每题..." / "标题（短号 cb2f4ae5） 每题..." / "WEXAM-1（短号 af706829） 每题..."
//   - "（短号 703a4661） 每题..." / "短号：557ee46c 每题..." / "任务 WEXAM-1：每题..."
//   - "**WEXAM-1** 每题..." / "`b8f22339` 每题..." / "【8f6fb36a】 统一使用万元" / "ebc0fd67每题..."
// While preserving natural numeric/date answers like "100,000 元", "100000 元", "10000000 元", and "20261222 起生效".
func (h *feishuHandlers) extractFeishuLeadingRef(rest string) (ref string, answer string, explicit bool, malformed bool) {
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return "", "", false, false
	}
	// 0a. System-generated Webuddy collab URL at start: http(s)://.../#collab:ct_...
	if loc := feishuReplyURLRefRe.FindStringSubmatchIndex(rest); len(loc) == 6 {
		clean := strings.TrimSpace(rest[loc[4]:loc[5]])
		after := rest[loc[1]:]
		return clean, trimFeishuReplyAnswerPrefix(after), true, false
	}
	// 0b. System-generated full card line or title + "（短号 <id>）":
	// e.g. "任务：学生错题重新练习，答对奖励多少星？（短号 88d866cb） 每题奖励两颗星"
	// or   "WEXAM-1（短号 af706829） 每题奖励两颗星"
	if loc := feishuReplyCardLineRefRe.FindStringSubmatchIndex(rest); len(loc) == 6 {
		rawRef := strings.TrimSpace(rest[loc[4]:loc[5]])
		after := rest[loc[1]:]
		clean := strings.Trim(strings.TrimPrefix(strings.TrimPrefix(rawRef, "#"), "＃"), ".,，；;。！？!?()（）[]【】:：`")
		if clean == "" || !h.isExplicitFeishuTopicRef("#"+clean) {
			return "", "", true, true
		}
		return clean, trimFeishuReplyAnswerPrefix(after), true, false
	}
	// 1. Explicit labeled card/talk prefixes: "（短号 ...）", "短号 ...", "任务 WEXAM-1：..."
	if loc := feishuReplyLabeledRefRe.FindStringSubmatchIndex(rest); len(loc) == 4 {
		rawRef := strings.TrimSpace(rest[loc[2]:loc[3]])
		after := rest[loc[1]:]
		// Handle no-gap CJK immediately following labeled ref (e.g. "任务 WEXAM-1每题...")
		if mBare := feishuReplyBareRefPrefixRe.FindStringSubmatchIndex(rawRef); len(mBare) == 4 && mBare[1] < len(rawRef) {
			extra := rawRef[mBare[1]:]
			rawRef = rawRef[mBare[2]:mBare[3]]
			after = extra + after
		}
		clean := strings.Trim(strings.TrimPrefix(strings.TrimPrefix(rawRef, "#"), "＃"), ".,，；;。！？!?()（）[]【】:：`")
		if clean == "" || !h.isExplicitFeishuTopicRef("#"+clean) {
			return "", "", true, true
		}
		// Reject obviously non-ID words after "短号" / "任务" if labeled as "短号"
		if !feishuStructuredRefRe.MatchString(clean) && !feishuHexShortRe.MatchString(clean) && !h.isExplicitFeishuTopicRef(clean) {
			// Only fail if user explicitly wrote 短号/编号/ID; "任务 明天上线" is plain prose if no ID shape!
			prefixHead := rest[:loc[2]]
			if strings.Contains(prefixHead, "短号") || strings.Contains(prefixHead, "编号") || strings.Contains(strings.ToLower(prefixHead), "id") {
				return "", "", true, true
			}
		} else {
			return clean, trimFeishuReplyAnswerPrefix(after), true, false
		}
	}
	// 2. Unlabeled ref (optional brackets/backticks: `b8f22339`, 【8f6fb36a】, #eca45885, ebc0fd67每题..., WEXAM-1每题...)
	if loc := feishuReplyBareRefPrefixRe.FindStringSubmatchIndex(rest); len(loc) == 4 {
		fullMatch := rest[loc[0]:loc[1]]
		rawRef := strings.TrimSpace(rest[loc[2]:loc[3]])
		after := rest[loc[1]:]
		wrapped := strings.HasPrefix(fullMatch, "（") || strings.HasPrefix(fullMatch, "(") || strings.HasPrefix(fullMatch, "[") || strings.HasPrefix(fullMatch, "【") || strings.HasPrefix(fullMatch, "`")
		// Check boundary after match: must be EOF, whitespace, punctuation, or non-ASCII (e.g. CJK "每题...") —
		// NEVER split inside an ASCII alphanumeric/formatted-number token like "100,000" or "abcdef1234567890xyz"!
		validBoundary := true
		if after != "" {
			r := []rune(after)[0]
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
				validBoundary = false
			}
			// Guard thousands-formatted amounts like "100,000 元" where pure digits precede ",000"
			if (r == ',' || r == '.') && len(after) > 1 && after[1] >= '0' && after[1] <= '9' && feishuDigitsOnlyRe.MatchString(strings.TrimPrefix(strings.TrimPrefix(rawRef, "#"), "＃")) {
				validBoundary = false
			}
		}
		if validBoundary {
			checkTok := rawRef
			if wrapped && !strings.HasPrefix(checkTok, "#") && !strings.HasPrefix(checkTok, "＃") {
				// Wrapped hex/issue/ct_ IDs like `b8f22339` or 【8f6fb36a】 are explicit refs if valid ref shape
				checkTok = rawRef
			}
			if h.isExplicitFeishuTopicRef(checkTok) {
				clean := strings.TrimPrefix(strings.TrimPrefix(rawRef, "#"), "＃")
				return clean, trimFeishuReplyAnswerPrefix(after), true, false
			}
		}
	}
	// 3. Fallback to first whitespace/punct token check (e.g., #shortid or DB-matched 4+ char short prefix)
	rawLeading, trailing := splitFeishuLeadingToken(rest)
	if h.isExplicitFeishuTopicRef(rawLeading) {
		clean := strings.Trim(strings.TrimPrefix(strings.TrimPrefix(rawLeading, "#"), "＃"), ".,，；;。！？!?()（）[]【】:：`")
		return clean, trailing, true, false
	}
	return "", rest, false, false
}

func (h *feishuHandlers) topicIssueKey(t domain.WorkItem) string {
	return strings.TrimSpace(t.Key)
}

func (h *feishuHandlers) isExplicitFeishuTopicRef(rawToken string) bool {
	tok := strings.TrimSpace(rawToken)
	if tok == "" {
		return false
	}
	if strings.HasPrefix(tok, "#") {
		return true
	}
	clean := strings.Trim(tok, ".,，；;。！？!?()（）[]【】:：")
	if clean == "" {
		return false
	}
	if feishuStructuredRefRe.MatchString(clean) {
		return true
	}
	if feishuHexShortRe.MatchString(clean) && feishuHexLetterRe.MatchString(clean) {
		return true
	}
	if h.repo != nil && len(clean) >= 4 {
		lower := strings.ToLower(clean)
		if all, err := h.repo.ListWorkItems(repo.WorkItemListFilter{View: "all"}); err == nil {
			for _, t := range all {
				idLower := strings.ToLower(t.ID)
				shortLower := strings.ToLower(feishuShortID(t.ID))
				if idLower == lower || shortLower == lower || strings.HasPrefix(strings.TrimPrefix(idLower, "wi_"), lower) || strings.HasPrefix(strings.TrimPrefix(idLower, "ct_"), lower) {
					return true
				}
				if ik := h.topicIssueKey(t); ik != "" && strings.EqualFold(ik, clean) {
					return true
				}
			}
		}
	}
	return false
}

func isFeishuRoleKeywordSlashNext(afterSlash string) bool {
	s := strings.TrimSpace(afterSlash)
	for _, kw := range []string{"执行人", "负责人", "开发人", "开发人员", "指派人", "指派给", "执行", "负责", "开发", "指派", "复核人", "审核人", "审查人", "评审人", "把关人", "复审人", "测试人", "测试人员", "复核", "审核", "审查", "评审", "把关", "复审", "测试", "签收人", "验收人", "签收", "验收"} {
		if strings.HasPrefix(s, kw) {
			rest := strings.TrimLeft(strings.TrimPrefix(s, kw), " \t\u3000")
			if strings.HasPrefix(rest, ":") || strings.HasPrefix(rest, "：") {
				return true
			}
		}
	}
	return false
}

func isNonPersonFeishuClausePrefix(prefix string) bool {
	p := strings.TrimSpace(prefix)
	if p == "" {
		return true
	}
	runes := []rune(p)
	if len(runes) == 1 {
		switch p {
		case "需", "要", "待", "可", "已", "未", "再", "先", "后", "并", "及", "或", "不", "免", "应", "须", "能", "会", "去", "来", "做", "把", "将", "给", "被", "从", "按", "对", "在", "为", "向", "和", "与", "跟":
			return true
		}
	}
	if len(runes) > 10 {
		return true
	}
	for _, nonPerson := range []string{
		"需要", "无需", "不用", "不必", "等待", "自动", "手动", "自行", "统一", "重新", "再次", "一起", "共同",
		"跳过", "取消", "完成", "任务", "功能", "需求", "项目", "代码", "接口", "页面", "系统", "后台", "前端", "后端",
		"模块", "数据", "问题", "补丁", "断点", "续学", "自习室", "奖励", "报表", "结果", "版本", "状态", "答案", "题目",
		"交付", "修改", "方案", "文档", "说明", "支持", "实现", "修复", "优化", "调整", "检查", "添加", "新增", "增加",
		"删除", "移除", "展示", "显示", "查看", "查询", "用户", "学生", "学员", "老师", "教师", "家长", "管理员", "客户",
		"同学", "互评", "人工", "申请", "单元", "冒烟", "回归", "压力", "性能", "边界", "空表", "用例", "环境", "错题", "解析",
		"姓名", "没有", "填写", "空白", "为空", "非空", "看见", "明细", "答题", "可查看", "列表", "字段", "信息", "权限", "角色",
		"必须", "应该", "不能", "可以", "暂不", "先不", "全部", "所有", "每次", "每轮", "上线",
		"发布", "提交", "合并", "分支", "测试", "校验", "通过", "开始", "结束",
		"必填", "选填", "可选", "只读", "隐藏", "可见", "不可见", "退回", "撤销", "签字", "签名", "头像", "手机", "电话", "邮箱",
		"昵称", "工号", "部门", "职位", "人数", "人次", "上限", "下限", "统计", "默认", "缺省", "多选", "单选", "反馈页", "入口",
		"意见", "反馈", "原因", "备注", "记录", "日志", "历史", "详情", "摘要", "文案", "提示", "标题", "编号", "链接", "附件",
		"文件", "评论", "时间", "日期", "金额", "分数", "星星", "关卡", "进度", "正确率", "出题", "禁止", "允许", "限制",
	} {
		if strings.Contains(p, nonPerson) {
			return true
		}
	}
	return false
}

func isCompactModalOrUIPrefix(cleanTarget string) bool {
	runes := []rune(strings.TrimSpace(cleanTarget))
	if len(runes) < 2 {
		return false
	}
	switch runes[0] {
	case '可', '能', '须', '应', '必', '只', '为', '改', '未', '已', '无', '非', '不', '多', '单', '选', '填':
		return true
	}
	return false
}

func isFeishuRoleClauseTail(afterVerb string) bool {
	s := strings.Trim(strings.TrimSpace(afterVerb), " \t\r\n\u3000。.,，；;！!？?、)）]】\"'“”‘’")
	if s == "" {
		return true
	}
	switch s {
	case "一下", "一次", "一遍", "吧", "即可", "就行", "通过", "确认", "完", "完毕", "把关", "一下吧",
		"代码", "质量", "功能", "接口", "改动", "变更", "交付", "补丁", "方案", "文档", "结果",
		"实现", "逻辑", "前端", "后端", "用例", "页面", "内容", "全部改动", "本次改动", "这次改动",
		"代码质量", "一下代码", "一下改动", "代码一下", "本次交付", "这次交付", "交付件":
		return true
	}
	return false
}

func looksLikeFeishuPersonTarget(cleanPrefix string) bool {
	s := strings.TrimSpace(cleanPrefix)
	if s == "" {
		return false
	}
	if feishuASCIILoginRe.MatchString(s) {
		return true
	}
	if strings.ContainsAny(s, "/、和与及跟或") {
		return true
	}
	runes := []rune(s)
	if len(runes) < 2 || len(runes) > 4 {
		return false
	}
	for _, r := range runes {
		if !unicode.Is(unicode.Han, r) {
			return false
		}
	}
	return true
}

func expandFeishuRoleClauses(text string) string {
	// Split "(执行|...|审核)后" into "$1，" ONLY when NOT followed by "的" (so "老师审核后的答案" stays prose!).
	var b strings.Builder
	last := 0
	for _, loc := range feishuAfterActionRe.FindAllStringSubmatchIndex(text, -1) {
		b.WriteString(text[last:loc[0]])
		afterRest := text[loc[1]:]
		if strings.HasPrefix(afterRest, "的") || strings.HasPrefix(afterRest, "果") || strings.HasPrefix(afterRest, "续") {
			b.WriteString(text[loc[0]:loc[1]])
		} else {
			b.WriteString(text[loc[2]:loc[3]])
			b.WriteString("，")
		}
		last = loc[1]
	}
	b.WriteString(text[last:])
	out := b.String()
	// Split conjunction-joined actor clauses such as "请@_user_2 执行并请@_user_3 复核"
	out = feishuConjRoleSplitRe.ReplaceAllString(out, "$1，$2")
	// Split space-separated actor clauses such as "请@_user_2 执行 @_user_3 复核 我签收"
	for i := 0; i < 3; i++ {
		next := feishuSpaceActionSplitRe.ReplaceAllString(out, "$1，$2")
		if next == out {
			break
		}
		out = next
	}
	return out
}

func (h *feishuHandlers) userHasOtherFeishuBinding(botID string, userID int64, mentionOpenID string) bool {
	if h.repo == nil || userID <= 0 || strings.TrimSpace(mentionOpenID) == "" {
		return false
	}
	bindings, err := h.repo.BotUserBindings(userID)
	if err != nil {
		return false
	}
	for _, b := range bindings {
		if b.UserID == userID && (botID == "" || b.BotID == botID) && strings.TrimSpace(b.SenderID) != "" && b.SenderID != mentionOpenID {
			return true
		}
	}
	return false
}

func (h *feishuHandlers) parseFeishuInlineRoles(botID, projectID, text string, senderUID int64, mentionBindings map[string]feishuMentionBinding) (assigneeUID, reviewerUID, signerUID int64, acceptanceCriteria string, roleErr string) {
	if h.repo == nil || strings.TrimSpace(projectID) == "" {
		return 0, 0, 0, "", ""
	}
	proj, ok := h.repo.Project(projectID)
	if !ok {
		return 0, 0, 0, "", ""
	}
	seenUID := map[int64]bool{}
	memberIDs := make([]int64, 0, len(proj.Members)+1)
	addUID := func(uid int64) {
		if uid > 0 && !seenUID[uid] {
			seenUID[uid] = true
			memberIDs = append(memberIDs, uid)
		}
	}
	addUID(proj.OwnerID)
	for _, m := range proj.Members {
		addUID(m.UserID)
	}
	members := make([]domain.User, 0, len(memberIDs))
	memberLabels := make([]string, 0, len(memberIDs))
	for _, uid := range memberIDs {
		if u, found := h.repo.User(uid); found {
			members = append(members, u)
			if cn := strings.TrimSpace(u.ChineseName); cn != "" && !strings.EqualFold(cn, strings.TrimSpace(u.LoginName)) {
				memberLabels = append(memberLabels, fmt.Sprintf("%s(%s)", cn, u.LoginName))
			} else {
				memberLabels = append(memberLabels, nonEmptyStr(u.LoginName, fmt.Sprintf("user-%d", u.ID)))
			}
		}
	}

	matchMembersByName := func(name string) []domain.User {
		var matches []domain.User
		for _, u := range members {
			if strings.EqualFold(strings.TrimSpace(u.ChineseName), name) || strings.EqualFold(strings.TrimSpace(u.LoginName), name) {
				matches = append(matches, u)
			}
		}
		return matches
	}

	resolveMentionKey := func(roleLabel, raw string, requireWrite bool) (uid int64, handled bool, errMsg string) {
		trimmed := strings.Trim(strings.TrimSpace(raw), " \t\r\n\u3000。.,，；;！!？?、/|()（）[]【】\"'“”‘’`")
		if trimmed == "" {
			return 0, false, ""
		}
		if mb, exists := mentionBindings[trimmed]; exists {
			if mb.IsBot {
				return 0, true, fmt.Sprintf("不能将机器人指定为%s人", roleLabel)
			}
			if mb.UserID > 0 {
				if !seenUID[mb.UserID] {
					return 0, true, fmt.Sprintf("成员「%s」不在当前项目中，不能指定为%s人", nonEmptyStr(mb.DisplayName, mb.Name), roleLabel)
				}
				if !h.userCanAccessProjectMember(projectID, mb.UserID, requireWrite) {
					return 0, true, fmt.Sprintf("成员「%s」没有当前项目的%s权限", nonEmptyStr(mb.DisplayName, mb.Name), roleLabel)
				}
				return mb.UserID, true, ""
			}
			if mb.Name != "" {
				ms := matchMembersByName(mb.Name)
				if len(ms) == 1 {
					// P1-5 guard: if this unbound Feishu open_id has the same display name as an
					// existing member who is ALREADY bound to a DIFFERENT Feishu open_id on this bot,
					// NEVER assign that existing member — stop and ask for explicit confirmation/binding!
					if mb.OpenID != "" && h.userHasOtherFeishuBinding(botID, ms[0].ID, mb.OpenID) {
						return 0, true, fmt.Sprintf("被提及的飞书账号（%s）尚未绑定，且与已绑定其他飞书账号的成员「%s」同名；为避免同名误派，请先完成飞书绑定或改用登录名明确指定%s人", mb.Name, nonEmptyStr(ms[0].ChineseName, ms[0].LoginName), roleLabel)
					}
					if !h.userCanAccessProjectMember(projectID, ms[0].ID, requireWrite) {
						return 0, true, fmt.Sprintf("成员「%s」没有当前项目的%s权限", mb.Name, roleLabel)
					}
					return ms[0].ID, true, ""
				}
				if len(ms) > 1 {
					return 0, true, fmt.Sprintf("项目内存在多位重名成员匹配%s人「%s」，请先绑定飞书身份或改用登录名", roleLabel, mb.Name)
				}
				return 0, true, fmt.Sprintf("未在当前项目成员中找到被提及的%s人「%s」", roleLabel, mb.Name)
			}
			return 0, true, fmt.Sprintf("无法识别提及「%s」对应的%s人", trimmed, roleLabel)
		}
		if strings.HasPrefix(trimmed, "@_user_") {
			return 0, true, fmt.Sprintf("无法识别未绑定的飞书提及「%s」对应的%s人", trimmed, roleLabel)
		}
		return 0, false, ""
	}

	resolveSingleName := func(roleLabel, rawName string, requireWrite, strict bool) (int64, string) {
		if uid, handled, mErr := resolveMentionKey(roleLabel, rawName, requireWrite); handled {
			return uid, mErr
		}
		name := trimFeishuRoleToken(rawName)
		if name == "" {
			if strict {
				return 0, fmt.Sprintf("显式指定的%s人为空", roleLabel)
			}
			return 0, ""
		}
		if (name == "我" || name == "本人") && senderUID > 0 {
			if !h.userCanAccessProjectMember(projectID, senderUID, requireWrite) {
				return 0, fmt.Sprintf("发起人没有当前项目的%s权限", roleLabel)
			}
			return senderUID, ""
		}
		matches := matchMembersByName(name)
		if len(matches) == 1 {
			if !h.userCanAccessProjectMember(projectID, matches[0].ID, requireWrite) {
				return 0, fmt.Sprintf("成员「%s」没有当前项目的%s权限", name, roleLabel)
			}
			return matches[0].ID, ""
		}
		if len(matches) > 1 {
			cands := make([]string, 0, len(matches))
			for _, u := range matches {
				cands = append(cands, fmt.Sprintf("%s(%s)", nonEmptyStr(u.ChineseName, u.LoginName), u.LoginName))
			}
			return 0, fmt.Sprintf("项目内存在多位重名成员匹配%s人「%s」（%s），请改用登录名明确指定", roleLabel, name, strings.Join(cands, "、"))
		}
		if strict {
			return 0, fmt.Sprintf("未在当前项目成员中找到%s人「%s」", roleLabel, name)
		}
		return 0, ""
	}

	resolveRole := func(re *regexp.Regexp, roleLabel string, requireWrite bool, strictKeywords map[string]bool) (int64, string) {
		allIdx := re.FindAllStringSubmatchIndex(text, -1)
		if len(allIdx) == 0 {
			return 0, ""
		}
		var chosenUID int64
		var chosenName string
		for _, idx := range allIdx {
			if len(idx) < 6 {
				continue
			}
			kw := strings.TrimSpace(text[idx[2]:idx[3]])
			rawVal := text[idx[4]:idx[5]]
			strict := strictKeywords[kw]
			uid, errMsg := resolveSingleName(roleLabel, rawVal, requireWrite, strict)
			if errMsg != "" {
				return 0, errMsg
			}
			// Guard against slash-joined multi-person values like "复核：苏宁/周悦"
			// while preserving slash-separated role lists like "执行:林溪 / 复核:苏宁 / 签收:周悦".
			if uid > 0 && idx[5] < len(text) {
				tail := strings.TrimLeft(text[idx[5]:], " \t\u3000")
				if strings.HasPrefix(tail, "/") || strings.HasPrefix(tail, "、") {
					sep := tail[:1]
					if strings.HasPrefix(tail, "、") {
						sep = "、"
					}
					afterSep := strings.TrimLeft(strings.TrimPrefix(tail, sep), " \t\u3000")
					if afterSep != "" && !isFeishuRoleKeywordSlashNext(afterSep) {
						nextSeg := afterSep
						if cut := strings.IndexAny(nextSeg, " \t\r\n，,；;。！？!?/|、（）()【】[]"); cut >= 0 {
							nextSeg = nextSeg[:cut]
						}
						if nextSeg != "" {
							if nextUID, _, _ := resolveMentionKey(roleLabel, nextSeg, requireWrite); nextUID > 0 && nextUID != uid {
								return 0, fmt.Sprintf("消息中同时指定了多位不同的%s人（%s、%s），请确认唯一%s人", roleLabel, trimFeishuRoleToken(rawVal), nextSeg, roleLabel)
							}
							if nextTok := trimFeishuRoleToken(nextSeg); nextTok != "" && (nextTok == "我" || nextTok == "本人" || len(matchMembersByName(nextTok)) > 0) {
								return 0, fmt.Sprintf("消息中同时指定了多位不同的%s人（%s、%s），请确认唯一%s人", roleLabel, trimFeishuRoleToken(rawVal), nextTok, roleLabel)
							}
						}
					}
				}
			}
			if uid > 0 {
				if chosenUID > 0 && chosenUID != uid {
					return 0, fmt.Sprintf("消息中同时指定了多位不同的%s人（%s、%s），请确认唯一%s人", roleLabel, chosenName, trimFeishuRoleToken(rawVal), roleLabel)
				}
				chosenUID = uid
				chosenName = trimFeishuRoleToken(rawVal)
			}
		}
		return chosenUID, ""
	}

	var errs []string
	var errMsg string
	assigneeUID, errMsg = resolveRole(feishuRoleAssigneeRe, "执行", true, map[string]bool{
		"执行": true, "执行人": true, "负责人": true, "开发人": true, "开发人员": true, "指派": true, "指派人": true, "指派给": true,
	})
	if errMsg != "" {
		errs = append(errs, errMsg)
	}
	reviewerUID, errMsg = resolveRole(feishuRoleReviewerRe, "复核", false, map[string]bool{
		"复核": true, "复核人": true, "审核": true, "审核人": true, "审查": true, "审查人": true,
		"评审": true, "评审人": true, "把关": true, "把关人": true, "复审": true, "复审人": true,
		"审校": true, "审校人": true, "核验": true, "核验人": true,
		"测试负责人": true, "测试人": true, "测试人员": true, "质检": true, "质检人": true, "质检员": true,
		"代码评审": true, "代码评审人": true, "代码审查": true, "代码审查人": true,
		"QA": true, "qa": true, "Qa": true,
	})
	if errMsg != "" {
		errs = append(errs, errMsg)
	}
	signerUID, errMsg = resolveRole(feishuRoleSignerRe, "签收", true, map[string]bool{
		"签收": true, "签收人": true, "验收人": true,
	})
	if errMsg != "" {
		errs = append(errs, errMsg)
	}

	// Capture non-person "验收/验收标准：<criteria>" clauses into structured acceptanceCriteria.
	if m := feishuCriteriaLineRe.FindStringSubmatch(text); len(m) == 2 {
		val := strings.TrimSpace(m[1])
		tok := trimFeishuRoleToken(val)
		if val != "" && len(matchMembersByName(tok)) == 0 && tok != "我" && tok != "本人" {
			acceptanceCriteria = val
		}
	}

	// Natural-language fallback for everyday team phrasing such as:
	// "请林溪执行，@_user_3 复核，我签收。", "请@_user_2 执行，复核 @_user_3 ，我签收。",
	// "请@_user_2 执行，复核人是@_user_3 ，我签收。", "@_user_2 开发，@_user_3 测试，我签收。"
	// Always scan all clauses so conflicting role assignments (e.g. "苏宁复核，周悦复核") are caught!
	if len(errs) == 0 {
		expanded := expandFeishuRoleClauses(text)
		clauses := feishuClauseSplitRe.Split(expanded, -1)

		isMultiPersonActorExpr := func(expr string) bool {
			for _, sep := range []string{"以及", "或者", "和", "与", "及", "跟", "或", "/", "、"} {
				if idx := strings.Index(expr, sep); idx > 0 && idx+len(sep) < len(expr) {
					left := strings.TrimSpace(expr[:idx])
					right := strings.TrimSpace(expr[idx+len(sep):])
					if left != "" && right != "" {
						leftHas := strings.HasPrefix(left, "@_user_") || left == "我" || left == "本人" || len(matchMembersByName(trimFeishuRoleToken(left))) > 0
						rightHas := strings.HasPrefix(right, "@_user_") || right == "我" || right == "本人" || len(matchMembersByName(trimFeishuRoleToken(right))) > 0
						if leftHas && (rightHas || looksLikeFeishuPersonTarget(trimFeishuRoleToken(right))) {
							return true
						}
					}
				}
			}
			return false
		}

		// detectMemberHonorific catches explicit person references with a Chinese honorific suffix
		// such as "苏宁老师" / "苏宁同学" / "@_user_3 老师" so they ask confirmation instead of
		// silently matching non-person prose ("老师"/"同学") and skipping formal review!
		detectMemberHonorific := func(rawTarget, cleanTarget string) (memberName string, matched bool) {
			for _, hon := range []string{"老师", "同学", "哥", "姐", "总"} {
				if strings.HasSuffix(cleanTarget, hon) && len(cleanTarget) > len(hon) {
					base := strings.TrimSpace(strings.TrimSuffix(cleanTarget, hon))
					if base != "" {
						if ms := matchMembersByName(base); len(ms) == 1 {
							return nonEmptyStr(ms[0].ChineseName, ms[0].LoginName), true
						}
					}
				}
				if strings.HasSuffix(strings.TrimSpace(rawTarget), hon) {
					baseRaw := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rawTarget), hon))
					if strings.HasPrefix(baseRaw, "@_user_") {
						return baseRaw, true
					}
				}
			}
			return "", false
		}

		assignRoleUID := func(roleKind, roleLabel string, uid int64) string {
			if uid <= 0 {
				return ""
			}
			switch roleKind {
			case "assignee":
				if assigneeUID > 0 && assigneeUID != uid {
					return fmt.Sprintf("消息中同时指定了多位不同的%s人，请确认唯一%s人", roleLabel, roleLabel)
				}
				assigneeUID = uid
			case "reviewer":
				if reviewerUID > 0 && reviewerUID != uid {
					return fmt.Sprintf("消息中同时指定了多位不同的%s人，请确认唯一%s人", roleLabel, roleLabel)
				}
				reviewerUID = uid
			case "signer":
				if signerUID > 0 && signerUID != uid {
					return fmt.Sprintf("消息中同时指定了多位不同的%s人，请确认唯一%s人", roleLabel, roleLabel)
				}
				signerUID = uid
			}
			return ""
		}

		resolveRoleFirstInClause := func(clause string) (roleKind string, uid int64, matched bool, errMsg string) {
			c := strings.TrimSpace(clause)
			if strings.ContainsAny(c, ":：") {
				return "", 0, false, ""
			}
			isSpaceOnly := false
			isCompact := false
			m := feishuRoleFirstDirectiveRe.FindStringSubmatch(c)
			if len(m) != 3 {
				m = feishuRoleFirstSpaceRe.FindStringSubmatch(c)
				if len(m) == 3 {
					isSpaceOnly = true
				} else {
					m = feishuRoleFirstCompactRe.FindStringSubmatch(c)
					if len(m) != 3 {
						return "", 0, false, ""
					}
					isCompact = true
				}
			}
			roleKw := strings.TrimSpace(m[1])
			rawTarget := strings.TrimSpace(m[2])
			// Guard compound nouns like "测试人数为三人", "测试人次统计", "测试人员可见..." where
			// "人" is part of "人数/人次/人员/人群", NOT "<role>人 + <personName>".
			if isCompact && strings.HasSuffix(roleKw, "人") {
				for _, comp := range []string{"数", "次", "员", "群", "口"} {
					if strings.HasPrefix(rawTarget, comp) {
						return "", 0, false, ""
					}
				}
			}
			roleLabel := ""
			requireWrite := false
			isExplicitPersonNoun := strings.HasSuffix(roleKw, "人") || strings.HasSuffix(roleKw, "人员") || strings.HasSuffix(roleKw, "员")
			switch roleKw {
			case "执行", "执行人", "负责", "负责人", "开发", "开发人", "开发人员":
				roleKind = "assignee"
				roleLabel = "执行"
				requireWrite = true
			case "复核", "复核人", "审核", "审核人", "审查", "审查人", "评审", "评审人", "把关", "把关人", "复审", "复审人", "审校", "审校人", "核验", "核验人", "测试负责人", "测试", "测试人", "测试人员", "质检", "质检人", "质检员", "代码评审", "代码评审人", "代码审查", "代码审查人", "QA", "qa", "Qa":
				roleKind = "reviewer"
				roleLabel = "复核"
				requireWrite = false
			case "签收", "签收人", "验收", "验收人":
				roleKind = "signer"
				roleLabel = "签收"
				requireWrite = true
			default:
				return "", 0, false, ""
			}
			for _, suf := range []string{"来负责", "负责", "来复核", "复核", "来审核", "审核", "来测试", "测试", "来执行", "执行", "来开发", "开发", "来签收", "签收", "担任", "承担", "来做一下", "来做", "处理", "一下", "吧", "来", "去"} {
				trimmed := strings.TrimSpace(strings.TrimSuffix(strings.TrimRight(rawTarget, "。.,，；;！!？?"), suf))
				if trimmed != "" && trimmed != rawTarget {
					rawTarget = trimmed
				}
			}
			if rawTarget == "" {
				if isSpaceOnly || isCompact {
					return "", 0, false, ""
				}
				return roleKind, 0, true, fmt.Sprintf("显式指定的%s人为空", roleLabel)
			}
			if isMultiPersonActorExpr(rawTarget) {
				return roleKind, 0, true, fmt.Sprintf("消息中同时指定了多位不同的%s人（%s），请确认唯一%s人", roleLabel, rawTarget, roleLabel)
			}
			if uid, handled, mErr := resolveMentionKey(roleLabel, rawTarget, requireWrite); handled {
				return roleKind, uid, true, mErr
			}
			cleanTarget := trimFeishuRoleToken(rawTarget)
			if (cleanTarget == "我" || cleanTarget == "本人") && senderUID > 0 {
				if !h.userCanAccessProjectMember(projectID, senderUID, requireWrite) {
					return roleKind, 0, true, fmt.Sprintf("发起人没有当前项目的%s权限", roleLabel)
				}
				return roleKind, senderUID, true, ""
			}
			if ms := matchMembersByName(cleanTarget); len(ms) == 1 {
				if !h.userCanAccessProjectMember(projectID, ms[0].ID, requireWrite) {
					return roleKind, 0, true, fmt.Sprintf("成员「%s」没有当前项目的%s权限", cleanTarget, roleLabel)
				}
				return roleKind, ms[0].ID, true, ""
			} else if len(ms) > 1 {
				return roleKind, 0, true, fmt.Sprintf("项目内存在多位重名成员匹配%s人「%s」，请改用登录名明确指定", roleLabel, cleanTarget)
			}
			// Guard against honorifics on a known project member (e.g. "复核人是苏宁老师", "复核人苏宁同学"):
			// ask confirmation instead of silently dropping the reviewer!
			if honBase, hasHon := detectMemberHonorific(rawTarget, cleanTarget); hasHon {
				return roleKind, 0, true, fmt.Sprintf("显式指定的%s人「%s」包含称呼，请确认为项目成员「%s」或使用 @ 提及", roleLabel, cleanTarget, honBase)
			}
			// For compact clauses ("复核人王小明" vs prose "复核人必填", "复核人可退回", "QA反馈页"),
			// only reject when the target looks like a person name or @mention and is not UI/form prose.
			if isCompact {
				if !isNonPersonFeishuClausePrefix(cleanTarget) && !isCompactModalOrUIPrefix(cleanTarget) && (strings.HasPrefix(rawTarget, "@") || looksLikeFeishuPersonTarget(cleanTarget)) {
					return roleKind, 0, true, fmt.Sprintf("未在当前项目成员中找到%s人「%s」", roleLabel, cleanTarget)
				}
				return "", 0, false, ""
			}
			// For space-only / directive clauses ("审核人改为选填" vs "审核人是王小明"), reject non-prose targets.
			if !isNonPersonFeishuClausePrefix(cleanTarget) {
				if !isSpaceOnly || isExplicitPersonNoun || strings.HasPrefix(rawTarget, "@") || looksLikeFeishuPersonTarget(cleanTarget) {
					return roleKind, 0, true, fmt.Sprintf("未在当前项目成员中找到%s人「%s」", roleLabel, cleanTarget)
				}
			}
			return "", 0, false, ""
		}

		matchActorInClause := func(clause, roleLabel string, verbs []string, requireWrite, strictUnknown bool) (int64, bool, string) {
			c := strings.TrimSpace(clause)
			if c == "" {
				return 0, false, ""
			}
			// Skip already-colon-labeled clauses so "执行：林溪" isn't re-matched as natural clause
			if strings.ContainsAny(c, ":：") {
				return 0, false, ""
			}
			for _, verb := range verbs {
				idx := strings.Index(c, verb)
				if idx <= 0 {
					continue
				}
				// For ASCII abbreviations like "QA"/"qa"/"Qa", enforce ASCII letter boundary so we never match inside English words.
				if verb == "QA" || verb == "qa" || verb == "Qa" {
					prev := c[idx-1]
					if (prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') {
						continue
					}
					if end := idx + len(verb); end < len(c) {
						next := c[end]
						if (next >= 'a' && next <= 'z') || (next >= 'A' && next <= 'Z') {
							continue
						}
					}
				}
				rawPrefix := strings.TrimSpace(c[:idx])
				afterVerb := strings.TrimSpace(c[idx+len(verb):])
				if verb == "负责" {
					delegatedToSpecificRole := false
					for _, specific := range []string{"复核", "审核", "审查", "评审", "把关", "复审", "测试", "QA", "qa", "Qa", "签收", "验收", "执行", "开发", "处理", "实现"} {
						if strings.HasPrefix(afterVerb, specific) || strings.HasSuffix(strings.TrimRight(afterVerb, "。.,，；;！!？?"), specific) {
							delegatedToSpecificRole = true
							break
						}
					}
					if delegatedToSpecificRole {
						continue
					}
				}
				hasExplicitLead := false
				prefix := rawPrefix
				for _, lead := range []string{"请", "由", "让", "交给", "交由", "指派给", "指派", "找", "并请", "再请", "再由", "然后由", "然后请", "最后由", "最后请", "安排", "麻烦", "改为", "改由", "换成"} {
					if strings.HasPrefix(prefix, lead) {
						prefix = strings.TrimSpace(strings.TrimPrefix(prefix, lead))
						hasExplicitLead = true
					}
				}
				for _, suf := range []string{"来做一下", "来做", "做一下", "做一次", "负责做", "负责进行", "负责", "帮我", "帮忙做", "帮忙", "担任", "承担", "进行", "兼任", "协助", "作为", "做", "来", "去"} {
					prefix = strings.TrimSpace(strings.TrimSuffix(prefix, suf))
				}
				if prefix == "" {
					continue
				}
				if isMultiPersonActorExpr(prefix) {
					return 0, false, fmt.Sprintf("消息中同时指定了多位不同的%s人（%s），请确认唯一%s人", roleLabel, prefix, roleLabel)
				}
				// 1. Exact Feishu @mention placeholder (resolved via open_id binding).
				if uid, handled, mErr := resolveMentionKey(roleLabel, prefix, requireWrite); handled {
					if mErr != "" {
						return 0, false, mErr
					}
					return uid, true, ""
				}
				// Check trailing @mention placeholder inside a longer prefix (e.g. "请 @_user_2 ").
				if mLoc := feishuMentionRe.FindString(prefix); mLoc != "" {
					mKey := strings.TrimSpace(mLoc)
					if uid, handled, mErr := resolveMentionKey(roleLabel, mKey, requireWrite); handled {
						if mErr != "" {
							return 0, false, mErr
						}
						return uid, true, ""
					}
				}
				cleanPrefix := trimFeishuRoleToken(prefix)
				if cleanPrefix == "" {
					continue
				}
				if (cleanPrefix == "我" || cleanPrefix == "本人") && senderUID > 0 && (isFeishuRoleClauseTail(afterVerb) || hasExplicitLead) {
					if !h.userCanAccessProjectMember(projectID, senderUID, requireWrite) {
						return 0, false, fmt.Sprintf("发起人没有当前项目的%s权限", roleLabel)
					}
					return senderUID, true, ""
				}
				if ms := matchMembersByName(cleanPrefix); len(ms) == 1 && (isFeishuRoleClauseTail(afterVerb) || hasExplicitLead) {
					if !h.userCanAccessProjectMember(projectID, ms[0].ID, requireWrite) {
						return 0, false, fmt.Sprintf("成员「%s」没有当前项目的%s权限", cleanPrefix, roleLabel)
					}
					return ms[0].ID, true, ""
				} else if len(ms) > 1 && (isFeishuRoleClauseTail(afterVerb) || hasExplicitLead) {
					return 0, false, fmt.Sprintf("项目内存在多位重名成员匹配%s人「%s」，请改用登录名明确指定", roleLabel, cleanPrefix)
				}
				// Also check "<member><connector><modifier><roleVerb>" patterns such as:
				// "请苏宁做代码复核", "苏宁做代码复核", "苏宁负责验收前的测试", "请王小明做代码复核", "苏宁担任质量把关".
				if hasExplicitLead || isFeishuRoleClauseTail(afterVerb) {
					for _, conn := range []string{"负责做", "负责进行", "负责", "来做一下", "来做", "做一下", "做一次", "帮忙做", "帮忙", "担任", "承担", "进行", "协助", "兼任", "作为", "做"} {
						if cIdx := strings.Index(cleanPrefix, conn); cIdx > 0 {
							headName := strings.TrimSpace(cleanPrefix[:cIdx])
							modTail := strings.TrimSpace(cleanPrefix[cIdx+len(conn):])
							if len([]rune(modTail)) > 8 {
								continue
							}
							if (headName == "我" || headName == "本人") && senderUID > 0 {
								if !h.userCanAccessProjectMember(projectID, senderUID, requireWrite) {
									return 0, false, fmt.Sprintf("发起人没有当前项目的%s权限", roleLabel)
								}
								return senderUID, true, ""
							}
							if ms := matchMembersByName(headName); len(ms) == 1 {
								if !h.userCanAccessProjectMember(projectID, ms[0].ID, requireWrite) {
									return 0, false, fmt.Sprintf("成员「%s」没有当前项目的%s权限", headName, roleLabel)
								}
								return ms[0].ID, true, ""
							} else if len(ms) > 1 {
								return 0, false, fmt.Sprintf("项目内存在多位重名成员匹配%s人「%s」，请改用登录名明确指定", roleLabel, headName)
							}
							if isFeishuRoleClauseTail(afterVerb) && !isNonPersonFeishuClausePrefix(headName) &&
								(hasExplicitLead || (strictUnknown && looksLikeFeishuPersonTarget(headName))) {
								return 0, false, fmt.Sprintf("未在当前项目成员中找到%s人「%s」", roleLabel, headName)
							}
						}
					}
					for _, u := range members {
						for _, cand := range []string{strings.TrimSpace(u.ChineseName), strings.TrimSpace(u.LoginName)} {
							if cand != "" && strings.HasSuffix(cleanPrefix, cand) && len(matchMembersByName(cand)) == 1 {
								if !h.userCanAccessProjectMember(projectID, u.ID, requireWrite) {
									return 0, false, fmt.Sprintf("成员「%s」没有当前项目的%s权限", cand, roleLabel)
								}
								return u.ID, true, ""
							}
						}
					}
				}
				// P0-1 & P1-4 balance: reject explicit unknown person targets (e.g. "交由王小明复核", "王小明复核"),
				// while NEVER misclassifying ordinary feature prose ("添加答案审核状态", "错题本补充单元测试",
				// "答案审核通过后给学生发星") where substantive domain nouns follow the verb or prefix is non-person!
				if isFeishuRoleClauseTail(afterVerb) && !isNonPersonFeishuClausePrefix(cleanPrefix) &&
					(hasExplicitLead || strings.HasPrefix(prefix, "@") || (strictUnknown && looksLikeFeishuPersonTarget(cleanPrefix))) {
					return 0, false, fmt.Sprintf("未在当前项目成员中找到%s人「%s」", roleLabel, cleanPrefix)
				}
			}
			return 0, false, ""
		}
		for _, cl := range clauses {
			if roleKind, uid, matched, rfErr := resolveRoleFirstInClause(cl); matched {
				if rfErr != "" {
					errs = append(errs, rfErr)
				} else if confErr := assignRoleUID(roleKind, map[string]string{"assignee": "执行", "reviewer": "复核", "signer": "签收"}[roleKind], uid); confErr != "" {
					errs = append(errs, confErr)
				}
				continue
			}
			if uid, ok, cErr := matchActorInClause(cl, "执行", []string{"执行", "开发", "处理", "实现", "负责"}, true, false); cErr != "" {
				errs = append(errs, cErr)
			} else if ok {
				if confErr := assignRoleUID("assignee", "执行", uid); confErr != "" {
					errs = append(errs, confErr)
				}
			}
			if uid, ok, cErr := matchActorInClause(cl, "复核", []string{"复核", "评审", "审查", "审核", "把关", "测试", "复审", "QA", "qa", "Qa"}, false, true); cErr != "" {
				errs = append(errs, cErr)
			} else if ok {
				if confErr := assignRoleUID("reviewer", "复核", uid); confErr != "" {
					errs = append(errs, confErr)
				}
			}
			if uid, ok, cErr := matchActorInClause(cl, "签收", []string{"签收", "验收"}, true, false); cErr != "" {
				errs = append(errs, cErr)
			} else if ok {
				if confErr := assignRoleUID("signer", "签收", uid); confErr != "" {
					errs = append(errs, confErr)
				}
			}
		}

		// Final P0-1 safety invariant: if any bound/unbound human @mention appeared inside a clause
		// that contains a role keyword (复核/审核/测试/评审/QA/执行/开发/签收/验收) yet was NOT captured
		// into any role (assignee/reviewer/signer), NEVER silently drop them — stop and ask to confirm!
		if len(errs) == 0 && len(mentionBindings) > 0 {
			for _, cl := range clauses {
				if !strings.Contains(cl, "@_user_") {
					continue
				}
				hasRoleWord := false
				for _, kw := range []string{"复核", "审核", "审查", "评审", "把关", "复审", "测试", "QA", "qa", "Qa", "执行", "开发", "签收", "验收"} {
					if strings.Contains(cl, kw) {
						hasRoleWord = true
						break
					}
				}
				if !hasRoleWord {
					continue
				}
				for _, mKey := range feishuMentionRe.FindAllString(cl, -1) {
					key := strings.TrimSpace(mKey)
					mb, ok := mentionBindings[key]
					if !ok || mb.IsBot {
						continue
					}
					assigned := mb.UserID > 0 && (mb.UserID == assigneeUID || mb.UserID == reviewerUID || mb.UserID == signerUID)
					if !assigned {
						errs = append(errs, fmt.Sprintf("检测到角色分工语句中提及了「%s」，但未能明确归属角色，请使用「执行：/复核：/签收：」明确指定后再发送", nonEmptyStr(mb.DisplayName, nonEmptyStr(mb.Name, key))))
					}
				}
			}
		}
	}

	if len(errs) > 0 {
		hint := ""
		if len(memberLabels) > 0 {
			hint = "\n可选项目成员：" + strings.Join(memberLabels, "、")
		}
		return 0, 0, 0, "", fmt.Sprintf("### 角色分工识别失败，已停止建单\n%s。%s\n请确认成员姓名或登录名后重新发送（系统不会自动取消复核或降级分工）。", strings.Join(errs, "；"), hint)
	}
	return assigneeUID, reviewerUID, signerUID, acceptanceCriteria, ""
}

func (h *feishuHandlers) listFeishuAvailableProjectNames() []string {
	if h.repo == nil {
		return nil
	}
	out := []string{}
	for _, p := range h.repo.Projects() {
		if p.ArchivedAt != nil {
			continue
		}
		label := nonEmptyStr(strings.TrimSpace(p.Name), strings.TrimSpace(p.ID))
		if label != "" {
			out = append(out, label)
		}
	}
	return out
}

func feishuShortID(topicID string) string {
	trimmed := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(topicID), "wi_"), "ct_")
	if len(trimmed) > 8 {
		return trimmed[:8]
	}
	return trimmed
}

func feishuTopicLinkLine(publicBase, topicID string) string {
	if publicBase == "" || strings.TrimSpace(topicID) == "" {
		return ""
	}
	return "直达任务：" + publicBase + "/#workitem:" + url.PathEscape(topicID)
}

func parseFeishuTopicAndRest(rest string) (string, string) {
	rawTok, tail := splitFeishuLeadingToken(rest)
	return strings.TrimPrefix(rawTok, "#"), tail
}

func extractFeishuAPIError(body []byte) string {
	var parsed map[string]any
	if json.Unmarshal(body, &parsed) == nil {
		if msg, _ := parsed["error"].(string); strings.TrimSpace(msg) != "" {
			return strings.TrimSpace(msg)
		}
		if msg, _ := parsed["message"].(string); strings.TrimSpace(msg) != "" {
			return strings.TrimSpace(msg)
		}
	}
	s := strings.TrimSpace(string(body))
	if s == "" {
		return "操作未通过校验"
	}
	if len([]rune(s)) > 240 {
		return string([]rune(s)[:240]) + "…"
	}
	return s
}

func (h *feishuHandlers) projectDisplayName(projectID string) string {
	if h.repo != nil && strings.TrimSpace(projectID) != "" {
		if p, ok := h.repo.Project(projectID); ok && strings.TrimSpace(p.Name) != "" {
			return p.Name
		}
	}
	return projectID
}

func (h *feishuHandlers) resolveFeishuProject(tag string) (string, []string) {
	tag = strings.TrimSpace(tag)
	if tag == "" || h.repo == nil {
		return "", nil
	}
	projects := h.repo.Projects()
	// Pass 1: exact match on ID, Key, or Name (case-insensitive), excluding archived projects.
	var exact []domain.Project
	for _, p := range projects {
		if p.ArchivedAt != nil {
			continue
		}
		if strings.EqualFold(p.ID, tag) || strings.EqualFold(p.Key, tag) || strings.EqualFold(p.Name, tag) {
			exact = append(exact, p)
		}
	}
	if len(exact) == 1 {
		return exact[0].ID, nil
	}
	if len(exact) > 1 {
		names := make([]string, 0, len(exact))
		for _, p := range exact {
			names = append(names, nonEmptyStr(strings.TrimSpace(p.Name), p.ID))
		}
		return "", names
	}
	// Pass 2: substring fallback on Name, Key, or ID, excluding archived projects.
	// If multiple active projects match, report ambiguity instead of silently picking the first one.
	lower := strings.ToLower(tag)
	var partial []domain.Project
	for _, p := range projects {
		if p.ArchivedAt != nil {
			continue
		}
		if strings.Contains(strings.ToLower(p.Name), lower) || strings.Contains(strings.ToLower(p.Key), lower) || strings.Contains(strings.ToLower(p.ID), lower) {
			partial = append(partial, p)
		}
	}
	if len(partial) == 1 {
		return partial[0].ID, nil
	}
	if len(partial) > 1 {
		names := make([]string, 0, len(partial))
		for _, p := range partial {
			names = append(names, nonEmptyStr(strings.TrimSpace(p.Name), p.ID))
		}
		return "", names
	}
	return "", nil
}

func (h *feishuHandlers) resolveFeishuProjectID(tag string) string {
	id, _ := h.resolveFeishuProject(tag)
	return id
}

func (h *feishuHandlers) resolveFeishuTopic(projectID, ref string, requireOpenQuestion, explicitProject bool) (domain.WorkItem, string) {
	if h.repo == nil {
		return domain.WorkItem{}, "服务端存储未就绪"
	}
	topics, _ := h.repo.ListWorkItems(repo.WorkItemListFilter{ProjectID: projectID, View: "all"})
	if len(topics) == 0 && projectID != "" && !explicitProject {
		topics, _ = h.repo.ListWorkItems(repo.WorkItemListFilter{View: "all"})
	}
	ref = strings.TrimSpace(strings.TrimPrefix(ref, "#"))
	if ref == "" {
		var cands []domain.WorkItem
		for _, t := range topics {
			if t.Status == domain.WorkItemStatusCompleted || t.Status == domain.WorkItemStatusArchived {
				continue
			}
			if requireOpenQuestion && h.latestOpenQuestionID(t.ID) == "" {
				continue
			}
			cands = append(cands, t)
		}
		if len(cands) == 1 {
			return cands[0], ""
		}
		if len(cands) == 0 {
			scopeLabel := "当前项目"
			if explicitProject && projectID != "" {
				scopeLabel = fmt.Sprintf("指定项目「%s」", h.projectDisplayName(projectID))
			}
			if requireOpenQuestion {
				return domain.WorkItem{}, scopeLabel + "没有待答复的阻塞问题，已停止操作以避免影响其他项目"
			}
			return domain.WorkItem{}, scopeLabel + "没有进行中的协作任务，已停止操作以避免影响其他项目"
		}
		return domain.WorkItem{}, fmt.Sprintf("存在 %d 项进行中任务，请指定任务短号（发送 `进度` 可查看短号）", len(cands))
	}

	lower := strings.ToLower(ref)
	structuredRef := h.isExplicitFeishuTopicRef(ref)
	var matches []domain.WorkItem
	for _, t := range topics {
		idLower := strings.ToLower(t.ID)
		shortLower := strings.ToLower(feishuShortID(t.ID))
		issueKey := h.topicIssueKey(t)
		if idLower == lower || shortLower == lower || strings.HasPrefix(strings.TrimPrefix(idLower, "wi_"), lower) || strings.HasPrefix(strings.TrimPrefix(idLower, "ct_"), lower) ||
			(len(lower) >= 6 && strings.HasSuffix(idLower, lower)) ||
			(issueKey != "" && strings.EqualFold(issueKey, ref)) {
			matches = append(matches, t)
			continue
		}
		if !structuredRef && !requireOpenQuestion && strings.Contains(strings.ToLower(t.Title), lower) {
			matches = append(matches, t)
		}
	}
	if len(matches) == 0 && projectID != "" {
		all, _ := h.repo.ListWorkItems(repo.WorkItemListFilter{View: "all"})
		if explicitProject {
			for _, t := range all {
				idLower := strings.ToLower(t.ID)
				shortLower := strings.ToLower(feishuShortID(t.ID))
				issueKey := h.topicIssueKey(t)
				if idLower == lower || shortLower == lower || strings.HasPrefix(strings.TrimPrefix(idLower, "wi_"), lower) || strings.HasPrefix(strings.TrimPrefix(idLower, "ct_"), lower) ||
					(issueKey != "" && strings.EqualFold(issueKey, ref)) {
					return domain.WorkItem{}, fmt.Sprintf(
						"未在指定项目「%s」中找到任务 `%s`（该任务实际属于项目「%s」），已停止操作以防跨项目误操作；请改用 `#%s` 后重试",
						h.projectDisplayName(projectID), ref, h.projectDisplayName(t.ProjectID), h.projectDisplayName(t.ProjectID),
					)
				}
			}
			return domain.WorkItem{}, fmt.Sprintf("未在指定项目「%s」中找到匹配 `%s` 的协作任务（发送 `#%s 进度` 查看列表）", h.projectDisplayName(projectID), ref, h.projectDisplayName(projectID))
		}
		for _, t := range all {
			idLower := strings.ToLower(t.ID)
			shortLower := strings.ToLower(feishuShortID(t.ID))
			issueKey := h.topicIssueKey(t)
			if idLower == lower || shortLower == lower || strings.HasPrefix(strings.TrimPrefix(idLower, "wi_"), lower) || strings.HasPrefix(strings.TrimPrefix(idLower, "ct_"), lower) ||
				(issueKey != "" && strings.EqualFold(issueKey, ref)) {
				matches = append(matches, t)
			}
		}
	}
	if len(matches) == 0 {
		return domain.WorkItem{}, fmt.Sprintf("未找到匹配 `%s` 的协作任务（发送 `进度` 查看列表）", ref)
	}
	if len(matches) > 1 {
		return domain.WorkItem{}, fmt.Sprintf("匹配到 %d 个任务，请使用更完整的 8 位短号", len(matches))
	}
	return matches[0], ""
}

func (h *feishuHandlers) resolveFeishuDevice(query string) (domain.CollabDevice, string) {
	if h.repo == nil {
		return domain.CollabDevice{}, "服务端存储未就绪"
	}
	devs, err := h.repo.ListCollabDevices()
	if err != nil || len(devs) == 0 {
		return domain.CollabDevice{}, "当前没有已注册的在线执行设备"
	}
	q := strings.ToLower(strings.TrimSpace(query))
	var onlineMatches []domain.CollabDevice
	var allMatches []domain.CollabDevice
	for _, d := range devs {
		hay := strings.ToLower(d.ID + " " + d.Name + " " + d.OS + " " + d.Arch)
		if q == "win" {
			q = "windows"
		}
		if q == "mac" {
			q = "darwin"
		}
		if strings.Contains(hay, q) {
			allMatches = append(allMatches, d)
			if isFeishuDeviceOnline(d) {
				onlineMatches = append(onlineMatches, d)
			}
		}
	}
	if len(onlineMatches) == 1 {
		return onlineMatches[0], ""
	}
	if len(onlineMatches) > 1 {
		var names []string
		for _, d := range onlineMatches {
			names = append(names, fmt.Sprintf("%s (`%s`)", d.Name, d.ID))
		}
		return domain.CollabDevice{}, "匹配到多台在线设备，请改用更精确的名称或设备 ID：" + strings.Join(names, "、")
	}
	if len(allMatches) > 0 {
		return domain.CollabDevice{}, fmt.Sprintf("设备「%s」当前离线，请确认该机器上的 Webuddy Companion 正在运行", allMatches[0].Name)
	}
	return domain.CollabDevice{}, fmt.Sprintf("未找到匹配 `%s` 的设备", query)
}

func isFeishuDeviceOnline(d domain.CollabDevice) bool {
	return strings.EqualFold(strings.TrimSpace(d.Status), "online") && time.Since(d.LastSeenAt) < 5*time.Minute
}

func (h *feishuHandlers) latestOpenQuestionID(workItemID string) string {
	entries, err := h.repo.ListWorkItemEntries(workItemID)
	if err != nil {
		return ""
	}
	answered := map[string]bool{}
	for _, e := range entries {
		if e.ParentEntryID != "" && e.Kind == domain.WorkItemEntryKindComment {
			answered[e.ParentEntryID] = true
		}
	}
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Kind == domain.WorkItemEntryKindQuestion && !answered[entries[i].ID] {
			return entries[i].ID
		}
	}
	return ""
}

func (h *feishuHandlers) latestCandidateID(workItemID string) (string, string) {
	cands, err := h.repo.ListCandidates(workItemID)
	if err != nil || len(cands) == 0 {
		return "", ""
	}
	last := cands[len(cands)-1]
	return last.ID, nonEmptyStr(last.VersionLabel, "V1")
}

func (h *feishuHandlers) issueFeishuConfirmChallenge(ctx context.Context, bot domain.NotificationBot, senderOpenID, workItemID, candID, action string) (string, domain.Candidate, int, []byte) {
	cand, _, _ := h.repo.GetCandidate(workItemID, candID)
	code, body := h.invokeFeishuInternalAPI(ctx, bot, senderOpenID, http.MethodPost,
		"/api/v1/work-items/"+url.PathEscape(workItemID)+"/candidates/"+url.PathEscape(candID)+"/confirm-challenge",
		map[string]any{"action": action},
	)
	if code >= 400 {
		return "", cand, code, body
	}
	var out struct {
		Nonce string `json:"nonce"`
	}
	_ = json.Unmarshal(body, &out)
	return out.Nonce, cand, code, body
}

func (h *feishuHandlers) resolveFeishuActorUser(bot domain.NotificationBot, senderOpenID string) *auth.User {
	if h.repo == nil {
		return nil
	}
	var uid int64
	if strings.TrimSpace(senderOpenID) != "" {
		if binding, err := h.repo.BotUserBinding(bot.BotID, senderOpenID); err == nil && binding.UserID > 0 {
			uid = binding.UserID
		}
	}
	if uid == 0 && bot.OwnerID > 0 {
		uid = bot.OwnerID
	}
	if uid == 0 {
		return nil
	}
	u, ok := h.repo.User(uid)
	if !ok {
		return nil
	}
	return &auth.User{
		ID:              u.ID,
		StaffID:         u.StaffID,
		LoginName:       u.LoginName,
		ChineseName:     nonEmptyStr(u.ChineseName, u.LoginName),
		DeptID:          u.DeptID,
		DeptName:        u.DeptName,
		IsPlatformAdmin: strings.EqualFold(strings.TrimSpace(u.PlatformRole), "admin"),
		AuthTime:        time.Now().UTC(),
	}
}

func (h *feishuHandlers) invokeFeishuInternalAPI(ctx context.Context, bot domain.NotificationBot, senderOpenID, method, path string, payload any) (int, []byte) {
	if h.router == nil {
		return http.StatusServiceUnavailable, []byte(`{"error":"internal router unavailable"}`)
	}
	raw, _ := json.Marshal(payload)
	req := httptest.NewRequest(method, "http://webuddy.internal"+path, bytes.NewReader(raw))
	req = req.WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://webuddy.internal")
	if actor := h.resolveFeishuActorUser(bot, senderOpenID); actor != nil {
		req = req.WithContext(context.WithValue(req.Context(), requestUserContextKey{}, actor))
	}
	w := httptest.NewRecorder()
	h.router.ServeHTTP(w, req)
	return w.Code, w.Body.Bytes()
}

func (h *feishuHandlers) buildFeishuHelpMarkdown(projectID, publicBase string) string {
	onlineCount := 0
	if devs, err := h.repo.ListCollabDevices(); err == nil {
		for _, d := range devs {
			if isFeishuDeviceOnline(d) {
				onlineCount++
			}
		}
	}
	lines := []string{
		"### Webuddy 飞书协作助手 · 快捷指令",
		fmt.Sprintf("当前默认项目：**%s** · 在线执行设备：**%d 台**", h.projectDisplayName(projectID), onlineCount),
		"",
		"**1. 查全局与设备**",
		"- `进度` 或 `/status`：查看进行中协作任务、待答复问题与跨设备同步摘要",
		"- `设备` 或 `/devices`：查看 MacBook / Mac mini / Windows 在线状态与可用 AI 工具",
		"- `详情 <短号>`：查看指定任务的最新交付版本、复核状态与阻塞问题",
		"",
		"**2. 协同推进与交接**",
		"- 直接发一句需求（群里 `@我`）：立即建单并同步到所有客户端工作台与无限画布（支持 `#项目名 需求内容` 跨项目指定）",
		"- `派发 <设备> <工具> <短号>`：如 `派发 laptop claude ab12cd34`",
		"- `回复 <短号> <内容>`：答复 AI 阻塞问题并自动唤醒远端执行器",
		"- `复核通过 <短号> [意见]` / `退回 <短号> <原因>` / `签收 <短号> [备注]`",
	}
	if publicBase != "" {
		lines = append(lines, "直达任务："+publicBase+"/#/collaboration")
	}
	return strings.Join(lines, "\n")
}

func (h *feishuHandlers) buildFeishuDevicesMarkdown(publicBase string) string {
	devs, _ := h.repo.ListCollabDevices()
	lines := []string{"### Webuddy 跨设备执行节点"}
	if len(devs) == 0 {
		lines = append(lines, "- 暂无已登记的客户端设备")
	} else {
		for _, d := range devs {
			online := isFeishuDeviceOnline(d)
			badge := "离线"
			if online {
				badge = "在线"
			}
			tools := d.Tools
			if len(tools) == 0 && strings.TrimSpace(d.ToolsJSON) != "" {
				_ = json.Unmarshal([]byte(d.ToolsJSON), &tools)
			}
			toolText := "无"
			if len(tools) > 0 {
				toolText = strings.Join(tools, ", ")
			}
			lines = append(lines, fmt.Sprintf("- **%s**（`%s/%s` · %s）\n  - ID：`%s` · 工具：`%s`", d.Name, d.OS, d.Arch, badge, d.ID, toolText))
		}
	}
	if publicBase != "" {
		lines = append(lines, "直达任务："+publicBase+"/#/collaboration")
	}
	return strings.Join(lines, "\n")
}

func (h *feishuHandlers) buildFeishuTopicDetailMarkdown(t domain.WorkItem, publicBase string) string {
	candID, verLabel := h.latestCandidateID(t.ID)
	openQ := h.latestOpenQuestionID(t.ID)
	lines := []string{
		fmt.Sprintf("### 任务详情 · %s", t.Title),
		fmt.Sprintf("- 短号：`%s`（完整 `%s`）", feishuShortID(t.ID), t.ID),
		fmt.Sprintf("- 项目：**%s** · 状态：`%s`", h.projectDisplayName(t.ProjectID), string(t.Status)),
	}
	if t.AssigneeName != "" || t.ReviewerName != "" || t.SignerName != "" {
		lines = append(lines, fmt.Sprintf("- 分工：主责 %s · 复核 %s · 签收 %s",
			nonEmptyStr(t.AssigneeName, "未指定"), nonEmptyStr(t.ReviewerName, "未指定"), nonEmptyStr(t.SignerName, "未指定")))
	}
	if candID != "" {
		lines = append(lines, fmt.Sprintf("- 最新交付候选：**%s**（`%s`）", verLabel, candID))
	}
	if openQ != "" {
		lines = append(lines, fmt.Sprintf("- 待答复阻塞问题：`%s`（发送 `回复 %s <答复>` 可直接唤醒）", openQ, feishuShortID(t.ID)))
	}
	if link := feishuTopicLinkLine(publicBase, t.ID); link != "" {
		lines = append(lines, link)
	}
	return strings.Join(lines, "\n")
}

func (h *feishuHandlers) buildFeishuProjectStatusMarkdown(projectID, publicBase string) string {
	projName := h.projectDisplayName(projectID)
	topics, _ := h.repo.ListWorkItems(repo.WorkItemListFilter{ProjectID: projectID, View: "focus"})
	activeTopics := make([]domain.WorkItem, 0, 8)
	for _, t := range topics {
		if t.Status != domain.WorkItemStatusCompleted && t.Status != domain.WorkItemStatusArchived {
			activeTopics = append(activeTopics, t)
			if len(activeTopics) >= 8 {
				break
			}
		}
	}
	wsItems, _ := h.repo.ListWorkspaceSessionSyncs(repo.WorkspaceSessionSyncFilter{
		ProjectID: projectID,
		KeyOnly:   true,
		Limit:     5,
	})
	var lines []string
	lines = append(lines, "### Webuddy 项目实时进度 · "+projName)
	if len(activeTopics) == 0 {
		lines = append(lines, "- 当前无进行中的协作议题")
	} else {
		lines = append(lines, fmt.Sprintf("- 进行中协作任务（%d 项）：", len(activeTopics)))
		for _, t := range activeTopics {
			extra := ""
			if h.latestOpenQuestionID(t.ID) != "" {
				extra += " · 待答复"
			}
			if _, ver := h.latestCandidateID(t.ID); ver != "" {
				extra += " · " + ver
			}
			lines = append(lines, fmt.Sprintf("  - `%s` **%s**（%s%s）", feishuShortID(t.ID), t.Title, string(t.Status), extra))
		}
	}
	if len(wsItems) > 0 {
		lines = append(lines, fmt.Sprintf("- 最近同步的跨设备关键工作（%d 项）：", len(wsItems)))
		for _, ws := range wsItems {
			lines = append(lines, fmt.Sprintf("  - `%s` · %s (%s) — %s", ws.Branch, ws.Title, ws.DeviceName, ws.Summary))
		}
	}
	if publicBase != "" {
		lines = append(lines, "直达任务："+publicBase+"/#/collaboration")
	}
	return strings.Join(lines, "\n")
}

func (h *feishuHandlers) replyFeishuEvent(ctx context.Context, bot domain.NotificationBot, messageID, chatID, markdown string) error {
	_, err := h.replyFeishuEventWithID(ctx, bot, messageID, chatID, markdown)
	return err
}

func (h *feishuHandlers) replyFeishuEventWithID(ctx context.Context, bot domain.NotificationBot, messageID, chatID, markdown string) (string, error) {
	if h.notifications == nil || h.notifications.service == nil || h.repo == nil {
		return "", nil
	}
	secret, err := h.repo.BotCredential(bot.ID)
	if err != nil || strings.TrimSpace(secret) == "" {
		if err != nil {
			return "", err
		}
		return "", fmt.Errorf("feishu bot credential missing for %s", bot.ID)
	}
	appProv := h.notifications.service.FeishuApp
	if appProv == nil {
		appProv = notification.NewFeishuAppProvider()
	}
	var lastErr error
	if strings.TrimSpace(messageID) != "" {
		if replyMsgID, err := appProv.ReplyCardWithID(ctx, bot.BotID, secret, messageID, markdown); err == nil {
			return replyMsgID, nil
		} else {
			lastErr = err
		}
	}
	if strings.TrimSpace(chatID) != "" {
		if err := appProv.Send(ctx, bot.BotID, secret, chatID, markdown); err == nil {
			return "", nil
		} else {
			lastErr = err
		}
	}
	return "", lastErr
}
