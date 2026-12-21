-- Cross-device workspace & session sync ledger (Mac <-> Windows <-> Web)
-- plus key-work milestone sharing and Feishu/Bot notification hooks.
--
-- Pre-apply Audit (READ-ONLY):
--   Purely additive table; does not modify existing topics, issues, or sessions.
--
-- Rollback Instructions:
--   DROP TABLE IF EXISTS workspace_session_syncs;

CREATE TABLE IF NOT EXISTS workspace_session_syncs (
  id VARCHAR(128) PRIMARY KEY,
  tenant_id VARCHAR(96) NOT NULL DEFAULT '',
  owner_user_id BIGINT NOT NULL DEFAULT 0,
  owner_name VARCHAR(191) NOT NULL DEFAULT '',
  project_id VARCHAR(96) NOT NULL DEFAULT '',
  project_name VARCHAR(191) NOT NULL DEFAULT '',
  repository_id VARCHAR(128) NOT NULL DEFAULT '',
  repo_name VARCHAR(191) NOT NULL DEFAULT '',
  repo_url TEXT,
  topic_id VARCHAR(96) NOT NULL DEFAULT '',
  issue_id VARCHAR(96) NOT NULL DEFAULT '',
  issue_key VARCHAR(64) NOT NULL DEFAULT '',
  device_id VARCHAR(128) NOT NULL DEFAULT '',
  device_name VARCHAR(191) NOT NULL DEFAULT '',
  device_os VARCHAR(32) NOT NULL DEFAULT '',
  worktree_id VARCHAR(128) NOT NULL DEFAULT '',
  worktree_path TEXT,
  branch VARCHAR(191) NOT NULL DEFAULT '',
  head_sha VARCHAR(64) NOT NULL DEFAULT '',
  dirty BOOLEAN NOT NULL DEFAULT FALSE,
  dirty_summary VARCHAR(255) NOT NULL DEFAULT '',
  modified_files_json TEXT,
  tool_id VARCHAR(64) NOT NULL DEFAULT '',
  external_session_id VARCHAR(191) NOT NULL DEFAULT '',
  title VARCHAR(255) NOT NULL DEFAULT '',
  summary TEXT,
  recent_turns_json LONGTEXT,
  handoff_markdown LONGTEXT,
  key_work BOOLEAN NOT NULL DEFAULT FALSE,
  status VARCHAR(32) NOT NULL DEFAULT 'active',
  synced_at DATETIME(3) NULL,
  created_at DATETIME(3) NULL,
  updated_at DATETIME(3) NULL,
  INDEX idx_ws_sync_owner_updated (owner_user_id, updated_at),
  INDEX idx_ws_sync_project_updated (project_id, updated_at),
  INDEX idx_ws_sync_device (device_id)
) CHARACTER SET utf8mb4;
