package domain

import (
	"fmt"
	"strings"
	"time"
)

type CollabTopic struct {
	LastActivityAt time.Time `json:"lastActivityAt,omitempty"`
	ID                 string    `json:"id"`
	ProjectID          string    `json:"projectId"`
	RepositoryID       string    `json:"repositoryId"`
	LinkedIssueID       string    `json:"linkedIssueId,omitempty"`
	SourceIssueExplicit bool      `json:"sourceIssueExplicit,omitempty"`
	SourceIssueVersion  string    `json:"sourceIssueVersion,omitempty"`
	AssigneeUserID      int64     `json:"assigneeUserId,omitempty"`
	AssigneeName        string    `json:"assigneeName,omitempty"`
	ReviewerUserID      int64     `json:"reviewerUserId,omitempty"`
	ReviewerName        string    `json:"reviewerName,omitempty"`
	SignerUserID        int64     `json:"signerUserId,omitempty"`
	SignerName          string    `json:"signerName,omitempty"`
	SourceRef           string    `json:"sourceRef,omitempty"`
	ExecutorDeviceID   string    `json:"executorDeviceId,omitempty"`
	ExecutorDeviceName string    `json:"executorDeviceName,omitempty"`
	ExecutorTool       string    `json:"executorTool,omitempty"`
	BoundWorkspaceID   string    `json:"boundWorkspaceId,omitempty"`
	ActiveRunID        string    `json:"activeRunId,omitempty"`
	ActiveRound        int       `json:"activeRound,omitempty"`
	ContextVersion     int       `json:"contextVersion,omitempty"`
	AcceptanceCriteria string    `json:"acceptanceCriteria"`
	VerifyCmd          string    `json:"verifyCmd"`
	MaxAttempts        int       `json:"maxAttempts,omitempty"`
	MaxDurationSec     int       `json:"maxDurationSec,omitempty"`
	Slug               string    `json:"slug"`
	Title          string    `json:"title"`
	Status         string    `json:"status"`
	DocMarkdown    string    `json:"docMarkdown"`
	BaseBranch     string    `json:"baseBranch"`
	HeadCommitSHA  string    `json:"headCommitSha"`
	DocRepoPath    string    `json:"docRepoPath"`
	MetricsJSON    string    `json:"metricsJson"`
	CreatedBy      string    `json:"createdBy"`
	UpdatedBy      string    `json:"updatedBy"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
	SourceCount    int64                   `json:"sourceCount"`
	EntryCount     int64                   `json:"entryCount"`
	AuditCount     int64                   `json:"auditCount"`
	DeliveryStage  string                  `json:"deliveryStage,omitempty"`
	HasCandidate   bool                    `json:"hasCandidate,omitempty"`
	WorkSummary    *CollabTopicWorkSummary `json:"workSummary,omitempty"`
	EnvBlock       *CollabTopicEnvBlock    `json:"envBlock,omitempty"`
}

// CollabTopicEnvBlock mirrors execution-environment block diagnostics on topic list
// responses so DeskHome and Companion stay aligned with /topics/:id and /inbox.
type CollabTopicEnvBlock struct {
	EventID     string `json:"eventId,omitempty"`
	RunID       string `json:"runId,omitempty"`
	Round       int    `json:"round,omitempty"`
	Attempt     int    `json:"attempt,omitempty"`
	Reason      string `json:"reason"`
	ErrorClass  string `json:"errorClass,omitempty"`
	Summary     string `json:"summary"`
	Diagnostic  string `json:"diagnostic,omitempty"`
	DeviceID    string `json:"deviceId,omitempty"`
	DeviceName  string `json:"deviceName,omitempty"`
	Tool        string `json:"tool,omitempty"`
	OwnerUserID int64  `json:"ownerUserId,omitempty"`
	OwnerName   string `json:"ownerName,omitempty"`
	Status      string `json:"status"`
	CanRecheck  bool   `json:"canRecheck,omitempty"`
	CreatedAt   string `json:"createdAt,omitempty"`
	ResolvedAt  string `json:"resolvedAt,omitempty"`
}

// CollabTopicWorkSummary is the compact authoritative collaboration status projected
// onto GET /api/collab/topics items (and round-tripped through Companion).
type CollabTopicWorkSummary struct {
	State           string               `json:"state"`
	StateLabel      string               `json:"stateLabel,omitempty"`
	Headline        string               `json:"headline,omitempty"`
	PrimaryAction   string               `json:"primaryAction,omitempty"`
	NextActor       string               `json:"nextActor,omitempty"`
	NextActorUserID int64                `json:"nextActorUserId,omitempty"`
	AssigneeUserID  int64                `json:"assigneeUserId,omitempty"`
	AssigneeName    string               `json:"assigneeName,omitempty"`
	ReviewerUserID  int64                `json:"reviewerUserId,omitempty"`
	ReviewerName    string               `json:"reviewerName,omitempty"`
	SignerUserID    int64                `json:"signerUserId,omitempty"`
	SignerName      string               `json:"signerName,omitempty"`
	ForMe           bool                 `json:"forMe"`
	Round           int                  `json:"round,omitempty"`
	CandidateID     string               `json:"candidateId,omitempty"`
	VersionLabel    string               `json:"versionLabel,omitempty"`
	HasCandidate    bool                 `json:"hasCandidate,omitempty"`
	DeliveryStage   string               `json:"deliveryStage,omitempty"`
	AllowedActions  []string             `json:"allowedActions,omitempty"`
	EnvBlock        *CollabTopicEnvBlock `json:"envBlock,omitempty"`
	ProgressPct     int                  `json:"progressPct,omitempty"`
}

type CollabSourceBinding struct {
	ProjectID string    `json:"projectId"`
	SourceRef string    `json:"sourceRef"`
	TopicID   string    `json:"topicId"`
	CreatedAt time.Time `json:"createdAt"`
}

type CollabPrivateNote struct {
	ID              string    `json:"id"`
	TopicID         string    `json:"topicId"`
	RequestID       string    `json:"requestId"`
	SenderUserID    int64     `json:"senderUserId"`
	RecipientUserID int64     `json:"recipientUserId"`
	Body            string    `json:"body"`
	CreatedAt       time.Time `json:"createdAt"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

type CollabSource struct {
	ID               string    `json:"id"`
	TopicID          string    `json:"topicId"`
	FileName         string    `json:"fileName"`
	MimeType         string    `json:"mimeType"`
	MediaKind        string    `json:"mediaKind,omitempty"`   // image | video | audio | pdf | markdown | file
	Status           string    `json:"status,omitempty"`      // uploaded | processing | ready | failed
	DerivedText      string    `json:"derivedText,omitempty"` // AI-readable digest or extracted text
	SHA256           string    `json:"sha256,omitempty"`
	SizeBytes        int64     `json:"sizeBytes"`
	StoragePath      string    `json:"-"`
	RepoRelativePath string    `json:"repoRelativePath"`
	Caption          string    `json:"caption"`
	UploadedBy       string    `json:"uploadedBy"`
	CreatedAt        time.Time `json:"createdAt"`
	DownloadURL      string    `json:"downloadUrl,omitempty"`
}

// CollabDispatchRun records rstack-inspired agent-lead handoff & heterogeneous review telemetry.
type CollabDispatchRun struct {
	RequestID             string           `json:"requestId,omitempty"`
	TargetDevice          string           `json:"targetDevice,omitempty"`
	TargetDeviceName      string           `json:"targetDeviceName,omitempty"`
	InstanceID            string           `json:"instanceId,omitempty"`
	LeaseID               string           `json:"leaseId,omitempty"`
	ThreadID              string           `json:"threadId,omitempty"`
	Round                 int              `json:"round,omitempty"`
	Status                string           `json:"status,omitempty"` // queued | queued_for_device | running | verifying | waiting_human | done | failed | cancelled
	ContextVersion        int              `json:"contextVersion,omitempty"`
	AdoptedContextVersion int              `json:"adoptedContextVersion,omitempty"`
	RuleRefsJSON          string           `json:"ruleRefsJson,omitempty"`
	RuleRefs              []CollabRuleRef  `json:"ruleRefs,omitempty"`
	CandidateID           string           `json:"candidateId,omitempty"`
	LinkedIssueID         string           `json:"linkedIssueId,omitempty"`
	Summary               string           `json:"summary,omitempty"`
	LastError             string           `json:"lastError,omitempty"`
	UpdatedAt             time.Time        `json:"updatedAt,omitempty"`

	ID             string    `json:"id"`
	TopicID        string    `json:"topicId"`
	BuilderModel   string    `json:"builderModel"`
	BuilderFamily  string    `json:"builderFamily"`
	ReviewerModel  string    `json:"reviewerModel,omitempty"`
	ReviewerFamily string    `json:"reviewerFamily,omitempty"`
	Heterogeneous  bool      `json:"heterogeneous"`
	Attempt        int       `json:"attempt"`
	Verdict        string    `json:"verdict"` // pending | passed | rework
	GapTag         string    `json:"gapTag,omitempty"`
	CreatedBy      string    `json:"createdBy"`
	CreatedAt      time.Time `json:"createdAt"`
}

// CollabIntervention records rstack-inspired friction points so repeated issues auto-suggest team rules.
type CollabIntervention struct {
	ID        string    `json:"id"`
	TopicID   string    `json:"topicId"`
	EntryID   string    `json:"entryId,omitempty"`
	Kind      string    `json:"kind"` // disagree | rework | manual_override
	GapTag    string    `json:"gapTag"`
	Summary   string    `json:"summary"`
	ActorName string    `json:"actorName"`
	Resolved  bool      `json:"resolved"`
	CreatedAt time.Time `json:"createdAt"`
}

type CollabAuditItem struct {
	ID             string `json:"id"`
	Text           string `json:"text"`
	Category       string `json:"category,omitempty"`       // bug | nit | pre_existing
	Severity       string `json:"severity,omitempty"`       // high | medium | low
	FilePath       string `json:"filePath,omitempty"`       // e.g. exam/generator.py:42
	VerifierStatus string `json:"verifierStatus,omitempty"` // verified | unverified
	Checked        bool   `json:"checked"`
	Dismissed      bool   `json:"dismissed"`
	HumanNote      string `json:"humanNote"`
}

type CollabEntry struct {
	MetaJSON          string            `json:"metaJson,omitempty"`
	ID                string            `json:"id"`
	TopicID           string            `json:"topicId"`
	ParentEntryID     string            `json:"parentEntryId,omitempty"`
	Stance            string            `json:"stance,omitempty"` // agree | disagree | question | proposal | decision
	Kind              string            `json:"kind"`
	AuthorName        string            `json:"authorName"`
	AuthorKind        string            `json:"authorKind"`
	AgentName         string            `json:"agentName"`
	CommitSHA         string            `json:"commitSha"`
	Summary           string            `json:"summary"`
	BodyMarkdown      string            `json:"bodyMarkdown"`
	SessionTranscript string            `json:"sessionTranscript"`
	Items             []CollabAuditItem `json:"items"`
	DroppedAt         *time.Time        `json:"droppedAt"`
	DroppedBy         string            `json:"droppedBy"`
	CreatedAt         time.Time         `json:"createdAt"`
	UpdatedAt         time.Time         `json:"updatedAt"`
}

type CollabDropBundle struct {
	Topic          CollabTopic          `json:"topic"`
	Entry          *CollabEntry         `json:"entry,omitempty"`
	ActiveItems    []CollabAuditItem    `json:"activeItems"`
	Sources        []CollabSource       `json:"sources"`
	Rules          []CollabRuleRef      `json:"rules,omitempty"`
	Conflicts      []CollabRuleConflict `json:"conflicts,omitempty"`
	PromptMarkdown string               `json:"promptMarkdown"`
}

// CollabRuleRef identifies a specific approved rule version frozen into an execution round.
type CollabRuleRef struct {
	ID                   string `json:"id"`
	Version              int    `json:"version"`
	Scope                string `json:"scope"` // project | org
	Title                string `json:"title"`
	Content              string `json:"content,omitempty"`
	AcceptanceCheck      string `json:"acceptanceCheck,omitempty"`
	SourceTopicID        string `json:"sourceTopicId,omitempty"`
	SourceEntryID        string `json:"sourceEntryId,omitempty"`
	ApprovedBy           string `json:"approvedBy,omitempty"`
	ContentHash          string `json:"contentHash,omitempty"`
	DeliveredContentHash string `json:"deliveredContentHash,omitempty"`
	Truncated            bool   `json:"truncated,omitempty"`
	Mandatory            bool   `json:"mandatory,omitempty"`
}

// CollabRuleConflict records two matched approved rules that appear to contradict each other.
type CollabRuleConflict struct {
	RuleAID string `json:"ruleAId"`
	RuleBID string `json:"ruleBId"`
	Reason  string `json:"reason"`
	Note    string `json:"note,omitempty"`
}

// CollabLinkedIssue is a lightweight summary of the executable Issue bound to a topic.
type CollabLinkedIssue struct {
	ID     string `json:"id"`
	Key    string `json:"key,omitempty"`
	Number int    `json:"number,omitempty"`
	Title  string `json:"title"`
	Status string `json:"status"`
	URL    string `json:"url"`
}

// CollabDevice records an authenticated Companion device owned by a user for execution binding.
type CollabDevice struct {
	ID          string    `json:"id"`
	OwnerUserID int64     `json:"ownerUserId"`
	OwnerName   string    `json:"ownerName"`
	Name        string    `json:"name"`
	OS          string    `json:"os"`
	Arch        string    `json:"arch"`
	ToolsJSON        string    `json:"toolsJson,omitempty"`
	Tools            []string  `json:"tools,omitempty"`
	CapabilitiesJSON string    `json:"capabilitiesJson,omitempty"`
	Capabilities     []string  `json:"capabilities,omitempty"`
	Status           string    `json:"status"` // online | offline
	LastSeenAt  time.Time `json:"lastSeenAt"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// CollabCommand is a durable, claim-once cross-device instruction (start, continue, reply, cancel).
type CollabCommand struct {
	ID                    string     `json:"id"`
	TopicID               string     `json:"topicId"`
	RequestID             string     `json:"requestId"`
	Kind                  string     `json:"kind"`   // start | continue | reply | cancel
	Status                string     `json:"status"` // queued | claimed | applied | superseded | rejected
	TargetDeviceID        string     `json:"targetDeviceId,omitempty"`
	TargetRunID           string     `json:"targetRunId,omitempty"`
	TargetRound           int        `json:"targetRound,omitempty"`
	QuestionID            string     `json:"questionId,omitempty"`
	CandidateID           string     `json:"candidateId,omitempty"`
	ParentEntryID         string     `json:"parentEntryId,omitempty"`
	Tool                  string     `json:"tool,omitempty"`
	PayloadMarkdown       string     `json:"payloadMarkdown,omitempty"`
	MetaJSON              string     `json:"metaJson,omitempty"`
	CreatedBy             string     `json:"createdBy,omitempty"`
	CreatedByUserID       int64      `json:"createdByUserId,omitempty"`
	ClaimedByDeviceID     string     `json:"claimedByDeviceId,omitempty"`
	ClaimedAt             *time.Time `json:"claimedAt,omitempty"`
	AppliedAt             *time.Time `json:"appliedAt,omitempty"`
	AppliedLeaseID        string     `json:"appliedLeaseId,omitempty"`
	AppliedContextVersion int        `json:"appliedContextVersion,omitempty"`
	RejectReason          string     `json:"rejectReason,omitempty"`
	CreatedAt             time.Time  `json:"createdAt"`
	UpdatedAt             time.Time  `json:"updatedAt"`
}

// CollabBlockingQuestion is stored inside a stance=="question" CollabEntry.MetaJSON.
type CollabBlockingQuestion struct {
	EventID           string   `json:"eventId,omitempty"`
	QuestionID        string   `json:"questionId"`
	RunID             string   `json:"runId,omitempty"`
	LeaseID           string   `json:"leaseId,omitempty"`
	Round               int      `json:"round,omitempty"`
	ContextVersion      int      `json:"contextVersion,omitempty"`
	DecisionRevision    int      `json:"decisionRevision"`
	HasDecisionRevision bool     `json:"hasDecisionRevision,omitempty"`
	Reason              string   `json:"reason,omitempty"` // decision_required | auto_review_ambiguous | budget_exhausted | timeout | repeated_error | missing_tool | missing_verify_tool
	WorkspaceDigest     string   `json:"workspaceDigest,omitempty"`
	BusinessTreeSHA     string   `json:"businessTreeSha,omitempty"`
	ChangedFiles        []string `json:"changedFiles,omitempty"`
	Prompt            string   `json:"prompt"`
	Options           []string `json:"options,omitempty"`
	Impact            string   `json:"impact,omitempty"`
	Assignee          string   `json:"assignee,omitempty"`
	AssigneeUserID    int64    `json:"assigneeUserId,omitempty"`
	ForMe             *bool    `json:"forMe,omitempty"`
	AllowedUserIDs    []int64  `json:"allowedUserIds,omitempty"`
	Status            string   `json:"status"` // open | replied | resolved | closed
	Reply             string   `json:"reply,omitempty"`
	RepliedBy         string   `json:"repliedBy,omitempty"`
	RepliedByUserID   int64    `json:"repliedByUserId,omitempty"`
	RepliedAt         string   `json:"repliedAt,omitempty"`
	ReplyRequestID    string   `json:"replyRequestId,omitempty"`
	CommandID         string   `json:"commandId,omitempty"`
	ResumedLeaseID    string   `json:"resumedLeaseId,omitempty"`
	AppliedAt         string   `json:"appliedAt,omitempty"`
}

// BuildCollabDropBundle is shared by the platform and the doc-only companion path.
func BuildCollabDropBundle(topic CollabTopic, entry *CollabEntry, sources []CollabSource) CollabDropBundle {
	b := CollabDropBundle{Topic: topic, Entry: entry, Sources: sources, ActiveItems: []CollabAuditItem{}}
	var p strings.Builder
	fmt.Fprintf(&p, "# 协作议题：%s\n\n## 记忆与规则优先级（团队强制）\n全局约定 > 团队规则 > 仓库现状 > 个人 AI 记忆（冲突时优先遵守团队规则）。\n\n## 议题元数据\n议题：%s\n仓库：%s\n基线分支：%s\n验收 Commit SHA：%s\n\n", topic.Title, topic.ID, topic.RepositoryID, topic.BaseBranch, topic.HeadCommitSHA)
	p.WriteString("## 待处理审计项与人工批注\n已划掉项明确排除，不得重新加入本次任务。\n")
	if entry != nil {
		fmt.Fprintf(&p, "卡片：%s\n验收 Commit SHA：%s\n%s\n", entry.ID, entry.CommitSHA, entry.Summary)
		// Rank high-signal bugs first, then nits, then pre-existing items (Anthropic Code Review pattern).
		rank := func(it CollabAuditItem) int {
			cat := it.Category
			if cat == "" {
				cat = "bug"
			}
			base := 0
			switch cat {
			case "bug":
				base = 0
			case "nit":
				base = 10
			case "pre_existing":
				base = 20
			}
			switch it.Severity {
			case "high":
				return base + 0
			case "medium":
				return base + 1
			default:
				return base + 2
			}
		}
		active := make([]CollabAuditItem, 0, len(entry.Items))
		for _, item := range entry.Items {
			if !item.Dismissed {
				active = append(active, item)
			}
		}
		for i := 0; i < len(active); i++ {
			for j := i + 1; j < len(active); j++ {
				if rank(active[j]) < rank(active[i]) {
					active[i], active[j] = active[j], active[i]
				}
			}
		}
		for _, item := range active {
			b.ActiveItems = append(b.ActiveItems, item)
			cat := item.Category
			if cat == "" {
				cat = "bug"
			}
			sev := item.Severity
			if sev == "" {
				sev = "medium"
			}
			loc := ""
			if item.FilePath != "" {
				loc = " (`" + item.FilePath + "`)"
			}
			fmt.Fprintf(&p, "- [%s/%s]%s %s\n  人工批注：%s\n", strings.ToUpper(cat), strings.ToUpper(sev), loc, item.Text, item.HumanNote)
		}
		if entry.Kind != "ai_audit" {
			fmt.Fprintf(&p, "\n%s\n", entry.BodyMarkdown)
			if entry.Kind == "ai_session" && entry.SessionTranscript != "" {
				fmt.Fprintf(&p, "\n### 完整 AI 会话记录\n%s\n", entry.SessionTranscript)
			}
		}
	}
	p.WriteString("\n## 源头素材仓库路径\n")
	for _, s := range sources {
		fmt.Fprintf(&p, "- %s — %s\n", s.RepoRelativePath, s.Caption)
	}
	fmt.Fprintf(&p, "\n## 文档正文\n%s\n\n## 系统性排查与防漂移要求（Anthropic Review 准则）\n1. 先阅读文档、源头素材与仓库 REVIEW.md（若存在），核对验收 Commit SHA。\n2. **同类问题全仓横扫（Same-Bug Sweep）**：每修复一条 BUG 项，必须检索整个仓库/PR 中是否存在同类实例并一次性修全，避免只改单点遗漏其他文件。\n3. **增量聚焦（Delta Focus）**：严格按上述高信号 BUG 项与人工批注执行，严禁擅自恢复已划掉项或顺带大改无关历史代码。\n%s\n", topic.DocMarkdown, CollabDropFooterLine)
	b.PromptMarkdown = p.String()
	return b
}
