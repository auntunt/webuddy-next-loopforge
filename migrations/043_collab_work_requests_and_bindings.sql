-- PR 1: Three-user collaboration work-requests, unique non-empty issue->topic bindings,
-- and issue-scoped discussion group deduplication.
--
-- Pre-apply Historical Conflict Audit (READ-ONLY — run before applying in production;
-- DO NOT auto-mutate historical EXP-1/EXP-2 records at startup):
--
--   1. Duplicate non-empty (project_id, linked_issue_id) topics:
--      SELECT project_id, linked_issue_id, COUNT(*) AS topic_cnt,
--             GROUP_CONCAT(id ORDER BY created_at ASC) AS topic_ids
--      FROM collab_topics
--      WHERE linked_issue_id IS NOT NULL AND linked_issue_id <> ''
--      GROUP BY project_id, linked_issue_id
--      HAVING COUNT(*) > 1;
--
--   2. Duplicate issue-scoped group sessions:
--      SELECT project_id,
--             JSON_UNQUOTE(JSON_EXTRACT(payload, '$.issueId')) AS issue_id,
--             COUNT(*) AS group_cnt,
--             GROUP_CONCAT(id ORDER BY created_at ASC) AS session_ids
--      FROM assistant_sessions
--      WHERE JSON_EXTRACT(payload, '$.groupMode') = TRUE
--        AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.issueId')) <> ''
--      GROUP BY project_id, JSON_UNQUOTE(JSON_EXTRACT(payload, '$.issueId'))
--      HAVING COUNT(*) > 1;
--
-- Rollback Instructions:
--   DROP TABLE IF EXISTS issue_group_bindings;
--   DROP TABLE IF EXISTS collab_work_requests;
--   DROP TABLE IF EXISTS collab_issue_bindings;
--   (The new columns on collab_topics are strictly additive and safe to leave nullable/defaulted,
--    or drop them individually with ALTER TABLE collab_topics DROP COLUMN ... if desired.)

ALTER TABLE collab_topics
  ADD COLUMN source_issue_explicit BOOLEAN DEFAULT FALSE,
  ADD COLUMN source_issue_version VARCHAR(64) DEFAULT '',
  ADD COLUMN assignee_user_id BIGINT DEFAULT 0,
  ADD COLUMN assignee_name TEXT,
  ADD COLUMN reviewer_user_id BIGINT DEFAULT 0,
  ADD COLUMN reviewer_name TEXT,
  ADD COLUMN signer_user_id BIGINT DEFAULT 0,
  ADD COLUMN signer_name TEXT;

-- Unique mapping ONLY for non-empty linked issue IDs.
-- Empty linked_issue_id topics do not insert into this table, so legacy/standalone topics coexist freely.
CREATE TABLE IF NOT EXISTS collab_issue_bindings (
  tenant_id VARCHAR(96) NOT NULL,
  project_id VARCHAR(96) NOT NULL,
  issue_id VARCHAR(96) NOT NULL,
  topic_id VARCHAR(96) NOT NULL,
  created_at DATETIME(3) NULL,
  PRIMARY KEY (tenant_id, project_id, issue_id),
  INDEX idx_collab_issue_bindings_topic (topic_id),
  INDEX idx_collab_issue_bindings_issue (issue_id)
) CHARACTER SET utf8mb4;

-- Idempotent work-request ledger keyed by (tenant_id, created_by_user_id, project_id, request_id).
CREATE TABLE IF NOT EXISTS collab_work_requests (
  tenant_id VARCHAR(96) NOT NULL,
  created_by_user_id BIGINT NOT NULL DEFAULT 0,
  project_id VARCHAR(96) NOT NULL,
  request_id VARCHAR(128) NOT NULL,
  issue_id VARCHAR(96) NOT NULL,
  topic_id VARCHAR(96) NOT NULL,
  takeover_request_id VARCHAR(96) DEFAULT '',
  content_sha256 VARCHAR(64) NOT NULL,
  created_at DATETIME(3) NULL,
  PRIMARY KEY (tenant_id, created_by_user_id, project_id, request_id),
  INDEX idx_collab_work_requests_topic (topic_id),
  INDEX idx_collab_work_requests_issue (issue_id)
) CHARACTER SET utf8mb4;

-- Unique binding for issue-scoped discussion groups (normal project groups have no row here).
CREATE TABLE IF NOT EXISTS issue_group_bindings (
  project_id VARCHAR(96) NOT NULL,
  issue_id VARCHAR(96) NOT NULL,
  session_id VARCHAR(96) NOT NULL,
  created_at DATETIME(3) NULL,
  PRIMARY KEY (project_id, issue_id),
  INDEX idx_issue_group_bindings_session (session_id)
) CHARACTER SET utf8mb4;
