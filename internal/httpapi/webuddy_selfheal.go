package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
)

// SelfHealIncident records an automated platform or Agent self-repair event
// so the team can periodically review recurring logic/config gaps and encode
// permanent fixes into the platform.
type SelfHealIncident struct {
	ID            string    `json:"id"`
	Timestamp     time.Time `json:"timestamp"`
	ProjectID     string    `json:"projectId,omitempty"`
	ProjectName   string    `json:"projectName,omitempty"`
	Category      string    `json:"category"` // repo_branch_mismatch | sandbox_missing | agent_self_heal | run_failure
	Actor         string    `json:"actor"`    // platform-auto | agent-mcp | user
	Symptom       string    `json:"symptom"`
	RootCause     string    `json:"rootCause"`
	AutoFixAction string    `json:"autoFixAction"`
	Status        string    `json:"status"` // auto_fixed | needs_review | reviewed
	ReviewedBy    string    `json:"reviewedBy,omitempty"`
	ReviewedAt    time.Time `json:"reviewedAt,omitempty"`
	ReviewNote    string    `json:"reviewNote,omitempty"`
}

type selfHealStore struct {
	mu      sync.Mutex
	items   []SelfHealIncident
	path    string
	ready   bool
	loadErr error
}

var defaultSelfHealStore = &selfHealStore{}

func (s *selfHealStore) dataFilePath() string {
	if s.path != "" {
		return s.path
	}
	base := strings.TrimSpace(os.Getenv("AGENTFLOW_DATA_DIR"))
	if base == "" {
		base = strings.TrimSpace(os.Getenv("AGENTFLOW_WORKSPACES"))
	}
	if base == "" {
		base = filepath.Join(os.TempDir(), "webuddy-data")
	}
	return filepath.Join(base, "selfheal-incidents.json")
}

func (s *selfHealStore) loadLocked() {
	if s.ready && adePlatformStateRepo() == nil {
		return
	}
	s.items, s.loadErr = decodeADEPlatformState[[]SelfHealIncident]("selfheal_incidents", s.dataFilePath())
	s.ready = s.loadErr == nil
}

func (s *selfHealStore) mutate(fn func(*[]SelfHealIncident) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if adePlatformStateRepo() == nil {
		s.loadLocked()
		if s.loadErr != nil {
			return s.loadErr
		}
	}
	return mutateADEPlatformState("selfheal_incidents", s.dataFilePath(), &s.items, func(items *[]SelfHealIncident) error {
		if err := fn(items); err != nil {
			return err
		}
		if len(*items) > 300 {
			*items = (*items)[len(*items)-300:]
		}
		return nil
	})
}

func (s *selfHealStore) RecordChecked(inc SelfHealIncident) (SelfHealIncident, error) {
	if inc.ID == "" {
		inc.ID = fmt.Sprintf("sh-%d", time.Now().UTC().UnixNano())
	}
	if inc.Timestamp.IsZero() {
		inc.Timestamp = time.Now().UTC()
	}
	if inc.Status == "" {
		inc.Status = "auto_fixed"
	}
	if err := s.mutate(func(items *[]SelfHealIncident) error {
		*items = append(*items, inc)
		return nil
	}); err != nil {
		return SelfHealIncident{}, err
	}
	return inc, nil
}

func (s *selfHealStore) Record(inc SelfHealIncident) SelfHealIncident {
	saved, _ := s.RecordChecked(inc)
	return saved
}

func (s *selfHealStore) List() []SelfHealIncident {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	out := make([]SelfHealIncident, len(s.items))
	copy(out, s.items)
	sort.Slice(out, func(i, j int) bool {
		return out[i].Timestamp.After(out[j].Timestamp)
	})
	return out
}

func (s *selfHealStore) MarkReviewedChecked(id, reviewer, note string) (SelfHealIncident, bool, error) {
	var reviewed SelfHealIncident
	err := s.mutate(func(items *[]SelfHealIncident) error {
		for i := range *items {
			inc := &(*items)[i]
			if inc.ID == id {
				inc.Status = "reviewed"
				inc.ReviewedBy = reviewer
				inc.ReviewedAt = time.Now().UTC()
				if strings.TrimSpace(note) != "" {
					inc.ReviewNote = strings.TrimSpace(note)
				}
				reviewed = *inc
				return nil
			}
		}
		return os.ErrNotExist
	})
	if err == os.ErrNotExist {
		return SelfHealIncident{}, false, nil
	}
	if err != nil {
		return SelfHealIncident{}, false, err
	}
	return reviewed, true, nil
}

func (s *selfHealStore) MarkReviewed(id, reviewer, note string) (SelfHealIncident, bool) {
	reviewed, ok, _ := s.MarkReviewedChecked(id, reviewer, note)
	return reviewed, ok
}

// runSelfHealScan inspects repositories (scoped to visibleProjects if non-nil)
// and shared sandbox readiness, automatically fixing safe config mismatches
// and logging every fix into the review ledger.
func runSelfHealScan(ctx context.Context, store *repo.Store, visibleProjects map[string]bool, actor string) ([]SelfHealIncident, int) {
	fixed, _, checked, _ := runSelfHealScanChecked(ctx, store, visibleProjects, actor)
	return fixed, checked
}

