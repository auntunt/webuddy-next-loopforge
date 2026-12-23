package httpapi

import (
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"agentflow/internal/domain"

	"github.com/gin-gonic/gin"
)

// CollabArtifactTablePreview represents structured preview data for tabular
// deliverables (CSV/TSV) so homepage cards and issue drawers display real rows
// without hardcoding filenames or column names.
type CollabArtifactTablePreview struct {
	Headers   []string   `json:"headers"`
	Rows      [][]string `json:"rows"`
	TotalRows int        `json:"totalRows"`
	Truncated bool       `json:"truncated"`
}

// CollabArtifactDiff summarizes concrete row/line differences between two
// consecutive candidate versions (e.g. V1 -> V2).
type CollabArtifactDiff struct {
	PrevVersionLabel string   `json:"prevVersionLabel"`
	CurVersionLabel  string   `json:"curVersionLabel"`
	PrevRowCount     int      `json:"prevRowCount"`
	CurRowCount      int      `json:"curRowCount"`
	RemovedValues    []string `json:"removedValues,omitempty"`
	AddedValues      []string `json:"addedValues,omitempty"`
	OrderPreserved   bool     `json:"orderPreserved"`
	Summary          string   `json:"summary"`
}

// CollabArtifactView is the unified read model for one deliverable file.
type CollabArtifactView struct {
	Path        string                      `json:"path"`
	FileName    string                      `json:"fileName"`
	Change      string                      `json:"change,omitempty"`
	SizeBytes   int64                       `json:"sizeBytes,omitempty"`
	SHA256      string                      `json:"sha256,omitempty"`
	DownloadURL string                      `json:"downloadUrl,omitempty"`
	IsTable     bool                        `json:"isTable,omitempty"`
	Table       *CollabArtifactTablePreview `json:"table,omitempty"`
	PreviewText string                      `json:"previewText,omitempty"`
	Truncated   bool                        `json:"truncated,omitempty"`
	Diff        *CollabArtifactDiff         `json:"diff,omitempty"`
}

// CollabCandidateVersionView exposes downloadable history versions (V1, V2, ...).
type CollabCandidateVersionView struct {
	CandidateID        string               `json:"candidateId"`
	VersionLabel       string               `json:"versionLabel"`
	Round              int                  `json:"round,omitempty"`
	IsCurrent          bool                 `json:"isCurrent"`
	Returned           bool                 `json:"returned,omitempty"`
	Accepted           bool                 `json:"accepted,omitempty"`
	VerificationStatus string               `json:"verificationStatus,omitempty"`
	CreatedAt          time.Time            `json:"createdAt,omitempty"`
	Artifacts          []CollabArtifactView `json:"artifacts,omitempty"`
}

// CollabEnvBlock captures a structured execution-environment or CLI initialization
// failure routed strictly to the executor / device owner (never the business initiator).
type CollabEnvBlock struct {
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
	Status      string `json:"status"` // open | rechecking | resolved
	CanRecheck  bool   `json:"canRecheck,omitempty"`
	CreatedAt   string `json:"createdAt,omitempty"`
	ResolvedAt  string `json:"resolvedAt,omitempty"`
}

// CollabExecutionTargetView describes where execution will run or is running.
type CollabExecutionTargetView struct {
	DeviceID           string                `json:"deviceId,omitempty"`
	DeviceName         string                `json:"deviceName,omitempty"`
	RepoID             string                `json:"repoId,omitempty"`
	RepoName           string                `json:"repoName,omitempty"`
	Branch             string                `json:"branch,omitempty"`
	Model              string                `json:"model,omitempty"`
	ExecutionMode      string                `json:"executionMode,omitempty"`      // duty_device | assignee_takeover | team_open | local_device | discussion
	ExecutionModeLabel string                `json:"executionModeLabel,omitempty"` // 值班设备代跑 | 待同事接手 | 团队待认领 | 本机执行 | 纯讨论
	DispatchStage      string                `json:"dispatchStage,omitempty"`      // not_dispatched | queued | running | env_blocked | delivered
	DispatchStageLabel string                `json:"dispatchStageLabel,omitempty"` // 未派发 | 已派发 | 待设备就绪 | 已进入模型执行 | 执行环境受阻 | 已交付
	DeviceOnline       bool                  `json:"deviceOnline"`
	CLIDetected        bool                  `json:"cliDetected"`
	ToolInitialized    bool                  `json:"toolInitialized"`
	ModelRunning       bool                  `json:"modelRunning"`
	Delivered          bool                  `json:"delivered"`
	EligibleDevices    []domain.CollabDevice `json:"eligibleDevices,omitempty"`
	AuthBoundaryNote   string                `json:"authBoundaryNote,omitempty"`
}

// CollabFormalReviewSummary aliases domain.DeliveryFormalReviewSummary so server
// responses and Companion proxy round-trips share the exact same schema.
type CollabFormalReviewSummary = domain.DeliveryFormalReviewSummary

// CollabReceiptSummary summarizes business signoff for unified page views.
type CollabReceiptSummary struct {
	CandidateID  string    `json:"candidateId,omitempty"`
	VersionLabel string    `json:"versionLabel,omitempty"`
	Stage        string    `json:"stage,omitempty"`
	AcceptedBy   string    `json:"acceptedBy,omitempty"`
	Env          string    `json:"env,omitempty"`
	Note         string    `json:"note,omitempty"`
	AcceptedAt   time.Time `json:"acceptedAt,omitempty"`
}

// CollabLateFeedbackItem represents an unadopted follow-up opinion that arrived
// after the next rework round had already started.
type CollabLateFeedbackItem struct {
	EntryID    string    `json:"entryId"`
	AuthorName string    `json:"authorName,omitempty"`
	Summary    string    `json:"summary,omitempty"`
	Body       string    `json:"body"`
	CreatedAt  time.Time `json:"createdAt,omitempty"`
}

// CollabWorkSummary is the single authoritative server-computed state shared
// across Homepage inbox, Issues list, Issue drawer, and Collab detail.
type CollabWorkSummary struct {
	IssueID          string                       `json:"issueId,omitempty"`
	IssueKey         string                       `json:"issueKey,omitempty"`
	TopicID          string                       `json:"topicId"`
	GroupSessionID   string                       `json:"groupSessionId,omitempty"`
	ProjectID        string                       `json:"projectId"`
	ProjectName      string                       `json:"projectName,omitempty"`
	Title            string                       `json:"title"`
	Description      string                       `json:"description,omitempty"`
	AcceptanceCriteria string                     `json:"acceptanceCriteria,omitempty"`
	EvidenceSummary  string                       `json:"evidenceSummary,omitempty"`
	Round            int                          `json:"round"`
	CandidateID      string                       `json:"candidateId,omitempty"`
	VersionLabel     string                       `json:"versionLabel,omitempty"`
	ContextVersion   int                          `json:"contextVersion"`
	DecisionRevision int                          `json:"decisionRevision"`
	TopicUpdatedAt   time.Time                    `json:"topicUpdatedAt,omitempty"`
	State            string                       `json:"state"` // waiting_takeover | queued_for_device | running | env_blocked | waiting_review | returned | waiting_signoff | completed | needs_reply | failed | stop_unconfirmed | executor_offline | needs_reverify | draft
	StateLabel       string                       `json:"stateLabel"`
	Headline         string                       `json:"headline"`
	PrimaryAction    string                       `json:"primaryAction,omitempty"`
	NextActor        string                       `json:"nextActor,omitempty"`
	NextActorUserID  int64                        `json:"nextActorUserId,omitempty"`
	RequestedBy      string                       `json:"requestedBy,omitempty"`
	AssigneeUserID   int64                        `json:"assigneeUserId,omitempty"`
	AssigneeName     string                       `json:"assigneeName,omitempty"`
	ReviewerUserID   int64                        `json:"reviewerUserId,omitempty"`
	ReviewerName     string                       `json:"reviewerName,omitempty"`
	SignerUserID     int64                        `json:"signerUserId,omitempty"`
	SignerName       string                       `json:"signerName,omitempty"`
	ForMe            bool                         `json:"forMe"`
	AllowedActions   []string                     `json:"allowedActions"`
	ExecutionTarget  *CollabExecutionTargetView   `json:"executionTarget,omitempty"`
	EnvBlock         *CollabEnvBlock              `json:"envBlock,omitempty"`
	RetryAttempt     int                          `json:"retryAttempt,omitempty"`
	Artifact         *CollabArtifactView          `json:"artifact,omitempty"`
	Artifacts        []CollabArtifactView         `json:"artifacts,omitempty"`
	Versions         []CollabCandidateVersionView `json:"versions,omitempty"`
	Review           *CollabFormalReviewSummary   `json:"review,omitempty"`
	Receipt          *CollabReceiptSummary        `json:"receipt,omitempty"`
	OpenQuestion     *domain.CollabBlockingQuestion `json:"openQuestion,omitempty"`
	LatestReturnNote    string                   `json:"latestReturnNote,omitempty"`
	LatestReturnBy      string                   `json:"latestReturnBy,omitempty"`
	LateFeedbackCount      int                      `json:"lateFeedbackCount,omitempty"`
	PendingLateFeedback    []CollabLateFeedbackItem `json:"pendingLateFeedback,omitempty"`
	ArtifactsIncomplete    bool                     `json:"artifactsIncomplete,omitempty"`
	UnretrievableArtifacts []string                 `json:"unretrievableArtifacts,omitempty"`
	ProgressPct            int                      `json:"progressPct"`
}

