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
-- Manual Operator Cutover Procedure (AGENTS.md:49-54):
--   1. Apply this DDL script manually against the production MySQL database:
--        mysql -h <host> -u <user> -p <database> < migrations/049_ade_platform_states.sql
--   2. Quiesce / write-freeze all legacy writers BEFORE exporting: stop all running
--      `agentflow` API and worker instances (keep them stopped until Step 6) so no
--      late legacy JSON file writes occur after export/verification and get shadowed
--      once SQL rows take precedence.
--   3. On the host holding the authoritative legacy JSON files, create a private
--      owner-only (0600) temporary file and export the validated tab-separated snapshot
--      data (`-export-legacy-platform-state-out` enforces 0600 permissions in Go
--      regardless of shell umask, generates NO SQL, and opens NO database connection):
--        ADE_TSV="$(umask 077 && mktemp "${TMPDIR:-/tmp}/ade_platform_states.XXXXXXXXXX")"
--        agentflow -export-legacy-platform-state-out "$ADE_TSV"
--   4. Load the exported TSV data manually via the MySQL client (`IGNORE` preserves any
--      existing SQL rows so live data is never overwritten):
--        mysql --local-infile=1 -h <host> -u <user> -p <database> -e "
--          LOAD DATA LOCAL INFILE '${ADE_TSV}'
--          IGNORE INTO TABLE ade_platform_states
--          CHARACTER SET utf8mb4
--          FIELDS TERMINATED BY '\t' ESCAPED BY ''
--          LINES TERMINATED BY '\n'
--          (namespace, payload)
--          SET created_at = CURRENT_TIMESTAMP(3), updated_at = CURRENT_TIMESTAMP(3);
--        "
--   5. Run the strictly read-only cutover verification check (opens MySQL without running
--      migrations/DDL and fails if any local snapshot is missing OR conflicts with an
--      existing SQL row), then immediately remove the private export file:
--        agentflow -mysql-dsn "<dsn>" -verify-legacy-platform-state
--        rm -f "$ADE_TSV"
--   6. Set `AGENTFLOW_LEGACY_JSON_FALLBACK=off` across all API and worker instances,
--      then start all services (ending the write-freeze with all writers on MySQL).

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
