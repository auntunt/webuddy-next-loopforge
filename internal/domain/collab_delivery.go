package domain

import "time"

const (
	CollabEntryKindDeliveryCandidate = "delivery_candidate"
	CollabEntryKindAcceptanceReceipt = "acceptance_receipt"
	CollabEntryKindFormalReview      = "formal_review"

	DeliveryEnvLocalSample      = "local_sample"
	DeliveryEnvStaging          = "staging"
	DeliveryEnvCustomerIntranet = "customer_intranet"
	DeliveryEnvProduction       = "production"

	VerificationUnverified            = "unverified"
	VerificationPassed                = "passed"
	VerificationFailed                = "failed"
	VerificationAcceptedWithException = "accepted_with_exception"

	AcceptanceStageTechReady        = "tech_ready"
	AcceptanceStageBusinessAccepted = "business_accepted"
	AcceptanceStageReturned         = "returned"
)

func IsValidDeliveryEnv(v string) bool {
	switch v {
	case DeliveryEnvLocalSample, DeliveryEnvStaging, DeliveryEnvCustomerIntranet, DeliveryEnvProduction:
		return true
	}
	return false
}

func IsValidVerificationStatus(v string) bool {
	switch v {
	case VerificationUnverified, VerificationPassed, VerificationFailed, VerificationAcceptedWithException:
		return true
	}
	return false
}

func IsValidAcceptanceStage(v string) bool {
	switch v {
	case AcceptanceStageTechReady, AcceptanceStageBusinessAccepted, AcceptanceStageReturned:
		return true
	}
	return false
}

type DeliveryArtifact struct {
	Path      string `json:"path"`
	Change    string `json:"change,omitempty"`
	Evidence  string `json:"evidence,omitempty"`
	URL       string `json:"url,omitempty"`
	Preview   string `json:"preview,omitempty"`
	SizeBytes int64  `json:"sizeBytes,omitempty"`
}

type DeliveryCheck struct {
	Name    string `json:"name"`
	Status  string `json:"status"` // passed | failed | skipped
	Summary string `json:"summary,omitempty"`
}

// DeliveryRemoteDependency tracks a delivered file path that recipients must fetch
// via a specific shared Git commit (rather than direct HTTP upload) so cross-round
// rework candidates inherit and re-verify remote reachability even after later rounds.
type DeliveryRemoteDependency struct {
	Path         string `json:"path"`
	RepositoryID string `json:"repositoryId,omitempty"`
	RepoOrigin   string `json:"repoOrigin,omitempty"`
	HeadCommit   string `json:"headCommit,omitempty"`
	PublishedRef string `json:"publishedRef,omitempty"`
}

