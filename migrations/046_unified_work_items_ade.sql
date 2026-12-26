-- 046_unified_work_items_ade.sql
-- Unified 4-Pillar ADE Delivery Backbone: WorkItem, Immutable Candidate,
-- Entries, Formal/AI Reviews, Signoffs, Anti-ABA Confirm Challenges,
-- Candidate Evidence, and Server-Side Taste Graph Atoms.
--
-- Pre-apply Audit (READ-ONLY):
--   Purely additive tables + idempotent INSERT IGNORE backfill from legacy
--   collab_topics and issues if present.
--   All composite unique index columns are VARCHAR <= 128 (utf8mb4 safe).
--   No JSON columns declare DEFAULT values.
--
-- Rollback Instructions:
--   DROP TABLE IF EXISTS work_item_smart_entry_requests;
--   DROP TABLE IF EXISTS work_item_candidate_evidences;
--   DROP TABLE IF EXISTS taste_atoms;
--   DROP TABLE IF EXISTS work_item_confirm_challenges;
--   DROP TABLE IF EXISTS work_item_signoffs;
--   DROP TABLE IF EXISTS work_item_reviews;
--   DROP TABLE IF EXISTS work_item_entries;
--   DROP TABLE IF EXISTS work_item_candidates;
--   DROP TABLE IF EXISTS work_items;

