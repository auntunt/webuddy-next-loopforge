package repo

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"agentflow/internal/domain"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func projectWorkspaceSpecFromRow(r projectWorkspaceSpecRow) domain.ProjectWorkspaceSpec {
	hasSnap := strings.TrimSpace(r.BaselineSnapshotSHA256) != "" || strings.TrimSpace(r.BaselineSnapshotPath) != ""
	hasClone := strings.TrimSpace(r.RepoCloneURL) != ""
	return domain.ProjectWorkspaceSpec{
		ProjectID:              r.ProjectID,
		TenantID:               r.TenantID,
		RepositoryID:           r.RepositoryID,
		RepoCloneURL:           r.RepoCloneURL,
		BaseBranch:             firstNonEmptyStr(r.BaseBranch, "main"),
		EnvironmentID:          r.EnvironmentID,
		KnowledgePolicy:        firstNonEmptyStr(r.KnowledgePolicy, "auto"),
		BaselineCommitSHA:      r.BaselineCommitSHA,
		BaselineTreeSHA:        r.BaselineTreeSHA,
		BaselineSnapshotSHA256: r.BaselineSnapshotSHA256,
		BaselineSnapshotPath:   r.BaselineSnapshotPath,
		HasBaselineSnapshot:    hasSnap,
		CodeSourceReady:        hasClone || hasSnap,
		UpdatedByUserID:        r.UpdatedByUserID,
		UpdatedByName:          r.UpdatedByName,
		UpdatedAt:              r.UpdatedAt.UTC(),
	}
}

func firstNonEmptyStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

// GetProjectWorkspaceSpec returns the persisted workspace spec for projectID.
func (r *CollabRepo) GetProjectWorkspaceSpec(projectID string) (domain.ProjectWorkspaceSpec, bool, error) {
	var row projectWorkspaceSpecRow
	err := r.DB.Where("project_id = ?", strings.TrimSpace(projectID)).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.ProjectWorkspaceSpec{}, false, nil
	}
	if err != nil {
		return domain.ProjectWorkspaceSpec{}, false, err
	}
	return projectWorkspaceSpecFromRow(row), true, nil
}

