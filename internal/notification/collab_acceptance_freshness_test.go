package notification

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestCollabAcceptanceNotificationFreshness(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T) (*Service, *fakeProvider, domain.NotificationBot, string) {
		t.Helper()
		svc, f, bot, run := serviceFixture(t)
		_ = svc.Store.DB.Where("run_id = ?", run.ID).Delete(&domain.NotificationDelivery{}).Error
		topic, err := svc.Store.CreateCollabTopic(domain.CollabTopic{
			ID:          "topic-accept-1",
			ProjectID:   bot.ProjectID,
			Title:       "日报导出",
			Status:      "active",
			ActiveRound: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		cand1 := domain.DeliveryCandidate{
			ID:                "dc-1",
			EventID:           "ev-1",
			Round:             1,
			VersionLabel:      "V1",
			TargetEnv:         "staging",
			RequiredTargetEnv: "production",
		}
		rawC1, _ := json.Marshal(cand1)
		if _, err := svc.Store.CreateCollabEntry(domain.CollabEntry{
			ID:       cand1.ID,
			TopicID:  topic.ID,
			Kind:     domain.CollabEntryKindDeliveryCandidate,
			MetaJSON: string(rawC1),
		}); err != nil {
			t.Fatal(err)
		}
		return svc, f, bot, topic.ID
	}

	enqueue := func(t *testing.T, svc *Service, bot domain.NotificationBot, topicID string) string {
		t.Helper()
		metaJSON, _ := json.Marshal(map[string]any{
			"candidateId":       "dc-1",
			"eventId":           "ev-1",
			"round":             1,
			"stage":             "V1",
			"targetEnv":         "staging",
			"requiredTargetEnv": "production",
		})
		id := domain.CollabNotificationDeliveryID("cand:ev-1", bot.ID)
		now := time.Now().UTC()
		if err := svc.Store.CreateNotificationDelivery(domain.NotificationDelivery{
			ID:            id,
			ProjectID:     bot.ProjectID,
			BotID:         bot.ID,
			SourceType:    "collab_topic",
			SourceID:      topicID,
			EventType:     "ready_for_acceptance",
			WaitingPolicy: "event",
			TargetID:      bot.Target.ID,
			TargetType:    bot.Target.Type,
			TargetName:    bot.Target.Name,
			Content:       "故意不含 V1/V2 字样的通知正文",
			MetaJSON:      string(metaJSON),
			Status:        "pending",
			CreatedAt:     now,
			NextAttemptAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}

	t.Run("preserves reminder when staging accepted but required target env production still pending", func(t *testing.T) {
		svc, f, bot, topicID := setup(t)
		id := enqueue(t, svc, bot, topicID)
		recStaging, _ := json.Marshal(domain.AcceptanceReceipt{
			ID:          "ar-1",
			CandidateID: "dc-1",
			Stage:       "business_accepted",
			Env:         "staging",
		})
		if _, err := svc.Store.CreateCollabEntry(domain.CollabEntry{
			ID:       "ar-1",
			TopicID:  topicID,
			Kind:     domain.CollabEntryKindAcceptanceReceipt,
			MetaJSON: string(recStaging),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.ProcessOne(ctx); err != nil {
			t.Fatal(err)
		}
		if f.sent != 1 {
			t.Fatalf("expected reminder preserved (sent=1) while required production env still pending, got sent=%d", f.sent)
		}
		got, err := svc.Store.NotificationDelivery(id)
		if err != nil || got.Status != "sent" {
			t.Fatalf("expected status=sent, got %+v err=%v", got, err)
		}
	})

	t.Run("cancels reminder via ProcessOne when required target env production accepted", func(t *testing.T) {
		svc, f, bot, topicID := setup(t)
		id := enqueue(t, svc, bot, topicID)
		recProd, _ := json.Marshal(domain.AcceptanceReceipt{
			ID:          "ar-2",
			CandidateID: "dc-1",
			Stage:       "business_accepted",
			Env:         "production",
		})
		if _, err := svc.Store.CreateCollabEntry(domain.CollabEntry{
			ID:       "ar-2",
			TopicID:  topicID,
			Kind:     domain.CollabEntryKindAcceptanceReceipt,
			MetaJSON: string(recProd),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.ProcessOne(ctx); err != nil {
			t.Fatal(err)
		}
		if f.sent != 0 {
			t.Fatalf("expected 0 sends after production acceptance, got sent=%d", f.sent)
		}
		got, err := svc.Store.NotificationDelivery(id)
		if err != nil || got.Status != "cancelled" {
			t.Fatalf("expected status=cancelled, got %+v err=%v", got, err)
		}
	})

	t.Run("cancels reminder via ProcessOne when candidate returned", func(t *testing.T) {
		svc, f, bot, topicID := setup(t)
		id := enqueue(t, svc, bot, topicID)
		recRet, _ := json.Marshal(domain.AcceptanceReceipt{
			ID:          "ar-3",
			CandidateID: "dc-1",
			Stage:       "returned",
			Env:         "staging",
		})
		if _, err := svc.Store.CreateCollabEntry(domain.CollabEntry{
			ID:       "ar-3",
			TopicID:  topicID,
			Kind:     domain.CollabEntryKindAcceptanceReceipt,
			MetaJSON: string(recRet),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.ProcessOne(ctx); err != nil {
			t.Fatal(err)
		}
		if f.sent != 0 {
			t.Fatalf("expected 0 sends after return, got sent=%d", f.sent)
		}
		got, err := svc.Store.NotificationDelivery(id)
		if err != nil || got.Status != "cancelled" {
			t.Fatalf("expected status=cancelled, got %+v err=%v", got, err)
		}
	})

	t.Run("cancels reminder via ProcessOne when candidate superseded by newer candidate", func(t *testing.T) {
		svc, f, bot, topicID := setup(t)
		id := enqueue(t, svc, bot, topicID)
		cand2 := domain.DeliveryCandidate{
			ID:           "dc-2",
			EventID:      "ev-2",
			Round:        2,
			VersionLabel: "V2",
			TargetEnv:    "staging",
		}
		rawC2, _ := json.Marshal(cand2)
		if _, err := svc.Store.CreateCollabEntry(domain.CollabEntry{
			ID:       cand2.ID,
			TopicID:  topicID,
			Kind:     domain.CollabEntryKindDeliveryCandidate,
			MetaJSON: string(rawC2),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.ProcessOne(ctx); err != nil {
			t.Fatal(err)
		}
		if f.sent != 0 {
			t.Fatalf("expected 0 sends after supersede, got sent=%d", f.sent)
		}
		got, err := svc.Store.NotificationDelivery(id)
		if err != nil || got.Status != "cancelled" {
			t.Fatalf("expected status=cancelled, got %+v err=%v", got, err)
		}
	})
}