CREATE TABLE IF NOT EXISTS work_items (
  id VARCHAR(96) PRIMARY KEY,
  project_id VARCHAR(96) NOT NULL,
  repository_id VARCHAR(128) NOT NULL DEFAULT '',
  parent_id VARCHAR(96) NOT NULL DEFAULT '',
  item_key VARCHAR(64) NOT NULL,
  status VARCHAR(32) NOT NULL DEFAULT 'open',
  delivery_stage VARCHAR(32) NOT NULL DEFAULT 'not_started',
  kind VARCHAR(32) NOT NULL DEFAULT 'feature',
  priority VARCHAR(32) NOT NULL DEFAULT 'medium',
  assignee_user_id BIGINT NOT NULL DEFAULT 0,
  reviewer_user_id BIGINT NOT NULL DEFAULT 0,
  signer_user_id BIGINT NOT NULL DEFAULT 0,
  context_version INT NOT NULL DEFAULT 1,
  decision_revision INT NOT NULL DEFAULT 0,
  active_round INT NOT NULL DEFAULT 1,
  active_run_id VARCHAR(96) NOT NULL DEFAULT '',
  current_candidate_id VARCHAR(96) NOT NULL DEFAULT '',
  payload JSON,
  created_at DATETIME(3) NULL,
  updated_at DATETIME(3) NULL,
  UNIQUE INDEX uq_work_items_project_key (project_id, item_key),
  INDEX idx_work_items_project (project_id),
  INDEX idx_work_items_parent (parent_id),
  INDEX idx_work_items_status (status),
  INDEX idx_work_items_delivery_stage (delivery_stage),
  INDEX idx_work_items_assignee (assignee_user_id)
) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS work_item_candidates (
  id VARCHAR(96) PRIMARY KEY,
  work_item_id VARCHAR(96) NOT NULL,
  version_label VARCHAR(32) NOT NULL,
  round INT NOT NULL DEFAULT 1,
  run_id VARCHAR(96) NULL,
  commit_sha VARCHAR(64) NOT NULL DEFAULT '',
  tree_sha VARCHAR(64) NOT NULL DEFAULT '',
  artifacts_digest VARCHAR(64) NOT NULL DEFAULT '',
  writer_id VARCHAR(128) NOT NULL DEFAULT '',
  writer_kind VARCHAR(32) NOT NULL DEFAULT 'human',
  verification_status VARCHAR(32) NOT NULL DEFAULT 'unverified',
  superseded_by_id VARCHAR(96) NOT NULL DEFAULT '',
  payload JSON,
  created_at DATETIME(3) NULL,
  UNIQUE INDEX uq_wi_cand_version (work_item_id, version_label),
  UNIQUE INDEX uq_wi_cand_run_id (run_id),
  INDEX idx_wi_cand_work_item (work_item_id),
  INDEX idx_wi_cand_tree (tree_sha)
) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS work_item_entries (
  id VARCHAR(96) PRIMARY KEY,
  work_item_id VARCHAR(96) NOT NULL,
  candidate_id VARCHAR(96) NOT NULL DEFAULT '',
  parent_entry_id VARCHAR(96) NOT NULL DEFAULT '',
  kind VARCHAR(32) NOT NULL,
  stance VARCHAR(32) NOT NULL DEFAULT '',
  author_user_id BIGINT NOT NULL DEFAULT 0,
  author_name VARCHAR(128) NOT NULL DEFAULT '',
  meta_json LONGTEXT,
  body_markdown LONGTEXT,
  created_at DATETIME(3) NULL,
  updated_at DATETIME(3) NULL,
  INDEX idx_wi_entries_wi (work_item_id),
  INDEX idx_wi_entries_cand (candidate_id),
  INDEX idx_wi_entries_kind (kind)
) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS work_item_reviews (
  id VARCHAR(96) PRIMARY KEY,
  work_item_id VARCHAR(96) NOT NULL,
  candidate_id VARCHAR(96) NOT NULL,
  tree_sha VARCHAR(64) NOT NULL,
  request_id VARCHAR(128) NOT NULL,
  review_kind VARCHAR(32) NOT NULL,
  decision VARCHAR(32) NOT NULL,
  reviewer_user_id BIGINT NOT NULL DEFAULT 0,
  reviewer_id VARCHAR(128) NOT NULL DEFAULT '',
  writer_id VARCHAR(128) NOT NULL DEFAULT '',
  context_version INT NOT NULL DEFAULT 1,
  decision_revision INT NOT NULL DEFAULT 0,
  artifacts_digest VARCHAR(64) NOT NULL DEFAULT '',
  challenge_nonce VARCHAR(128) NOT NULL DEFAULT '',
  valid BOOLEAN NOT NULL DEFAULT TRUE,
  invalid_reason TEXT,
  payload JSON,
  created_at DATETIME(3) NULL,
  UNIQUE INDEX uq_wi_rev_req (work_item_id, request_id),
  INDEX idx_wi_rev_wi (work_item_id),
  INDEX idx_wi_rev_cand (candidate_id),
  INDEX idx_wi_rev_tree (tree_sha)
) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS work_item_signoffs (
  id VARCHAR(96) PRIMARY KEY,
  work_item_id VARCHAR(96) NOT NULL,
  candidate_id VARCHAR(96) NOT NULL,
  tree_sha VARCHAR(64) NOT NULL,
  request_id VARCHAR(128) NOT NULL,
  stage VARCHAR(32) NOT NULL,
  env VARCHAR(32) NOT NULL DEFAULT 'local_sample',
  signer_user_id BIGINT NOT NULL DEFAULT 0,
  challenge_nonce VARCHAR(128) NOT NULL DEFAULT '',
  note TEXT,
  payload JSON,
  created_at DATETIME(3) NULL,
  UNIQUE INDEX uq_wi_signoff_req (work_item_id, request_id),
  INDEX idx_wi_signoff_wi (work_item_id),
  INDEX idx_wi_signoff_cand (candidate_id),
  INDEX idx_wi_signoff_tree (tree_sha)
) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS work_item_confirm_challenges (
  nonce VARCHAR(128) PRIMARY KEY,
  work_item_id VARCHAR(96) NOT NULL,
  candidate_id VARCHAR(96) NOT NULL,
  tree_sha VARCHAR(64) NOT NULL,
  context_version INT NOT NULL,
  decision_revision INT NOT NULL,
  round INT NOT NULL,
  action VARCHAR(32) NOT NULL,
  actor_user_id BIGINT NOT NULL DEFAULT 0,
  expires_at DATETIME(3) NOT NULL,
  consumed_at DATETIME(3) NULL,
  created_at DATETIME(3) NULL,
  INDEX idx_wi_chal_wi (work_item_id)
) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS taste_atoms (
  id VARCHAR(96) PRIMARY KEY,
  tenant_id VARCHAR(96) NOT NULL DEFAULT 'default',
  user_id BIGINT NOT NULL DEFAULT 0,
  project_id VARCHAR(96) NOT NULL DEFAULT '',
  dimension VARCHAR(32) NOT NULL,
  status VARCHAR(32) NOT NULL DEFAULT 'candidate',
  shared_kb_id VARCHAR(96) NOT NULL DEFAULT '',
  source_work_item_id VARCHAR(96) NOT NULL DEFAULT '',
  source_candidate_id VARCHAR(96) NOT NULL DEFAULT '',
  payload JSON,
  created_at DATETIME(3) NULL,
  updated_at DATETIME(3) NULL,
  INDEX idx_taste_tenant (tenant_id),
  INDEX idx_taste_user (user_id),
  INDEX idx_taste_project (project_id),
  INDEX idx_taste_dim (dimension),
  INDEX idx_taste_status (status)
) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS work_item_candidate_evidences (
  id VARCHAR(96) PRIMARY KEY,
  work_item_id VARCHAR(96) NOT NULL,
  candidate_id VARCHAR(96) NOT NULL,
  tree_sha VARCHAR(64) NOT NULL,
  kind VARCHAR(32) NOT NULL,
  payload JSON,
  created_at DATETIME(3) NULL,
  updated_at DATETIME(3) NULL,
  INDEX idx_wi_ev_wi (work_item_id),
  INDEX idx_wi_ev_cand (candidate_id),
  INDEX idx_wi_ev_tree (tree_sha),
  INDEX idx_wi_ev_kind (kind)
) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS work_item_smart_entry_requests (
  project_id VARCHAR(96) NOT NULL,
  created_by_user_id BIGINT NOT NULL DEFAULT 0,
  request_id VARCHAR(128) NOT NULL,
  work_item_id VARCHAR(96) NOT NULL,
  content_sha256 VARCHAR(64) NOT NULL DEFAULT '',
  created_at DATETIME(3) NULL,
  PRIMARY KEY (project_id, created_by_user_id, request_id)
) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;