// UpdateProjectWorkspaceSpecTx locks the project_workspace_specs row inside a transaction
// (or creates it if missing) and applies mutate atomically, preventing concurrent lost updates.
func (r *CollabRepo) UpdateProjectWorkspaceSpecTx(projectID string, mutate func(spec *domain.ProjectWorkspaceSpec, found bool) error) (domain.ProjectWorkspaceSpec, string, error) {
	pid := strings.TrimSpace(projectID)
	if pid == "" {
		return domain.ProjectWorkspaceSpec{}, "", errors.New("projectId is required")
	}
	var out domain.ProjectWorkspaceSpec
	var prevSnapshotPath string
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		var row projectWorkspaceSpecRow
		q := tx
		if r.DB.Dialector.Name() != "sqlite" {
			q = q.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		findErr := q.Where("project_id = ?", pid).First(&row).Error
		found := findErr == nil
		if findErr != nil && !errors.Is(findErr, gorm.ErrRecordNotFound) {
			return findErr
		}
		var spec domain.ProjectWorkspaceSpec
		if found {
			spec = projectWorkspaceSpecFromRow(row)
			prevSnapshotPath = spec.BaselineSnapshotPath
		} else {
			spec = domain.ProjectWorkspaceSpec{ProjectID: pid, KnowledgePolicy: "auto"}
		}
		if err := mutate(&spec, found); err != nil {
			return err
		}
		spec.ProjectID = pid
		nextRow := projectWorkspaceSpecRow{
			ProjectID:              pid,
			TenantID:               strings.TrimSpace(spec.TenantID),
			RepositoryID:           strings.TrimSpace(spec.RepositoryID),
			RepoCloneURL:           strings.TrimSpace(spec.RepoCloneURL),
			BaseBranch:             firstNonEmptyStr(spec.BaseBranch, "main"),
			EnvironmentID:          strings.TrimSpace(spec.EnvironmentID),
			KnowledgePolicy:        firstNonEmptyStr(spec.KnowledgePolicy, "auto"),
			BaselineCommitSHA:      strings.TrimSpace(spec.BaselineCommitSHA),
			BaselineTreeSHA:        strings.TrimSpace(spec.BaselineTreeSHA),
			BaselineSnapshotSHA256: strings.TrimSpace(spec.BaselineSnapshotSHA256),
			BaselineSnapshotPath:   strings.TrimSpace(spec.BaselineSnapshotPath),
			UpdatedByUserID:        spec.UpdatedByUserID,
			UpdatedByName:          strings.TrimSpace(spec.UpdatedByName),
			UpdatedAt:              time.Now().UTC(),
		}
		if found {
			if err := tx.Save(&nextRow).Error; err != nil {
				return err
			}
		} else {
			if err := tx.Create(&nextRow).Error; err != nil {
				return err
			}
		}
		out = projectWorkspaceSpecFromRow(nextRow)
		return nil
	})
	if err != nil {
		return domain.ProjectWorkspaceSpec{}, "", err
	}
	return out, prevSnapshotPath, nil
}
func (r *CollabRepo) UpsertProjectWorkspaceSpec(spec domain.ProjectWorkspaceSpec) (domain.ProjectWorkspaceSpec, error) {
	pid := strings.TrimSpace(spec.ProjectID)
	if pid == "" {
		return domain.ProjectWorkspaceSpec{}, errors.New("projectId is required")
	}
	now := time.Now().UTC()
	row := projectWorkspaceSpecRow{
		ProjectID:              pid,
		TenantID:               strings.TrimSpace(spec.TenantID),
		RepositoryID:           strings.TrimSpace(spec.RepositoryID),
		RepoCloneURL:           strings.TrimSpace(spec.RepoCloneURL),
		BaseBranch:             firstNonEmptyStr(spec.BaseBranch, "main"),
		EnvironmentID:          strings.TrimSpace(spec.EnvironmentID),
		KnowledgePolicy:        firstNonEmptyStr(spec.KnowledgePolicy, "auto"),
		BaselineCommitSHA:      strings.TrimSpace(spec.BaselineCommitSHA),
		BaselineTreeSHA:        strings.TrimSpace(spec.BaselineTreeSHA),
		BaselineSnapshotSHA256: strings.TrimSpace(spec.BaselineSnapshotSHA256),
		BaselineSnapshotPath:   strings.TrimSpace(spec.BaselineSnapshotPath),
		UpdatedByUserID:        spec.UpdatedByUserID,
		UpdatedByName:          strings.TrimSpace(spec.UpdatedByName),
		UpdatedAt:              now,
	}
	if err := r.DB.Clauses(clause.OnConflict{UpdateAll: true}).Create(&row).Error; err != nil {
		return domain.ProjectWorkspaceSpec{}, err
	}
	return projectWorkspaceSpecFromRow(row), nil
}

