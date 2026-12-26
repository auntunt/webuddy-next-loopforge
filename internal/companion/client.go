package companion

import (
	"agentflow/internal/domain"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var apiTransport = func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxIdleConnsPerHost = 16
	t.IdleConnTimeout = 90 * time.Second
	t.TLSHandshakeTimeout = 10 * time.Second
	t.ResponseHeaderTimeout = 30 * time.Second
	return t
}()

type syncCacheEntry struct {
	etag  string
	state CollabSyncState
}

// Client communicates with a remote Webuddy control plane over HTTP.
type Client struct {
	cacheMu sync.Mutex
	states  map[string]syncCacheEntry
	baseURL string
	token   string
	http    *http.Client
}

// NewClient creates a remote Webuddy API client.
func NewClient(baseURL, token string) *Client {
	return &Client{
		states:  make(map[string]syncCacheEntry),
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:   strings.TrimSpace(token),
		http:    &http.Client{Transport: apiTransport, Timeout: 25 * time.Second},
	}
}

type HealthInfo struct {
	OK      bool   `json:"ok"`
	Status  string `json:"status,omitempty"`
	Version string `json:"version,omitempty"`
	Raw     string `json:"raw,omitempty"`
}

type UserInfo struct {
	ID          int64  `json:"id"`
	LoginName   string `json:"loginName"`
	ChineseName string `json:"chineseName,omitempty"`
	IsGuest     bool   `json:"isGuest,omitempty"`
	IsAdmin     bool   `json:"isAdmin,omitempty"`
}

type ProjectItem struct {
	ID                  string `json:"id"`
	Key                 string `json:"key"`
	Name                string `json:"name"`
	Description         string `json:"description"`
	DefaultRepositoryID string `json:"defaultRepositoryId,omitempty"`
}

type RepoItem struct {
	ID            string `json:"id"`
	ProjectID     string `json:"projectId"`
	Provider      string `json:"provider"`
	Name          string `json:"name"`
	CloneURL      string `json:"cloneUrl,omitempty"`
	WebURL        string `json:"webUrl,omitempty"`
	DefaultBranch string `json:"defaultBranch"`
	LocalPath     string `json:"localPath,omitempty"`
}

type IssueCollabSummary struct {
	State           string `json:"state,omitempty"`
	StateLabel      string `json:"stateLabel,omitempty"`
	Headline        string `json:"headline,omitempty"`
	PrimaryAction   string `json:"primaryAction,omitempty"`
	NextActor       string `json:"nextActor,omitempty"`
	NextActorUserID int64  `json:"nextActorUserId,omitempty"`
	ForMe           *bool  `json:"forMe,omitempty"`
	SignerName      string `json:"signerName,omitempty"`
	ReviewerName    string `json:"reviewerName,omitempty"`
}

type IssueItem struct {
	ID            string              `json:"id"`
	ProjectID     string              `json:"projectId"`
	Number        int                 `json:"number"`
	Title         string              `json:"title"`
	Description   string              `json:"description"`
	Status        string              `json:"status"`
	Priority      string              `json:"priority"`
	RepositoryID  string              `json:"repositoryId,omitempty"`
	RepositoryIDs []string            `json:"repositoryIds,omitempty"`
	CollabTopicID string              `json:"collabTopicId,omitempty"`
	CollabSummary *IssueCollabSummary `json:"collabSummary,omitempty"`
	UpdatedAt     string              `json:"updatedAt,omitempty"`
}

// EffectiveRepositoryID returns the explicit primary repository ID bound to the issue.
func (i IssueItem) EffectiveRepositoryID() string {
	if id := strings.TrimSpace(i.RepositoryID); id != "" {
		return id
	}
	for _, id := range i.RepositoryIDs {
		if t := strings.TrimSpace(id); t != "" {
			return t
		}
	}
	return ""
}

type RunItem struct {
	ID        string `json:"id"`
	ProjectID string `json:"projectId,omitempty"`
	IssueID   string `json:"issueId,omitempty"`
	Status    string `json:"status"`
	Title     string `json:"title,omitempty"`
	Branch    string `json:"branch,omitempty"`
	CreatedAt string `json:"createdAt,omitempty"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

type BlindSpotItem struct {
	ID       string `json:"id,omitempty"`
	Title    string `json:"title,omitempty"`
	Summary  string `json:"summary,omitempty"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Severity string `json:"severity,omitempty"`
	Status   string `json:"status,omitempty"`
}

type ReviewItem struct {
	ID         string          `json:"id"`
	ProjectID  string          `json:"projectId"`
	IssueID    string          `json:"issueId,omitempty"`
	RunID      string          `json:"runId,omitempty"`
	Title      string          `json:"title"`
	Status     string          `json:"status"`
	Verdict    string          `json:"verdict,omitempty"`
	RiskTier   string          `json:"riskTier,omitempty"`
	RepoPath   string          `json:"repoPath,omitempty"`
	Round      int             `json:"round,omitempty"`
	Blocking   []string        `json:"blocking,omitempty"`
	BlindSpots []BlindSpotItem `json:"blindSpots,omitempty"`
	CreatedAt  string          `json:"createdAt,omitempty"`
}

type EjectPayload struct {
	OK                 bool            `json:"ok"`
	Ejected            bool            `json:"ejected"`
	TicketID           string          `json:"ticketId"`
	SpaceID            string          `json:"spaceId,omitempty"`
	ProjectID          string          `json:"projectId"`
	RepositoryID       string          `json:"repositoryId,omitempty"`
	RunID              string          `json:"runId,omitempty"`
	RunPaused          bool            `json:"runPaused"`
	Branch             string          `json:"branch"`
	BaseBranch         string          `json:"baseBranch"`
	RepoCloneURL       string          `json:"repoCloneUrl"`
	RepoPath           string          `json:"repoPath"`
	MCPCommand         string          `json:"mcpCommand"`
	GitCheckoutCommand string          `json:"gitCheckoutCommand"`
	CursorDeepLink     string          `json:"cursorDeepLink,omitempty"`
	CompanionDeepLink  string          `json:"companionDeepLink,omitempty"`
	ContextKey         string          `json:"contextKey,omitempty"`
	LatestReviewID     string          `json:"latestReviewId,omitempty"`
	BlindSpots         []BlindSpotItem `json:"blindSpots,omitempty"`
	BlockingFindings   []string        `json:"blockingFindings,omitempty"`
	FailureDiagnosis   string          `json:"failureDiagnosis,omitempty"`
	DiffPreview        string          `json:"diffPreview,omitempty"`
	ExportedAt         string          `json:"exportedAt,omitempty"`
}

