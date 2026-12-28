-- 049_ade_platform_states.sql
-- Consolidated SQL storage for legacy Webuddy/ADE JSON platform state snapshots (MySQL 8.4 compatible):
--   Namespaces stored in `ade_platform_states`:
--     - tenants
--     - platform_policy
--     - user_rbac
--     - ram_governance
--     - mcp_v2
--     - selfheal_incidents
--     - autotest
--     - shared_kb
--     - takeover_manifest:<topicId>|<candidateId> (or sha256 digest when key > 173 bytes)
--
-- Manual Operator SQL Cutover Procedure (AGENTS.md:49-54):
--   1. Apply this DDL script manually against the production MySQL database:
--        mysql -h <host> -u <user> -p <database> < migrations/049_ade_platform_states.sql
--   2. On the host holding the authoritative legacy JSON files, generate the schema-validated
--      SQL data migration script (pure read-only local validation; opens NO database connection
--      and performs NO database writes):
--        agentflow -export-legacy-platform-state-sql > /tmp/049_ade_platform_states_data.sql
--   3. Review `/tmp/049_ade_platform_states_data.sql` and apply it manually via the MySQL client:
--        mysql -h <host> -u <user> -p <database> < /tmp/049_ade_platform_states_data.sql
--   4. Verify (read-only) that every existing local legacy JSON snapshot is present and valid in MySQL:
--        agentflow -mysql-dsn "<dsn>" -verify-legacy-platform-state
--      Or inspect directly in MySQL:
--        SELECT namespace, JSON_VALID(payload) AS valid_json, CHAR_LENGTH(payload) AS bytes, updated_at
--        FROM ade_platform_states
--        ORDER BY namespace;
--   5. Set `AGENTFLOW_LEGACY_JSON_FALLBACK=off` across all API/worker instances and restart.

CREATE TABLE IF NOT EXISTS ade_platform_states (
  namespace VARCHAR(191) NOT NULL,
  payload LONGTEXT NOT NULL,
  created_at DATETIME(3) NULL DEFAULT CURRENT_TIMESTAMP(3),
  updated_at DATETIME(3) NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
  PRIMARY KEY (namespace)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

SET @db := DATABASE();
SET @sql := (
  SELECT IF(
    EXISTS(
      SELECT 1 FROM information_schema.COLUMNS
      WHERE TABLE_SCHEMA = @db
        AND TABLE_NAME = 'ade_platform_states'
        AND COLUMN_NAME = 'payload'
        AND DATA_TYPE <> 'longtext'
    ),
    'ALTER TABLE ade_platform_states MODIFY COLUMN payload LONGTEXT NOT NULL',
    'SELECT 1'
  )
);
PREPARE stmt FROM @sql;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;
