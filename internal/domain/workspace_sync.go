package domain

import "time"

// WorkspaceSessionTurn captures a single redacted conversation turn synced across devices.
type WorkspaceSessionTurn struct {
	Role      string `json:"role"` // user | assistant | system
	Text      string `json:"text"`
	Timestamp string `json:"timestamp,omitempty"`
}

// WorkspaceSessionSync represents a cross-device checkpoint of an active local
// workspace (git repo/branch/HEAD/dirty files) paired with its AI/human session
// context so the user can resume seamlessly across macOS, Windows, and Web.
type WorkspaceSessionSync struct {
	ID                string                 `json:"id"`
	TenantID          string                 `json:"tenantId,omitempty"`
	OwnerUserID       int64                  `json:"ownerUserId"`
	OwnerName         string                 `json:"ownerName,omitempty"`
	ProjectID         string                 `json:"projectId,omitempty"`
	ProjectName       string                 `json:"projectName,omitempty"`
	RepositoryID      string                 `json:"repositoryId,omitempty"`
	RepoName          string                 `json:"repoName,omitempty"`
	RepoURL           string                 `json:"repoUrl,omitempty"`
	TopicID           string                 `json:"topicId,omitempty"`
	IssueID           string                 `json:"issueId,omitempty"`
	IssueKey          string                 `json:"issueKey,omitempty"`
	DeviceID          string                 `json:"deviceId"`
	DeviceName        string                 `json:"deviceName,omitempty"`
	DeviceOS          string                 `json:"deviceOs,omitempty"`
	WorktreeID        string                 `json:"worktreeId,omitempty"`
	WorktreePath      string                 `json:"worktreePath,omitempty"`
	Branch            string                 `json:"branch,omitempty"`
	HeadSHA           string                 `json:"headSha,omitempty"`
	Dirty             bool                   `json:"dirty"`
	DirtySummary      string                 `json:"dirtySummary,omitempty"`
	ModifiedFiles     []string               `json:"modifiedFiles,omitempty"`
	ToolID            string                 `json:"toolId,omitempty"`
	ExternalSessionID string                 `json:"externalSessionId,omitempty"`
	Title             string                 `json:"title,omitempty"`
	Summary           string                 `json:"summary,omitempty"`
	RecentTurns       []WorkspaceSessionTurn `json:"recentTurns,omitempty"`
	HandoffMarkdown   string                 `json:"handoffMarkdown,omitempty"`
	KeyWork           bool                   `json:"keyWork"`
	Visibility        string                 `json:"visibility,omitempty"` // private | project | team
	CheckpointID      string                 `json:"checkpointId,omitempty"`
	Status            string                 `json:"status"` // active | paused | handoff | completed
	SyncedAt          time.Time              `json:"syncedAt"`
	CreatedAt         time.Time              `json:"createdAt"`
	UpdatedAt         time.Time              `json:"updatedAt"`
}