func workCheckpointFromRow(r workCheckpointRow) domain.WorkCheckpoint {
	var completed, decisions, remaining, changedFiles []string
	var rules []domain.CollabRuleRef
	var turns []domain.WorkspaceSessionTurn
	if strings.TrimSpace(r.CompletedJSON) != "" {
		_ = json.Unmarshal([]byte(r.CompletedJSON), &completed)
	}
	if strings.TrimSpace(r.DecisionsJSON) != "" {
		_ = json.Unmarshal([]byte(r.DecisionsJSON), &decisions)
	}
	if strings.TrimSpace(r.RemainingJSON) != "" {
		_ = json.Unmarshal([]byte(r.RemainingJSON), &remaining)
	}
	if strings.TrimSpace(r.ChangedFilesJSON) != "" {
		_ = json.Unmarshal([]byte(r.ChangedFilesJSON), &changedFiles)
	}
	if strings.TrimSpace(r.AppliedRulesJSON) != "" {
		_ = json.Unmarshal([]byte(r.AppliedRulesJSON), &rules)
	}
	if strings.TrimSpace(r.ConversationTurnsJSON) != "" {
		_ = json.Unmarshal([]byte(r.ConversationTurnsJSON), &turns)
	}
	if completed == nil {
		completed = []string{}
	}
	if decisions == nil {
		decisions = []string{}
	}
	if remaining == nil {
		remaining = []string{}
	}
	if changedFiles == nil {
		changedFiles = []string{}
	}
	cp := domain.WorkCheckpoint{
		ID:                    r.ID,
		TenantID:              r.TenantID,
		ProjectID:             r.ProjectID,
		WorkItemID:            r.WorkItemID,
		ParentCheckpointID:    r.ParentCheckpointID,
		CandidateID:           r.CandidateID,
		SessionSyncID:         r.SessionSyncID,
		CreatedByUserID:       r.CreatedByUserID,
		CreatedByName:         r.CreatedByName,
		TargetUserID:          r.TargetUserID,
		TargetUserName:        r.TargetUserName,
		CollabMode:            firstNonEmptyStr(r.CollabMode, "handoff"),
		RepositoryID:          r.RepositoryID,
		RepoCloneURL:          r.RepoCloneURL,
		BaseBranch:            firstNonEmptyStr(r.BaseBranch, "main"),
		Branch:                r.Branch,
		BaseCommitSHA:         r.BaseCommitSHA,
		CommitSHA:             r.CommitSHA,
		TreeSHA:               r.TreeSHA,
		SnapshotArchiveSHA256: r.SnapshotArchiveSHA256,
		SnapshotArchivePath:   r.SnapshotArchivePath,
		HasCodeSnapshot:       r.HasCodeSnapshot,
		Goal:                  r.Goal,
		Completed:             completed,
		Decisions:             decisions,
		Remaining:             remaining,
		ChangedFiles:          changedFiles,
		KnowledgeRevision:     r.KnowledgeRevision,
		AppliedRules:          rules,
		SourceToolID:          r.SourceToolID,
		ExternalSessionID:     r.ExternalSessionID,
		ConversationTurns:     turns,
		Visibility:            firstNonEmptyStr(r.Visibility, "project"),
		Status:                firstNonEmptyStr(r.Status, "ready"),
		DeepLink:              "webuddy://continue?checkpointId=" + r.ID,
		CreatedAt:             r.CreatedAt.UTC(),
		UpdatedAt:             r.UpdatedAt.UTC(),
	}
	return cp
}

