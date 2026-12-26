package domain

import "time"

// ProjectWorkspaceSpec captures the single shared workspace contract for a project.
// Local absolute paths stay on individual devices; only repo identity, clone URL
// (when available), or a verified baseline snapshot archive live here.
type ProjectWorkspaceSpec struct {
	ProjectID              string    `json:"projectId"`
	TenantID               string    `json:"tenantId,omitempty"`
	RepositoryID           string    `json:"repositoryId,omitempty"`
	RepoName               string    `json:"repoName,omitempty"`
	RepoCloneURL           string    `json:"repoCloneUrl,omitempty"`
	BaseBranch             string    `json:"baseBranch"`
	EnvironmentID          string    `json:"environmentId,omitempty"`
	KnowledgePolicy        string    `json:"knowledgePolicy"` // auto | manual
	BaselineCommitSHA      string    `json:"baselineCommitSha,omitempty"`
	BaselineTreeSHA        string    `json:"baselineTreeSha,omitempty"`
	BaselineSnapshotSHA256 string    `json:"baselineSnapshotSha256,omitempty"`
	BaselineSnapshotPath   string    `json:"-"`
	HasBaselineSnapshot    bool      `json:"hasBaselineSnapshot"`
	CodeSourceReady        bool      `json:"codeSourceReady"`
	KnowledgeRevision      string    `json:"knowledgeRevision,omitempty"`
	UpdatedByUserID        int64     `json:"updatedByUserId,omitempty"`
	UpdatedByName          string    `json:"updatedByName,omitempty"`
	UpdatedAt              time.Time `json:"updatedAt,omitempty"`
}

// EffectiveKnowledgeItem is the single unified representation of a team/project
// rule or reference item applied automatically to agent sessions.
type EffectiveKnowledgeItem struct {
	ID         string   `json:"id"`
	Key        string   `json:"key"`
	SourceType string   `json:"sourceType"` // shared_kb | taste | rule
	Kind       string   `json:"kind"`       // rule (mandatory) | reference
	Title      string   `json:"title"`
	Summary    string   `json:"summary,omitempty"`
	Content    string   `json:"content"`
	Scope      string   `json:"scope"` // project | org
	Mandatory  bool     `json:"mandatory"`
	Tags       []string `json:"tags,omitempty"`
	UpdatedAt  string   `json:"updatedAt,omitempty"`
	ContentSHA string   `json:"contentSha"`
}

// EffectiveKnowledgeBundle is returned by GET /api/v1/projects/:id/effective-knowledge.
type EffectiveKnowledgeBundle struct {
	ProjectID      string                   `json:"projectId"`
	Revision       string                   `json:"revision"`
	MandatoryCount int                      `json:"mandatoryCount"`
	ReferenceCount int                      `json:"referenceCount"`
	Items          []EffectiveKnowledgeItem `json:"items"`
}

// WorkCheckpoint binds code snapshot, context decisions, applied knowledge revision,
// and next steps into one verified handoff/collaboration package.
type WorkCheckpoint struct {
	ID                    string                 `json:"id"`
	TenantID              string                 `json:"tenantId,omitempty"`
	ProjectID             string                 `json:"projectId"`
	ProjectName           string                 `json:"projectName,omitempty"`
	WorkItemID            string                 `json:"workItemId,omitempty"`
	WorkItemKey           string                 `json:"workItemKey,omitempty"`
	ParentCheckpointID    string                 `json:"parentCheckpointId,omitempty"`
	CandidateID           string                 `json:"candidateId,omitempty"`
	SessionSyncID         string                 `json:"sessionSyncId,omitempty"`
	CreatedByUserID       int64                  `json:"createdByUserId,omitempty"`
	CreatedByName         string                 `json:"createdByName,omitempty"`
	TargetUserID          int64                  `json:"targetUserId,omitempty"`
	TargetUserName        string                 `json:"targetUserName,omitempty"`
	CollabMode            string                 `json:"collabMode"` // watch | co_work | handoff
	RepositoryID          string                 `json:"repositoryId,omitempty"`
	RepoCloneURL          string                 `json:"repoCloneUrl,omitempty"`
	BaseBranch            string                 `json:"baseBranch,omitempty"`
	Branch                string                 `json:"branch,omitempty"`
	BaseCommitSHA         string                 `json:"baseCommitSha,omitempty"`
	CommitSHA             string                 `json:"commitSha,omitempty"`
	TreeSHA               string                 `json:"treeSha,omitempty"`
	SnapshotArchiveSHA256 string                 `json:"snapshotArchiveSha256,omitempty"`
	SnapshotArchivePath   string                 `json:"-"`
	HasCodeSnapshot       bool                   `json:"hasCodeSnapshot"`
	Goal                  string                 `json:"goal"`
	Completed             []string               `json:"completed"`
	Decisions             []string               `json:"decisions"`
	Remaining             []string               `json:"remaining"`
	ChangedFiles          []string               `json:"changedFiles"`
	KnowledgeRevision     string                 `json:"knowledgeRevision,omitempty"`
	AppliedRules          []CollabRuleRef        `json:"appliedRules,omitempty"`
	SourceToolID          string                 `json:"sourceToolId,omitempty"`
	ExternalSessionID     string                 `json:"externalSessionId,omitempty"`
	ConversationTurns     []WorkspaceSessionTurn `json:"conversationTurns,omitempty"`
	Visibility            string                 `json:"visibility"` // private | project
	Status                string                 `json:"status"`     // ready | accepted | superseded
	DeepLink              string                 `json:"deepLink,omitempty"`
	CreatedAt             time.Time              `json:"createdAt"`
	UpdatedAt             time.Time              `json:"updatedAt"`
}