func pendingLateFeedbackEntries(
	entries []domain.CollabEntry,
	allCmds []domain.CollabCommand,
	resolved bool,
) []CollabLateFeedbackItem {
	if resolved {
		return nil
	}
	var out []CollabLateFeedbackItem
	for _, e := range entries {
		if !strings.Contains(e.MetaJSON, `"lateFeedback":true`) {
			continue
		}
		var meta map[string]any
		if json.Unmarshal([]byte(e.MetaJSON), &meta) != nil {
			continue
		}
		isLate, _ := meta["lateFeedback"].(bool)
		if !isLate {
			continue
		}
		disp, _ := meta["lateFeedbackDisposition"].(string)
		if disp == "adopted" || disp == "ignored" {
			continue
		}
		adopted := false
		for _, cm := range allCmds {
			if (cm.Kind == "continue" || cm.Kind == "start") && cm.Status != "cancelled" && cm.CreatedAt.After(e.CreatedAt) {
				adopted = true
				break
			}
		}
		if adopted {
			continue
		}
		out = append(out, CollabLateFeedbackItem{
			EntryID:    e.ID,
			AuthorName: strings.TrimSpace(e.AuthorName),
			Summary:    strings.TrimSpace(e.Summary),
			Body:       strings.TrimSpace(e.BodyMarkdown),
			CreatedAt:  e.CreatedAt,
		})
	}
	return out
}

func parseSourceIDFromDownloadURL(rawURL string) string {
	const marker = "/sources/"
	idx := strings.Index(rawURL, marker)
	if idx < 0 {
		return ""
	}
	rest := rawURL[idx+len(marker):]
	if slash := strings.Index(rest, "/"); slash > 0 {
		return rest[:slash]
	}
	return ""
}

func isTabularFileName(name string) (bool, rune) {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(name)))
	switch ext {
	case ".csv":
		return true, ','
	case ".tsv":
		return true, '\t'
	default:
		return false, 0
	}
}

func parseTabularPreview(content string, sep rune, maxRows int) (*CollabArtifactTablePreview, bool) {
	trimmed := strings.TrimSpace(strings.TrimPrefix(content, "\ufeff"))
	if trimmed == "" {
		return nil, false
	}
	r := csv.NewReader(strings.NewReader(trimmed))
	r.Comma = sep
	r.FieldsPerRecord = -1
	records, err := r.ReadAll()
	if err != nil || len(records) == 0 {
		return nil, false
	}
	headers := records[0]
	dataRows := records[1:]
	total := len(dataRows)
	truncated := false
	shown := dataRows
	if maxRows > 0 && len(shown) > maxRows {
		shown = shown[:maxRows]
		truncated = true
	}
	return &CollabArtifactTablePreview{
		Headers:   headers,
		Rows:      shown,
		TotalRows: total,
		Truncated: truncated,
	}, true
}

func computeTabularDiff(prevVer, curVer string, prevTable, curTable *CollabArtifactTablePreview) *CollabArtifactDiff {
	if prevTable == nil || curTable == nil {
		return nil
	}
	rowKey := func(row []string) string {
		if len(row) == 0 {
			return ""
		}
		if len(row) == 1 {
			return strings.TrimSpace(row[0])
		}
		parts := make([]string, len(row))
		for i, cell := range row {
			parts[i] = strings.TrimSpace(cell)
		}
		return strings.Join(parts, " | ")
	}
	prevKeys := make([]string, 0, len(prevTable.Rows))
	prevCounts := map[string]int{}
	for _, row := range prevTable.Rows {
		k := rowKey(row)
		prevKeys = append(prevKeys, k)
		prevCounts[k]++
	}
	curKeys := make([]string, 0, len(curTable.Rows))
	curCounts := map[string]int{}
	for _, row := range curTable.Rows {
		k := rowKey(row)
		curKeys = append(curKeys, k)
		curCounts[k]++
	}
	var removed, added []string
	remCounts := make(map[string]int, len(curCounts))
	for k, n := range curCounts {
		remCounts[k] = n
	}
	for _, k := range prevKeys {
		if remCounts[k] > 0 {
			remCounts[k]--
		} else if k != "" {
			removed = append(removed, k)
		}
	}
	prevLeft := make(map[string]int, len(prevCounts))
	for k, n := range prevCounts {
		prevLeft[k] = n
	}
	for _, k := range curKeys {
		if prevLeft[k] > 0 {
			prevLeft[k]--
		} else if k != "" {
			added = append(added, k)
		}
	}
	// Check whether the remaining common keys preserved relative order.
	orderPreserved := true
	prevPos := 0
	for _, ck := range curKeys {
		if prevCounts[ck] == 0 {
			continue
		}
		found := false
		for prevPos < len(prevKeys) {
			if prevKeys[prevPos] == ck {
				prevPos++
				found = true
				break
			}
			prevPos++
		}
		if !found {
			orderPreserved = false
			break
		}
	}

	var parts []string
	parts = append(parts, fmt.Sprintf("%d 笔变 %d 笔", prevTable.TotalRows, curTable.TotalRows))
	if len(removed) > 0 {
		shown := removed
		suffix := ""
		if len(shown) > 3 {
			shown = shown[:3]
			suffix = fmt.Sprintf(" 等 %d 项", len(removed))
		}
		parts = append(parts, "已移除 "+strings.Join(shown, "、")+suffix)
	}
	if len(added) > 0 {
		shown := added
		suffix := ""
		if len(shown) > 3 {
			shown = shown[:3]
			suffix = fmt.Sprintf(" 等 %d 项", len(added))
		}
		parts = append(parts, "新增 "+strings.Join(shown, "、")+suffix)
	}
	if len(removed) == 0 && len(added) == 0 && prevTable.TotalRows == curTable.TotalRows {
		parts = append(parts, "行数未变")
	}
	return &CollabArtifactDiff{
		PrevVersionLabel: prevVer,
		CurVersionLabel:  curVer,
		PrevRowCount:     prevTable.TotalRows,
		CurRowCount:      curTable.TotalRows,
		RemovedValues:    removed,
		AddedValues:      added,
		OrderPreserved:   orderPreserved,
		Summary:          strings.Join(parts, "，"),
	}
}

