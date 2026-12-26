-- 047_cloud_hub_devices_keys_usage.sql
-- Lightweight Personal/Team Cloud Hub: Companion Devices, Token Usage Ledger,
-- and Encrypted Shared API Key Vault.
--
-- Pre-apply Audit (READ-ONLY):
--   Purely additive tables; does not modify existing work_items, users, or tokens.
--   All indexed VARCHAR columns are <= 128 bytes (utf8mb4 safe).
--
-- Rollback Instructions:
--   DROP TABLE IF EXISTS cloud_shared_keys;
--   DROP TABLE IF EXISTS cloud_token_usage_events;
--   DROP TABLE IF EXISTS cloud_companion_devices;

CREATE TABLE IF NOT EXISTS cloud_companion_devices (
  device_id VARCHAR(128) PRIMARY KEY,
  owner_user_id BIGINT NOT NULL DEFAULT 0,
  owner_name VARCHAR(191) NOT NULL DEFAULT '',
  tenant_id VARCHAR(96) NOT NULL DEFAULT '',
  device_name VARCHAR(191) NOT NULL DEFAULT '',
  device_os VARCHAR(64) NOT NULL DEFAULT '',
  client_version VARCHAR(64) NOT NULL DEFAULT '',
  listen_addr VARCHAR(128) NOT NULL DEFAULT '',
  cli_tools_json TEXT,
  active_worktrees INT NOT NULL DEFAULT 0,
  active_sessions INT NOT NULL DEFAULT 0,
  status VARCHAR(32) NOT NULL DEFAULT 'active',
  last_heartbeat_at DATETIME(3) NULL,
  created_at DATETIME(3) NULL,
  updated_at DATETIME(3) NULL,
  INDEX idx_hub_devices_owner_updated (owner_user_id, updated_at),
  INDEX idx_hub_devices_tenant_status (tenant_id, status)
) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS cloud_token_usage_events (
  id VARCHAR(128) PRIMARY KEY,
  tenant_id VARCHAR(96) NOT NULL DEFAULT '',
  user_id BIGINT NOT NULL DEFAULT 0,
  user_name VARCHAR(191) NOT NULL DEFAULT '',
  project_id VARCHAR(96) NOT NULL DEFAULT '',
  device_id VARCHAR(128) NOT NULL DEFAULT '',
  device_name VARCHAR(191) NOT NULL DEFAULT '',
  session_id VARCHAR(191) NOT NULL DEFAULT '',
  work_item_id VARCHAR(128) NOT NULL DEFAULT '',
  title VARCHAR(255) NOT NULL DEFAULT '',
  tool_id VARCHAR(64) NOT NULL DEFAULT '',
  provider VARCHAR(64) NOT NULL DEFAULT '',
  model VARCHAR(128) NOT NULL DEFAULT '',
  key_id VARCHAR(128) NOT NULL DEFAULT '',
  key_source VARCHAR(32) NOT NULL DEFAULT 'personal',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  cached_tokens BIGINT NOT NULL DEFAULT 0,
  total_tokens BIGINT NOT NULL DEFAULT 0,
  recorded_at DATETIME(3) NULL,
  INDEX idx_hub_usage_user_time (user_id, recorded_at),
  INDEX idx_hub_usage_tenant_time (tenant_id, recorded_at),
  INDEX idx_hub_usage_key (key_id)
) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS cloud_shared_keys (
  id VARCHAR(128) PRIMARY KEY,
  tenant_id VARCHAR(96) NOT NULL DEFAULT '',
  owner_user_id BIGINT NOT NULL DEFAULT 0,
  owner_name VARCHAR(191) NOT NULL DEFAULT '',
  label VARCHAR(191) NOT NULL DEFAULT '',
  provider VARCHAR(64) NOT NULL DEFAULT '',
  base_url VARCHAR(512) NOT NULL DEFAULT '',
  env_var_name VARCHAR(128) NOT NULL DEFAULT '',
  secret_ciphertext TEXT,
  masked_preview VARCHAR(64) NOT NULL DEFAULT '',
  secret_fingerprint VARCHAR(64) NOT NULL DEFAULT '',
  allowed_models_json TEXT,
  share_scope VARCHAR(32) NOT NULL DEFAULT 'private',
  shared_user_ids_json TEXT,
  allow_device_sync BOOLEAN NOT NULL DEFAULT TRUE,
  daily_token_limit BIGINT NOT NULL DEFAULT 0,
  used_tokens_total BIGINT NOT NULL DEFAULT 0,
  status VARCHAR(32) NOT NULL DEFAULT 'active',
  last_used_at DATETIME(3) NULL,
  created_at DATETIME(3) NULL,
  updated_at DATETIME(3) NULL,
  INDEX idx_hub_keys_tenant_status (tenant_id, status),
  INDEX idx_hub_keys_owner (owner_user_id)
) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;
