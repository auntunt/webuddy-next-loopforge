package repo

import (
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type workItemTicketBudgetRow struct {
	TicketID      string `gorm:"primaryKey;size:128"`
	TokenLimit    int64
	CircuitBroken bool
	PausePending  bool
	PauseReason   string `gorm:"type:text"`
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

func (workItemTicketBudgetRow) TableName() string { return "work_item_ticket_budgets" }

type WorkItemTicketBudget struct {
	TicketID      string
	TokenLimit    int64
	CircuitBroken bool
	PausePending  bool
	PauseReason   string
	CreatedAt     time.Time
	UpdatedAt     time.Time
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
	return WorkItemTicketBudget(row), nil
}

func (r *WorkItemBudgetsRepo) Update(ticketID string, defaultLimit int64, fn func(*WorkItemTicketBudget)) (WorkItemTicketBudget, error) {
	budget, err := defaultWorkItemBudget(ticketID, defaultLimit)
	if err != nil {
		return WorkItemTicketBudget{}, err
	}
	err = r.DB.Transaction(func(tx *gorm.DB) error {
		// Materialize the key before locking so concurrent first updates serialize too.
		initial := workItemTicketBudgetRow(budget)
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
		budget = WorkItemTicketBudget(row)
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
		row.CircuitBroken, row.PausePending, row.PauseReason = budget.CircuitBroken, budget.PausePending, budget.PauseReason
		if err := tx.Save(&row).Error; err != nil {
			return err
		}
		budget = WorkItemTicketBudget(row)
		return nil
	})
	if err != nil {
		return WorkItemTicketBudget{}, err
	}
	return budget, nil
}