func (h *collabHandlers) buildCandidateArtifacts(topicID string, cand domain.DeliveryCandidate, sourceByID map[string]domain.CollabSource) []CollabArtifactView {
	const maxInlineRows = 50
	out := make([]CollabArtifactView, 0, len(cand.Artifacts))
	for _, a := range cand.Artifacts {
		if a.Change == "deleted" || strings.TrimSpace(a.Path) == "" {
			continue
		}
		view := CollabArtifactView{
			Path:        a.Path,
			FileName:    filepath.Base(a.Path),
			Change:      a.Change,
			SizeBytes:   a.SizeBytes,
			DownloadURL: strings.TrimSpace(a.URL),
		}
		var rawText string
		var fullSize int64 = a.SizeBytes
		if sid := parseSourceIDFromDownloadURL(a.URL); sid != "" {
			if src, ok := sourceByID[sid]; ok {
				view.SHA256 = src.SHA256
				if src.SizeBytes > 0 {
					view.SizeBytes = src.SizeBytes
					fullSize = src.SizeBytes
				}
				if src.StoragePath != "" {
					if data, err := os.ReadFile(src.StoragePath); err == nil {
						if view.SHA256 == "" {
							sum := sha256.Sum256(data)
							view.SHA256 = hex.EncodeToString(sum[:])
						}
						view.SizeBytes = int64(len(data))
						fullSize = int64(len(data))
						if len(data) <= 256*1024 {
							rawText = string(data)
						} else {
							rawText = string(data[:64*1024])
							view.Truncated = true
						}
					}
				}
			}
		}
		if rawText == "" && strings.TrimSpace(a.Preview) != "" {
			rawText = a.Preview
			if view.SHA256 == "" {
				sum := sha256.Sum256([]byte(rawText))
				view.SHA256 = hex.EncodeToString(sum[:])
			}
		}
		if isTab, sep := isTabularFileName(view.FileName); isTab && rawText != "" {
			if tbl, ok := parseTabularPreview(rawText, sep, maxInlineRows); ok {
				view.IsTable = true
				view.Table = tbl
				view.Truncated = view.Truncated || tbl.Truncated
			}
		}
		if !view.IsTable && rawText != "" {
			runes := []rune(rawText)
			if len(runes) > 1200 {
				view.PreviewText = string(runes[:1200]) + "\n…（内容较长，请下载原件查看完整内容）"
				view.Truncated = true
			} else {
				view.PreviewText = rawText
			}
		}
		if fullSize > 256*1024 {
			view.Truncated = true
		}
		out = append(out, view)
	}
	return out
}