// DeliveryCandidate is a concrete artifact/version offered for verification & acceptance.
type DeliveryCandidate struct {
	RequestID                string             `json:"requestId,omitempty"`
	RecordedBy               string             `json:"recordedBy,omitempty"`
	RunID                    string             `json:"runId,omitempty"`
	LeaseID                  string             `json:"leaseId,omitempty"`
	Round                    int                `json:"round,omitempty"`
	EventID                  string             `json:"eventId,omitempty"`
	RepositoryID             string             `json:"repositoryId,omitempty"`
	RepoOrigin               string             `json:"repoOrigin,omitempty"`
	WorktreeID               string             `json:"worktreeId,omitempty"`
	Branch                   string             `json:"branch,omitempty"`
	ExpectedBranch           string             `json:"expectedBranch,omitempty"`
	HeadCommit               string             `json:"headCommit,omitempty"`
	AncestorCommits          []string           `json:"ancestorCommits,omitempty"`
	ContextVersion           int                `json:"contextVersion,omitempty"`
	DecisionRevision         int                `json:"decisionRevision,omitempty"`
	HasDecisionRevision      bool               `json:"hasDecisionRevision,omitempty"`
	DeliveryKind             string             `json:"deliveryKind,omitempty"` // "" | artifact | text_answer
	MissingFiles             []string           `json:"missingFiles,omitempty"`
	ViolatingFiles           []string           `json:"violatingFiles,omitempty"`
	DeliverableIssues        []string           `json:"deliverableIssues,omitempty"`
	BaselineCommit           string             `json:"baselineCommit,omitempty"`
	SourceKind               string             `json:"sourceKind,omitempty"` // loop_verified | pty | manual
	EvidenceComplete            bool               `json:"evidenceComplete,omitempty"`
	ArtifactsComplete             bool               `json:"artifactsComplete"`
	ArtifactsDownloadable         int                `json:"artifactsDownloadable,omitempty"`
	ArtifactsTotal                int                `json:"artifactsTotal,omitempty"`
	ArtifactsOmittedCount         int                `json:"artifactsOmittedCount,omitempty"`
	OmittedFilesCommittedInHead   bool               `json:"omittedFilesCommittedInHead,omitempty"`
	OmittedFilesPublishedOnRemote bool               `json:"omittedFilesPublishedOnRemote,omitempty"`
	PublishedRef                  string             `json:"publishedRef,omitempty"`
	ArtifactCompletenessReason    string                     `json:"artifactCompletenessReason,omitempty"`
	RemoteArtifactPaths           []string                   `json:"remoteArtifactPaths,omitempty"`
	RemoteDependencies            []DeliveryRemoteDependency `json:"remoteDependencies,omitempty"`
	UnretrievableArtifacts        []string                   `json:"unretrievableArtifacts,omitempty"`
	PatchDownloadURL              string                     `json:"patchDownloadUrl,omitempty"`
	PatchCoveredPaths             []string                   `json:"patchCoveredPaths,omitempty"`
	PatchDeltaPaths               []string                   `json:"patchDeltaPaths,omitempty"`
	PatchBaseCommit               string                     `json:"patchBaseCommit,omitempty"`
	GitFetchHint                  string                     `json:"gitFetchHint,omitempty"`
	Artifacts                []DeliveryArtifact `json:"artifacts,omitempty"`
	Checks                   []DeliveryCheck    `json:"checks,omitempty"`
	AppliedRules             []CollabRuleRef    `json:"appliedRules,omitempty"`
	ID                       string             `json:"id"`
	VersionLabel             string    `json:"versionLabel"`                // e.g. V1, V2, V3
	CommitOrRef              string    `json:"commitOrRef"`                 // commit SHA, tag, PR ref, or package ref
	ReviewID                 string    `json:"reviewId,omitempty"`          // optional link to CodeReviewRecord.ID
	TargetEnv                string    `json:"targetEnv"`                   // local_sample | staging | customer_intranet | production
	RequiredTargetEnv        string    `json:"requiredTargetEnv,omitempty"` // final target env still required (e.g. customer_intranet)
	VerificationStatus       string    `json:"verificationStatus"`          // unverified | passed | failed | accepted_with_exception
	EvidenceSummary          string    `json:"evidenceSummary"`
	OwnerName                string    `json:"ownerName,omitempty"`             // next-step responsible person (e.g. "林夏")
	AffectedItems            []string  `json:"affectedItems,omitempty"`         // explicit items requiring re-verification on supersede
	AutoTestRunIDs           []string  `json:"autoTestRunIds,omitempty"`        // optional explicit AutoTestRun IDs pinned to this candidate
	SupersedesCandidateID    string    `json:"supersedesCandidateId,omitempty"` // immediately preceding candidate ID
	CreatedBy                string    `json:"createdBy"`
	CreatedAt                time.Time `json:"createdAt"`
	InvalidatedByCandidateID string    `json:"invalidatedByCandidateId,omitempty"` // set when superseded by a newer candidate
	InvalidationReason       string    `json:"invalidationReason,omitempty"`
}

// AcceptanceReceipt is an append-only signoff or return record bound to a specific candidateId.
type AcceptanceReceipt struct {
	RequestID               string    `json:"requestId,omitempty"`
	RecordedBy              string    `json:"recordedBy,omitempty"`
	ID                      string    `json:"id"`
	CandidateID             string    `json:"candidateId"`
	Stage                   string    `json:"stage"` // tech_ready | business_accepted | returned
	ActorName               string    `json:"actorName"`
	Env                     string    `json:"env"` // local_sample | staging | customer_intranet | production
	Note                    string    `json:"note"`
	NextOwner               string    `json:"nextOwner,omitempty"` // optional handoff owner for nextGap
	CreatedAt               time.Time `json:"createdAt"`
	PreservedFromSuperseded bool      `json:"preservedFromSuperseded,omitempty"` // computed read-side: true if candidate was superseded
}

