-- 048_foolproof_collab_checkpoints.sql
-- Foolproof Collaboration (MySQL 8.4 compatible):
--   1. Separate private cross-device sync from explicit project/team sharing.
--   2. Store project workspace specs (including baseline snapshot metadata for no-remote repos).
--   3. Store unified WorkCheckpoint handoff bundles (code snapshot + decisions + context + knowledge revision).

SET @db := DATABASE();
SET @sql := (
  SELECT IF(
    EXISTS(
      SELECT 1 FROM information_schema.TABLES
      WHERE TABLE_SCHEMA = @db AND TABLE_NAME = 'workspace_session_syncs'
    ) AND NOT EXISTS(
      SELECT 1 FROM information_schema.COLUMNS
      WHERE TABLE_SCHEMA = @db AND TABLE_NAME = 'workspace_session_syncs' AND COLUMN_NAME = 'visibility'
    ),
    'ALTER TABLE workspace_session_syncs ADD COLUMN visibility VARCHAR(24) NOT NULL DEFAULT ''private''',
    'SELECT 1'
  )
);
PREPARE stmt FROM @sql;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

SET @sql := (
  SELECT IF(
    EXISTS(
      SELECT 1 FROM information_schema.TABLES
      WHERE TABLE_SCHEMA = @db AND TABLE_NAME = 'workspace_session_syncs'
    ) AND NOT EXISTS(
      SELECT 1 FROM information_schema.COLUMNS
      WHERE TABLE_SCHEMA = @db AND TABLE_NAME = 'workspace_session_syncs' AND COLUMN_NAME = 'checkpoint_id'
    ),
    'ALTER TABLE workspace_session_syncs ADD COLUMN checkpoint_id VARCHAR(96) NOT NULL DEFAULT ''''',
    'SELECT 1'
  )
);
PREPARE stmt FROM @sql;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

CREATE TABLE IF NOT EXISTS project_workspace_specs (
  project_id VARCHAR(96) PRIMARY KEY,
  tenant_id VARCHAR(96) NOT NULL DEFAULT '',
  repository_id VARCHAR(128) NOT NULL DEFAULT '',
  repo_clone_url TEXT,
  base_branch VARCHAR(191) NOT NULL DEFAULT 'main',
  environment_id VARCHAR(128) NOT NULL DEFAULT '',
  knowledge_policy VARCHAR(32) NOT NULL DEFAULT 'auto',
  baseline_commit_sha VARCHAR(128) NOT NULL DEFAULT '',
  baseline_tree_sha VARCHAR(128) NOT NULL DEFAULT '',
  baseline_snapshot_sha256 VARCHAR(128) NOT NULL DEFAULT '',
  baseline_snapshot_path TEXT,
  updated_by_user_id BIGINT NOT NULL DEFAULT 0,
  updated_by_name VARCHAR(191) NOT NULL DEFAULT '',
  updated_at DATETIME(3) NULL,
  INDEX idx_pws_tenant (tenant_id)
) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS work_checkpoints (
  id VARCHAR(96) PRIMARY KEY,
  tenant_id VARCHAR(96) NOT NULL DEFAULT '',
  project_id VARCHAR(96) NOT NULL DEFAULT '',
  work_item_id VARCHAR(96) NOT NULL DEFAULT '',
  parent_checkpoint_id VARCHAR(96) NOT NULL DEFAULT '',
  candidate_id VARCHAR(96) NOT NULL DEFAULT '',
  session_sync_id VARCHAR(128) NOT NULL DEFAULT '',
  created_by_user_id BIGINT NOT NULL DEFAULT 0,
  created_by_name VARCHAR(191) NOT NULL DEFAULT '',
  target_user_id BIGINT NOT NULL DEFAULT 0,
  target_user_name VARCHAR(191) NOT NULL DEFAULT '',
  collab_mode VARCHAR(32) NOT NULL DEFAULT 'handoff',
  repository_id VARCHAR(128) NOT NULL DEFAULT '',
  repo_clone_url TEXT,
  base_branch VARCHAR(191) NOT NULL DEFAULT 'main',
  branch VARCHAR(191) NOT NULL DEFAULT '',
  base_commit_sha VARCHAR(128) NOT NULL DEFAULT '',
  commit_sha VARCHAR(128) NOT NULL DEFAULT '',
  tree_sha VARCHAR(128) NOT NULL DEFAULT '',
  snapshot_archive_sha256 VARCHAR(128) NOT NULL DEFAULT '',
  snapshot_archive_path TEXT,
  has_code_snapshot BOOLEAN NOT NULL DEFAULT FALSE,
  goal TEXT,
  completed_json LONGTEXT,
  decisions_json LONGTEXT,
  remaining_json LONGTEXT,
  changed_files_json TEXT,
  knowledge_revision VARCHAR(96) NOT NULL DEFAULT '',
  applied_rules_json LONGTEXT,
  source_tool_id VARCHAR(64) NOT NULL DEFAULT '',
  external_session_id VARCHAR(191) NOT NULL DEFAULT '',
  conversation_turns_json LONGTEXT,
  visibility VARCHAR(24) NOT NULL DEFAULT 'project',
  status VARCHAR(32) NOT NULL DEFAULT 'ready',
  created_at DATETIME(3) NULL,
  updated_at DATETIME(3) NULL,
  INDEX idx_wcp_project_created (project_id, created_at),
  INDEX idx_wcp_work_item (work_item_id),
  INDEX idx_wcp_target_status (target_user_id, status),
  INDEX idx_wcp_creator (created_by_user_id)
) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;

-- Widen rules.id to 128 so injective rule_taste_atom_<96-char-atom-id> (112 chars) never overflows under strict MySQL.
SET @sql := (
  SELECT IF(
    EXISTS(
      SELECT 1 FROM information_schema.COLUMNS
      WHERE TABLE_SCHEMA = @db AND TABLE_NAME = 'rules' AND COLUMN_NAME = 'id' AND CHARACTER_MAXIMUM_LENGTH < 128
    ),
    'ALTER TABLE rules MODIFY COLUMN id VARCHAR(128) NOT NULL',
    'SELECT 1'
  )
);
PREPARE stmt FROM @sql;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;