func candidateArtifactsDigest(artifacts []CollabArtifactView, cand domain.DeliveryCandidate) string {
	var parts []string
	for _, a := range artifacts {
		parts = append(parts, a.Path+":"+a.SHA256+":"+fmt.Sprintf("%d", a.SizeBytes))
	}
	if len(parts) == 0 {
		parts = append(parts, cand.ID, cand.CommitOrRef, cand.HeadCommit)
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(sum[:])
}

// buildCollabWorkSummary computes the single authoritative collaboration state
// for a topic, parameterized by the current viewer (may be nil for read-only
// server projections). Used by homepage inbox, issues list, issue drawer, and
// collab detail so all views always agree.
func (h *collabHandlers) buildCollabWorkSummary(
	c *gin.Context,
	t domain.CollabTopic,
	entries []domain.CollabEntry,
	sources []domain.CollabSource,
	sheet domain.UnifiedDeliverySheet,
) CollabWorkSummary {
	actorUID := int64(0)
	actorName := ""
	actorLogin := ""
	isAdmin := !authRequired()
	canWrite := !authRequired()
	if c != nil {
		actorUID = h.actorUserID(c)
		actorName = strings.TrimSpace(h.actor(c))
		if u, ok := h.requestUser(c.Request, true); ok && u != nil {
			actorLogin = strings.TrimSpace(u.LoginName)
		}
		isAdmin = h.isPlatformAdmin(c.Request)
		canWrite = !authRequired() || t.ProjectID == "" || h.projectWriterAllowed(c, t.ProjectID, actorUID)
	}
	matchesActor := func(uid int64, name string) bool {
		if c == nil {
			return false
		}
		if uid > 0 && actorUID > 0 {
			return uid == actorUID
		}
		n := strings.TrimSpace(name)
		if n == "" {
			return false
		}
		return (actorName != "" && strings.EqualFold(n, actorName)) || (actorLogin != "" && strings.EqualFold(n, actorLogin))
	}

	var proj domain.Project
	hasProj := false
	if t.ProjectID != "" {
		proj, hasProj = h.repo.Project(t.ProjectID)
	}
	isOwnerOrAdmin := !authRequired() || isAdmin || (hasProj && proj.OwnerID > 0 && proj.OwnerID == actorUID)

	issueKey := ""
	if li := h.linkedIssueSummary(t); li != nil {
		issueKey = li.Key
	}

	repoName := ""
	branch := strings.TrimSpace(t.BaseBranch)
	if t.RepositoryID != "" {
		if rObj, ok := h.repo.Repository(t.RepositoryID); ok {
			repoName = rObj.Name
			if branch == "" {
				branch = rObj.DefaultBranch
			}
		}
	}

	signerUID := t.SignerUserID
	designatedSignerName := strings.TrimSpace(t.SignerName)
	if designatedSignerName == "" && signerUID > 0 {
		designatedSignerName = h.lookupUserDisplayName(signerUID)
	}
	signerName := designatedSignerName
	if signerName == "" && t.Status != "resolved" {
		signerName = nonEmptyStr(t.CreatedBy, t.UpdatedBy)
	}
	reviewerUID := t.ReviewerUserID
	reviewerName := strings.TrimSpace(t.ReviewerName)
	if reviewerName == "" && reviewerUID > 0 {
		reviewerName = h.lookupUserDisplayName(reviewerUID)
	}
	assigneeUID := t.AssigneeUserID
	assigneeName := strings.TrimSpace(t.AssigneeName)
	if assigneeName == "" && assigneeUID > 0 {
		assigneeName = h.lookupUserDisplayName(assigneeUID)
	}

	sourceByID := make(map[string]domain.CollabSource, len(sources))
	for _, src := range sources {
		sourceByID[src.ID] = src
	}

	// Build downloadable version list & structured artifacts with V(n-1)->Vn diff.
	versions := make([]CollabCandidateVersionView, 0, len(sheet.Candidates))
	var currentArtifacts []CollabArtifactView
	var prevPrimaryTable *CollabArtifactTablePreview
	prevVerLabel := ""
	for _, cv := range sheet.Candidates {
		arts := h.buildCandidateArtifacts(t.ID, cv.DeliveryCandidate, sourceByID)
		returned := cv.LatestStage == domain.AcceptanceStageReturned
		accepted := cv.LatestStage == domain.AcceptanceStageBusinessAccepted
		if len(arts) > 0 && arts[0].IsTable && arts[0].Table != nil {
			if prevPrimaryTable != nil && prevVerLabel != "" {
				arts[0].Diff = computeTabularDiff(prevVerLabel, cv.VersionLabel, prevPrimaryTable, arts[0].Table)
			}
			prevPrimaryTable = arts[0].Table
			prevVerLabel = cv.VersionLabel
		}
		versions = append(versions, CollabCandidateVersionView{
			CandidateID:        cv.ID,
			VersionLabel:       cv.VersionLabel,
			Round:              cv.Round,
			IsCurrent:          cv.IsCurrent,
			Returned:           returned,
			Accepted:           accepted,
			VerificationStatus: cv.VerificationStatus,
			CreatedAt:          cv.CreatedAt,
			Artifacts:          arts,
		})
		if cv.IsCurrent {
			currentArtifacts = arts
		}
	}

	var primaryArt *CollabArtifactView
	if len(currentArtifacts) > 0 {
		cp := currentArtifacts[0]
		primaryArt = &cp
	}

	latestRun, hasRun, _ := h.repo.LatestCollabDispatchRun(t.ID)
	rawCmds, _ := h.repo.ListPendingCollabCommandsForTopics([]string{t.ID})
	cmds := make([]domain.CollabCommand, 0, len(rawCmds))
	hasPendingReply := false
	for _, cm := range rawCmds {
		if cm.Kind != "cancel" {
			cmds = append(cmds, cm)
			if cm.Kind == "reply" {
				hasPendingReply = true
			}
		}
	}
	trEntry, latestTR := latestTakeoverRequest(entries)
	var openTR *collabTakeoverRequest
	if isOpenTakeoverActive(trEntry, latestTR, latestRun, hasRun) {
		openTR = latestTR
	}
	if assigneeName == "" && latestTR != nil {
		assigneeName = latestTR.AssigneeName
		assigneeUID = latestTR.AssigneeUserID
	}

	// Execution target preview (respects strict device ownership/authorization).
	activeTool := strings.TrimSpace(t.ExecutorTool)
	if activeTool == "" && hasRun {
		activeTool = strings.TrimSpace(latestRun.BuilderModel)
	}
	execTarget := &CollabExecutionTargetView{
		RepoID:           t.RepositoryID,
		RepoName:         repoName,
		Branch:           branch,
		Model:            activeTool,
		AuthBoundaryNote: "本任务退回后沿用本机，可暂停",
	}
	var boundExecDev domain.CollabDevice
	hasBoundExecDev := false
	if t.ExecutorDeviceID != "" {
		execTarget.DeviceID = t.ExecutorDeviceID
		execTarget.DeviceName = t.ExecutorDeviceName
		if ed, ok, _ := h.repo.GetCollabDevice(t.ExecutorDeviceID); ok {
			boundExecDev = ed
			hasBoundExecDev = true
			execTarget.DeviceOnline = ed.Status == "online"
			execTarget.DeviceName = nonEmptyStr(execTarget.DeviceName, ed.Name)
			if len(ed.Tools) > 0 {
				execTarget.CLIDetected = activeTool == "" || deviceSupportsTool(ed, activeTool)
			}
		}
	} else if c != nil && openTR != nil && canActOnTakeover(actorUID, isOwnerOrAdmin, openTR) {
		reqTool := ""
		if openTR.ToolExplicit {
			reqTool = openTR.RequestedTool
		}
		ownCap, _, otherOnline := h.eligibleDispatchDevices(c, t, reqTool)
		if len(ownCap) > 0 {
			execTarget.EligibleDevices = ownCap
			if len(ownCap) == 1 {
				execTarget.DeviceID = ownCap[0].ID
				execTarget.DeviceName = ownCap[0].Name
				execTarget.DeviceOnline = true
			}
		} else if len(otherOnline) > 0 {
			execTarget.EligibleDevices = otherOnline
		}
	} else if openTR != nil && openTR.AssigneeUserID > 0 {
		// Show only friendly device name (no device ID / no invocation capability) for requester visibility.
		if allDevs, err := h.repo.ListCollabDevices(); err == nil {
			for _, d := range allDevs {
				if d.OwnerUserID == openTR.AssigneeUserID && d.Status == "online" {
					execTarget.DeviceName = d.Name
					execTarget.DeviceOnline = true
					break
				}
			}
		}
	}

	// Latest return note & actor on current/recent returned candidate.
	latestReturnNote := ""
	latestReturnBy := ""
	var latestReturnAt time.Time
	for i := len(sheet.AcceptanceReceipts) - 1; i >= 0; i-- {
		rec := sheet.AcceptanceReceipts[i]
		if rec.Stage == domain.AcceptanceStageReturned {
			latestReturnNote = strings.TrimSpace(rec.Note)
			latestReturnBy = strings.TrimSpace(rec.ActorName)
			latestReturnAt = rec.CreatedAt
			break
		}
	}

	// Latest business acceptance receipt.
	var receiptSummary *CollabReceiptSummary
	if sheet.CurrentCandidate != nil {
		for i := len(sheet.CurrentCandidate.Receipts) - 1; i >= 0; i-- {
			rec := sheet.CurrentCandidate.Receipts[i]
			if rec.Stage == domain.AcceptanceStageBusinessAccepted {
				receiptSummary = &CollabReceiptSummary{
					CandidateID:  rec.CandidateID,
					VersionLabel: sheet.CurrentCandidate.VersionLabel,
					Stage:        rec.Stage,
					AcceptedBy:   nonEmptyStr(rec.ActorName, rec.RecordedBy),
					Env:          rec.Env,
					Note:         rec.Note,
					AcceptedAt:   rec.CreatedAt,
				}
				break
			}
		}
	}

	// Formal review evaluation (enabled when topic specifies reviewerUserId > 0).
	var reviewSummary *CollabFormalReviewSummary
	if reviewerUID > 0 {
		reviewSummary = h.evaluateCurrentFormalReview(t, entries, sheet.CurrentCandidate, currentArtifacts)
	}

	// Blocking question & environment-block checks.
	activeEnvBlock := extractLatestEnvBlock(entries, max(t.ActiveRound, latestRun.Round))
	if activeEnvBlock != nil && activeEnvBlock.Status == "open" {
		if activeEnvBlock.OwnerName == "" {
			activeEnvBlock.OwnerName = nonEmptyStr(assigneeName, execTarget.DeviceName)
		}
		if activeEnvBlock.OwnerUserID == 0 {
			activeEnvBlock.OwnerUserID = assigneeUID
		}
	}
	questions := extractBlockingQuestionsForRound(entries, t.ActiveRound)
	var openQ *domain.CollabBlockingQuestion
	if !(hasRun && strings.EqualFold(strings.TrimSpace(latestRun.Status), "cancelled")) {
		for i := len(questions) - 1; i >= 0; i-- {
			if questions[i].Status == "open" {
				cp := questions[i]
				openQ = &cp
				break
			}
		}
	}

	// Stop unconfirmed / offline switch checks.
	stopState, stopReason := "", ""
	if hasRun && (latestRun.Status == "stopping_old_device" || latestRun.Status == "stop_unconfirmed") {
		allCmds := listHandoffStateCommands(h.repo, t.ID)
		stopState, stopReason, _ = computeHandoffStopState(h.repo, latestRun, allCmds)
	}
	execDevID := strings.TrimSpace(t.ExecutorDeviceID)
	execDevName := strings.TrimSpace(t.ExecutorDeviceName)
	if execDevID == "" && hasRun && strings.TrimSpace(latestRun.TargetDevice) != "" {
		execDevID = strings.TrimSpace(latestRun.TargetDevice)
		execDevName = nonEmptyStr(execDevName, latestRun.TargetDeviceName)
	}
	execOffline := false
	if execDevID != "" {
		if ed, ok, _ := h.repo.GetCollabDevice(execDevID); ok && ed.Status != "online" {
			execOffline = true
			execDevName = nonEmptyStr(execDevName, ed.Name)
		}
	}
	execOfflineSwitchable := false
	if c != nil && execOffline && canWrite && (len(cmds) > 0 || (hasRun && (latestRun.Status == "queued" || latestRun.Status == "queued_for_device" || latestRun.Status == "running" || latestRun.Status == "verifying"))) {
		activeTool := strings.TrimSpace(t.ExecutorTool)
		if activeTool == "" && hasRun {
			activeTool = strings.TrimSpace(latestRun.BuilderModel)
		}
		ownCap, _, othCap := h.eligibleDispatchDevices(c, t, activeTool)
		for _, d := range ownCap {
			if d.ID != "" && d.ID != execDevID {
				execOfflineSwitchable = true
				break
			}
		}
		if !execOfflineSwitchable {
			for _, d := range othCap {
				if d.ID != "" && d.ID != execDevID {
					execOfflineSwitchable = true
					break
				}
			}
		}
	}

	s := CollabWorkSummary{
		IssueID:            t.LinkedIssueID,
		IssueKey:           issueKey,
		TopicID:            t.ID,
		ProjectID:          t.ProjectID,
		ProjectName:        nonEmptyStr(proj.Name, t.ProjectID),
		Title:              t.Title,
		Description:        t.DocMarkdown,
		AcceptanceCriteria: strings.TrimSpace(t.AcceptanceCriteria),
		Round:              max(t.ActiveRound, latestRun.Round),
		RetryAttempt:       latestRun.Attempt,
		ContextVersion:     max(1, t.ContextVersion),
		DecisionRevision:   sheet.DecisionRevision.RevisionNumber,
		TopicUpdatedAt:     t.UpdatedAt,
		RequestedBy:        nonEmptyStr(t.CreatedBy, t.UpdatedBy),
		AssigneeUserID:     assigneeUID,
		AssigneeName:       assigneeName,
		ReviewerUserID:     reviewerUID,
		ReviewerName:       reviewerName,
		SignerUserID:       signerUID,
		SignerName:         signerName,
		AllowedActions:     []string{},
		ExecutionTarget:    execTarget,
		Artifact:           primaryArt,
		Artifacts:          currentArtifacts,
		Versions:           versions,
		Review:             reviewSummary,
		Receipt:            receiptSummary,
		OpenQuestion:       openQ,
		LatestReturnNote:   latestReturnNote,
		LatestReturnBy:     latestReturnBy,
	}
	if openTR != nil && strings.TrimSpace(openTR.RequestedBy) != "" {
		s.RequestedBy = openTR.RequestedBy
	}
	if sheet.CurrentCandidate != nil {
		s.CandidateID = sheet.CurrentCandidate.ID
		s.VersionLabel = sheet.CurrentCandidate.VersionLabel
		s.EvidenceSummary = strings.TrimSpace(sheet.CurrentCandidate.EvidenceSummary)
	}
	hasDownloadable := false
	for _, v := range versions {
		for _, a := range v.Artifacts {
			if a.DownloadURL != "" {
				hasDownloadable = true
				break
			}
		}
	}

	topicResolved := t.Status == "resolved" || (sheet.CurrentCandidate != nil && sheet.CurrentCandidate.LatestStage == domain.AcceptanceStageBusinessAccepted && sheet.DeliveryStage != "awaiting_target_env")
	allTopicCmds, _ := h.repo.ListCollabCommands(t.ID, 50)
	pendingLate := pendingLateFeedbackEntries(entries, allTopicCmds, topicResolved)
	s.PendingLateFeedback = pendingLate
	s.LateFeedbackCount = len(pendingLate)
	artifactsIncomplete := sheet.CurrentCandidate != nil &&
		sheet.CurrentCandidate.SourceKind == "loop_verified" &&
		!sheet.CurrentCandidate.ArtifactsComplete &&
		(sheet.CurrentCandidate.ArtifactsOmittedCount > 0 || len(sheet.CurrentCandidate.RemoteDependencies) > 0 || len(sheet.CurrentCandidate.UnretrievableArtifacts) > 0)
	var liveMissingDeps []string
	if !artifactsIncomplete && sheet.CurrentCandidate != nil && sheet.CurrentCandidate.SourceKind == "loop_verified" {
		if missingDeps, withdrawn := verifyCandidateRemoteDependencies(h.repo, t, sheet.CurrentCandidate.DeliveryCandidate); withdrawn {
			artifactsIncomplete = true
			liveMissingDeps = missingDeps
		}
	}
	if artifactsIncomplete {
		s.ArtifactsIncomplete = true
		missingPaths := append([]string(nil), liveMissingDeps...)
		if len(missingPaths) == 0 {
			missingPaths = appendUniqueFold(missingPaths, sheet.CurrentCandidate.UnretrievableArtifacts...)
		}
		if len(missingPaths) == 0 {
			missingPaths = appendUniqueFold(missingPaths, candidateRemoteDependentPaths(sheet.CurrentCandidate.DeliveryCandidate)...)
		}
		if len(missingPaths) > 0 {
			s.UnretrievableArtifacts = append([]string(nil), missingPaths...)
		}
		if strings.Contains(s.EvidenceSummary, "可按精确提交通过 Git 获取") || strings.Contains(s.EvidenceSummary, "验证证据齐全") || len(liveMissingDeps) > 0 {
			candCopy := sheet.CurrentCandidate.DeliveryCandidate
			if len(missingPaths) > 0 {
				candCopy.UnretrievableArtifacts = missingPaths
			}
			s.EvidenceSummary = refreshWithdrawnEvidenceSummary(candCopy)
		}
	}

	// Populate separated execution mode & dispatch stage telemetry so UI never
	// conflates device online / CLI detected / tool initialized / model running / delivered.
	isDutyDevice := hasBoundExecDev && boundExecDev.OwnerUserID == 0
	switch {
	case isDutyDevice:
		execTarget.ExecutionMode = "duty_device"
		if assigneeName != "" {
			execTarget.ExecutionModeLabel = fmt.Sprintf("值班设备代跑（负责人：%s）", assigneeName)
		} else {
			execTarget.ExecutionModeLabel = "值班设备代跑"
		}
	case openTR != nil && openTR.AssigneeUserID > 0:
		execTarget.ExecutionMode = "assignee_takeover"
		execTarget.ExecutionModeLabel = fmt.Sprintf("等待 %s 接手", nonEmptyStr(assigneeName, openTR.AssigneeName))
	case openTR != nil:
		execTarget.ExecutionMode = "team_open"
		execTarget.ExecutionModeLabel = "团队待认领"
	case t.ExecutorDeviceID != "":
		execTarget.ExecutionMode = "local_device"
		execTarget.ExecutionModeLabel = fmt.Sprintf("%s 执行", nonEmptyStr(assigneeName, nonEmptyStr(execDevName, "执行设备")))
	default:
		execTarget.ExecutionMode = "discussion"
		execTarget.ExecutionModeLabel = "纯讨论"
	}

	envBlockedActive := (activeEnvBlock != nil && activeEnvBlock.Status == "open") ||
		(hasRun && strings.EqualFold(strings.TrimSpace(latestRun.Status), "env_blocked"))
	if envBlockedActive && activeEnvBlock != nil && activeEnvBlock.ErrorClass == "cli_missing" {
		execTarget.CLIDetected = false
	}
	execTarget.Delivered = sheet.CurrentCandidate != nil
	switch {
	case envBlockedActive:
		execTarget.ToolInitialized = false
		execTarget.ModelRunning = false
		execTarget.DispatchStage = "env_blocked"
		execTarget.DispatchStageLabel = "执行环境受阻"
	case execTarget.Delivered:
		execTarget.ToolInitialized = true
		execTarget.ModelRunning = false
		execTarget.DispatchStage = "delivered"
		execTarget.DispatchStageLabel = "已交付"
	case hasRun && (latestRun.Status == "running" || latestRun.Status == "verifying"):
		execTarget.ToolInitialized = true
		execTarget.ModelRunning = true
		execTarget.DispatchStage = "running"
		execTarget.DispatchStageLabel = "已进入模型执行"
	case len(cmds) > 0 || (hasRun && (latestRun.Status == "queued" || latestRun.Status == "queued_for_device")):
		execTarget.ToolInitialized = false
		execTarget.ModelRunning = false
		execTarget.DispatchStage = "queued"
		if execOffline {
			execTarget.DispatchStageLabel = "待设备就绪"
		} else {
			execTarget.DispatchStageLabel = "已派发"
		}
	case hasRun && latestRun.Status == "waiting_human":
		execTarget.ToolInitialized = true
		execTarget.ModelRunning = false
		execTarget.DispatchStage = "waiting_human"
		execTarget.DispatchStageLabel = "待确认"
	default:
		execTarget.ToolInitialized = false
		execTarget.ModelRunning = false
		execTarget.DispatchStage = "not_dispatched"
		execTarget.DispatchStageLabel = "未派发"
	}

	// Canonical state machine — produces ONE unambiguous state for the current round.
	candReady := sheet.CurrentCandidate != nil &&
		sheet.CurrentCandidate.LatestStage != domain.AcceptanceStageReturned &&
		(sheet.CurrentCandidate.LatestStage != domain.AcceptanceStageBusinessAccepted || sheet.DeliveryStage == "awaiting_target_env") &&
		sheet.CurrentCandidate.VerificationStatus != domain.VerificationFailed &&
		!(sheet.CurrentCandidate.SourceKind == "loop_verified" && !sheet.CurrentCandidate.EvidenceComplete) &&
		!sheet.CurrentCandidate.Stale && !sheet.CurrentCandidate.NeedsReverify

	// Guard: if a newer round is actively running or queued (e.g., after return/rework),
	// an older candidate must NOT be surfaced as waiting_review/waiting_signoff.
	activeRunNewerThanCand := (len(cmds) > 0) ||
		(hasRun && isActiveCollabRun(latestRun.Status) &&
			(sheet.CurrentCandidate == nil || latestRun.Round > sheet.CurrentCandidate.Round || latestRun.CandidateID != sheet.CurrentCandidate.ID))

	switch {
	case t.Status == "resolved" || (sheet.CurrentCandidate != nil && sheet.CurrentCandidate.LatestStage == domain.AcceptanceStageBusinessAccepted && sheet.DeliveryStage != "awaiting_target_env"):
		s.State = "completed"
		acceptedBy := receiptSummaryName(receiptSummary)
		verLbl := nonEmptyStr(s.VersionLabel, "结果")
		rowInfo := ""
		if primaryArt != nil && primaryArt.IsTable && primaryArt.Table != nil {
			rowInfo = fmt.Sprintf(" · %d 笔", primaryArt.Table.TotalRows)
		}
		if acceptedBy != "" {
			s.StateLabel = "已完成"
			s.ProgressPct = 100
			s.Headline = fmt.Sprintf("%s已签收 %s%s", acceptedBy, verLbl, rowInfo)
		} else {
			// Topic was closed directly via status="resolved" with NO formal acceptance receipt:
			// NEVER fabricate "<creator>已签收" or attribute signoff to someone who never signed!
			closedBy := nonEmptyStr(strings.TrimSpace(t.UpdatedBy), "协作者")
			s.StateLabel = "已关闭（未验收）"
			if sheet.CurrentCandidate != nil {
				s.ProgressPct = 80
			} else {
				s.ProgressPct = 0
			}
			s.Headline = fmt.Sprintf("%s已直接关闭（未经正式签收）", closedBy)
		}
		s.PrimaryAction = "下载结果"
		if hasDownloadable {
			s.AllowedActions = append(s.AllowedActions, "download")
		}

	case hasRun && (latestRun.Status == "stop_unconfirmed" || (latestRun.Status == "stopping_old_device" && stopState == "stop_unconfirmed")):
		s.State = "stop_unconfirmed"
		s.StateLabel = "待确认停止"
		s.ProgressPct = 50
		s.Headline = nonEmptyStr(stopReason, "原设备未确认停止，请核对旧端产物后再决定是否强制接管")
		s.PrimaryAction = "查看并确认接管"
		s.NextActor = nonEmptyStr(latestRun.CreatedBy, signerName)
		s.ForMe = canWrite && (isOwnerOrAdmin || matchesActor(0, latestRun.CreatedBy) || matchesActor(0, t.CreatedBy))

	case envBlockedActive:
		s.State = "env_blocked"
		s.StateLabel = "执行环境受阻"
		s.ProgressPct = 20
		blk := CollabEnvBlock{
			Round:       s.Round,
			Attempt:     latestRun.Attempt,
			Reason:      "env_blocked",
			Summary:     nonEmptyStr(latestRun.LastError, "执行环境暂时无法启动任务，请检查本机环境后继续"),
			DeviceID:    execDevID,
			DeviceName:  execDevName,
			Tool:        activeTool,
			OwnerUserID: assigneeUID,
			OwnerName:   nonEmptyStr(assigneeName, execDevName),
			Status:      "open",
		}
		if activeEnvBlock != nil {
			blk = *activeEnvBlock
			if blk.OwnerName == "" {
				blk.OwnerName = nonEmptyStr(assigneeName, execDevName)
			}
			if blk.OwnerUserID == 0 {
				blk.OwnerUserID = assigneeUID
			}
		}
		ownerName := nonEmptyStr(blk.OwnerName, nonEmptyStr(assigneeName, "执行人"))
		ownerUID := blk.OwnerUserID
		if ownerUID == 0 {
			ownerUID = assigneeUID
		}
		isTechOwner := false
		if !authRequired() {
			isTechOwner = true
		} else if ownerUID > 0 {
			isTechOwner = actorUID == ownerUID || isOwnerOrAdmin
		} else if ownerName != "" {
			isTechOwner = matchesActor(0, ownerName) || isOwnerOrAdmin
		} else {
			isTechOwner = isOwnerOrAdmin
		}
		canRecheck := canWrite && isTechOwner
		blk.CanRecheck = canRecheck
		s.EnvBlock = &blk
		s.OpenQuestion = nil
		s.NextActor = ownerName
		s.NextActorUserID = ownerUID
		s.ForMe = canRecheck
		if canRecheck {
			s.Headline = nonEmptyStr(blk.Summary, "执行环境受阻，请修复后重新检查并继续")
			s.PrimaryAction = "重新检查并继续"
			s.AllowedActions = append(s.AllowedActions, "recheck_env")
		} else {
			s.Headline = fmt.Sprintf("%s的电脑暂时无法启动任务，等%s处理", ownerName, ownerName)
			s.PrimaryAction = "查看详情"
		}

	case openQ != nil:
		s.State = "needs_reply"
		s.StateLabel = "待答复"
		s.ProgressPct = 45
		s.Headline = openQ.Prompt
		s.PrimaryAction = "答复并继续"
		s.NextActor = nonEmptyStr(openQ.Assignee, signerName)
		s.NextActorUserID = openQ.AssigneeUserID
		forMe := false
		if !authRequired() {
			forMe = true
		} else if len(openQ.AllowedUserIDs) > 0 {
			forMe = slices.Contains(openQ.AllowedUserIDs, actorUID)
		} else if openQ.AssigneeUserID > 0 {
			forMe = openQ.AssigneeUserID == actorUID
		} else if strings.TrimSpace(openQ.Assignee) != "" {
			forMe = matchesActor(0, openQ.Assignee)
		} else {
			forMe = isOwnerOrAdmin || matchesActor(0, t.CreatedBy)
		}
		s.ForMe = canWrite && forMe
		if s.ForMe {
			s.AllowedActions = append(s.AllowedActions, "reply_question")
		}

	case candReady && !activeRunNewerThanCand && reviewerUID > 0 && (reviewSummary == nil || !reviewSummary.Valid):
		s.State = "waiting_review"
		s.StateLabel = fmt.Sprintf("待%s复核", nonEmptyStr(reviewerName, "复核人"))
		s.ProgressPct = 70
		s.NextActor = nonEmptyStr(reviewerName, "复核人")
		s.NextActorUserID = reviewerUID
		verLbl := nonEmptyStr(s.VersionLabel, "当前版本")
		isReviewer := c != nil && actorUID > 0 && actorUID == reviewerUID && h.userCanAccessProjectMember(t.ProjectID, actorUID, false)
		s.ForMe = isReviewer
		rowHint := ""
		if primaryArt != nil && primaryArt.IsTable && primaryArt.Table != nil {
			if primaryArt.Diff != nil && primaryArt.Diff.Summary != "" {
				rowHint = " · " + primaryArt.Diff.Summary
			} else {
				rowHint = fmt.Sprintf(" · %d 笔", primaryArt.Table.TotalRows)
			}
		}
		if s.ForMe {
			if artifactsIncomplete {
				s.Headline = fmt.Sprintf("%s 交付文件不完整，需退回补齐", verLbl)
				s.PrimaryAction = "退回补齐"
				s.AllowedActions = append(s.AllowedActions, "return_rework")
			} else {
				s.Headline = fmt.Sprintf("%s 待你复核%s", verLbl, rowHint)
				s.PrimaryAction = "复核通过"
				s.AllowedActions = append(s.AllowedActions, "approve_review", "return_rework")
			}
		} else {
			s.Headline = fmt.Sprintf("等 %s 复核 %s%s", s.NextActor, verLbl, rowHint)
			s.PrimaryAction = "查看结果"
		}
		if hasDownloadable {
			s.AllowedActions = append(s.AllowedActions, "download")
		}

	case candReady && !activeRunNewerThanCand:
		s.State = "waiting_signoff"
		s.StateLabel = fmt.Sprintf("待%s签收", nonEmptyStr(signerName, "签收人"))
		s.ProgressPct = 85
		s.NextActor = nonEmptyStr(signerName, "签收人")
		s.NextActorUserID = signerUID
		verLbl := nonEmptyStr(s.VersionLabel, "当前版本")
		rowHint := ""
		if primaryArt != nil && primaryArt.IsTable && primaryArt.Table != nil {
			rowHint = fmt.Sprintf(" · %d 笔", primaryArt.Table.TotalRows)
		}
		if artifactsIncomplete {
			s.Headline = fmt.Sprintf("%s 交付文件不完整，暂不能签收", verLbl)
		} else if reviewSummary != nil && reviewSummary.Valid && reviewerName != "" {
			s.Headline = fmt.Sprintf("%s已复核 %s%s", reviewerName, verLbl, rowHint)
		} else {
			gapText := sheet.NextGap
			if idx := strings.LastIndex(gapText, " · 责任人："); idx >= 0 {
				gapText = strings.TrimSpace(gapText[:idx])
			}
			gapText = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(gapText, "，可验收"), "可验收"))
			if gapText == "样例通过" {
				gapText = "样例验证通过"
			}
			if gapText != "" {
				s.Headline = fmt.Sprintf("%s 可验收 · %s", verLbl, gapText)
			} else {
				s.Headline = fmt.Sprintf("%s 可验收%s", verLbl, rowHint)
			}
		}
		isSigner := false
		if !authRequired() {
			isSigner = true
		} else if signerUID > 0 {
			isSigner = actorUID == signerUID && canWrite
		} else {
			isSigner = canWrite && (matchesActor(0, t.CreatedBy) || (hasRun && matchesActor(0, latestRun.CreatedBy)) || isOwnerOrAdmin)
		}
		s.ForMe = isSigner
		if s.ForMe {
			if artifactsIncomplete {
				s.Headline = fmt.Sprintf("%s 交付文件不完整，需退回补齐", verLbl)
				s.PrimaryAction = "退回补齐"
				s.AllowedActions = append(s.AllowedActions, "return_rework")
			} else {
				if sheet.DeliveryStage == "awaiting_target_env" && sheet.CurrentCandidate.LatestStage == domain.AcceptanceStageBusinessAccepted {
					s.PrimaryAction = "确认目标环境"
				} else if s.LateFeedbackCount > 0 {
					s.PrimaryAction = "处理补充意见并签收"
				} else {
					s.PrimaryAction = "签收 " + verLbl
				}
				s.AllowedActions = append(s.AllowedActions, "accept_delivery", "return_rework")
			}
		} else {
			s.PrimaryAction = "查看结果"
		}
		if hasDownloadable {
			s.AllowedActions = append(s.AllowedActions, "download")
		}

	case openTR != nil && !(sheet.CurrentCandidate != nil && sheet.CurrentCandidate.LatestStage == domain.AcceptanceStageReturned && (trEntry == nil || latestReturnAt.IsZero() || !trEntry.CreatedAt.After(latestReturnAt))):
		s.State = "waiting_takeover"
		s.StateLabel = "等接手"
		s.ProgressPct = 10
		s.NextActor = nonEmptyStr(openTR.AssigneeName, "同事")
		s.NextActorUserID = openTR.AssigneeUserID
		isRequester := openTR.RequestedByUserID > 0 && openTR.RequestedByUserID == actorUID
		if isRequester {
			s.ForMe = false
			s.Headline = fmt.Sprintf("等 %s 接手", s.NextActor)
			s.PrimaryAction = "查看详情"
		} else {
			s.ForMe = canWrite && (openTR.AssigneeUserID == 0 || openTR.AssigneeUserID == actorUID || isOwnerOrAdmin)
			if s.ForMe {
				s.Headline = fmt.Sprintf("%s请你接手", nonEmptyStr(openTR.RequestedBy, "同事"))
				s.PrimaryAction = "接手并开始"
				s.AllowedActions = append(s.AllowedActions, "accept_takeover")
			} else {
				s.Headline = fmt.Sprintf("%s 请求 %s 接手", nonEmptyStr(openTR.RequestedBy, "同事"), s.NextActor)
				s.PrimaryAction = "查看详情"
			}
		}

	case hasRun && latestRun.Status == "failed":
		s.State = "failed"
		s.StateLabel = "处理失败"
		s.ProgressPct = 50
		s.Headline = nonEmptyStr(latestRun.LastError, "执行失败，请检查并重试")
		s.PrimaryAction = "查看详情"
		s.NextActor = nonEmptyStr(latestRun.CreatedBy, signerName)
		s.ForMe = canWrite && (!authRequired() || matchesActor(0, latestRun.CreatedBy) || matchesActor(0, t.CreatedBy) || isOwnerOrAdmin)

	case hasRun && (latestRun.Status == "queued" || latestRun.Status == "queued_for_device") && len(cmds) == 0 && isRunOrphanedByRejection(h.repo, t.ID, latestRun.ID):
		s.State = "failed"
		s.StateLabel = "处理失败"
		s.ProgressPct = 50
		s.Headline = nonEmptyStr(latestRun.LastError, formatDeviceLabelCN(t.ExecutorDeviceName)+" 拒绝了任务，请检查并重试")
		s.PrimaryAction = "查看详情"
		s.NextActor = nonEmptyStr(latestRun.CreatedBy, signerName)
		s.ForMe = canWrite && (!authRequired() || matchesActor(0, latestRun.CreatedBy) || matchesActor(0, t.CreatedBy) || isOwnerOrAdmin)

	case execOfflineSwitchable:
		s.State = "executor_offline"
		s.StateLabel = "可换机"
		s.ProgressPct = 35
		devLabel := formatDeviceLabelCN(nonEmptyStr(execDevName, execDevID))
		if hasPendingReply {
			s.Headline = "答复已保存，原电脑离线 · 可换机"
		} else if hasRun && (latestRun.Status == "running" || latestRun.Status == "verifying") {
			s.Headline = fmt.Sprintf("%s 运行中离线 · 可换机（需确认停止）", devLabel)
		} else {
			s.Headline = fmt.Sprintf("%s 已离线 · 可换机", devLabel)
		}
		s.PrimaryAction = "切换设备"
		s.NextActor = nonEmptyStr(actorName, signerName)
		s.ForMe = true

	case sheet.CurrentCandidate != nil && sheet.CurrentCandidate.LatestStage == domain.AcceptanceStageReturned:
		s.State = "returned"
		s.ProgressPct = 40
		verLbl := nonEmptyStr(sheet.CurrentCandidate.VersionLabel, "上一版")
		hasClaimedCmd := false
		for _, cm := range cmds {
			switch strings.ToLower(strings.TrimSpace(cm.Status)) {
			case "claimed", "running", "executing":
				hasClaimedCmd = true
			}
		}
		runStatusLower := strings.ToLower(strings.TrimSpace(latestRun.Status))
		hasActiveExecutingRun := hasRun && (runStatusLower == "running" || runStatusLower == "verifying")
		hasNoExecutor := t.AssigneeUserID == 0 && strings.TrimSpace(t.AssigneeName) == "" && assigneeUID == 0 && strings.TrimSpace(t.ExecutorDeviceID) == ""

		switch {
		case hasActiveExecutingRun || hasClaimedCmd:
			s.StateLabel = "已退回 · 正在重做"
			if latestReturnBy != "" {
				s.Headline = fmt.Sprintf("%s退回 %s · 正在重做 · 你可以离开", latestReturnBy, verLbl)
			} else {
				s.Headline = fmt.Sprintf("%s 已退回，正在重做 · 你可以离开", verLbl)
			}
			s.NextActor = nonEmptyStr(assigneeName, execDevName)
			s.NextActorUserID = assigneeUID
		case hasNoExecutor:
			s.StateLabel = "已退回 · 待指派执行人"
			if latestReturnBy != "" {
				s.Headline = fmt.Sprintf("%s 已退回 %s，待指派执行人", latestReturnBy, verLbl)
			} else {
				s.Headline = fmt.Sprintf("%s 已退回，待指派执行人", verLbl)
			}
			s.NextActor = ""
			s.NextActorUserID = 0
		default:
			s.StateLabel = "已退回 · 待执行人接手"
			if latestReturnBy != "" {
				s.Headline = fmt.Sprintf("%s 已退回 %s，待执行人接手", latestReturnBy, verLbl)
			} else {
				s.Headline = fmt.Sprintf("%s 已退回，待执行人接手", verLbl)
			}
			s.NextActor = nonEmptyStr(assigneeName, execDevName)
			s.NextActorUserID = assigneeUID
		}
		if hasDownloadable {
			s.AllowedActions = append(s.AllowedActions, "download")
		}

	case len(cmds) > 0 || (hasRun && (latestRun.Status == "queued" || latestRun.Status == "queued_for_device")):
		s.State = "queued_for_device"
		if execOffline {
			s.StateLabel = "待设备就绪"
		} else {
			s.StateLabel = "已派发"
		}
		s.ProgressPct = 25
		devLabel := nonEmptyStr(formatDeviceLabelCN(nonEmptyStr(execDevName, t.ExecutorDeviceName)), "执行设备")
		if execOffline && hasPendingReply {
			s.Headline = "答复已保存，原电脑离线，等待恢复或转交其他设备"
		} else if execOffline {
			s.Headline = fmt.Sprintf("%s 暂未就绪（离线），任务已保留，等待恢复后继续", devLabel)
		} else if isDutyDevice && assigneeName != "" {
			s.Headline = fmt.Sprintf("已派发给值班设备 %s 代跑（负责人：%s · 等待接收）", devLabel, assigneeName)
		} else {
			s.Headline = fmt.Sprintf("已派发给 %s（等待接收）", devLabel)
		}
		s.NextActor = nonEmptyStr(assigneeName, execDevName)
		s.NextActorUserID = assigneeUID
		if hasDownloadable {
			s.AllowedActions = append(s.AllowedActions, "download")
		}

	case hasRun && (latestRun.Status == "running" || latestRun.Status == "verifying" || latestRun.Status == "stopping_old_device"):
		s.State = "running"
		s.StateLabel = "执行中"
		s.ProgressPct = 50
		if latestRun.Status == "stopping_old_device" {
			s.Headline = "正在停止原设备，尚未接手"
		} else {
			s.Headline = fmt.Sprintf("%s 正在处理第 %d 轮 · 你可以离开", nonEmptyStr(formatDeviceLabelCN(execDevName), nonEmptyStr(latestRun.BuilderModel, "执行端")), max(1, latestRun.Round))
		}
		s.NextActor = nonEmptyStr(assigneeName, execDevName)
		s.NextActorUserID = assigneeUID
		if hasDownloadable {
			s.AllowedActions = append(s.AllowedActions, "download")
		}

	case sheet.CurrentCandidate != nil && (sheet.CurrentCandidate.Stale || sheet.CurrentCandidate.NeedsReverify):
		s.State = "needs_reverify"
		s.StateLabel = "待复验"
		s.ProgressPct = 60
		s.Headline = nonEmptyStr(sheet.CurrentCandidate.ReverifyReason, "需求或执行目标已更新，需按新要求复验")
		s.PrimaryAction = "查看结果"
		s.NextActor = signerName
		s.ForMe = canWrite && (!authRequired() || matchesActor(0, t.CreatedBy) || isOwnerOrAdmin)

	case sheet.CurrentCandidate != nil && sheet.CurrentCandidate.SourceKind == "loop_verified" && !sheet.CurrentCandidate.EvidenceComplete:
		s.State = "failed"
		s.StateLabel = "证据待补齐"
		s.ProgressPct = 55
		s.Headline = fmt.Sprintf("%s 证据待补齐 · 缺少%s", sheet.CurrentCandidate.VersionLabel, strings.Join(missingLoopEvidence(sheet.CurrentCandidate.DeliveryCandidate), "、"))
		s.PrimaryAction = "查看结果"
		s.NextActor = signerName
		s.ForMe = canWrite && (!authRequired() || matchesActor(0, t.CreatedBy) || isOwnerOrAdmin)

	default:
		s.State = "draft"
		s.StateLabel = "待开始"
		s.ProgressPct = 5
		s.Headline = "已创建，待开始处理"
		s.NextActor = nonEmptyStr(assigneeName, signerName)
	}

	return s
}