// CollabTopicReview is an append-only formal review conclusion recorded by the
// designated reviewer for a specific delivery candidate and frozen target provenance.
type CollabTopicReview struct {
	ID               string    `json:"id"`
	TopicID          string    `json:"topicId"`
	CandidateID      string    `json:"candidateId"`
	RequestID        string    `json:"requestId"`
	Round            int       `json:"round,omitempty"`
	Decision         string    `json:"decision"` // approved | returned
	ReviewerUserID   int64     `json:"reviewerUserId"`
	ReviewerName     string    `json:"reviewerName"`
	ContextVersion   int       `json:"contextVersion"`
	DecisionRevision int       `json:"decisionRevision"`
	FileDigest       string    `json:"fileDigest,omitempty"`
	RepositoryID     string    `json:"repositoryId,omitempty"`
	BaseBranch       string    `json:"baseBranch,omitempty"`
	HeadCommitSHA    string    `json:"headCommitSha,omitempty"`
	BoundWorkspaceID string    `json:"boundWorkspaceId,omitempty"`
	Note             string    `json:"note,omitempty"`
	CreatedAt        time.Time `json:"createdAt"`
}

type DeliveryTopicSummary struct {
	ID             string    `json:"id"`
	ProjectID      string    `json:"projectId"`
	RepositoryID   string    `json:"repositoryId,omitempty"`
	Title          string    `json:"title"`
	Status         string    `json:"status"` // draft | active | resolved (kept distinct from deliveryStage!)
	ContextVersion int       `json:"contextVersion,omitempty"`
	BaseBranch     string    `json:"baseBranch,omitempty"`
	HeadCommitSHA  string    `json:"headCommitSha,omitempty"`
	AssigneeUserID int64     `json:"assigneeUserId,omitempty"`
	AssigneeName   string    `json:"assigneeName,omitempty"`
	ReviewerUserID int64     `json:"reviewerUserId,omitempty"`
	ReviewerName   string    `json:"reviewerName,omitempty"`
	SignerUserID   int64     `json:"signerUserId,omitempty"`
	SignerName     string    `json:"signerName,omitempty"`
	CreatedBy      string    `json:"createdBy,omitempty"`
	UpdatedBy      string    `json:"updatedBy,omitempty"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

type DeliveryDecisionRevision struct {
	RevisionNumber    int        `json:"revisionNumber"` // count of stance=="decision" entries (0 if none)
	DecisionEntryID   string     `json:"decisionEntryId,omitempty"`
	Summary           string     `json:"summary,omitempty"`
	AuthorName        string     `json:"authorName,omitempty"`
	DecidedAt         *time.Time `json:"decidedAt,omitempty"`
	OpenDisagreements int        `json:"openDisagreements"`
	ConsensusState    string     `json:"consensusState"` // discussing | disputed | decided | resolved
}

type ReverifyItem struct {
	Item                 string `json:"item"`
	PreviousCandidateID  string `json:"previousCandidateId"`
	PreviousVersionLabel string `json:"previousVersionLabel"`
	PreviousStatus       string `json:"previousStatus"`
	PreviousEnv          string `json:"previousEnv"`
	Reason               string `json:"reason"`
	Resolved             bool   `json:"resolved"`
}

type DeliveryCodeReviewSummary struct {
	ReviewID                string          `json:"reviewId"`
	Found                   bool            `json:"found"`
	Title                   string          `json:"title,omitempty"`
	Verdict                 string          `json:"verdict,omitempty"`
	RiskTier                string          `json:"riskTier,omitempty"`
	HeadCommit              string          `json:"headCommit,omitempty"`
	Round                   int             `json:"round,omitempty"`
	BusinessSignoffStatus   string          `json:"businessSignoffStatus,omitempty"`
	BlindSpotTotal          int             `json:"blindSpotTotal"`
	BlindSpotUnacknowledged int             `json:"blindSpotUnacknowledged"`
	BlindSpotManualVerified int             `json:"blindSpotManualVerified"`
	BlindSpotSpotChecked    int             `json:"blindSpotSpotChecked"`
	SpotCheckOnly           bool            `json:"spotCheckOnly"`
	Endorsement             string          `json:"endorsement,omitempty"`
	Warning                 string          `json:"warning,omitempty"`
	BlindSpots              []BlindSpotItem `json:"blindSpots,omitempty"`
}

type DeliveryAutoTestSummary struct {
	ID          string    `json:"id"`
	CandidateID string    `json:"candidateId"`
	CaseID      string    `json:"caseId"`
	CaseTitle   string    `json:"caseTitle,omitempty"`
	Status      string    `json:"status"` // passed | healed | failed
	Mode        string    `json:"mode,omitempty"`
	ReviewID    string    `json:"reviewId,omitempty"`
	CommitSHA   string    `json:"commitSha,omitempty"`
	DurationMs  int64     `json:"durationMs,omitempty"`
	FinishedAt  time.Time `json:"finishedAt,omitempty"`
}

type DeliveryCandidateView struct {
	DeliveryCandidate
	IsCurrent      bool                       `json:"isCurrent"`
	Stale          bool                       `json:"stale"`
	NeedsReverify  bool                       `json:"needsReverify"`
	ReverifyReason string                     `json:"reverifyReason,omitempty"`
	ReverifyItems  []ReverifyItem             `json:"reverifyItems,omitempty"`
	NextRoundRules []CollabRuleRef            `json:"nextRoundRules,omitempty"`
	LatestStage    string                     `json:"latestStage,omitempty"` // "" | tech_ready | business_accepted | returned
	Receipts       []AcceptanceReceipt        `json:"receipts"`
	CodeReview     *DeliveryCodeReviewSummary `json:"codeReview,omitempty"`
	AutoTestRuns   []DeliveryAutoTestSummary  `json:"autoTestRuns"`
}

// DeliveryFormalReviewSummary summarizes the designated reviewer's conclusion on
// the current delivery candidate. Shared by server and Companion proxy.
type DeliveryFormalReviewSummary struct {
	ID             string    `json:"id,omitempty"`
	CandidateID    string    `json:"candidateId,omitempty"`
	VersionLabel   string    `json:"versionLabel,omitempty"`
	Round          int       `json:"round,omitempty"`
	Status         string    `json:"status"` // pending | approved | returned | invalidated
	ReviewerUserID int64     `json:"reviewerUserId,omitempty"`
	ReviewerName   string    `json:"reviewerName,omitempty"`
	Note           string    `json:"note,omitempty"`
	FileDigest     string    `json:"fileDigest,omitempty"`
	Valid          bool      `json:"valid"`
	InvalidReason  string    `json:"invalidReason,omitempty"`
	ReviewedAt     time.Time `json:"reviewedAt,omitempty"`
	Required       bool      `json:"required"`
}

type UnifiedDeliverySheet struct {
	Topic              DeliveryTopicSummary         `json:"topic"`
	DecisionRevision   DeliveryDecisionRevision     `json:"decisionRevision"`
	DeliveryStage      string                       `json:"deliveryStage"` // not_started | in_verification | awaiting_target_env | needs_reverify | returned | tech_ready | business_accepted
	CurrentCandidateID string                       `json:"currentCandidateId,omitempty"`
	CurrentCandidate   *DeliveryCandidateView       `json:"currentCandidate,omitempty"`
	Candidates         []DeliveryCandidateView      `json:"candidates"`         // chronological V1..Vn with preserved old evidence
	AcceptanceReceipts []AcceptanceReceipt          `json:"acceptanceReceipts"` // full append-only receipt log across all candidates
	LinkedCodeReview   *DeliveryCodeReviewSummary   `json:"linkedCodeReview,omitempty"`
	LinkedAutoTestRuns []DeliveryAutoTestSummary    `json:"linkedAutoTestRuns"` // deduplicated by run.ID, strictly bound to candidates
	FormalReview       *DeliveryFormalReviewSummary `json:"formalReview,omitempty"`
	ViewerUserID       int64                        `json:"viewerUserId,omitempty"`
	ViewerName         string                       `json:"viewerName,omitempty"`
	NextOwner          string                       `json:"nextOwner,omitempty"`
	NextGap            string                       `json:"nextGap"` // deterministic 1-line summary e.g. "样例已绿 · 待客户内网验证 · 责任人：林夏"
	GeneratedAt        time.Time                    `json:"generatedAt"`
}