// RemoteSnapshot bundles synchronized entities and non-fatal sync warnings.
type RemoteSnapshot struct {
	ServerURL      string            `json:"serverUrl"`
	Reachable      bool              `json:"reachable"`
	AuthOK         bool              `json:"authOk"`
	FetchedAt      string            `json:"fetchedAt"`
	Health         HealthInfo        `json:"health"`
	User           *UserInfo         `json:"user,omitempty"`
	Projects       []ProjectItem     `json:"projects"`
	Repositories   []RepoItem        `json:"repositories"`
	WorkItems      []domain.WorkItem `json:"workItems"`
	Issues         []IssueItem       `json:"issues"`
	Runs           []RunItem         `json:"runs"`
	Reviews        []ReviewItem      `json:"reviews"`
	Warnings       []string          `json:"warnings,omitempty"`
	FailedSections []string          `json:"failedSections,omitempty"`
}

// Health checks GET /api/health.
func (c *Client) Health(ctx context.Context) (HealthInfo, error) {
	var out HealthInfo
	body, status, err := c.do(ctx, http.MethodGet, "/api/health", nil)
	if err != nil {
		return out, err
	}
	if status >= 400 {
		return out, fmt.Errorf("health returned HTTP %d: %s", status, strings.TrimSpace(string(body)))
	}
	if err := json.Unmarshal(body, &out); err != nil {
		out.OK = status == http.StatusOK
		out.Raw = strings.TrimSpace(string(body))
		return out, nil
	}
	if !out.OK && strings.EqualFold(out.Status, "ok") {
		out.OK = true
	}
	return out, nil
}

// CurrentUser fetches GET /api/auth/current.
func (c *Client) CurrentUser(ctx context.Context) (*UserInfo, error) {
	body, status, err := c.do(ctx, http.MethodGet, "/api/auth/current", nil)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, fmt.Errorf("auth/current returned HTTP %d", status)
	}
	var wrap struct {
		User *UserInfo `json:"user"`
	}
	if err := json.Unmarshal(body, &wrap); err == nil && wrap.User != nil {
		return wrap.User, nil
	}
	var direct UserInfo
	if err := json.Unmarshal(body, &direct); err == nil && (direct.LoginName != "" || direct.ID != 0) {
		return &direct, nil
	}
	return nil, errors.New("unauthenticated or guest session")
}

// ListProjects fetches GET /api/projects.
func (c *Client) ListProjects(ctx context.Context) ([]ProjectItem, error) {
	var items []ProjectItem
	if err := c.getJSON(ctx, "/api/projects", &items); err != nil {
		return nil, err
	}
	return items, nil
}

// ListRepositories fetches GET /api/repositories.
func (c *Client) ListRepositories(ctx context.Context) ([]RepoItem, error) {
	var items []RepoItem
	if err := c.getJSON(ctx, "/api/repositories", &items); err != nil {
		return nil, err
	}
	return items, nil
}

// ListIssues fetches GET /api/issues.
func (c *Client) ListIssues(ctx context.Context, projectID string) ([]IssueItem, error) {
	path := "/api/issues"
	if strings.TrimSpace(projectID) != "" {
		path += "?projectId=" + url.QueryEscape(strings.TrimSpace(projectID))
	}
	body, status, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, fmt.Errorf("GET %s returned HTTP %d: %s", path, status, extractAPIError(body))
	}
	var direct []IssueItem
	if err := json.Unmarshal(body, &direct); err == nil {
		return direct, nil
	}
	var wrap struct {
		Issues []IssueItem `json:"issues"`
	}
	if err := json.Unmarshal(body, &wrap); err == nil {
		return wrap.Issues, nil
	}
	return nil, fmt.Errorf("decode issues: unexpected JSON shape")
}

// ListRuns fetches GET /api/runs.
func (c *Client) ListRuns(ctx context.Context, projectID string) ([]RunItem, error) {
	path := "/api/runs"
	if strings.TrimSpace(projectID) != "" {
		path += "?projectId=" + url.QueryEscape(strings.TrimSpace(projectID))
	}
	body, status, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, fmt.Errorf("GET %s returned HTTP %d: %s", path, status, extractAPIError(body))
	}
	var rawItems []map[string]any
	if err := json.Unmarshal(body, &rawItems); err != nil {
		var wrap struct {
			Runs []map[string]any `json:"runs"`
		}
		if wErr := json.Unmarshal(body, &wrap); wErr != nil {
			return nil, fmt.Errorf("decode runs: %w", err)
		}
		rawItems = wrap.Runs
	}
	out := make([]RunItem, 0, len(rawItems))
	for _, m := range rawItems {
		item := RunItem{
			ID:        strField(m, "id"),
			Status:    strField(m, "status"),
			Title:     strField(m, "title", "workflowName", "name"),
			ProjectID: strField(m, "projectId"),
			IssueID:   strField(m, "issueId"),
			CreatedAt: strField(m, "createdAt"),
			UpdatedAt: strField(m, "updatedAt"),
		}
		if ec, ok := m["executionContext"].(map[string]any); ok {
			if item.ProjectID == "" {
				item.ProjectID = strField(ec, "projectId")
			}
			if item.IssueID == "" {
				item.IssueID = strField(ec, "issueId")
			}
			if item.Branch == "" {
				item.Branch = strField(ec, "workBranch", "branch")
			}
		}
		out = append(out, item)
	}
	return out, nil
}