func receiptSummaryName(r *CollabReceiptSummary) string {
	if r == nil {
		return ""
	}
	return strings.TrimSpace(r.AcceptedBy)
}

func isOpenTakeoverActive(trEntry *domain.CollabEntry, tr *collabTakeoverRequest, latestRun domain.CollabDispatchRun, hasRun bool) bool {
	if tr == nil || tr.Status != "open" {
		return false
	}
	if hasRun && isActiveCollabRun(latestRun.Status) {
		return false
	}
	if hasRun && latestRun.Status == "failed" {
		runTs := latestRun.UpdatedAt
		if runTs.IsZero() {
			runTs = latestRun.CreatedAt
		}
		if trEntry == nil || runTs.IsZero() || !trEntry.CreatedAt.After(runTs) {
			return false
		}
	}
	return true
}

// evaluateCurrentFormalReview is a placeholder hook implemented fully in PR 3's
// formal review module (collab_reviews.go); kept cleanly separated so PR 2 stays
// compilable and self-contained before PR 3 lands.
func (h *collabHandlers) evaluateCurrentFormalReview(
	t domain.CollabTopic,
	entries []domain.CollabEntry,
	curCand *domain.DeliveryCandidateView,
	artifacts []CollabArtifactView,
) *CollabFormalReviewSummary {
	return h.evaluateFormalReviewForCandidate(t, entries, curCand, artifacts)
}

