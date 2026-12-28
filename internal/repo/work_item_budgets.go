package repo

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type workItemTicketBudgetRow struct {
	TicketID           string `gorm:"primaryKey;size:128"`
	TokenLimit         int64
	CircuitBroken      bool
	PendingPauseRunIDs string `gorm:"type:text"`
	PauseClaimUntil    *time.Time
	PauseReason        string `gorm:"type:text"`
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

func (workItemTicketBudgetRow) TableName() string { return "work_item_ticket_budgets" }

type WorkItemTicketBudget struct {
	TicketID           string
	TokenLimit         int64
	CircuitBroken      bool
	PendingPauseRunIDs []string
	PauseClaimUntil    *time.Time
	PauseReason        string
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

func normalizePendingPauseRunIDs(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	out := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func encodePendingPauseRunIDs(ids []string) string {
	norm := normalizePendingPauseRunIDs(ids)
	if len(norm) == 0 {
		return ""
	}
	b, err := json.Marshal(norm)
	if err != nil {
		return ""
	}
	return string(b)
}

func decodePendingPauseRunIDs(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var ids []string
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return nil
	}
	return normalizePendingPauseRunIDs(ids)
}

func cloneTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := t.UTC()
	return &v
}

func workItemBudgetFromRow(row workItemTicketBudgetRow) WorkItemTicketBudget {
	return WorkItemTicketBudget{
		TicketID:           row.TicketID,
		TokenLimit:         row.TokenLimit,
		CircuitBroken:      row.CircuitBroken,
		PendingPauseRunIDs: decodePendingPauseRunIDs(row.PendingPauseRunIDs),
		PauseClaimUntil:    cloneTimePtr(row.PauseClaimUntil),
		PauseReason:        row.PauseReason,
		CreatedAt:          row.CreatedAt,
		UpdatedAt:          row.UpdatedAt,
	}
}

func workItemBudgetToRow(b WorkItemTicketBudget) workItemTicketBudgetRow {
	return workItemTicketBudgetRow{
		TicketID:           b.TicketID,
		TokenLimit:         b.TokenLimit,
		CircuitBroken:      b.CircuitBroken,
		PendingPauseRunIDs: encodePendingPauseRunIDs(b.PendingPauseRunIDs),
		PauseClaimUntil:    cloneTimePtr(b.PauseClaimUntil),
		PauseReason:        b.PauseReason,
		CreatedAt:          b.CreatedAt,
		UpdatedAt:          b.UpdatedAt,
	}
}

type WorkItemBudgetsRepo struct{ *deps }

func defaultWorkItemBudget(ticketID string, defaultLimit int64) (WorkItemTicketBudget, error) {
	ticketID = strings.TrimSpace(ticketID)
	if ticketID == "" {
		return WorkItemTicketBudget{}, errors.New("ticket ID is required")
	}
	if defaultLimit <= 0 {
		return WorkItemTicketBudget{}, errors.New("default ticket budget must be positive")
	}
	return WorkItemTicketBudget{TicketID: ticketID, TokenLimit: defaultLimit}, nil
}

func (r *WorkItemBudgetsRepo) Get(ticketID string, defaultLimit int64) (WorkItemTicketBudget, error) {
	budget, err := defaultWorkItemBudget(ticketID, defaultLimit)
	if err != nil {
		return WorkItemTicketBudget{}, err
	}
	var row workItemTicketBudgetRow
	err = r.DB.First(&row, "ticket_id = ?", budget.TicketID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return budget, nil
	}
	if err != nil {
		return WorkItemTicketBudget{}, err
	}
	if row.TokenLimit <= 0 {
		row.TokenLimit = defaultLimit
	}
	return workItemBudgetFromRow(row), nil
}

func (r *WorkItemBudgetsRepo) Update(ticketID string, defaultLimit int64, fn func(*WorkItemTicketBudget)) (WorkItemTicketBudget, error) {
	budget, err := defaultWorkItemBudget(ticketID, defaultLimit)
	if err != nil {
		return WorkItemTicketBudget{}, err
	}
	err = r.DB.Transaction(func(tx *gorm.DB) error {
		// Materialize the key before locking so concurrent first updates serialize too.
		initial := workItemBudgetToRow(budget)
		conflict := clause.OnConflict{
			Columns:   []clause.Column{{Name: "ticket_id"}},
			DoUpdates: clause.AssignmentColumns([]string{"ticket_id"}),
		}
		if err := tx.Clauses(conflict).Create(&initial).Error; err != nil {
			return err
		}
		var row workItemTicketBudgetRow
		if err := r.locking(tx).First(&row, "ticket_id = ?", budget.TicketID).Error; err != nil {
			return err
		}
		budget = workItemBudgetFromRow(row)
		if budget.TokenLimit <= 0 {
			budget.TokenLimit = defaultLimit
		}
		if fn != nil {
			fn(&budget)
		}
		// The callback owns policy fields only. Keep identity and timestamps database-owned.
		row.TokenLimit = budget.TokenLimit
		if row.TokenLimit <= 0 {
			row.TokenLimit = defaultLimit
		}
		row.CircuitBroken = budget.CircuitBroken
		row.PendingPauseRunIDs = encodePendingPauseRunIDs(budget.PendingPauseRunIDs)
		row.PauseClaimUntil = cloneTimePtr(budget.PauseClaimUntil)
		row.PauseReason = budget.PauseReason
		if err := tx.Save(&row).Error; err != nil {
			return err
		}
		budget = workItemBudgetFromRow(row)
		return nil
	})
	if err != nil {
		return WorkItemTicketBudget{}, err
	}
	return budget, nil
}