func marshalJSONStringSlice(items []string) string {
	if len(items) == 0 {
		return "[]"
	}
	b, err := json.Marshal(items)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// CreateWorkCheckpoint persists a new WorkCheckpoint.
func (r *CollabRepo) CreateWorkCheckpoint(cp domain.WorkCheckpoint) (domain.WorkCheckpoint, error) {
	return r.CreateWorkCheckpointWithHandoffTx(cp, "", 0, "", nil)
}

// CreateWorkCheckpointWithHandoffTx atomically persists a WorkCheckpoint together with
// any linked WorkItem assignee update and handoff timeline entry inside a single DB transaction.
func (r *CollabRepo) CreateWorkCheckpointWithHandoffTx(
	cp domain.WorkCheckpoint,
	handoffWorkItemID string,
	assigneeUserID int64,
	assigneeName string,
	handoffEntry *domain.WorkItemEntry,
) (domain.WorkCheckpoint, error) {
	if strings.TrimSpace(cp.ID) == "" {
		return domain.WorkCheckpoint{}, errors.New("checkpoint id is required")
	}
	now := time.Now().UTC()
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = now
	}
	cp.UpdatedAt = now
	vis := strings.ToLower(strings.TrimSpace(cp.Visibility))
	if vis != "private" {
		vis = "project"
	}
	mode := strings.ToLower(strings.TrimSpace(cp.CollabMode))
	switch mode {
	case "watch", "co_work", "handoff":
	default:
		mode = "handoff"
	}
	status := strings.ToLower(strings.TrimSpace(cp.Status))
	switch status {
	case "ready", "accepted", "superseded":
	default:
		status = "ready"
	}
	rulesJSON := "[]"
	if len(cp.AppliedRules) > 0 {
		if b, err := json.Marshal(cp.AppliedRules); err == nil {
			rulesJSON = string(b)
		}
	}
	turnsJSON := "[]"
	if len(cp.ConversationTurns) > 0 {
		if b, err := json.Marshal(cp.ConversationTurns); err == nil {
			turnsJSON = string(b)
		}
	}
	row := workCheckpointRow{
		ID:                    strings.TrimSpace(cp.ID),
		TenantID:              strings.TrimSpace(cp.TenantID),
		ProjectID:             strings.TrimSpace(cp.ProjectID),
		WorkItemID:            strings.TrimSpace(cp.WorkItemID),
		ParentCheckpointID:    strings.TrimSpace(cp.ParentCheckpointID),
		CandidateID:           strings.TrimSpace(cp.CandidateID),
		SessionSyncID:         strings.TrimSpace(cp.SessionSyncID),
		CreatedByUserID:       cp.CreatedByUserID,
		CreatedByName:         strings.TrimSpace(cp.CreatedByName),
		TargetUserID:          cp.TargetUserID,
		TargetUserName:        strings.TrimSpace(cp.TargetUserName),
		CollabMode:            mode,
		RepositoryID:          strings.TrimSpace(cp.RepositoryID),
		RepoCloneURL:          strings.TrimSpace(cp.RepoCloneURL),
		BaseBranch:            firstNonEmptyStr(cp.BaseBranch, "main"),
		Branch:                strings.TrimSpace(cp.Branch),
		BaseCommitSHA:         strings.TrimSpace(cp.BaseCommitSHA),
		CommitSHA:             strings.TrimSpace(cp.CommitSHA),
		TreeSHA:               strings.TrimSpace(cp.TreeSHA),
		SnapshotArchiveSHA256: strings.TrimSpace(cp.SnapshotArchiveSHA256),
		SnapshotArchivePath:   strings.TrimSpace(cp.SnapshotArchivePath),
		HasCodeSnapshot:       cp.HasCodeSnapshot,
		Goal:                  strings.TrimSpace(cp.Goal),
		CompletedJSON:         marshalJSONStringSlice(cp.Completed),
		DecisionsJSON:         marshalJSONStringSlice(cp.Decisions),
		RemainingJSON:         marshalJSONStringSlice(cp.Remaining),
		ChangedFilesJSON:      marshalJSONStringSlice(cp.ChangedFiles),
		KnowledgeRevision:     strings.TrimSpace(cp.KnowledgeRevision),
		AppliedRulesJSON:      rulesJSON,
		SourceToolID:          strings.TrimSpace(cp.SourceToolID),
		ExternalSessionID:     strings.TrimSpace(cp.ExternalSessionID),
		ConversationTurnsJSON: turnsJSON,
		Visibility:            vis,
		Status:                status,
		CreatedAt:             cp.CreatedAt,
		UpdatedAt:             cp.UpdatedAt,
	}
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		linkedID := firstNonEmptyStr(handoffWorkItemID, cp.WorkItemID)
		if linkedID != "" {
			td := &deps{DB: tx}
			var wiRow workItemRow
			if err := td.locking(tx.Where("id = ?", linkedID)).Take(&wiRow).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrWorkItemNotFound
				}
				return err
			}
			if strings.TrimSpace(wiRow.ProjectID) != strings.TrimSpace(cp.ProjectID) {
				return errors.New("work item project mismatch")
			}
			if strings.TrimSpace(handoffWorkItemID) != "" && assigneeUserID > 0 {
				wi := workItemFromRow(wiRow)
				wi.AssigneeUserID = assigneeUserID
				wi.AssigneeName = strings.TrimSpace(assigneeName)
				wi.UpdatedAt = now
				nextWIRow := workItemToRow(wi)
				nextWIRow.Created = wiRow.Created
				if err := tx.Save(&nextWIRow).Error; err != nil {
					return err
				}
				if handoffEntry != nil {
					entry := *handoffEntry
					if strings.TrimSpace(entry.ID) == "" {
						entry.ID = newWorkItemUUID("wie_")
					}
					if entry.CreatedAt.IsZero() {
						entry.CreatedAt = now
					}
					entry.UpdatedAt = entry.CreatedAt
					c := entry.CreatedAt.UTC()
					u := entry.UpdatedAt.UTC()
					eRow := workItemEntryRow{
						ID:            entry.ID,
						WorkItemID:    wi.ID,
						CandidateID:   strings.TrimSpace(entry.CandidateID),
						ParentEntryID: strings.TrimSpace(entry.ParentEntryID),
						Kind:          strings.TrimSpace(entry.Kind),
						Stance:        strings.TrimSpace(entry.Stance),
						AuthorUserID:  entry.AuthorUserID,
						AuthorName:    strings.TrimSpace(entry.AuthorName),
						MetaJSON:      entry.MetaJSON,
						BodyMarkdown:  entry.BodyMarkdown,
						Created:       &c,
						Updated:       &u,
					}
					if err := tx.Create(&eRow).Error; err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return domain.WorkCheckpoint{}, err
	}
	return workCheckpointFromRow(row), nil
}