// buildCollabSummariesForIssues batch-projects authoritative CollabWorkSummary
// records onto issues using collab_issue_bindings (and unambiguous exact
// linked_issue_id in the same project). Never guesses by title or merges legacy
// duplicate issues.
func (h *collabHandlers) buildCollabSummariesForIssues(c *gin.Context, issues []domain.Issue) map[string]*CollabWorkSummary {
	out := make(map[string]*CollabWorkSummary)
	if h == nil || h.repo == nil || len(issues) == 0 {
		return out
	}
	ids := make([]string, 0, len(issues))
	byIssue := make(map[string]domain.Issue, len(issues))
	for _, iss := range issues {
		if strings.TrimSpace(iss.ID) == "" {
			continue
		}
		ids = append(ids, iss.ID)
		byIssue[iss.ID] = iss
	}
	if len(ids) == 0 {
		return out
	}
	topicsByIssue, err := h.repo.ListCollabTopicsByLinkedIssues(ids)
	if err != nil || len(topicsByIssue) == 0 {
		return out
	}
	groupIDs := h.repo.ListIssueGroupSessionIDsByIssues(ids)
	for iid, topic := range topicsByIssue {
		iss, ok := byIssue[iid]
		if !ok {
			continue
		}
		if iss.ProjectID != "" && topic.ProjectID != "" && iss.ProjectID != topic.ProjectID {
			continue
		}
		entries, err := h.repo.ListCollabEntries(topic.ID)
		if err != nil {
			continue
		}
		sources, _ := h.repo.ListCollabSources(topic.ID)
		sheet, _ := h.buildUnifiedDeliverySheet(topic, entries)
		ws := h.buildCollabWorkSummary(c, topic, entries, sources, sheet)
		if ws.IssueID == "" {
			ws.IssueID = iss.ID
		}
		if gid := groupIDs[iid]; gid != "" {
			ws.GroupSessionID = gid
		}
		cp := ws
		out[iid] = &cp
	}
	return out
}
