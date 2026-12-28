package repo

import (
	"agentflow/internal/domain"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type feishuEventReceiptRow struct {
	EventID        string    `gorm:"primaryKey;size:128"`
	BotID          string    `gorm:"size:128;index"`
	MessageID      string    `gorm:"size:128;index"`
	ReplyMessageID string    `gorm:"size:128;index"`
	ChatID         string    `gorm:"size:128"`
	Action         string    `gorm:"size:64"`
	TopicID        string    `gorm:"size:96"`
	ReplyMD        string    `gorm:"type:longtext"`
	ReplySent      bool      `gorm:"index"`
	Attempts       int
	LastError      string    `gorm:"type:text"`
	CreatedAt      time.Time `gorm:"index"`
	UpdatedAt      time.Time
}

func (feishuEventReceiptRow) TableName() string { return "feishu_event_receipts" }

func (r feishuEventReceiptRow) toDomain() domain.FeishuEventReceipt {
	return domain.FeishuEventReceipt{
		EventID:        r.EventID,
		BotID:          r.BotID,
		MessageID:      r.MessageID,
		ReplyMessageID: r.ReplyMessageID,
		ChatID:         r.ChatID,
		Action:         r.Action,
		TopicID:        r.TopicID,
		ReplyMD:        r.ReplyMD,
		ReplySent:      r.ReplySent,
		Attempts:       r.Attempts,
		LastError:      r.LastError,
		CreatedAt:      r.CreatedAt,
		UpdatedAt:      r.UpdatedAt,
	}
}

func (r *CollabRepo) GetFeishuEventReceipt(eventID string) (domain.FeishuEventReceipt, bool, error) {
	eventID = strings.TrimSpace(eventID)
	if r == nil || r.DB == nil || eventID == "" {
		return domain.FeishuEventReceipt{}, false, nil
	}
	var row feishuEventReceiptRow
	err := r.DB.First(&row, "event_id = ?", eventID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.FeishuEventReceipt{}, false, nil
	}
	if err != nil {
		return domain.FeishuEventReceipt{}, false, err
	}
	return row.toDomain(), true, nil
}

func (r *CollabRepo) SaveFeishuEventReceipt(rec domain.FeishuEventReceipt) error {
	rec.EventID = strings.TrimSpace(rec.EventID)
	if r == nil || r.DB == nil || rec.EventID == "" {
		return nil
	}
	now := time.Now().UTC()
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	rec.UpdatedAt = now
	row := feishuEventReceiptRow{
		EventID:        rec.EventID,
		BotID:          rec.BotID,
		MessageID:      rec.MessageID,
		ReplyMessageID: rec.ReplyMessageID,
		ChatID:         rec.ChatID,
		Action:         rec.Action,
		TopicID:        rec.TopicID,
		ReplyMD:        rec.ReplyMD,
		ReplySent:      rec.ReplySent,
		Attempts:       rec.Attempts,
		LastError:      rec.LastError,
		CreatedAt:      rec.CreatedAt,
		UpdatedAt:      rec.UpdatedAt,
	}
	return r.DB.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "event_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"bot_id", "message_id", "reply_message_id", "chat_id", "action", "topic_id", "reply_md", "reply_sent", "attempts", "last_error", "updated_at"}),
	}).Create(&row).Error
}

func (r *CollabRepo) FindFeishuTopicByMessageID(botID, chatID, messageID string) (string, bool, error) {
	messageID = strings.TrimSpace(messageID)
	if r == nil || r.DB == nil || messageID == "" {
		return "", false, nil
	}
	q := r.DB.Where("(message_id = ? OR reply_message_id = ?) AND topic_id <> ''", messageID, messageID)
	if b := strings.TrimSpace(botID); b != "" {
		q = q.Where("bot_id = ?", b)
	}
	if ch := strings.TrimSpace(chatID); ch != "" {
		q = q.Where("chat_id = ?", ch)
	}
	var row feishuEventReceiptRow
	err := q.Order("created_at DESC").First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return strings.TrimSpace(row.TopicID), strings.TrimSpace(row.TopicID) != "", nil
}

func (r *CollabRepo) ListPendingFeishuEventReceipts(since time.Time, limit int) ([]domain.FeishuEventReceipt, error) {
	return r.ListPendingFeishuEventReceiptsPage(since, time.Time{}, "", limit)
}

func (r *CollabRepo) ListPendingFeishuEventReceiptsPage(since time.Time, afterCreatedAt time.Time, afterEventID string, limit int) ([]domain.FeishuEventReceipt, error) {
	if r == nil || r.DB == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 100
	}
	q := r.DB.Where("reply_sent = ? AND created_at >= ?", false, since.UTC())
	if !afterCreatedAt.IsZero() {
		q = q.Where("(created_at > ?) OR (created_at = ? AND event_id > ?)", afterCreatedAt.UTC(), afterCreatedAt.UTC(), afterEventID)
	}
	var rows []feishuEventReceiptRow
	err := q.Order("created_at ASC, event_id ASC").
		Limit(limit).
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]domain.FeishuEventReceipt, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toDomain())
	}
	return out, nil
}
