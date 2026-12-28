package domain

import "time"

// WorkItemStatus represents the authoritative lifecycle status of a WorkItem.
type WorkItemStatus string

const (
	WorkItemStatusOpen            WorkItemStatus = "open"
	WorkItemStatusActive          WorkItemStatus = "active"
	WorkItemStatusAwaitingReview  WorkItemStatus = "awaiting_review"
	WorkItemStatusAwaitingSignoff WorkItemStatus = "awaiting_signoff"
	WorkItemStatusReturned        WorkItemStatus = "returned"
	WorkItemStatusCompleted       WorkItemStatus = "completed"
	WorkItemStatusArchived        WorkItemStatus = "archived"
)

func IsValidWorkItemStatus(v string) bool {
	switch WorkItemStatus(v) {
	case WorkItemStatusOpen,
		WorkItemStatusActive,
		WorkItemStatusAwaitingReview,
		WorkItemStatusAwaitingSignoff,
		WorkItemStatusReturned,
		WorkItemStatusCompleted,
		WorkItemStatusArchived:
		return true
	}
	return false
}

const (
	DeliveryStageNotStarted      = "not_started"
	DeliveryStageRunning         = "running"
	DeliveryStageVerifying       = "verifying"
	DeliveryStageAwaitingReview  = "awaiting_review"
	DeliveryStageAwaitingSignoff = "awaiting_signoff"
	DeliveryStageReturned        = "returned"
	DeliveryStageSignedOff       = "signed_off"
	DeliveryStageMerged          = "merged"
	DeliveryStageDeployed        = "deployed"
)

const (
	WorkItemKindFeature = "feature"
	WorkItemKindBug     = "bug"
	WorkItemKindChore   = "chore"
	WorkItemKindSOPTask = "sop_task"
	WorkItemKindQuestion = "question"
)

const (
	WorkItemPriorityLow    = "low"
	WorkItemPriorityMedium = "medium"
	WorkItemPriorityHigh   = "high"
	WorkItemPriorityUrgent = "urgent"
)

const (
	WorkItemEntryKindComment   = "comment"
	WorkItemEntryKindDecision  = "decision"
	WorkItemEntryKindQuestion  = "question"
	WorkItemEntryKindAudit     = "audit"
	WorkItemEntryKindHandoff   = "handoff"
	WorkItemEntryKindCandidate = "candidate"
	WorkItemEntryKindReview    = "review"
	WorkItemEntryKindSignoff   = "signoff"
)

const (
	ConfirmActionReviewApprove  = "review_approve"
	ConfirmActionReviewReturn   = "review_return"
	ConfirmActionSignoffAccept  = "signoff_accept"
	ConfirmActionSignoffReturn  = "signoff_return"
)

func IsValidConfirmAction(v string) bool {
	switch v {
	case ConfirmActionReviewApprove,
		ConfirmActionReviewReturn,
		ConfirmActionSignoffAccept,
		ConfirmActionSignoffReturn:
		return true
	}
	return false
}

// CanvasPos persists spatial coordinates for Desktop InfiniteCanvasView.
type CanvasPos struct {
	X         float64 `json:"x"`
	Y         float64 `json:"y"`
	Width     float64 `json:"width,omitempty"`
	Height    float64 `json:"height,omitempty"`
	Collapsed bool    `json:"collapsed,omitempty"`
}

