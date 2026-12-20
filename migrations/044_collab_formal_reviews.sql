-- PR 3: Formal reviewer approval ledger for three-user collaboration.
--
-- Pre-apply Audit (READ-ONLY):
--   This table is purely additive; existing topics with reviewer_user_id = 0 continue
--   using legacy acceptance behavior without requiring a formal review row.
--
-- Rollback Instructions:
--   DROP TABLE IF EXISTS collab_topic_reviews;

CREATE TABLE IF NOT EXISTS collab_topic_reviews (
  id VARCHAR(96) PRIMARY KEY,
  topic_id VARCHAR(96) NOT NULL,
  candidate_id VARCHAR(96) NOT NULL,
  request_id VARCHAR(128) NOT NULL,
  round INT DEFAULT 0,
  decision VARCHAR(32) NOT NULL,
  reviewer_user_id BIGINT DEFAULT 0,
  reviewer_name TEXT,
  context_version INT DEFAULT 0,
  decision_revision INT DEFAULT 0,
  file_digest VARCHAR(64) DEFAULT '',
  repository_id VARCHAR(128) DEFAULT '',
  base_branch VARCHAR(191) DEFAULT '',
  head_commit_sha VARCHAR(128) DEFAULT '',
  bound_workspace_id VARCHAR(128) DEFAULT '',
  note TEXT,
  created_at DATETIME(3) NULL,
  UNIQUE INDEX idx_collab_topic_reviews_req (topic_id, request_id),
  INDEX idx_collab_topic_reviews_cand (topic_id, candidate_id)
) CHARACTER SET utf8mb4;
