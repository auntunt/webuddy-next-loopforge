package repo

import (
	"agentflow/internal/domain"
	"fmt"
	"strings"

	"gorm.io/gorm"
)

// autoMigrateIncremental completes every incremental DDL the running database
// is missing (columns, tables, indexes) using gorm's Migrator. Unlike a full
// AutoMigrate — which would also ALTER existing columns to match model
// defaults (e.g. rewriting JSON columns to longblob) — this only ever ADDS
// what is absent, so a production schema migrated by the master binary is
// left untouched except for genuinely missing objects.
//
// The runs.repositories / run_artifacts.repository_dir / runs.pause_requested
// / runs.human_context / runs.cancel_requested / runs.sandbox_id additions
// from the master migrations are all covered here, which removes any
// dependency on schema_migrations marker IDs.
func autoMigrateIncremental(db *gorm.DB) error {
	m := db.Migrator()
	for _, model := range allModels() {
		if !m.HasTable(model) {
			create := m
			// Bot chat may contain supplementary Unicode (emoji).
			// Do not inherit a legacy database utf8mb3 default for these tables.
			if needsUTF8MB4Table(model) && db.Dialector.Name() == "mysql" {
				create = db.Set("gorm:table_options", utf8mb4TableOptions(db)).Migrator()
			}
			if err := create.CreateTable(model); err != nil {
				return fmt.Errorf("create table %T: %w", model, err)
			}
			continue
		}
		stmt := &gorm.Statement{DB: db}
		if err := stmt.Parse(model); err != nil {
			return fmt.Errorf("parse schema %T: %w", model, err)
		}
		for _, field := range stmt.Schema.Fields {
			if field.DBName == "" {
				continue
			}
			if !m.HasColumn(model, field.DBName) {
				if err := m.AddColumn(model, field.DBName); err != nil {
					return fmt.Errorf("add column %T.%s: %w", model, field.DBName, err)
				}
			}
		}
		for _, index := range stmt.Schema.ParseIndexes() {
			if !m.HasIndex(model, index.Name) {
				if err := m.CreateIndex(model, index.Name); err != nil {
					return fmt.Errorf("create index %T.%s: %w", model, index.Name, err)
				}
			}
		}
	}
	if db.Dialector.Name() == "mysql" {
		if err := widenMySQLTextColumns(db); err != nil {
			return err
		}
	}
	return nil
}

// widenMySQLTextColumns upgrades legacy 64 KB MySQL TEXT columns that store
// large markdown artifacts, diffs, prompts, or CLI stream payloads to LONGTEXT
// so >64 KB deliverables never trigger Error 1406 and freeze an active SOP run.
func widenMySQLTextColumns(db *gorm.DB) error {
	targets := [][2]string{
		{"ade_platform_states", "payload"},
		{"collab_topics", "doc_markdown"},
		{"collab_topics", "metrics_json"}, {"collab_entries", "body_markdown"}, {"collab_entries", "session_transcript"}, {"collab_entries", "items_json"}, {"collab_entries", "meta_json"},
		{"run_artifacts", "content"},
		{"runs", "input"},
		{"runs", "human_context"},
		{"run_events", "message"},
		{"run_previews", "error_text"},
		{"runner_task_events", "data"},
		{"assistant_preferences", "instructions"},
		{"bot_interactions", "content"},
		{"bot_interactions", "quote"},
		{"bot_interactions", "reply"},
		{"notification_deliveries", "content"},
		{"notification_deliveries", "report_request"},
	}
	for _, tc := range targets {
		table, col := tc[0], tc[1]
		var dataType string
		err := db.Raw(
			`SELECT LOWER(DATA_TYPE) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? AND COLUMN_NAME = ? LIMIT 1`,
			table, col,
		).Scan(&dataType).Error
		if err != nil || dataType == "" || dataType == "longtext" || dataType == "json" || dataType == "longblob" {
			continue
		}
		if dataType == "text" || dataType == "mediumtext" || dataType == "tinytext" {
			definition := "LONGTEXT"
			if table == "ade_platform_states" {
				definition += " NOT NULL"
			}
			if err := db.Exec(fmt.Sprintf("ALTER TABLE `%s` MODIFY COLUMN `%s` %s", table, col, definition)).Error; err != nil {
				return fmt.Errorf("widen %s.%s to LONGTEXT: %w", table, col, err)
			}
		}
	}
	var ruleIDMaxLen int64
	if err := db.Raw(
		`SELECT COALESCE(CHARACTER_MAXIMUM_LENGTH, 0) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'rules' AND COLUMN_NAME = 'id' LIMIT 1`,
	).Scan(&ruleIDMaxLen).Error; err == nil && ruleIDMaxLen > 0 && ruleIDMaxLen < 128 {
		if err := db.Exec("ALTER TABLE `rules` MODIFY COLUMN `id` VARCHAR(128) NOT NULL").Error; err != nil {
			return fmt.Errorf("widen rules.id to VARCHAR(128): %w", err)
		}
	}
	return nil
}

func needsUTF8MB4Table(model any) bool {
	switch model.(type) {
	case domain.BotInteraction, runArtifactRow, collabTopicRow, collabSourceRow, collabSourceBindingRow, collabCreateRequestRow, collabPrivateNoteRow, collabEntryRow, collabDispatchRunRow, collabInterventionRow, collabDeviceRow, collabCommandRow, feishuEventReceiptRow,
		workItemRow, workItemTicketBudgetRow, workItemCandidateRow, workItemEntryRow, workItemReviewRow, workItemSignoffRow, workItemConfirmChallengeRow, workItemCandidateEvidenceRow, workItemSmartEntryRequestRow, tasteAtomRow,
		cloudCompanionDeviceRow, cloudTokenUsageEventRow, cloudSharedKeyRow,
		projectWorkspaceSpecRow, workCheckpointRow, adePlatformStateRow:
		return true
	}
	return false
}

// utf8mb4TableOptions keeps emoji-capable tables on utf8mb4 even when the
// database default is a legacy utf8mb3 charset, without pinning a collation
// the rest of the schema does not share.
func utf8mb4TableOptions(db *gorm.DB) string {
	var charset, collation string
	err := db.Raw("SELECT default_character_set_name, default_collation_name FROM information_schema.SCHEMATA WHERE schema_name = DATABASE()").Row().Scan(&charset, &collation)
	if err != nil || !strings.EqualFold(charset, "utf8mb4") || !validCollationName(collation) {
		return "ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci"
	}
	return "ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=" + collation
}

// validCollationName guards collation identifiers interpolated into SQL.
func validCollationName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_') {
			return false
		}
	}
	return true
}