func runSelfHealScanChecked(ctx context.Context, store *repo.Store, visibleProjects map[string]bool, actor string) ([]SelfHealIncident, int, int, error) {
	if store == nil {
		return nil, 0, 0, nil
	}
	if actor == "" {
		actor = "platform-auto"
	}
	fixed := make([]SelfHealIncident, 0)
	repairedCount := 0
	checked := 0
	var auditErr error

	// 1. Check shared personal conversation sandbox readiness
	if len(store.ConversationSandboxes("")) == 0 {
		if err := store.PutSandbox(domain.SandboxProfile{
			ID:     "generic-native-workspace",
			Name:   "通用轻量工作区（Native）",
			Driver: domain.SandboxDriverNative,
			Shared: true,
		}); err == nil {
			repairedCount++
			inc, recErr := defaultSelfHealStore.RecordChecked(SelfHealIncident{
				Category:      "sandbox_missing",
				Actor:         actor,
				Symptom:       "平台缺少可供个人对话使用的共享工作区沙箱",
				RootCause:     "未配置共享 Docker 或 Native 沙箱，导致非管理员在个人对话中无法打开工作区",
				AutoFixAction: "已自动补建共享轻量工作区 generic-native-workspace (driver=native, shared=true)",
				Status:        "auto_fixed",
			})
			if recErr != nil {
				auditErr = errors.Join(auditErr, recErr)
			} else {
				fixed = append(fixed, inc)
			}
		}
	}

	// 2. Check repository default branches against real remote HEAD symrefs
	projects := map[string]string{}
	for _, p := range store.Projects() {
		projects[p.ID] = p.Name
	}
	for _, r := range store.Repositories() {
		if visibleProjects != nil && r.ProjectID != "" && !visibleProjects[r.ProjectID] {
			continue
		}
		if strings.TrimSpace(r.CloneURL) == "" {
			continue
		}
		checked++
		detected := gitwork.DetectRemoteDefaultBranch(ctx, r.CloneURL)
		if detected != "" && detected != strings.TrimSpace(r.DefaultBranch) {
			oldBranch := r.DefaultBranch
			r.DefaultBranch = detected
			if err := store.PutRepository(r); err == nil {
				repairedCount++
				inc, recErr := defaultSelfHealStore.RecordChecked(SelfHealIncident{
					ProjectID:     r.ProjectID,
					ProjectName:   projects[r.ProjectID],
					Category:      "repo_branch_mismatch",
					Actor:         actor,
					Symptom:       fmt.Sprintf("仓库 %s 配置默认分支为 %q，但远端真实默认分支为 %q", r.Name, oldBranch, detected),
					RootCause:     "添加仓库时默认写入了 main 或远端默认分支已切换，导致 SOP 克隆指定分支失败",
					AutoFixAction: fmt.Sprintf("已自动将仓库 %s 的 defaultBranch 从 %q 修正为 %q", r.ID, oldBranch, detected),
					Status:        "auto_fixed",
				})
				if recErr != nil {
					auditErr = errors.Join(auditErr, recErr)
				} else {
					fixed = append(fixed, inc)
				}
			}
		}
	}
	return fixed, repairedCount, checked, auditErr
}

// GET /api/webuddy/selfheal/incidents
func (h *webuddyEnvHandlers) listSelfHealIncidents(c *gin.Context) {
	all := defaultSelfHealStore.List()
	vis := h.visibleProjectIDSetForRequest(c.Request)
	out := make([]SelfHealIncident, 0, len(all))
	autoFixed, needsReview, reviewed := 0, 0, 0
	for _, inc := range all {
		if authRequired() && inc.ProjectID != "" && !vis[inc.ProjectID] {
			continue
		}
		out = append(out, inc)
		switch inc.Status {
		case "reviewed":
			reviewed++
		case "needs_review":
			needsReview++
		default:
			autoFixed++
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"incidents": out,
		"stats": gin.H{
			"total":       len(out),
			"autoFixed":   autoFixed,
			"needsReview": needsReview,
			"reviewed":    reviewed,
		},
	})
}

// POST /api/webuddy/selfheal/scan
func (h *webuddyEnvHandlers) scanSelfHeal(c *gin.Context) {
	actor := "platform-auto"
	if u, ok := h.requestUser(c.Request, true); ok && u != nil {
		actor = u.LoginName
	}
	var vis map[string]bool
	if authRequired() {
		vis = h.visibleProjectIDSetForRequest(c.Request)
	}
	fixed, repairedCount, checked, auditErr := runSelfHealScanChecked(c.Request.Context(), h.repo, vis, actor)
	if auditErr != nil {
		status := http.StatusInternalServerError
		if e, ok := auditErr.(adeMutationError); ok {
			status = e.status
		}
		c.JSON(status, gin.H{
			"ok":            false,
			"error":         auditErr.Error(),
			"checkedRepos":  checked,
			"repairedCount": repairedCount,
			"fixedCount":    len(fixed),
			"fixed":         fixed,
		})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":            true,
		"checkedRepos":  checked,
		"repairedCount": repairedCount,
		"fixedCount":    len(fixed),
		"fixed":         fixed,
	})
}

// POST /api/webuddy/selfheal/incidents/:id/review
func (h *webuddyEnvHandlers) reviewSelfHealIncident(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	reviewer := "admin"
	if u, ok := h.requestUser(c.Request, true); ok && u != nil {
		reviewer = u.LoginName
	}
	var body struct {
		ReviewNote string `json:"reviewNote"`
	}
	_ = decodeLimit(c, &body, 16<<10)
	updated, ok, err := defaultSelfHealStore.MarkReviewedChecked(id, reviewer, body.ReviewNote)
	if err != nil {
		writeADEMutationError(c, err)
		return
	}
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "未找到该复盘记录"})
		return
	}
	c.JSON(http.StatusOK, updated)
}