// GetWorkCheckpoint fetches a single WorkCheckpoint by ID.
func (r *CollabRepo) GetWorkCheckpoint(id string) (domain.WorkCheckpoint, bool, error) {
	var row workCheckpointRow
	err := r.DB.Where("id = ?", strings.TrimSpace(id)).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.WorkCheckpoint{}, false, nil
	}
	if err != nil {
		return domain.WorkCheckpoint{}, false, err
	}
	return workCheckpointFromRow(row), true, nil
}

// WorkCheckpointFilter controls list queries.
type WorkCheckpointFilter struct {
	ProjectID       string
	ProjectIDs      []string
	WorkItemID      string
	CreatedByUserID int64
	TargetUserID    int64
	IncludePrivate  bool
	ViewerUserID    int64
	Status          string
	Limit           int
}

// ListWorkCheckpoints returns checkpoints newest first.
func (r *CollabRepo) ListWorkCheckpoints(f WorkCheckpointFilter) ([]domain.WorkCheckpoint, error) {
	q := r.DB.Model(&workCheckpointRow{})
	if pid := strings.TrimSpace(f.ProjectID); pid != "" {
		q = q.Where("project_id = ?", pid)
	} else if len(f.ProjectIDs) > 0 {
		q = q.Where("project_id IN ?", f.ProjectIDs)
	}
	if wid := strings.TrimSpace(f.WorkItemID); wid != "" {
		q = q.Where("work_item_id = ?", wid)
	}
	if f.CreatedByUserID > 0 {
		q = q.Where("created_by_user_id = ?", f.CreatedByUserID)
	}
	if f.TargetUserID > 0 {
		q = q.Where("target_user_id = ?", f.TargetUserID)
	}
	if !f.IncludePrivate {
		if f.ViewerUserID > 0 {
			q = q.Where("(visibility <> 'private' OR created_by_user_id = ?)", f.ViewerUserID)
		} else {
			q = q.Where("visibility <> 'private'")
		}
	}
	if st := strings.TrimSpace(f.Status); st != "" {
		q = q.Where("status = ?", st)
	}
	limit := f.Limit
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	var rows []workCheckpointRow
	if err := q.Order("created_at desc").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]domain.WorkCheckpoint, 0, len(rows))
	for _, row := range rows {
		out = append(out, workCheckpointFromRow(row))
	}
	return out, nil
}

// UpdateWorkCheckpointStatus updates a checkpoint status (ready | accepted | superseded).
func (r *CollabRepo) UpdateWorkCheckpointStatus(id, status string) (domain.WorkCheckpoint, error) {
	st := strings.ToLower(strings.TrimSpace(status))
	switch st {
	case "ready", "accepted", "superseded":
	default:
		return domain.WorkCheckpoint{}, errors.New("invalid checkpoint status")
	}
	var row workCheckpointRow
	err := r.DB.Where("id = ?", strings.TrimSpace(id)).First(&row).Error
	if err != nil {
		return domain.WorkCheckpoint{}, err
	}
	row.Status = st
	row.UpdatedAt = time.Now().UTC()
	if err := r.DB.Save(&row).Error; err != nil {
		return domain.WorkCheckpoint{}, err
	}
	return workCheckpointFromRow(row), nil
}
