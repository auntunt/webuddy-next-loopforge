-- Optional MySQL DDL before restart. GORM AutoMigrate also adds missing columns/tables on dev/SQLite.
-- Rollback: DROP TABLE IF EXISTS collab_commands; DROP TABLE IF EXISTS collab_devices;
--           (New columns on collab_topics and collab_dispatch_runs are purely additive and safe to leave nullable/empty.)

ALTER TABLE collab_topics
  ADD COLUMN linked_issue_id VARCHAR(96) DEFAULT '',
  ADD COLUMN executor_device_id VARCHAR(128) DEFAULT '',
  ADD COLUMN executor_device_name TEXT,
  ADD COLUMN executor_tool VARCHAR(32) DEFAULT '',
  ADD COLUMN bound_workspace_id VARCHAR(128) DEFAULT '',
  ADD COLUMN active_run_id VARCHAR(96) DEFAULT '',
  ADD COLUMN active_round INT DEFAULT 0,
  ADD COLUMN context_version INT DEFAULT 1,
  ADD COLUMN acceptance_criteria TEXT,
  ADD COLUMN verify_cmd TEXT,
  ADD COLUMN max_attempts INT DEFAULT 0,
  ADD COLUMN max_duration_sec INT DEFAULT 0,
  ADD INDEX idx_collab_topics_linked_issue (linked_issue_id),
  ADD INDEX idx_collab_topics_executor_device (executor_device_id);

ALTER TABLE collab_dispatch_runs
  ADD COLUMN target_device_name TEXT,
  ADD COLUMN lease_id VARCHAR(96) DEFAULT '',
  ADD COLUMN round INT DEFAULT 0,
  ADD COLUMN status VARCHAR(32) DEFAULT '',
  ADD COLUMN context_version INT DEFAULT 0,
  ADD COLUMN adopted_context_version INT DEFAULT 0,
  ADD COLUMN rule_refs_json TEXT,
  ADD COLUMN candidate_id VARCHAR(96) DEFAULT '',
  ADD COLUMN linked_issue_id VARCHAR(96) DEFAULT '',
  ADD COLUMN summary TEXT,
  ADD COLUMN last_error TEXT,
  ADD COLUMN updated_at DATETIME(3) NULL,
  ADD INDEX idx_collab_dispatch_runs_lease (lease_id);

CREATE TABLE IF NOT EXISTS collab_devices (
  id VARCHAR(128) PRIMARY KEY,
  owner_user_id BIGINT DEFAULT 0,
  owner_name TEXT,
  name TEXT,
  os VARCHAR(32) DEFAULT '',
  arch VARCHAR(32) DEFAULT '',
  tools_json TEXT,
  status VARCHAR(32) DEFAULT '',
  last_seen_at DATETIME(3) NULL,
  created_at DATETIME(3) NULL,
  updated_at DATETIME(3) NULL,
  INDEX idx_collab_devices_owner (owner_user_id)
) CHARACTER SET utf8mb4;

CREATE TABLE IF NOT EXISTS collab_commands (
  id VARCHAR(96) PRIMARY KEY,
  topic_id VARCHAR(96) NOT NULL,
  request_id VARCHAR(128) NOT NULL,
  kind VARCHAR(32) NOT NULL,
  status VARCHAR(32) NOT NULL,
  target_device_id VARCHAR(128) DEFAULT '',
  target_run_id VARCHAR(96) DEFAULT '',
  target_round INT DEFAULT 0,
  question_id VARCHAR(96) DEFAULT '',
  candidate_id VARCHAR(96) DEFAULT '',
  parent_entry_id VARCHAR(96) DEFAULT '',
  tool VARCHAR(32) DEFAULT '',
  payload_markdown LONGTEXT,
  meta_json LONGTEXT,
  created_by TEXT,
  created_by_user_id BIGINT DEFAULT 0,
  claimed_by_device_id VARCHAR(128) DEFAULT '',
  claimed_at DATETIME(3) NULL,
  applied_at DATETIME(3) NULL,
  applied_lease_id VARCHAR(96) DEFAULT '',
  applied_context_version INT DEFAULT 0,
  reject_reason TEXT,
  created_at DATETIME(3) NULL,
  updated_at DATETIME(3) NULL,
  INDEX idx_collab_commands_topic (topic_id),
  INDEX idx_collab_commands_request (topic_id, request_id),
  INDEX idx_collab_commands_target (target_device_id, status)
) CHARACTER SET utf8mb4;