-- Idempotent backfill from legacy collab_topics (when upgrading an existing DB)
SET @db := DATABASE();
SET @sql := IF(
  EXISTS(
    SELECT 1 FROM information_schema.TABLES
    WHERE TABLE_SCHEMA = @db AND TABLE_NAME = 'collab_topics'
  ),
  'INSERT IGNORE INTO work_items (
    id, project_id, repository_id, parent_id, item_key, status, delivery_stage,
    kind, priority, assignee_user_id, reviewer_user_id, signer_user_id,
    context_version, decision_revision, active_round, active_run_id, current_candidate_id,
    payload, created_at, updated_at
  )
  SELECT
    CONCAT(''wi_'', SUBSTRING(ct.id, 1, 90)),
    ct.project_id,
    LEFT(COALESCE(ct.repository_id, ''''), 128),
    '''',
    CONCAT(''LEGACY-'', LEFT(ct.id, 54)),
    CASE WHEN ct.status = ''resolved'' THEN ''completed'' WHEN ct.status = ''active'' THEN ''active'' ELSE ''open'' END,
    ''not_started'',
    ''feature'',
    ''medium'',
    COALESCE(ct.assignee_user_id, 0),
    COALESCE(ct.reviewer_user_id, 0),
    COALESCE(ct.signer_user_id, 0),
    GREATEST(1, COALESCE(ct.context_version, 1)),
    0,
    GREATEST(1, COALESCE(ct.active_round, 1)),
    LEFT(COALESCE(ct.active_run_id, ''''), 96),
    '''',
    JSON_OBJECT(
      ''id'', CONCAT(''wi_'', SUBSTRING(ct.id, 1, 90)),
      ''key'', CONCAT(''LEGACY-'', LEFT(ct.id, 54)),
      ''projectId'', ct.project_id,
      ''repositoryId'', COALESCE(ct.repository_id, ''''),
      ''title'', COALESCE(ct.title, ''''),
      ''intentMarkdown'', COALESCE(ct.doc_markdown, ''''),
      ''acceptanceCriteria'', COALESCE(ct.acceptance_criteria, ''''),
      ''baseBranch'', COALESCE(ct.base_branch, ''''),
      ''headCommitSha'', COALESCE(ct.head_commit_sha, ''''),
      ''boundWorkspaceId'', COALESCE(ct.bound_workspace_id, ''''),
      ''assigneeUserId'', COALESCE(ct.assignee_user_id, 0),
      ''assigneeName'', COALESCE(ct.assignee_name, ''''),
      ''reviewerUserId'', COALESCE(ct.reviewer_user_id, 0),
      ''reviewerName'', COALESCE(ct.reviewer_name, ''''),
      ''signerUserId'', COALESCE(ct.signer_user_id, 0),
      ''signerName'', COALESCE(ct.signer_name, ''''),
      ''createdBy'', COALESCE(ct.created_by, ''''),
      ''updatedBy'', COALESCE(ct.updated_by, '''')
    ),
    ct.created_at,
    ct.updated_at
  FROM collab_topics ct',
  'SELECT 1'
);
PREPARE stmt FROM @sql;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

-- Idempotent backfill from legacy issues (only those without an already-migrated work_item)
SET @sql := IF(
  EXISTS(
    SELECT 1 FROM information_schema.TABLES
    WHERE TABLE_SCHEMA = @db AND TABLE_NAME = 'issues'
  ) AND EXISTS(
    SELECT 1 FROM information_schema.TABLES
    WHERE TABLE_SCHEMA = @db AND TABLE_NAME = 'projects'
  ),
  'INSERT IGNORE INTO work_items (
    id, project_id, repository_id, parent_id, item_key, status, delivery_stage,
    kind, priority, assignee_user_id, reviewer_user_id, signer_user_id,
    context_version, decision_revision, active_round, active_run_id, current_candidate_id,
    payload, created_at, updated_at
  )
  SELECT
    CONCAT(''wi_iss_'', LEFT(iss.id, 88)),
    iss.project_id,
    '''',
    '''',
    LEFT(CONCAT(COALESCE(NULLIF(p.project_key, ''''), ''ISS''), ''-'', COALESCE(iss.number, 0)), 64),
    CASE WHEN iss.status IN (''done'', ''closed'') THEN ''completed'' WHEN iss.status = ''in_progress'' THEN ''active'' ELSE ''open'' END,
    ''not_started'',
    COALESCE(NULLIF(iss.kind, ''''), ''feature''),
    ''medium'',
    COALESCE(iss.assignee_user_id, 0),
    0,
    0,
    1,
    0,
    1,
    '''',
    '''',
    JSON_OBJECT(
      ''id'', CONCAT(''wi_iss_'', LEFT(iss.id, 88)),
      ''key'', LEFT(CONCAT(COALESCE(NULLIF(p.project_key, ''''), ''ISS''), ''-'', COALESCE(iss.number, 0)), 64),
      ''projectId'', iss.project_id,
      ''title'', COALESCE(iss.title, ''''),
      ''status'', CASE WHEN iss.status IN (''done'', ''closed'') THEN ''completed'' WHEN iss.status = ''in_progress'' THEN ''active'' ELSE ''open'' END,
      ''kind'', COALESCE(NULLIF(iss.kind, ''''), ''feature''),
      ''priority'', ''medium''
    ),
    iss.created_at,
    iss.updated_at
  FROM issues iss
  LEFT JOIN projects p ON p.id = iss.project_id
  WHERE iss.number > 0',
  'SELECT 1'
);
PREPARE stmt FROM @sql;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;