// ListReviews fetches GET /api/codereview/reviews.
func (c *Client) ListReviews(ctx context.Context, projectID string, limit int) ([]ReviewItem, error) {
	q := url.Values{}
	if strings.TrimSpace(projectID) != "" {
		q.Set("projectId", strings.TrimSpace(projectID))
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	path := "/api/codereview/reviews"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var wrap struct {
		Reviews []ReviewItem `json:"reviews"`
	}
	if err := c.getJSON(ctx, path, &wrap); err != nil {
		return nil, err
	}
	return wrap.Reviews, nil
}

// EjectReview invokes POST /api/codereview/reviews/:id/eject.
func (c *Client) EjectReview(ctx context.Context, reviewID string) (*EjectPayload, error) {
	var out EjectPayload
	path := "/api/codereview/reviews/" + url.PathEscape(strings.TrimSpace(reviewID)) + "/eject"
	if err := c.postJSON(ctx, path, map[string]any{}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// EjectWorkItem resolves a WorkItem and its repository into an EjectPayload without calling retired /api/spaces routes.
func (c *Client) EjectWorkItem(ctx context.Context, workItemID string) (*EjectPayload, error) {
	detail, err := c.GetWorkItem(ctx, workItemID)
	if err != nil {
		return nil, err
	}
	wi := detail.WorkItem
	out := &EjectPayload{
		OK:           true,
		Ejected:      true,
		TicketID:     wi.ID,
		ProjectID:    wi.ProjectID,
		RepositoryID: wi.RepositoryID,
		RunID:        wi.ActiveRunID,
		BaseBranch:   wi.BaseBranch,
	}
	if wi.RepositoryID != "" {
		if repos, rErr := c.ListRepositories(ctx); rErr == nil {
			for _, rp := range repos {
				if rp.ID == wi.RepositoryID {
					out.RepoCloneURL = rp.CloneURL
					out.RepoPath = rp.LocalPath
					if out.BaseBranch == "" {
						out.BaseBranch = rp.DefaultBranch
					}
					break
				}
			}
		}
	}
	return out, nil
}

// TriggerRereview triggers POST /api/codereview/reviews/:id/rereview.
func (c *Client) TriggerRereview(ctx context.Context, reviewID string) (map[string]any, error) {
	var out map[string]any
	path := "/api/codereview/reviews/" + url.PathEscape(strings.TrimSpace(reviewID)) + "/rereview"
	if err := c.postJSON(ctx, path, map[string]any{}, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// SharedKBItem represents an item from Webuddy shared or project knowledge base.
type SharedKBItem struct {
	ID                string   `json:"id"`
	Title             string   `json:"title"`
	Summary           string   `json:"summary,omitempty"`
	Content           string   `json:"content,omitempty"`
	SourceType        string   `json:"sourceType,omitempty"`
	SourceProjectID   string   `json:"sourceProjectId,omitempty"`
	SourceProjectName string   `json:"sourceProjectName,omitempty"`
	Tags              []string `json:"tags,omitempty"`
	Confirmed         bool     `json:"confirmed,omitempty"`
	Conflict          bool     `json:"conflict,omitempty"`
	Scope             string   `json:"scope,omitempty"`
	ApprovalStatus    string   `json:"approvalStatus,omitempty"`
	VerifiedByHuman   bool     `json:"verifiedByHuman,omitempty"`
	Revoked           bool     `json:"revoked,omitempty"`
	ExpiresAt         string   `json:"expiresAt,omitempty"`
	UpdatedAt         string   `json:"updatedAt,omitempty"`
	Version           int      `json:"version,omitempty"`
}

// PublishSharedKBRequest publishes a distilled taste or engineering lesson to Webuddy Shared KB.
type PublishSharedKBRequest struct {
	Title             string   `json:"title"`
	Summary           string   `json:"summary,omitempty"`
	Content           string   `json:"content"`
	SourceType        string   `json:"sourceType,omitempty"`
	SourceProjectID   string   `json:"sourceProjectId,omitempty"`
	SourceProjectName string   `json:"sourceProjectName,omitempty"`
	Tags              []string `json:"tags,omitempty"`
	EvidenceRefs      []string `json:"evidenceRefs,omitempty"`
}

// RuleItem represents a platform or project rule definition from GET /api/rules.
type RuleItem struct {
	ID          string `json:"id"`
	ProjectID   string `json:"projectId,omitempty"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Content     string `json:"content,omitempty"`
	Scope       string `json:"scope,omitempty"`
	Enabled     bool   `json:"enabled"`
}

// ListSharedKB fetches GET /api/webuddy/kb/shared.
func (c *Client) ListSharedKB(ctx context.Context, query, sourceType string) ([]SharedKBItem, error) {
	return c.ListSharedKBForProject(ctx, query, sourceType, "")
}

// ListSharedKBForProject fetches GET /api/webuddy/kb/shared scoped to projectID when provided.
func (c *Client) ListSharedKBForProject(ctx context.Context, query, sourceType, projectID string) ([]SharedKBItem, error) {
	q := url.Values{}
	if strings.TrimSpace(query) != "" {
		q.Set("q", strings.TrimSpace(query))
	}
	if strings.TrimSpace(sourceType) != "" {
		q.Set("sourceType", strings.TrimSpace(sourceType))
	}
	if strings.TrimSpace(projectID) != "" {
		q.Set("projectId", strings.TrimSpace(projectID))
	}
	path := "/api/webuddy/kb/shared"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var wrap struct {
		Items []SharedKBItem `json:"items"`
	}
	if err := c.getJSON(ctx, path, &wrap); err != nil {
		return nil, err
	}
	if wrap.Items == nil {
		return []SharedKBItem{}, nil
	}
	return wrap.Items, nil
}

// PublishSharedKB invokes POST /api/webuddy/kb/shared.
func (c *Client) PublishSharedKB(ctx context.Context, req PublishSharedKBRequest) (map[string]any, error) {
	var out map[string]any
	if err := c.postJSON(ctx, "/api/webuddy/kb/shared", req, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// GetProjectKnowledge fetches GET /api/webuddy/kb/project-knowledge for a project.
func (c *Client) GetProjectKnowledge(ctx context.Context, projectID, query string) ([]SharedKBItem, error) {
	pid := strings.TrimSpace(projectID)
	if pid == "" {
		return []SharedKBItem{}, nil
	}
	q := url.Values{}
	q.Set("projectId", pid)
	if strings.TrimSpace(query) != "" {
		q.Set("q", strings.TrimSpace(query))
	}
	var wrap struct {
		Items           []SharedKBItem `json:"items"`
		Experiences     []SharedKBItem `json:"experiences"`
		KBPages         []SharedKBItem `json:"kbPages"`
		RequirementDocs []SharedKBItem `json:"requirementDocs"`
	}
	if err := c.getJSON(ctx, "/api/webuddy/kb/project-knowledge?"+q.Encode(), &wrap); err != nil {
		return nil, err
	}
	if len(wrap.Items) > 0 {
		return wrap.Items, nil
	}
	merged := make([]SharedKBItem, 0, len(wrap.Experiences)+len(wrap.KBPages)+len(wrap.RequirementDocs))
	merged = append(merged, wrap.Experiences...)
	merged = append(merged, wrap.KBPages...)
	merged = append(merged, wrap.RequirementDocs...)
	return merged, nil
}

// ListRules fetches GET /api/rules.
func (c *Client) ListRules(ctx context.Context) ([]RuleItem, error) {
	body, status, err := c.do(ctx, http.MethodGet, "/api/rules", nil)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, fmt.Errorf("GET /api/rules returned HTTP %d: %s", status, extractAPIError(body))
	}
	var direct []RuleItem
	if err := json.Unmarshal(body, &direct); err == nil {
		return direct, nil
	}
	var wrap struct {
		Rules []RuleItem `json:"rules"`
		Items []RuleItem `json:"items"`
	}
	if err := json.Unmarshal(body, &wrap); err == nil {
		if wrap.Rules != nil {
			return wrap.Rules, nil
		}
		if wrap.Items != nil {
			return wrap.Items, nil
		}
		return []RuleItem{}, nil
	}
	return nil, fmt.Errorf("decode rules: unexpected JSON shape")
}

// SyncSnapshot fetches remote state concurrently and collects partial errors as warnings.
func (c *Client) SyncSnapshot(ctx context.Context, projectID string) RemoteSnapshot {
	snap := RemoteSnapshot{
		ServerURL:    c.baseURL,
		FetchedAt:    time.Now().UTC().Format(time.RFC3339),
		Projects:     []ProjectItem{},
		Repositories: []RepoItem{},
		WorkItems:    []domain.WorkItem{},
		Issues:       []IssueItem{},
		Runs:         []RunItem{},
		Reviews:      []ReviewItem{},
	}
	if c.baseURL == "" {
		snap.Warnings = append(snap.Warnings, "未配置 ServerURL")
		return snap
	}

	var mu sync.Mutex
	addWarn := func(label string, err error) {
		if err == nil {
			return
		}
		mu.Lock()
		snap.Warnings = append(snap.Warnings, fmt.Sprintf("%s: %v", label, err))
		if label != "" {
			seen := false
			for _, existing := range snap.FailedSections {
				if existing == label {
					seen = true
					break
				}
			}
			if !seen {
				snap.FailedSections = append(snap.FailedSections, label)
			}
		}
		mu.Unlock()
	}

	health, hErr := c.Health(ctx)
	if hErr != nil {
		addWarn("health", hErr)
		return snap
	}
	snap.Reachable = true
	snap.Health = health

	var wg sync.WaitGroup
	wg.Add(7)

	go func() {
		defer wg.Done()
		u, err := c.CurrentUser(ctx)
		if err != nil {
			addWarn("auth", err)
			return
		}
		mu.Lock()
		snap.User = u
		snap.AuthOK = !u.IsGuest
		mu.Unlock()
	}()
	go func() {
		defer wg.Done()
		items, err := c.ListProjects(ctx)
		if err != nil {
			addWarn("projects", err)
			return
		}
		mu.Lock()
		snap.Projects = items
		mu.Unlock()
	}()
	go func() {
		defer wg.Done()
		items, err := c.ListRepositories(ctx)
		if err != nil {
			addWarn("repositories", err)
			return
		}
		mu.Lock()
		snap.Repositories = items
		mu.Unlock()
	}()
	go func() {
		defer wg.Done()
		items, err := c.ListWorkItems(ctx, projectID, "", "")
		if err != nil {
			addWarn("workItems", err)
			return
		}
		mu.Lock()
		snap.WorkItems = items
		mu.Unlock()
	}()
	go func() {
		defer wg.Done()
		items, err := c.ListIssues(ctx, projectID)
		if err != nil {
			addWarn("issues", err)
			return
		}
		mu.Lock()
		snap.Issues = items
		mu.Unlock()
	}()
	go func() {
		defer wg.Done()
		items, err := c.ListRuns(ctx, projectID)
		if err != nil {
			addWarn("runs", err)
			return
		}
		mu.Lock()
		snap.Runs = items
		mu.Unlock()
	}()
	go func() {
		defer wg.Done()
		items, err := c.ListReviews(ctx, projectID, 40)
		if err != nil {
			addWarn("reviews", err)
			return
		}
		mu.Lock()
		snap.Reviews = items
		mu.Unlock()
	}()
	wg.Wait()
	return snap
}

type HTTPStatusError struct {
	StatusCode int
	Message    string
	body       []byte
}

func (e *HTTPStatusError) Error() string { return e.Message }

func (c *Client) getJSON(ctx context.Context, path string, dest any) error {
	body, status, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	if status >= 400 {
		return &HTTPStatusError{StatusCode: status, body: body, Message: fmt.Sprintf("GET %s returned HTTP %d: %s", path, status, extractAPIError(body))}
	}
	if err := json.Unmarshal(body, dest); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	return nil
}

func (c *Client) postJSON(ctx context.Context, path string, payload any, dest any) error {
	return c.doJSON(ctx, http.MethodPost, path, payload, dest)
}

func (c *Client) doJSON(ctx context.Context, method, path string, payload any, dest any) error {
	var r io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		r = bytes.NewReader(raw)
	}
	body, status, err := c.do(ctx, method, path, r)
	if err != nil {
		return err
	}
	if status >= 400 {
		return &HTTPStatusError{StatusCode: status, body: body, Message: fmt.Sprintf("%s %s returned HTTP %d: %s", method, path, status, extractAPIError(body))}
	}
	if dest != nil && len(body) > 0 {
		if err := json.Unmarshal(body, dest); err != nil {
			return fmt.Errorf("decode %s: %w", path, err)
		}
	}
	return nil
}

func (c *Client) do(ctx context.Context, method, path string, body io.Reader) ([]byte, int, error) {
	data, status, _, err := c.doConditional(ctx, method, path, body, "")
	return data, status, err
}

func (c *Client) doConditional(ctx context.Context, method, path string, body io.Reader, etag string) ([]byte, int, string, error) {
	if c.baseURL == "" {
		return nil, 0, "", errors.New("server URL is empty")
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return nil, 0, "", err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	limit := int64(4 << 20)
	if method == http.MethodGet && strings.HasPrefix(path, "/api/v1/work-items") {
		limit = 16 << 20
	}
	var data []byte
	resp, err := doWithRetry(c.http, req, func(resp *http.Response) error {
		defer resp.Body.Close()
		var readErr error
		data, readErr = io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if int64(len(data)) > limit {
			return fmt.Errorf("%s %s: response exceeds %d MiB", method, path, limit>>20)
		}
		return readErr
	})
	if err != nil {
		return nil, 0, "", err
	}
	return data, resp.StatusCode, resp.Header.Get("ETag"), nil
}

// A nil consume hands the live body to the caller. Never replay a partial stream.
func doWithRetry(client *http.Client, req *http.Request, consume func(*http.Response) error) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		resp, err := client.Do(req)
		transient := false
		if err == nil {
			switch resp.StatusCode {
			case 502, 503, 504:
				transient = true
			}
			if consume != nil {
				err = consume(resp)
			}
		}
		var netErr net.Error
		if req.Method != http.MethodGet || attempt >= 2 || (!transient && !errors.As(err, &netErr) && !errors.Is(err, io.ErrUnexpectedEOF)) {
			return resp, err
		}
		if resp != nil && consume == nil {
			resp.Body.Close()
		}
		delay := []time.Duration{200 * time.Millisecond, 600 * time.Millisecond}[attempt]
		select {
		case <-req.Context().Done():
			return nil, req.Context().Err()
		case <-time.After(delay*3/4 + rand.N(delay/2)):
		}
	}
}

func extractAPIError(body []byte) string {
	var e struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &e); err == nil {
		if e.Error != "" {
			return e.Error
		}
		if e.Message != "" {
			return e.Message
		}
	}
	txt := strings.TrimSpace(string(body))
	if len(txt) > 200 {
		txt = txt[:200] + "..."
	}
	return txt
}

func strField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

// WorkItemDetail mirrors GET /api/v1/work-items/:id.
type WorkItemDetail struct {
	WorkItem         domain.WorkItem        `json:"workItem"`
	CurrentCandidate *domain.Candidate      `json:"currentCandidate,omitempty"`
	Candidates       []domain.Candidate     `json:"candidates"`
	Entries          []domain.WorkItemEntry `json:"entries"`
	Subtasks         []domain.WorkItem      `json:"subtasks"`
}

func workItemsAPIPath(workItemID string) string {
	return "/api/v1/work-items/" + url.PathEscape(strings.TrimSpace(workItemID))
}

// GetWorkItemSyncState fetches GET /api/v1/work-items and computes a deterministic sync revision.
func (c *Client) GetWorkItemSyncState(ctx context.Context, projectID string) (CollabSyncState, error) {
	c.cacheMu.Lock()
	cached := c.states[projectID]
	c.cacheMu.Unlock()
	q := url.Values{}
	if strings.TrimSpace(projectID) != "" {
		q.Set("projectId", strings.TrimSpace(projectID))
	}
	path := "/api/v1/work-items"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	raw, status, etag, err := c.doConditional(ctx, http.MethodGet, path, nil, cached.etag)
	var out CollabSyncState
	if err != nil {
		return out, err
	}
	if status == http.StatusNotModified {
		if cached.etag == "" {
			return out, errors.New("sync state missing for 304")
		}
		return cached.state, nil
	}
	if status >= 400 {
		return out, &HTTPStatusError{StatusCode: status, body: raw, Message: extractAPIError(raw)}
	}
	var resp struct {
		Items []domain.WorkItem `json:"items"`
		Total int               `json:"total"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return out, err
	}
	items := append([]domain.WorkItem(nil), resp.Items...)
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	h := sha256.New()
	var latest time.Time
	for _, it := range items {
		fmt.Fprintf(h, "%s|%s|%s|%d|%d|%d|%s\n", it.ID, it.Status, it.DeliveryStage, it.ContextVersion, it.DecisionRevision, it.ActiveRound, it.CurrentCandidateID)
		if it.UpdatedAt.After(latest) {
			latest = it.UpdatedAt
		}
	}
	out = CollabSyncState{
		Revision:   hex.EncodeToString(h.Sum(nil))[:16],
		TopicCount: max(resp.Total, len(items)),
	}
	if !latest.IsZero() {
		out.LatestUpdatedAt = latest.UTC().Format(time.RFC3339Nano)
	}
	c.cacheMu.Lock()
	c.states[projectID] = syncCacheEntry{etag: etag, state: out}
	c.cacheMu.Unlock()
	return out, nil
}

func (c *Client) SmartEntryWorkItem(ctx context.Context, req map[string]any) (map[string]any, error) {
	var out map[string]any
	err := c.postJSON(ctx, "/api/v1/work-items/smart-entry", req, &out)
	return out, err
}

func (c *Client) ListWorkItems(ctx context.Context, projectID, view, status string) ([]domain.WorkItem, error) {
	q := url.Values{}
	if strings.TrimSpace(projectID) != "" {
		q.Set("projectId", strings.TrimSpace(projectID))
	}
	if strings.TrimSpace(view) != "" {
		q.Set("view", strings.TrimSpace(view))
	}
	if strings.TrimSpace(status) != "" {
		q.Set("status", strings.TrimSpace(status))
	}
	path := "/api/v1/work-items"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var wrap struct {
		Items []domain.WorkItem `json:"items"`
	}
	if err := c.getJSON(ctx, path, &wrap); err != nil {
		return nil, err
	}
	if wrap.Items == nil {
		return []domain.WorkItem{}, nil
	}
	return wrap.Items, nil
}

func (c *Client) CreateWorkItem(ctx context.Context, req map[string]any) (domain.WorkItem, error) {
	var wrap struct {
		WorkItem domain.WorkItem `json:"workItem"`
	}
	err := c.postJSON(ctx, "/api/v1/work-items", req, &wrap)
	return wrap.WorkItem, err
}

func (c *Client) GetWorkItem(ctx context.Context, workItemID string) (WorkItemDetail, error) {
	var out WorkItemDetail
	err := c.getJSON(ctx, workItemsAPIPath(workItemID), &out)
	return out, err
}

func (c *Client) UpdateWorkItem(ctx context.Context, workItemID string, req map[string]any) (domain.WorkItem, error) {
	var wrap struct {
		WorkItem domain.WorkItem `json:"workItem"`
	}
	err := c.doJSON(ctx, http.MethodPatch, workItemsAPIPath(workItemID), req, &wrap)
	return wrap.WorkItem, err
}

func (c *Client) DeleteWorkItem(ctx context.Context, workItemID string) error {
	return c.doJSON(ctx, http.MethodDelete, workItemsAPIPath(workItemID), nil, nil)
}

func (c *Client) CreateWorkItemSubtask(ctx context.Context, workItemID string, req map[string]any) (map[string]any, error) {
	var out map[string]any
	err := c.postJSON(ctx, workItemsAPIPath(workItemID)+"/subtasks", req, &out)
	return out, err
}

func (c *Client) UpdateWorkItemPolicy(ctx context.Context, workItemID string, req map[string]any) (domain.WorkItem, error) {
	var wrap struct {
		WorkItem domain.WorkItem `json:"workItem"`
	}
	err := c.doJSON(ctx, http.MethodPut, workItemsAPIPath(workItemID)+"/policy", req, &wrap)
	return wrap.WorkItem, err
}

func (c *Client) DispatchWorkItem(ctx context.Context, workItemID string, req map[string]any) (map[string]any, error) {
	var out map[string]any
	err := c.postJSON(ctx, workItemsAPIPath(workItemID)+"/dispatch", req, &out)
	return out, err
}

func (c *Client) CreateWorkItemEntry(ctx context.Context, workItemID string, req map[string]any) (domain.WorkItemEntry, error) {
	var wrap struct {
		Entry domain.WorkItemEntry `json:"entry"`
	}
	err := c.postJSON(ctx, workItemsAPIPath(workItemID)+"/entries", req, &wrap)
	return wrap.Entry, err
}

func (c *Client) PatchWorkItemEntry(ctx context.Context, workItemID, entryID string, req map[string]any) (domain.WorkItemEntry, error) {
	var wrap struct {
		Entry domain.WorkItemEntry `json:"entry"`
	}
	err := c.doJSON(ctx, http.MethodPatch, workItemsAPIPath(workItemID)+"/entries/"+url.PathEscape(strings.TrimSpace(entryID)), req, &wrap)
	return wrap.Entry, err
}

func (c *Client) ListWorkItemCandidates(ctx context.Context, workItemID string) ([]domain.Candidate, string, error) {
	var wrap struct {
		Candidates         []domain.Candidate `json:"candidates"`
		CurrentCandidateID string             `json:"currentCandidateId"`
	}
	err := c.getJSON(ctx, workItemsAPIPath(workItemID)+"/candidates", &wrap)
	return wrap.Candidates, wrap.CurrentCandidateID, err
}

func (c *Client) CreateWorkItemCandidate(ctx context.Context, workItemID string, req map[string]any) (domain.Candidate, domain.WorkItem, error) {
	var wrap struct {
		Candidate domain.Candidate `json:"candidate"`
		WorkItem  domain.WorkItem  `json:"workItem"`
	}
	err := c.postJSON(ctx, workItemsAPIPath(workItemID)+"/candidates", req, &wrap)
	return wrap.Candidate, wrap.WorkItem, err
}

func (c *Client) GetWorkItemDeliverySheet(ctx context.Context, workItemID string) (domain.WorkItemDeliverySheet, error) {
	var out domain.WorkItemDeliverySheet
	err := c.getJSON(ctx, workItemsAPIPath(workItemID)+"/delivery-sheet", &out)
	return out, err
}

func (c *Client) CreateWorkItemConfirmChallenge(ctx context.Context, workItemID, candidateID, action string) (domain.WorkItemConfirmChallenge, error) {
	var out domain.WorkItemConfirmChallenge
	path := workItemsAPIPath(workItemID) + "/candidates/" + url.PathEscape(strings.TrimSpace(candidateID)) + "/confirm-challenge"
	err := c.postJSON(ctx, path, map[string]any{"action": action}, &out)
	return out, err
}

func (c *Client) RecordWorkItemReview(ctx context.Context, workItemID, candidateID string, req map[string]any) (map[string]any, error) {
	var out map[string]any
	path := workItemsAPIPath(workItemID) + "/candidates/" + url.PathEscape(strings.TrimSpace(candidateID)) + "/reviews"
	err := c.postJSON(ctx, path, req, &out)
	return out, err
}

func (c *Client) RunWorkItemAutomatedReview(ctx context.Context, workItemID, candidateID string, req map[string]any) (map[string]any, error) {
	var out map[string]any
	path := workItemsAPIPath(workItemID) + "/candidates/" + url.PathEscape(strings.TrimSpace(candidateID)) + "/reviews/run"
	err := c.postJSON(ctx, path, req, &out)
	return out, err
}

func (c *Client) AckWorkItemBlindSpots(ctx context.Context, workItemID, candidateID string, req map[string]any) (map[string]any, error) {
	var out map[string]any
	path := workItemsAPIPath(workItemID) + "/candidates/" + url.PathEscape(strings.TrimSpace(candidateID)) + "/blindspots/ack"
	err := c.postJSON(ctx, path, req, &out)
	return out, err
}

func (c *Client) RecordWorkItemSignoff(ctx context.Context, workItemID, candidateID string, req map[string]any) (map[string]any, error) {
	var out map[string]any
	path := workItemsAPIPath(workItemID) + "/candidates/" + url.PathEscape(strings.TrimSpace(candidateID)) + "/signoffs"
	err := c.postJSON(ctx, path, req, &out)
	return out, err
}

func (c *Client) GetWorkItemTMHImpact(ctx context.Context, workItemID, candidateID string) (map[string]any, error) {
	var out map[string]any
	path := workItemsAPIPath(workItemID) + "/candidates/" + url.PathEscape(strings.TrimSpace(candidateID)) + "/tmh-impact"
	err := c.getJSON(ctx, path, &out)
	return out, err
}

func (c *Client) RunWorkItemAutoTest(ctx context.Context, workItemID, candidateID string, req map[string]any) (map[string]any, error) {
	var out map[string]any
	path := workItemsAPIPath(workItemID) + "/candidates/" + url.PathEscape(strings.TrimSpace(candidateID)) + "/autotest/run"
	err := c.postJSON(ctx, path, req, &out)
	return out, err
}

func (c *Client) GetWorkItemTraceReplay(ctx context.Context, workItemID, candidateID string) (map[string]any, error) {
	var out map[string]any
	path := workItemsAPIPath(workItemID) + "/candidates/" + url.PathEscape(strings.TrimSpace(candidateID)) + "/trace-replay"
	err := c.getJSON(ctx, path, &out)
	return out, err
}

func (c *Client) PinTraceReplayGuardrail(ctx context.Context, workItemID, candidateID string, req map[string]any) (map[string]any, error) {
	var out map[string]any
	path := workItemsAPIPath(workItemID) + "/candidates/" + url.PathEscape(strings.TrimSpace(candidateID)) + "/trace-replay/pin"
	err := c.postJSON(ctx, path, req, &out)
	return out, err
}

func (c *Client) GetWorkItemROI(ctx context.Context, workItemID string) (domain.WorkItemROI, error) {
	var out domain.WorkItemROI
	err := c.getJSON(ctx, workItemsAPIPath(workItemID)+"/roi", &out)
	return out, err
}

func (c *Client) DownloadWorkItemCandidateSnapshot(ctx context.Context, workItemID, candidateID string) (*http.Response, error) {
	path := workItemsAPIPath(workItemID) + "/candidates/" + url.PathEscape(strings.TrimSpace(candidateID)) + "/snapshot"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	var tr http.RoundTripper = apiTransport
	if c.http != nil && c.http.Transport != nil {
		tr = c.http.Transport
	}
	client := &http.Client{Transport: tr, Timeout: 5 * time.Minute}
	resp, err := doWithRetry(client, req, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		return nil, &HTTPStatusError{StatusCode: resp.StatusCode, body: raw, Message: fmt.Sprintf("snapshot returned HTTP %d: %s", resp.StatusCode, extractAPIError(raw))}
	}
	return resp, nil
}

// ---------- Taste Graph (/api/v1/taste/*) ----------

func (c *Client) GetTasteReport(ctx context.Context, projectID string) (domain.TasteReport, error) {
	var out domain.TasteReport
	path := "/api/v1/taste/report"
	if strings.TrimSpace(projectID) != "" {
		path += "?projectId=" + url.QueryEscape(strings.TrimSpace(projectID))
	}
	err := c.getJSON(ctx, path, &out)
	return out, err
}

func (c *Client) UpsertServerTasteAtoms(ctx context.Context, projectID string, atoms []domain.TasteAtom) ([]domain.TasteAtom, error) {
	var wrap struct {
		OK    bool               `json:"ok"`
		Atoms []domain.TasteAtom `json:"atoms"`
	}
	err := c.postJSON(ctx, "/api/v1/taste/atoms", map[string]any{
		"projectId": strings.TrimSpace(projectID),
		"atoms":     atoms,
	}, &wrap)
	return wrap.Atoms, err
}

func (c *Client) DistillTasteFromWorkItem(ctx context.Context, workItemID, note string) (map[string]any, error) {
	var out map[string]any
	err := c.postJSON(ctx, "/api/v1/taste/distill-from-work-item", map[string]any{
		"workItemId": strings.TrimSpace(workItemID),
		"note":       strings.TrimSpace(note),
	}, &out)
	return out, err
}

func (c *Client) PublishServerTasteAtom(ctx context.Context, atomID, projectID, scope string, mandatory, promoteAsRule bool) (map[string]any, error) {
	var out map[string]any
	err := c.postJSON(ctx, "/api/v1/taste/publish", map[string]any{
		"atomId":        strings.TrimSpace(atomID),
		"projectId":     strings.TrimSpace(projectID),
		"scope":         strings.TrimSpace(scope),
		"mandatory":     mandatory,
		"promoteAsRule": promoteAsRule,
	}, &out)
	return out, err
}

// ---------- Project Members & KB ----------

func (c *Client) ListProjectMembers(ctx context.Context, projectID string) (map[string]any, error) {
	pid := strings.TrimSpace(projectID)
	var proj struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		OwnerID int64  `json:"ownerId"`
		Members []struct {
			UserID int64  `json:"userId"`
			Role   string `json:"role"`
		} `json:"members"`
	}
	if err := c.getJSON(ctx, "/api/projects/"+url.PathEscape(pid), &proj); err != nil {
		return nil, err
	}
	type userRow struct {
		ID          int64  `json:"id"`
		LoginName   string `json:"loginName"`
		ChineseName string `json:"chineseName"`
	}
	var users []userRow
	_ = c.getJSON(ctx, "/api/users", &users)
	userByID := make(map[int64]userRow, len(users))
	for _, u := range users {
		userByID[u.ID] = u
	}
	seen := map[int64]bool{}
	members := make([]map[string]any, 0, len(proj.Members)+1)
	addMember := func(uid int64, role string) {
		if uid <= 0 || seen[uid] {
			return
		}
		seen[uid] = true
		u := userByID[uid]
		display := strings.TrimSpace(u.ChineseName)
		if display == "" {
			display = strings.TrimSpace(u.LoginName)
		}
		if display == "" {
			display = fmt.Sprintf("user-%d", uid)
		}
		members = append(members, map[string]any{
			"userId":      uid,
			"loginName":   u.LoginName,
			"chineseName": u.ChineseName,
			"displayName": display,
			"role":        role,
			"canWrite":    !strings.EqualFold(strings.TrimSpace(role), "viewer"),
		})
	}
	if proj.OwnerID > 0 {
		addMember(proj.OwnerID, "owner")
	}
	for _, m := range proj.Members {
		addMember(m.UserID, m.Role)
	}
	return map[string]any{
		"ok":        true,
		"projectId": proj.ID,
		"members":   members,
	}, nil
}

func (c *Client) ProxyGet(ctx context.Context, path string) (map[string]any, error) {
	var out map[string]any
	err := c.getJSON(ctx, path, &out)
	return out, err
}

func (c *Client) ProxyPost(ctx context.Context, path string, body any) (map[string]any, error) {
	var out map[string]any
	err := c.postJSON(ctx, path, body, &out)
	return out, err
}

// StreamADEEvents opens a long-lived SSE stream to the remote server's /api/v1/events endpoint.
func (c *Client) StreamADEEvents(ctx context.Context) (*http.Response, error) {
	if strings.TrimSpace(c.baseURL) == "" {
		return nil, errors.New("serverUrl is not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/v1/events", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/event-stream")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	var tr http.RoundTripper = apiTransport
	if c.http != nil && c.http.Transport != nil {
		tr = c.http.Transport
	}
	client := &http.Client{Transport: tr}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, &HTTPStatusError{StatusCode: resp.StatusCode, body: raw, Message: extractAPIError(raw)}
	}
	return resp, nil
}

// SyncWorkspaceSessions pushes one or more cross-device workspace/session checkpoints to the server.
func (c *Client) SyncWorkspaceSessions(ctx context.Context, payload map[string]any) ([]domain.WorkspaceSessionSync, int, error) {
	var out struct {
		OK       bool                          `json:"ok"`
		Items    []domain.WorkspaceSessionSync `json:"items"`
		Notified int                           `json:"notified"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/workspace-sessions/sync", payload, &out); err != nil {
		return nil, 0, err
	}
	return out.Items, out.Notified, nil
}

// ListWorkspaceSessions fetches synced workspace/session checkpoints from the server.
func (c *Client) ListWorkspaceSessions(ctx context.Context, scope, projectID string) ([]domain.WorkspaceSessionSync, error) {
	q := url.Values{}
	if strings.TrimSpace(scope) != "" {
		q.Set("scope", strings.TrimSpace(scope))
	}
	if strings.TrimSpace(projectID) != "" {
		q.Set("projectId", strings.TrimSpace(projectID))
	}
	ep := "/api/v1/workspace-sessions"
	if enc := q.Encode(); enc != "" {
		ep += "?" + enc
	}
	var out struct {
		Items []domain.WorkspaceSessionSync `json:"items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, ep, nil, &out); err != nil {
		return nil, err
	}
	if out.Items == nil {
		return []domain.WorkspaceSessionSync{}, nil
	}
	return out.Items, nil
}

// GetWorkspaceSession fetches a single synced workspace/session checkpoint including full handoff notes.
func (c *Client) GetWorkspaceSession(ctx context.Context, id string) (domain.WorkspaceSessionSync, error) {
	var out struct {
		Item domain.WorkspaceSessionSync `json:"item"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/workspace-sessions/"+url.PathEscape(strings.TrimSpace(id)), nil, &out); err != nil {
		return domain.WorkspaceSessionSync{}, err
	}
	return out.Item, nil
}

// NotifyWorkspaceSession asks the server to send a synced key-work summary to the project's Feishu/Bot channel.
func (c *Client) NotifyWorkspaceSession(ctx context.Context, id, projectID, note string) (int, error) {
	var out struct {
		OK     bool `json:"ok"`
		Queued int  `json:"queued"`
	}
	body := map[string]any{}
	if strings.TrimSpace(projectID) != "" {
		body["projectId"] = strings.TrimSpace(projectID)
	}
	if strings.TrimSpace(note) != "" {
		body["note"] = strings.TrimSpace(note)
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/workspace-sessions/"+url.PathEscape(strings.TrimSpace(id))+"/notify", body, &out); err != nil {
		return 0, err
	}
	return out.Queued, nil
}

// SendHubDeviceHeartbeat posts device presence and capabilities to /api/v1/hub/devices/heartbeat.
func (c *Client) SendHubDeviceHeartbeat(ctx context.Context, payload map[string]any) (map[string]any, error) {
	var out map[string]any
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/hub/devices/heartbeat", payload, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ReportHubTokenUsage submits token accounting events to /api/v1/hub/usage/report.
func (c *Client) ReportHubTokenUsage(ctx context.Context, deviceID, deviceName string, events []map[string]any) (map[string]any, error) {
	var out map[string]any
	body := map[string]any{
		"deviceId":   strings.TrimSpace(deviceID),
		"deviceName": strings.TrimSpace(deviceName),
		"events":     events,
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/hub/usage/report", body, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// FetchHubOverview fetches lightweight Cloud Hub overview metrics for the signed-in user.
func (c *Client) FetchHubOverview(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/hub/overview?scope=mine&range=14d", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// FetchHubRuntimeKeys fetches authorized device-syncable keys (masked summaries for team-shared keys).
func (c *Client) FetchHubRuntimeKeys(ctx context.Context, deviceID string) (map[string]any, error) {
	ep := "/api/v1/hub/devices/runtime-keys"
	if did := strings.TrimSpace(deviceID); did != "" {
		ep += "?deviceId=" + url.QueryEscape(did)
	}
	var out map[string]any
	if err := c.doJSON(ctx, http.MethodGet, ep, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}