// WorkItem is the unified single delivery backbone unifying Topic, Issue, Room, and Space.
type WorkItem struct {
	ID                 string         `json:"id"` // "wi_<uuid>"
	Key                string         `json:"key"` // e.g. "PROJ-42" (monotonic per project)
	ProjectID          string         `json:"projectId"`
	RepositoryID       string         `json:"repositoryId,omitempty"`
	ParentID           string         `json:"parentId,omitempty"` // Subtask hierarchy within same WorkItem tree
	Title              string         `json:"title"`
	IntentMarkdown     string         `json:"intentMarkdown"` // Natural-language goal / spec
	AcceptanceCriteria string         `json:"acceptanceCriteria,omitempty"`
	Kind               string         `json:"kind"`     // feature | bug | chore | sop_task | question
	Priority           string         `json:"priority"` // low | medium | high | urgent
	Labels             []string       `json:"labels,omitempty"`
	Status             WorkItemStatus `json:"status"`
	DeliveryStage      string         `json:"deliveryStage"` // not_started | running | verifying | awaiting_review | awaiting_signoff | returned | signed_off | merged | deployed
	BacklogOrder       int            `json:"backlogOrder,omitempty"`

	ViewState *WorkItemViewState `json:"viewState,omitempty" gorm:"-"`

	// Git & Execution Binding
	BaseBranch         string `json:"baseBranch,omitempty"`
	HeadCommitSHA      string `json:"headCommitSha,omitempty"`
	BoundWorkspaceID   string `json:"boundWorkspaceId,omitempty"`
	ContextVersion     int    `json:"contextVersion"`   // Optimistic concurrency & invalidation version
	DecisionRevision   int    `json:"decisionRevision"` // Incremented on formal consensus decisions
	ActiveRound        int    `json:"activeRound"`
	ActiveRunID        string `json:"activeRunId,omitempty"`
	CurrentCandidateID string `json:"currentCandidateId,omitempty"`

	// Three-Role Accountability (Builder != Reviewer; Signer)
	AssigneeUserID int64  `json:"assigneeUserId,omitempty"`
	AssigneeName   string `json:"assigneeName,omitempty"`
	ReviewerUserID int64  `json:"reviewerUserId,omitempty"`
	ReviewerName   string `json:"reviewerName,omitempty"`
	SignerUserID   int64  `json:"signerUserId,omitempty"`
	SignerName     string `json:"signerName,omitempty"`

	// Optional Execution Policies (retained pillars as composable policies, not separate silos)
	Policy WorkItemPolicy `json:"policy"`

	// Canvas & Spatial Projection (for Desktop InfiniteCanvasView & FocusFlowCockpit)
	CanvasLayout *CanvasPos `json:"canvasLayout,omitempty"`

	CreatedByUserID int64     `json:"createdByUserId,omitempty"`
	CreatedBy       string    `json:"createdBy"`
	UpdatedBy       string    `json:"updatedBy"`
	CreatedAt       time.Time `json:"createdAt"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

// WorkItemPolicy defines optional execution, SOP, schedule, preview, and review policies.
type WorkItemPolicy struct {
	SOPMode            string `json:"sopMode,omitempty"` // none | attached | scheduled
	WorkflowID         string `json:"workflowId,omitempty"`
	ScheduleJobID      string `json:"scheduleJobId,omitempty"`
	ScheduleCron       string `json:"scheduleCron,omitempty"`
	ScheduleEnabled    bool   `json:"scheduleEnabled,omitempty"`
	SandboxID          string `json:"sandboxId,omitempty"`
	RunnerID           string `json:"runnerId,omitempty"`
	ExecutorTool       string `json:"executorTool,omitempty"` // codex | claude | codebuddy | ...
	VerifyCmd          string `json:"verifyCmd,omitempty"`
	PreviewTier        string `json:"previewTier,omitempty"` // auto | l1_contract | l2_preset | static
	RequireHeteroAI    bool   `json:"requireHeteroAi,omitempty"`
	RequireHumanReview bool   `json:"requireHumanReview,omitempty"`
	MaxAttempts        int    `json:"maxAttempts,omitempty"`
	MaxDurationSec     int    `json:"maxDurationSec,omitempty"`
}

// Candidate is an immutable delivery round artifact bound to TreeSHA & provenance.
type Candidate struct {
	ID           string `json:"id"` // "cand_<uuid>"
	WorkItemID   string `json:"workItemId"`
	VersionLabel string `json:"versionLabel"` // "V1", "V2", ...
	Round        int    `json:"round"`
	RunID        string `json:"runId,omitempty"`
	WriterKind   string `json:"writerKind"` // human | agent
	WriterID     string `json:"writerId"`   // user login or agent/tool ID
	WriterModel  string `json:"writerModel,omitempty"`
	WriterFamily string `json:"writerFamily,omitempty"`

	// Immutable Provenance Anchor
	RepositoryID          string            `json:"repositoryId,omitempty"`
	BaseBranch            string            `json:"baseBranch,omitempty"`
	BaselineCommitSHA     string            `json:"baselineCommitSha,omitempty"`
	CommitSHA             string            `json:"commitSha"`
	TreeSHA               string            `json:"treeSha"`         // REQUIRED immutable business tree SHA
	ArtifactsDigest       string            `json:"artifactsDigest"` // SHA-256 over key files + artifacts
	KeyFileDigests        map[string]string `json:"keyFileDigests,omitempty"`
	ChangedFiles          []string          `json:"changedFiles,omitempty"`
	SnapshotArchivePath   string            `json:"-"` // Server-side tar.gz path
	SnapshotArchiveSHA256 string            `json:"snapshotArchiveSha256,omitempty"`
	ContextVersion        int               `json:"contextVersion"`
	DecisionRevision      int               `json:"decisionRevision"`
	AppliedRules          []CollabRuleRef   `json:"appliedRules,omitempty"`
	AppliedRulesHash      string            `json:"appliedRulesHash,omitempty"`

	// Target & Status
	TargetEnv             string    `json:"targetEnv"`          // local_sample | staging | customer_intranet | production
	VerificationStatus    string    `json:"verificationStatus"` // unverified | passed | failed | accepted_with_exception
	EvidenceSummary       string    `json:"evidenceSummary,omitempty"`
	SupersedesCandidateID string    `json:"supersedesCandidateId,omitempty"`
	SupersededByID        string    `json:"supersededById,omitempty"`
	InvalidationReason    string    `json:"invalidationReason,omitempty"`
	CreatedAt             time.Time `json:"createdAt"`
}

// WorkItemEntry is an append-only timeline entry on a WorkItem.
type WorkItemEntry struct {
	ID            string    `json:"id"`
	WorkItemID    string    `json:"workItemId"`
	CandidateID   string    `json:"candidateId,omitempty"`
	ParentEntryID string    `json:"parentEntryId,omitempty"`
	Kind          string    `json:"kind"` // comment | decision | question | audit | handoff | candidate | review | signoff
	Stance        string    `json:"stance,omitempty"`
	AuthorUserID  int64     `json:"authorUserId,omitempty"`
	AuthorName    string    `json:"authorName"`
	MetaJSON      string    `json:"metaJson,omitempty"`
	BodyMarkdown  string    `json:"bodyMarkdown"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// WorkItemReview records a formal human or automated AI review bound to Candidate + TreeSHA.
type WorkItemReview struct {
	ID               string    `json:"id"`
	WorkItemID       string    `json:"workItemId"`
	CandidateID      string    `json:"candidateId"`
	TreeSHA          string    `json:"treeSha"`
	RequestID        string    `json:"requestId"`
	ReviewKind       string    `json:"reviewKind"` // formal_human | automated_ai
	Decision         string    `json:"decision"`   // approved | returned
	ReviewerUserID   int64     `json:"reviewerUserId,omitempty"`
	ReviewerID       string    `json:"reviewerId"`
	ReviewerName     string    `json:"reviewerName,omitempty"`
	ReviewerFamily   string    `json:"reviewerFamily,omitempty"`
	WriterID         string    `json:"writerId,omitempty"`
	ContextVersion   int       `json:"contextVersion"`
	DecisionRevision int       `json:"decisionRevision"`
	ArtifactsDigest  string    `json:"artifactsDigest"`
	AppliedRulesHash string    `json:"appliedRulesHash,omitempty"`
	ChallengeNonce   string    `json:"challengeNonce,omitempty"`
	Valid            bool      `json:"valid"`
	InvalidReason    string    `json:"invalidReason,omitempty"`
	Note             string    `json:"note,omitempty"`
	CodeReviewID     string    `json:"codeReviewId,omitempty"`
	CreatedAt        time.Time `json:"createdAt"`
}

// WorkItemSignoff records a business/technical signoff or return bound to Candidate + TreeSHA.
type WorkItemSignoff struct {
	ID             string    `json:"id"`
	WorkItemID     string    `json:"workItemId"`
	CandidateID    string    `json:"candidateId"`
	TreeSHA        string    `json:"treeSha"`
	RequestID      string    `json:"requestId"`
	Stage          string    `json:"stage"` // tech_ready | business_accepted | returned
	Env            string    `json:"env"`   // local_sample | staging | customer_intranet | production
	SignerUserID   int64     `json:"signerUserId,omitempty"`
	SignerName     string    `json:"signerName,omitempty"`
	ChallengeNonce string    `json:"challengeNonce,omitempty"`
	Note           string    `json:"note,omitempty"`
	CreatedAt      time.Time `json:"createdAt"`
}

// WorkItemConfirmChallenge is a single-use server-issued anti-forgery / ABA challenge nonce.
type WorkItemConfirmChallenge struct {
	Nonce            string     `json:"nonce"`
	WorkItemID       string     `json:"workItemId"`
	CandidateID      string     `json:"candidateId"`
	TreeSHA          string     `json:"treeSha"`
	ContextVersion   int        `json:"contextVersion"`
	DecisionRevision int        `json:"decisionRevision"`
	Round            int        `json:"round"`
	Action           string     `json:"action"` // review_approve | review_return | signoff_accept | signoff_return
	ActorUserID      int64      `json:"actorUserId,omitempty"`
	ExpiresAt        time.Time  `json:"expiresAt"`
	ConsumedAt       *time.Time `json:"consumedAt,omitempty"`
	CreatedAt        time.Time  `json:"createdAt"`
}

// TraceReplayRow represents one business before/after comparison scenario for Trace-Replay.
type TraceReplayRow struct {
	ID         string `json:"id"`
	TicketNo   string `json:"ticketNo"`
	Scene      string `json:"scene"`
	BeforeText string `json:"beforeText"`
	AfterText  string `json:"afterText"`
	Changed    bool   `json:"changed"`
	Summary    string `json:"summary,omitempty"`
	Pinned     bool   `json:"pinned,omitempty"`
}

// CandidateEvidence stores codereview, tmh_impact, autotest, and trace_replay evidence pinned to Candidate + TreeSHA.
type CandidateEvidence struct {
	ID              string             `json:"id"`
	WorkItemID      string             `json:"workItemId"`
	CandidateID     string             `json:"candidateId"`
	TreeSHA         string             `json:"treeSha"`
	Kind            string             `json:"kind"` // codereview | autotest | tmh_impact | trace_replay
	Status          string             `json:"status,omitempty"`
	Summary         string             `json:"summary,omitempty"`
	CodeReview      *CodeReviewRecord  `json:"codeReview,omitempty"`
	CodeMap         *CodeReviewCodeMap `json:"codeMap,omitempty"`
	HighRiskHits    []string           `json:"highRiskHits,omitempty"`
	BlindSpots      []BlindSpotItem    `json:"blindSpots,omitempty"`
	AutoTestRunIDs  []string           `json:"autoTestRunIds,omitempty"`
	TraceReplayRows []TraceReplayRow   `json:"traceReplayRows,omitempty"`
	CreatedAt       time.Time          `json:"createdAt"`
	UpdatedAt       time.Time          `json:"updatedAt"`
}

// WorkItemROI is the 1-Ticket ROI Ledger projection over a WorkItem and its Runs/Candidates.
type WorkItemROI struct {
	OK                        bool      `json:"ok"`
	WorkItemID                string    `json:"workItemId"`
	Key                       string    `json:"key"`
	Title                     string    `json:"title"`
	ProjectID                 string    `json:"projectId"`
	TokensUsed                int64     `json:"tokensUsed"`
	CostUSD                   float64   `json:"costUsd"`
	CostCNY                   float64   `json:"costCny"`
	ExecutionMinutes          float64   `json:"executionMinutes"`
	EstimatedManualHoursSaved float64   `json:"estimatedManualHoursSaved"`
	BlockingDefectsCaught     int       `json:"blockingDefectsCaught"`
	BlindSpotsAcknowledged    int       `json:"blindSpotsAcknowledged"`
	NewGuardrailsPinned       int       `json:"newGuardrailsPinned"`
	AutoTestPassed            int       `json:"autoTestPassed"`
	AutoTestHealed            int       `json:"autoTestHealed"`
	DeliveryMode              string    `json:"deliveryMode"`
	DeliveredPR               string    `json:"deliveredPr,omitempty"`
	ROIMultiple               float64   `json:"roiMultiple"`
	GeneratedAt               time.Time `json:"generatedAt"`
}

// FormalReviewSummary reports the evaluated validity of the current formal review on a candidate.
type FormalReviewSummary struct {
	Required       bool            `json:"required"`
	Status         string          `json:"status"` // pending | approved | returned | invalidated
	Valid          bool            `json:"valid"`
	InvalidReason  string          `json:"invalidReason,omitempty"`
	CandidateID    string          `json:"candidateId,omitempty"`
	TreeSHA        string          `json:"treeSha,omitempty"`
	ReviewerUserID int64           `json:"reviewerUserId,omitempty"`
	ReviewerName   string          `json:"reviewerName,omitempty"`
	Review         *WorkItemReview `json:"review,omitempty"`
}

// WorkItemDeliverySheet is the authoritative projection returned by GET /api/v1/work-items/:id/delivery-sheet.
type WorkItemDeliverySheet struct {
	WorkItem            WorkItem              `json:"workItem"`
	CurrentCandidate    *Candidate            `json:"currentCandidate,omitempty"`
	Candidates          []Candidate           `json:"candidates"`
	Entries             []WorkItemEntry       `json:"entries"`
	Subtasks            []WorkItem            `json:"subtasks"`
	FormalReview        *FormalReviewSummary  `json:"formalReview,omitempty"`
	FormalReviewHistory []WorkItemReview      `json:"formalReviewHistory,omitempty"`
	CodeReview          *CodeReviewRecord     `json:"codeReview,omitempty"`
	TMHImpact           *CodeReviewCodeMap    `json:"tmhImpact,omitempty"`
	HighRiskHits        []string              `json:"highRiskHits,omitempty"`
	BlindSpots          []BlindSpotItem       `json:"blindSpots,omitempty"`
	TraceReplayRows     []TraceReplayRow      `json:"traceReplayRows,omitempty"`
	AutoTests           []CandidateEvidence   `json:"autoTests,omitempty"`
	PreviewStatus       any                   `json:"previewStatus,omitempty"`
	Signoffs            []WorkItemSignoff     `json:"signoffs,omitempty"`
	ROI                 *WorkItemROI          `json:"roi,omitempty"`
	NextGap             string                `json:"nextGap"`
	AllowedActions      []string              `json:"allowedActions"`
}

// TasteAtom represents a distilled engineering taste / lesson atom persisted server-side.
type TasteAtom struct {
	ID                string    `json:"id"`
	TenantID          string    `json:"tenantId"`
	UserID            int64     `json:"userId,omitempty"`
	ProjectID         string    `json:"projectId,omitempty"`
	Dimension         string    `json:"dimension"` // architecture | coding_taste | anti_pattern | workflow | domain_rule | tooling
	Title             string    `json:"title"`
	Rule              string    `json:"rule"`
	Rationale         string    `json:"rationale,omitempty"`
	EvidenceQuote     string    `json:"evidenceQuote,omitempty"`
	SourceTool        string    `json:"sourceTool"` // work_item | claude | codex | cursor | workbuddy | manual
	SourceWorkItemID  string    `json:"sourceWorkItemId,omitempty"`
	SourceCandidateID string    `json:"sourceCandidateId,omitempty"`
	Frequency         int       `json:"frequency"`
	Confidence        float64   `json:"confidence"`
	Status            string    `json:"status"` // candidate | approved | published | dismissed
	SharedKBID        string    `json:"sharedKbId,omitempty"`
	RuleID            string    `json:"ruleId,omitempty"`
	CreatedAt         time.Time `json:"createdAt"`
	UpdatedAt         time.Time `json:"updatedAt"`
}

type TasteDimensionMeta struct {
	ID          string
	Label       string
	Description string
	Keywords    []string
}

var TasteDimensionSpecs = []TasteDimensionMeta{
	{
		ID:          "architecture",
		Label:       "架构边界与分层",
		Description: "模块拆分、包边界、接口解耦、数据流向与演进方向",
		Keywords:    []string{"架构", "分层", "解耦", "模块", "拆分", "边界", "单二进制", "独立", "architecture", "decouple", "module", "boundary", "layer"},
	},
	{
		ID:          "coding_taste",
		Label:       "编码品味与风格",
		Description: "命名约定、函数粒度、UI/UX 克制感与代码可读性偏好",
		Keywords:    []string{"风格", "品味", "优雅", "简洁", "可读", "命名", "重构", "style", "clean", "concise", "readable", "refactor", "ui", "ux"},
	},
	{
		ID:          "anti_pattern",
		Label:       "避坑红线与纠偏",
		Description: "明确禁止的做法、踩过的坑、不准碰的安全/环境底线",
		Keywords:    []string{"不要", "禁止", "不能", "避免", "绕过", "踩坑", "红线", "安全", "越权", "never", "avoid", "forbidden", "security", "leak"},
	},
	{
		ID:          "workflow",
		Label:       "研发协作与流程",
		Description: "分支策略、提交流程、测试验收、审查打回与交付节奏",
		Keywords:    []string{"流程", "分支", "worktree", "提交", "复核", "审查", "测试", "验收", "打回", "workflow", "branch", "review", "test", "verify", "sop"},
	},
	{
		ID:          "domain_rule",
		Label:       "业务规则与约束",
		Description: "核心业务概念、权限模型、租户/项目归属与领域知识",
		Keywords:    []string{"业务", "需求", "规则", "权限", "租户", "知识库", "金额", "精度", "domain", "business", "tenant", "permission", "requirement", "kb"},
	},
	{
		ID:          "tooling",
		Label:       "工具链与环境约定",
		Description: "本机/容器工具、端口、CLI、IDE 唤醒与上下文注入方式",
		Keywords:    []string{"工具", "终端", "桌面", "mcp", "cli", "docker", "ssh", "端口", "环境", "preview", "vscode", "tool", "env"},
	},
}

type TasteDimensionCoverage struct {
	ID             string `json:"id"`
	Label          string `json:"label"`
	Description    string `json:"description"`
	DistilledCount int    `json:"distilledCount"`
	CandidateCount int    `json:"candidateCount"`
	PublishedCount int    `json:"publishedCount"`
	Saturation     int    `json:"saturation"` // 0..100
	Status         string `json:"status"`     // distilled | partial | blindspot
}

type TasteGraphNode struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"` // root | dimension | atom | shared_kb
	Label     string `json:"label"`
	Dimension string `json:"dimension,omitempty"`
	Status    string `json:"status,omitempty"`
	Score     int    `json:"score,omitempty"`
	Meta      string `json:"meta,omitempty"`
}

type TasteGraphEdge struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Label string `json:"label,omitempty"`
}

type TasteReport struct {
	GeneratedAt     time.Time                `json:"generatedAt"`
	TenantID        string                   `json:"tenantId"`
	ProjectID       string                   `json:"projectId,omitempty"`
	OverallScore    int                      `json:"overallScore"`
	Dimensions      []TasteDimensionCoverage `json:"dimensions"`
	Atoms           []TasteAtom              `json:"atoms"`
	Nodes           []TasteGraphNode         `json:"nodes"`
	Edges           []TasteGraphEdge         `json:"edges"`
	BlindSpotAdvice []string                 `json:"blindSpotAdvice"`
}
