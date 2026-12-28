package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentflow/internal/codereview"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/webuddykb"

	"github.com/gin-gonic/gin"
)

// ============================================================================
// Webuddy Loose-Coupled Multi-Agent MCP Gateway v2 (/mcp/v2)
//
// Design Principles:
// - Host-agnostic: Works identically for WorkBuddy, Cursor, Claude Code, Codex,
//   CodeBuddy, Windsurf, or any custom Agent without binding to a specific IDE.
// - Session-independent calls: No private Webuddy workflow state machine required.
// - 9 orthogonal atomic tools:
//     1. context_save   2. context_get
//     3. kb_search      4. kb_impact      5. kb_chain
//     6. review_run     7. review_get
//     8. verify_run     9. verify_get
// - Security: Enforces project-level authorization, sensitive file guard,
//   never exposes approve/gate.pass to agents, and logs compact audit entries.
// ============================================================================

type sharedContextEntry struct {
	ProjectID string    `json:"projectId"`
	Key       string    `json:"key"`
	Revision  int       `json:"revision"`
	Digest    string    `json:"digest"`
	Content   string    `json:"content"`
	Tags      []string  `json:"tags,omitempty"`
	UpdatedBy string    `json:"updatedBy"`
	Client    string    `json:"client,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type mcpAuditEntry struct {
	Timestamp   time.Time `json:"ts"`
	Actor       string    `json:"actor"`
	TokenID     string    `json:"tokenId,omitempty"`
	ClientInfo  string    `json:"clientInfo,omitempty"`
	Tool        string    `json:"tool"`
	ProjectID   string    `json:"projectId,omitempty"`
	ResourceRef string    `json:"resourceRef,omitempty"`
	Status      string    `json:"status"` // ok | denied | error
	LatencyMs   int64     `json:"latencyMs"`
}

type tokenScopePolicy struct {
	ProjectIDs []string `json:"projectIds,omitempty"`
	Scopes     []string `json:"scopes,omitempty"`
}

type sharedContextStore struct {
	mu                sync.RWMutex
	path              string
	loaded            bool
	loadedPath        string
	loadedRepo        *repo.PlatformStateRepo
	loadErr           error
	auditFlushPending bool
	entries           map[string]sharedContextEntry // key: projectID + "|" + key
	audits            []mcpAuditEntry
	tokenPolicies     map[string]tokenScopePolicy // key: tokenID
}

var defaultMCPv2Store = &sharedContextStore{
	entries:       map[string]sharedContextEntry{},
	tokenPolicies: map[string]tokenScopePolicy{},
}

func (s *sharedContextStore) resolvePath() string {
	if p := strings.TrimSpace(os.Getenv("AGENTFLOW_MCP_V2_STORE")); p != "" {
		return p
	}
	if s.path != "" {
		return s.path
	}
	if dataDir := strings.TrimSpace(os.Getenv("WEBUDDY_DATA_DIR")); dataDir != "" {
		return filepath.Join(dataDir, "mcp_v2.json")
	}
	home, _ := os.UserHomeDir()
	if home == "" {
		return "/tmp/.webuddy-mcp-v2.json"
	}
	return filepath.Join(home, ".webuddy-mcp-v2.json")
}

func (s *sharedContextStore) resetLocked() {
	s.loaded = false
	s.loadedPath = ""
	s.loadedRepo = nil
	s.auditFlushPending = false
	s.entries = map[string]sharedContextEntry{}
	s.audits = nil
	s.tokenPolicies = map[string]tokenScopePolicy{}
	s.loadErr = nil
}

func (s *sharedContextStore) ensureLoadedLocked() {
	p, ps := s.resolvePath(), adePlatformStateRepo()
	if s.loaded && s.loadedPath == p && s.loadedRepo == ps {
		return
	}
	s.resetLocked()
	s.loadedPath, s.loadedRepo = p, ps

	raw, found, err := loadADEPlatformStateJSON("mcp_v2", p)
	// The old home file is a read-only fallback. An explicit override
	// must never pick up another user's token policies.
	if err == nil && !found && strings.TrimSpace(os.Getenv("AGENTFLOW_MCP_V2_STORE")) == "" {
		if home, homeErr := os.UserHomeDir(); homeErr == nil && home != "" {
			if legacy := filepath.Join(home, ".webuddy-mcp-v2.json"); legacy != p {
				raw, found, err = loadADEPlatformStateJSON("mcp_v2", legacy)
			}
		}
	}
	if err != nil {
		s.loadErr = err
		s.loaded = false
		return
	}
	if !found {
		s.loaded = true
		return
	}
	var disk struct {
		Entries       map[string]sharedContextEntry `json:"entries"`
		Audits        []mcpAuditEntry               `json:"audits"`
		TokenPolicies map[string]tokenScopePolicy   `json:"tokenPolicies"`
	}
	if err := json.Unmarshal(raw, &disk); err != nil {
		s.loadErr = fmt.Errorf("mcp v2 store corrupt: %w", err)
		s.loaded = false
		return
	}
	if disk.Entries != nil {
		s.entries = disk.Entries
	}
	s.audits = disk.Audits
	if disk.TokenPolicies != nil {
		s.tokenPolicies = disk.TokenPolicies
	}
	s.loaded = true
}

func (s *sharedContextStore) policyLoadError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLoadedLocked()
	return s.loadErr
}

func (s *sharedContextStore) saveLocked() error {
	s.auditFlushPending = false
	if s.loadErr != nil {
		return s.loadErr
	}
	if len(s.audits) > 500 {
		s.audits = s.audits[len(s.audits)-500:]
	}
	err := saveADEPlatformStateJSON("mcp_v2", map[string]any{
		"entries":       s.entries,
		"audits":        s.audits,
		"tokenPolicies": s.tokenPolicies,
	})
	if err != nil {
		s.loaded = false
	}
	return err
}

var allowedMCPv2Scopes = map[string]bool{
	"kb:read":       true,
	"context:read":  true,
	"context:write": true,
	"review:read":   true,
	"review:run":    true,
	"verify:read":   true,
	"verify:run":    true,
}

func validateMCPv2TokenPolicyInput(scopes []string) error {
	for _, raw := range scopes {
		sc := strings.TrimSpace(raw)
		if sc == "" {
			continue
		}
		if !allowedMCPv2Scopes[sc] {
			return fmt.Errorf("不支持的 MCP v2 权限标识: %q", sc)
		}
	}
	return nil
}

func normalizeStringSlice(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, raw := range in {
		v := strings.TrimSpace(raw)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func (s *sharedContextStore) setTokenPolicy(tokenID string, projectIDs, scopes []string) (tokenScopePolicy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLoadedLocked()
	if s.loadErr != nil {
		return tokenScopePolicy{}, s.loadErr
	}
	pol := tokenScopePolicy{
		ProjectIDs: normalizeStringSlice(projectIDs),
		Scopes:     normalizeStringSlice(scopes),
	}
	if len(pol.ProjectIDs) == 0 && len(pol.Scopes) == 0 {
		delete(s.tokenPolicies, tokenID)
	} else {
		s.tokenPolicies[tokenID] = pol
	}
	if err := s.saveLocked(); err != nil {
		return tokenScopePolicy{}, err
	}
	return pol, nil
}

func (s *sharedContextStore) getTokenPolicy(tokenID string) tokenScopePolicy {
	if strings.TrimSpace(tokenID) == "" {
		return tokenScopePolicy{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLoadedLocked()
	return s.tokenPolicies[tokenID]
}

func (s *sharedContextStore) deleteTokenPolicy(tokenID string) {
	if strings.TrimSpace(tokenID) == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLoadedLocked()
	delete(s.tokenPolicies, tokenID)
	s.saveLocked()
}

func (s *sharedContextStore) listAuditsFiltered(limit int, allow func(mcpAuditEntry) bool) []mcpAuditEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLoadedLocked()
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	out := make([]mcpAuditEntry, 0, limit)
	for i := len(s.audits) - 1; i >= 0 && len(out) < limit; i-- {
		if allow == nil || allow(s.audits[i]) {
			out = append(out, s.audits[i])
		}
	}
	return out
}

func requiredScopeForMCPv2Tool(tool string) (primary string, aliases []string) {
	switch tool {
	case "project_list", "skill_list", "skill_get", "env_self_heal", "workbench_brief":
		return "kb:read", []string{"context:read", "context:write", "review:read", "review:run", "verify:read", "verify:run"}
	case "issue_get":
		return "context:read", []string{"kb:read", "context:write", "review:read", "review:run", "verify:read", "verify:run"}
	case "issue_create":
		return "context:write", nil
	case "kb_search", "kb_impact", "kb_chain":
		return "kb:read", nil
	case "context_get":
		return "context:read", []string{"context:write", "kb:read"}
	case "context_save":
		return "context:write", nil
	case "review_get":
		return "review:read", []string{"review:run"}
	case "review_run":
		return "review:run", nil
	case "verify_get":
		return "verify:read", []string{"verify:run"}
	case "verify_run":
		return "verify:run", nil
	case "verify_report_local":
		return "verify:run", []string{"context:write", "review:run"}
	default:
		return "mcp:unknown", nil
	}
}

func (p tokenScopePolicy) allowsTool(tool string) (bool, string) {
	if len(p.Scopes) == 0 {
		return true, ""
	}
	primary, aliases := requiredScopeForMCPv2Tool(tool)
	allowed := map[string]bool{primary: true}
	for _, a := range aliases {
		allowed[a] = true
	}
	for _, sc := range p.Scopes {
		if sc == "*" || sc == "all" || allowed[sc] {
			return true, ""
		}
	}
	return false, fmt.Sprintf("Token 权限不足：当前密钥缺少 %s 权限，禁止调用 %s", primary, tool)
}

func (p tokenScopePolicy) allowsProject(projectID string) (bool, string) {
	if len(p.ProjectIDs) == 0 || strings.TrimSpace(projectID) == "" {
		return true, ""
	}
	for _, pid := range p.ProjectIDs {
		if pid == "*" || pid == projectID {
			return true, ""
		}
	}
	return false, fmt.Sprintf("Token 权限不足：当前密钥未授权访问项目 (projectId=%s)", projectID)
}

func (s *sharedContextStore) recordAudit(e mcpAuditEntry) {
	s.mu.Lock()
	s.ensureLoadedLocked()
	s.audits = append(s.audits, e)
	if len(s.audits) > 500 {
		s.audits = s.audits[len(s.audits)-500:]
	}
	// Coalesce read-only calls without flushing a stale cache after a rebind.
	targetPath, targetRepo := s.loadedPath, s.loadedRepo
	needTimer := targetRepo != nil && !s.auditFlushPending && s.loadErr == nil
	if needTimer {
		s.auditFlushPending = true
	}
	s.mu.Unlock()
	if needTimer {
		time.AfterFunc(2*time.Second, func() {
			s.mu.Lock()
			if s.auditFlushPending && s.loadedPath == targetPath && s.loadedRepo == targetRepo &&
				s.resolvePath() == targetPath && adePlatformStateRepo() == targetRepo {
				_ = s.saveLocked()
			}
			s.mu.Unlock()
		})
	}
}

func (s *sharedContextStore) saveContext(projectID, key, content string, tags []string, expectedRev int, actor, client string) (sharedContextEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLoadedLocked()

	composite := projectID + "|" + key
	cur, exists := s.entries[composite]
	if expectedRev > 0 && cur.Revision != expectedRev {
		return cur, fmt.Errorf("CONTEXT_CONFLICT: 当前版本为 rev %d（期望 rev %d），请先调用 context_get 获取最新版本后再合并更新", cur.Revision, expectedRev)
	}
	nextRev := 1
	if exists {
		nextRev = cur.Revision + 1
	}
	sum := sha256.Sum256([]byte(content))
	entry := sharedContextEntry{
		ProjectID: projectID,
		Key:       key,
		Revision:  nextRev,
		Digest:    hex.EncodeToString(sum[:])[:16],
		Content:   content,
		Tags:      tags,
		UpdatedBy: actor,
		Client:    client,
		UpdatedAt: time.Now().UTC(),
	}
	s.entries[composite] = entry
	if err := s.saveLocked(); err != nil {
		if exists {
			s.entries[composite] = cur
		} else {
			delete(s.entries, composite)
		}
		return sharedContextEntry{}, err
	}
	return entry, nil
}

func (s *sharedContextStore) getContext(projectID, key, query string) ([]sharedContextEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLoadedLocked()

	if key != "" {
		if e, ok := s.entries[projectID+"|"+key]; ok {
			return []sharedContextEntry{e}, true
		}
		return nil, false
	}
	q := strings.ToLower(strings.TrimSpace(query))
	var out []sharedContextEntry
	for _, e := range s.entries {
		if projectID != "" && e.ProjectID != projectID {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(e.Key+" "+e.Content+" "+strings.Join(e.Tags, " ")), q) {
			continue
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	if len(out) > 10 {
		out = out[:10]
	}
	return out, len(out) > 0
}

// ---------- Handler ----------

type webuddyMCPv2Handlers struct {
	*deps
	kb         *webuddyKBHandlers
	codeReview *codeReviewHandlers
	autoTest   *webuddyAutoTestHandlers
}

// GET /api/mcp/v2/audits?limit=50
func (h *webuddyMCPv2Handlers) listAudits(c *gin.Context) {
	if authRequired() {
		if _, ok := h.requestUser(c.Request, true); !ok {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
			return
		}
	}
	limit, _ := strconv.Atoi(c.Query("limit"))
	var allow func(mcpAuditEntry) bool
	if authRequired() && !h.isPlatformAdmin(c.Request) {
		visible := h.visibleProjectIDSetForRequest(c.Request)
		user, _ := h.requestUser(c.Request, true)
		allow = func(a mcpAuditEntry) bool {
			if a.ProjectID != "" && visible[a.ProjectID] {
				return true
			}
			return a.ProjectID == "" && user != nil && a.Actor == user.LoginName
		}
	}
	audits := defaultMCPv2Store.listAuditsFiltered(limit, allow)
	c.JSON(http.StatusOK, gin.H{"audits": audits})
}

func (h *webuddyMCPv2Handlers) handle(c *gin.Context) {
	if c.Request.Method != http.MethodPost {
		c.Header("Allow", "POST")
		c.JSON(http.StatusMethodNotAllowed, gin.H{"error": "MCP v2 accepts JSON-RPC POST requests"})
		return
	}
	var req agentToolRPCRequest
	dec := json.NewDecoder(io.LimitReader(c.Request.Body, 4<<20))
	dec.UseNumber()
	if err := dec.Decode(&req); err != nil {
		c.JSON(http.StatusBadRequest, agentToolRPCResponse{
			JSONRPC: "2.0",
			Error:   &agentToolRPCError{Code: -32700, Message: "parse error", Data: err.Error()},
		})
		return
	}
	if req.Method == "notifications/initialized" || req.Method == "notifications/cancelled" || (req.ID == nil && strings.HasPrefix(req.Method, "notifications/")) {
		c.Status(http.StatusAccepted)
		return
	}
	switch req.Method {
	case "initialize":
		c.JSON(http.StatusOK, agentToolRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": "2025-03-26",
				"capabilities":    map[string]any{"tools": map[string]any{}, "resources": map[string]any{}},
				"serverInfo":      map[string]any{"name": "webuddy-mcp-v2", "version": "2.3.0"},
			},
		})
	case "ping":
		c.JSON(http.StatusOK, agentToolRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}})
	case "resources/list":
		c.JSON(http.StatusOK, agentToolRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"resources": []map[string]any{
					{
						"uri":         "webuddy://projects",
						"name":        "已授权项目与仓库列表",
						"description": "当前账号/密钥有权访问的 Webuddy 项目 ID、项目名称与已登记代码仓库地址",
						"mimeType":    "application/json",
					},
				},
			},
		})
	case "resources/read":
		var params struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || strings.TrimSpace(params.URI) == "" {
			c.JSON(http.StatusOK, agentToolRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &agentToolRPCError{Code: -32602, Message: "invalid params: uri is required"},
			})
			return
		}
		if strings.TrimSpace(params.URI) != "webuddy://projects" {
			c.JSON(http.StatusOK, agentToolRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &agentToolRPCError{Code: -32002, Message: "resource not found: " + params.URI},
			})
			return
		}
		projs := h.listAuthorizedProjects(c.Request, "")
		raw, _ := json.Marshal(map[string]any{"ok": true, "count": len(projs), "projects": projs})
		c.JSON(http.StatusOK, agentToolRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"contents": []map[string]any{
					{
						"uri":      "webuddy://projects",
						"mimeType": "application/json",
						"text":     string(raw),
					},
				},
			},
		})
	case "tools/list":
		c.JSON(http.StatusOK, agentToolRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": webuddyMCPv2ToolSpecs()},
		})
	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			c.JSON(http.StatusOK, agentToolRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &agentToolRPCError{Code: -32602, Message: "invalid params", Data: err.Error()},
			})
			return
		}
		start := time.Now()
		actor := "local"
		if u, ok := h.requestUser(c.Request, true); ok && u != nil && u.LoginName != "" {
			actor = u.LoginName
		}
		tokenID := h.requestTokenID(c.Request)
		pol := h.requestTokenPolicy(c.Request)
		clientInfo := strings.TrimSpace(c.GetHeader("X-MCP-Client"))
		if clientInfo == "" {
			clientInfo = strings.TrimSpace(c.GetHeader("User-Agent"))
		}

		var (
			resPayload any
			pid, ref   string
			err        error
		)
		if ok, reason := pol.allowsTool(params.Name); !ok {
			err = fmt.Errorf("%s", reason)
		} else {
			resPayload, pid, ref, err = h.dispatchTool(c.Request.Context(), c.Request, actor, clientInfo, params.Name, params.Arguments)
		}
		status := "ok"
		if err != nil {
			status = "error"
			if strings.Contains(err.Error(), "无权") || strings.Contains(err.Error(), "禁止") || strings.Contains(err.Error(), "权限不足") {
				status = "denied"
			}
		}
		defaultMCPv2Store.recordAudit(mcpAuditEntry{
			Timestamp:   time.Now().UTC(),
			Actor:       actor,
			TokenID:     tokenID,
			ClientInfo:  clipRunText(clientInfo, 80),
			Tool:        params.Name,
			ProjectID:   pid,
			ResourceRef: clipRunText(ref, 120),
			Status:      status,
			LatencyMs:   time.Since(start).Milliseconds(),
		})
		if err != nil {
			errText := err.Error()
			if resPayload != nil {
				if payloadJSON, merr := json.Marshal(resPayload); merr == nil {
					errText = errText + "\n" + string(payloadJSON)
				}
			}
			errResult := map[string]any{
				"isError": true,
				"content": []map[string]any{{"type": "text", "text": errText}},
			}
			if resPayload != nil {
				errResult["structuredContent"] = resPayload
			}
			c.JSON(http.StatusOK, agentToolRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result:  errResult,
			})
			return
		}
		raw, _ := json.Marshal(resPayload)
		c.JSON(http.StatusOK, agentToolRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]any{{"type": "text", "text": string(raw)}},
			},
		})
	default:
		c.JSON(http.StatusOK, agentToolRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &agentToolRPCError{Code: -32601, Message: "method not found: " + req.Method},
		})
	}
}

type resolvedMCPTarget struct {
	ProjectID string
	RepoID    string
	RepoPath  string
	CloneURL  string
}

type mcpRepoSummary struct {
	RepoID        string `json:"repoId"`
	Name          string `json:"name"`
	CloneURL      string `json:"cloneUrl,omitempty"`
	DefaultBranch string `json:"defaultBranch,omitempty"`
}

type mcpProjectSummary struct {
	ProjectID    string           `json:"projectId"`
	Name         string           `json:"name"`
	Description  string           `json:"description,omitempty"`
	Repositories []mcpRepoSummary `json:"repositories"`
}

func (h *webuddyMCPv2Handlers) listAuthorizedProjects(r *http.Request, query string) []mcpProjectSummary {
	tokPol := h.requestTokenPolicy(r)
	visible := h.visibleProjectsForRequest(r, h.repo.Projects())
	reposByProj := map[string][]mcpRepoSummary{}
	for _, rp := range h.repo.Repositories() {
		reposByProj[rp.ProjectID] = append(reposByProj[rp.ProjectID], mcpRepoSummary{
			RepoID:        rp.ID,
			Name:          firstNonEmpty(rp.Name, rp.ID),
			CloneURL:      firstNonEmpty(rp.CloneURL, rp.WebURL),
			DefaultBranch: rp.DefaultBranch,
		})
	}
	q := strings.ToLower(strings.TrimSpace(query))
	out := make([]mcpProjectSummary, 0, len(visible))
	for _, p := range visible {
		if ok, _ := tokPol.allowsProject(p.ID); !ok {
			continue
		}
		repos := reposByProj[p.ID]
		if repos == nil {
			repos = []mcpRepoSummary{}
		}
		item := mcpProjectSummary{
			ProjectID:    p.ID,
			Name:         firstNonEmpty(p.Name, p.ID),
			Description:  strings.TrimSpace(p.Description),
			Repositories: repos,
		}
		if q != "" {
			matched := strings.Contains(strings.ToLower(item.ProjectID), q) ||
				strings.Contains(strings.ToLower(item.Name), q) ||
				strings.Contains(strings.ToLower(item.Description), q)
			if !matched {
				for _, rp := range repos {
					if strings.Contains(strings.ToLower(rp.Name), q) ||
						strings.Contains(strings.ToLower(rp.CloneURL), q) ||
						strings.Contains(strings.ToLower(rp.RepoID), q) {
						matched = true
						break
					}
				}
			}
			if !matched {
				continue
			}
		}
		out = append(out, item)
	}
	return out
}

func formatProjectCandidatesHint(projects []mcpProjectSummary) string {
	if len(projects) == 0 {
		return "当前账号下暂无已授权项目，可先在 Webuddy 创建或加入项目。"
	}
	limit := len(projects)
	if limit > 8 {
		limit = 8
	}
	parts := make([]string, 0, limit)
	for i := 0; i < limit; i++ {
		p := projects[i]
		repoURL := ""
		if len(p.Repositories) > 0 {
			repoURL = firstNonEmpty(p.Repositories[0].CloneURL, p.Repositories[0].Name)
		}
		if repoURL != "" {
			parts = append(parts, fmt.Sprintf("%s（%s，仓库：%s）", p.ProjectID, p.Name, repoURL))
		} else {
			parts = append(parts, fmt.Sprintf("%s（%s）", p.ProjectID, p.Name))
		}
	}
	suffix := ""
	if len(projects) > limit {
		suffix = fmt.Sprintf(" 等共 %d 个项目", len(projects))
	}
	return "可先调用 project_list 查看完整列表。当前已授权项目：" + strings.Join(parts, "；") + suffix
}

func (h *webuddyMCPv2Handlers) resolveAuthorizedTarget(r *http.Request, args map[string]any, requireRepo bool) (resolvedMCPTarget, error) {
	strArg := func(k string) string {
		if v, ok := args[k].(string); ok {
			return strings.TrimSpace(v)
		}
		return ""
	}
	pid := strArg("projectId")
	rp := strings.TrimRight(strArg("repoPath"), "/")
	remoteArg := normalizeGitRemoteForMatch(strArg("repoRemote"))

	tokPol := h.requestTokenPolicy(r)
	if pid != "" {
		// Allow friendly lookup by exact project Name (case-insensitive) if ID doesn't match directly.
		visList := h.visibleProjectsForRequest(r, h.repo.Projects())
		idFound := false
		for _, p := range visList {
			if p.ID == pid {
				idFound = true
				break
			}
		}
		if !idFound {
			for _, p := range visList {
				if strings.EqualFold(strings.TrimSpace(p.Name), pid) {
					if ok, _ := tokPol.allowsProject(p.ID); ok {
						pid = p.ID
						break
					}
				}
			}
		}
	}

	var visibleProjects map[string]bool
	if authRequired() {
		visibleProjects = h.visibleProjectIDSetForRequest(r)
		if pid != "" && !visibleProjects[pid] {
			return resolvedMCPTarget{}, fmt.Errorf("无权访问目标项目 (projectId=%s)", pid)
		}
	}
	if pid != "" {
		if ok, reason := tokPol.allowsProject(pid); !ok {
			return resolvedMCPTarget{}, fmt.Errorf("%s", reason)
		}
	}

	var matchedRepos []resolvedMCPTarget
	for _, repo := range h.repo.Repositories() {
		if visibleProjects != nil && !visibleProjects[repo.ProjectID] {
			continue
		}
		if ok, _ := tokPol.allowsProject(repo.ProjectID); !ok {
			continue
		}
		if pid != "" && repo.ProjectID != pid {
			continue
		}
		lp := strings.TrimRight(strings.TrimSpace(repo.LocalPath), "/")
		if lp == "" {
			lp = strings.TrimRight(strings.TrimSpace(remoteMirrorDirForRepo(repo)), "/")
		}
		item := resolvedMCPTarget{
			ProjectID: repo.ProjectID,
			RepoID:    repo.ID,
			RepoPath:  lp,
			CloneURL:  firstNonEmpty(repo.CloneURL, repo.WebURL),
		}
		if rp != "" && (lp == rp || repo.ID == rp) {
			return item, nil
		}
		if remoteArg != "" {
			rk := normalizeGitRemoteForMatch(item.CloneURL)
			if rk != "" && (rk == remoteArg || strings.HasSuffix(rk, "/"+remoteArg)) {
				return item, nil
			}
		}
		matchedRepos = append(matchedRepos, item)
	}

	if remoteArg != "" {
		return resolvedMCPTarget{}, fmt.Errorf("未在已授权项目中找到匹配 repoRemote=%q 的代码仓库。%s", strArg("repoRemote"), formatProjectCandidatesHint(h.listAuthorizedProjects(r, "")))
	}
	if rp != "" {
		if authRequired() {
			return resolvedMCPTarget{}, fmt.Errorf("无权访问未注册或非当前授权项目的仓库路径")
		}
		return resolvedMCPTarget{ProjectID: pid, RepoPath: rp}, nil
	}

	if len(matchedRepos) == 1 {
		return matchedRepos[0], nil
	}
	if pid != "" && !requireRepo {
		return resolvedMCPTarget{ProjectID: pid}, nil
	}
	if len(matchedRepos) == 0 {
		if !requireRepo {
			vis := h.visibleProjectsForRequest(r, h.repo.Projects())
			var allowed []string
			for _, p := range vis {
				if ok, _ := tokPol.allowsProject(p.ID); ok {
					allowed = append(allowed, p.ID)
				}
			}
			if len(allowed) == 1 {
				return resolvedMCPTarget{ProjectID: allowed[0]}, nil
			}
		}
		return resolvedMCPTarget{}, fmt.Errorf("请提供 projectId 或 repoRemote（git remote URL）以定位目标项目。%s", formatProjectCandidatesHint(h.listAuthorizedProjects(r, "")))
	}
	return resolvedMCPTarget{}, fmt.Errorf("存在多个可访问仓库，请传入 repoRemote 或 projectId 指定目标项目。%s", formatProjectCandidatesHint(h.listAuthorizedProjects(r, "")))
}

// StructuredFindingBrief enriches review findings with exact IDE jump URIs and line numbers.
type StructuredFindingBrief struct {
	ID         string `json:"id"`
	Severity   string `json:"severity"` // blocking | advisory
	File       string `json:"file,omitempty"`
	Line       int    `json:"line,omitempty"`
	Detail     string `json:"detail"`
	CursorURI  string `json:"cursorUri,omitempty"`
	VSCodeURI  string `json:"vscodeUri,omitempty"`
}

var findingFileLineRE = regexp.MustCompile(`([A-Za-z0-9_./-]+\.[A-Za-z0-9]{1,8}):(\d+)`)

func enrichFindingsWithJumpLinks(repoPath string, blocking, advisory []string) []StructuredFindingBrief {
	var out []StructuredFindingBrief
	build := func(kind string, items []string) {
		for i, text := range items {
			f := StructuredFindingBrief{
				ID:       fmt.Sprintf("%s:%d", kind, i),
				Severity: kind,
				Detail:   text,
			}
			if m := findingFileLineRE.FindStringSubmatch(text); len(m) == 3 {
				f.File = m[1]
				f.Line, _ = strconv.Atoi(m[2])
				if repoPath != "" && f.Line > 0 {
					abs := filepath.Join(repoPath, f.File)
					f.CursorURI = fmt.Sprintf("cursor://file/%s:%d", strings.TrimPrefix(abs, "/"), f.Line)
					f.VSCodeURI = fmt.Sprintf("vscode://file/%s:%d", strings.TrimPrefix(abs, "/"), f.Line)
				}
			}
			out = append(out, f)
		}
	}
	build("blocking", blocking)
	build("advisory", advisory)
	return out
}

func (h *webuddyMCPv2Handlers) dispatchTool(
	ctx context.Context,
	httpReq *http.Request,
	actor, clientInfo, name string,
	args map[string]any,
) (any, string, string, error) {
	strArg := func(k string) string {
		if v, ok := args[k].(string); ok {
			return strings.TrimSpace(v)
		}
		return ""
	}
	intArg := func(k string) int {
		switch v := args[k].(type) {
		case json.Number:
			n, _ := v.Int64()
			return int(n)
		case float64:
			return int(v)
		default:
			return 0
		}
	}

	switch name {
	case "project_list":
		q := strArg("query")
		projs := h.listAuthorizedProjects(httpReq, q)
		pol := h.requestTokenPolicy(httpReq)
		scopes := pol.Scopes
		if len(scopes) == 0 {
			scopes = []string{"* (full /mcp/v2 access)"}
		}
		return map[string]any{
			"ok":    true,
			"count": len(projs),
			"identity": map[string]any{
				"actor":             actor,
				"scopes":            scopes,
				"allowedProjectIds": pol.ProjectIDs,
			},
			"projects": projs,
			"hint":     "调用 issue_get / skill_list / skill_get / context_get / kb_search / review_get / verify_get 时可传入上述 projectId 或仓库 cloneUrl（作为 repoRemote）。",
		}, "", q, nil

	case "skill_list":
		pidArg := strArg("projectId")
		q := strings.ToLower(strArg("query"))
		vis := h.visibleProjectIDSetForRequest(httpReq)
		wfs := h.repo.Workflows()
		items := make([]map[string]any, 0, len(wfs))
		for _, wf := range wfs {
			if wf.Status != "" && wf.Status != "published" && !wf.Generic {
				continue
			}
			if !wf.Generic && authRequired() && !vis[wf.ProjectID] && !wf.Shared {
				continue
			}
			if pidArg != "" && !wf.Generic && wf.ProjectID != pidArg && !wf.Shared {
				continue
			}
			scene := classifySkillScene(wf)
			hay := strings.ToLower(wf.ID + " " + wf.Name + " " + wf.Description + " " + scene)
			if q != "" && !strings.Contains(hay, q) {
				continue
			}
			stages := make([]map[string]any, 0, len(wf.Nodes))
			gates := 0
			for _, n := range wf.Nodes {
				isGate := n.Type == "approval"
				if isGate {
					gates++
				}
				stages = append(stages, map[string]any{
					"id":                    n.ID,
					"name":                  n.Name,
					"type":                  n.Type,
					"requiresHumanApproval": isGate,
				})
			}
			scope := "project"
			if wf.Generic {
				scope = "builtin_pstack"
			} else if wf.Shared {
				scope = "shared"
			}
			items = append(items, map[string]any{
				"skillId":       wf.ID,
				"name":          wf.Name,
				"scene":         scene,
				"summary":       wf.Description,
				"scope":         scope,
				"projectId":     wf.ProjectID,
				"stageCount":    len(stages),
				"approvalGates": gates,
				"stages":        stages,
			})
		}
		return map[string]any{
			"ok":     true,
			"count":  len(items),
			"skills": items,
			"hint":   "调用 skill_get(skillId=...) 获取该场景 Skill 的完整执行阶段、提示词规则与人工拍板门禁。",
		}, pidArg, q, nil

	case "skill_get":
		skillID := strArg("skillId")
		if skillID == "" {
			skillID = strArg("workflowId")
		}
		if skillID == "" {
			return nil, "", "", fmt.Errorf("请提供 skillId（可先调用 skill_list 查看可用场景 Skill）")
		}
		vis := h.visibleProjectIDSetForRequest(httpReq)
		wf, ok := h.repo.Workflow(skillID)
		if !ok {
			if tpl, tplOK := h.repo.GenericTemplateByWorkflow(skillID); tplOK {
				wf = tpl.Workflow
				ok = true
			}
		}
		if !ok {
			return nil, "", skillID, fmt.Errorf("未找到指定 Skill/SOP (skillId=%s)", skillID)
		}
		if !wf.Generic && !wf.Shared && authRequired() && !vis[wf.ProjectID] {
			return nil, wf.ProjectID, skillID, fmt.Errorf("无权访问该项目 Skill (projectId=%s)", wf.ProjectID)
		}
		agentByID := map[string]domain.AgentDefinition{}
		for _, a := range h.repo.Agents() {
			agentByID[a.ID] = a
		}
		if tpl, tplOK := h.repo.GenericTemplateByWorkflow(wf.ID); tplOK {
			for _, a := range tpl.Agents {
				if _, exists := agentByID[a.ID]; !exists {
					agentByID[a.ID] = a
				}
			}
		}
		var md strings.Builder
		md.WriteString("# " + wf.Name + "\n\n")
		if strings.TrimSpace(wf.Description) != "" {
			md.WriteString(strings.TrimSpace(wf.Description) + "\n\n")
		}
		stages := make([]map[string]any, 0, len(wf.Nodes))
		for i, n := range wf.Nodes {
			isGate := n.Type == "approval"
			roleName := ""
			rolePrompt := ""
			if ag, exists := agentByID[n.AgentID]; exists {
				roleName = ag.Name
				rolePrompt = strings.TrimSpace(ag.Prompt)
			}
			instruction := strings.TrimSpace(n.TaskPrompt)
			if instruction == "" {
				instruction = rolePrompt
			}
			stages = append(stages, map[string]any{
				"index":                 i + 1,
				"id":                    n.ID,
				"name":                  n.Name,
				"type":                  n.Type,
				"roleName":              roleName,
				"requiresHumanApproval": isGate,
				"instruction":           instruction,
			})
			md.WriteString(fmt.Sprintf("## %d. %s", i+1, n.Name))
			if isGate {
				md.WriteString("（人工拍板点）")
			}
			md.WriteString("\n")
			if instruction != "" {
				md.WriteString(instruction + "\n\n")
			} else {
				md.WriteString("按阶段目标执行并产出验证证据。\n\n")
			}
		}
		assets := collectWorkflowSkillAssets(h.repo, wf)
		return map[string]any{
			"ok":                   true,
			"skillId":              wf.ID,
			"name":                 wf.Name,
			"scene":                classifySkillScene(wf),
			"summary":              wf.Description,
			"projectId":            wf.ProjectID,
			"generic":              wf.Generic,
			"stages":               stages,
			"resources":            assets,
			"resourceCount":        len(assets),
			"instructionsMarkdown": md.String(),
		}, wf.ProjectID, skillID, nil

	case "env_self_heal":
		action := strings.ToLower(strings.TrimSpace(strArg("action")))
		if action == "" {
			action = "scan"
		}
		pid := strings.TrimSpace(strArg("projectId"))
		reason := strings.TrimSpace(strArg("reason"))
		vis := h.visibleProjectIDSetForRequest(httpReq)
		if pid != "" && authRequired() && !vis[pid] {
			return nil, pid, action, fmt.Errorf("无权对项目 %s 执行环境自愈", pid)
		}
		switch action {
		case "scan", "sync_repo_default_branch", "ensure_shared_sandbox":
			scope := vis
			if pid != "" {
				scope = map[string]bool{pid: true}
			}
			fixed, checked := runSelfHealScan(ctx, h.repo, scope, "agent-mcp")
			return map[string]any{
				"ok":           true,
				"action":       action,
				"checkedRepos": checked,
				"fixedCount":   len(fixed),
				"fixed":        fixed,
				"hint":         "所有自愈动作已自动记入「效能与治理 › 自愈与异常复盘台账」，供团队定期回顾固化。",
			}, pid, action, nil
		case "record_incident":
			symptom := strings.TrimSpace(strArg("symptom"))
			if symptom == "" {
				symptom = reason
			}
			if symptom == "" {
				return nil, pid, action, fmt.Errorf("record_incident 需要提供 symptom 或 reason")
			}
			inc := defaultSelfHealStore.Record(SelfHealIncident{
				ProjectID:     pid,
				Category:      "agent_self_heal",
				Actor:         "agent-mcp",
				Symptom:       symptom,
				RootCause:     strings.TrimSpace(strArg("rootCause")),
				AutoFixAction: strings.TrimSpace(strArg("autoFixAction")),
				Status:        "needs_review",
			})
			return map[string]any{
				"ok":       true,
				"incident": inc,
			}, pid, inc.ID, nil
		default:
			return nil, pid, action, fmt.Errorf("不支持的自愈动作 %q（支持：scan | sync_repo_default_branch | ensure_shared_sandbox | record_incident）", action)
		}

	case "issue_get":
		issueID := strArg("issueId")
		pol := h.requestTokenPolicy(httpReq)
		vis := h.visibleProjectIDSetForRequest(httpReq)
		if issueID != "" {
			iss, ok := h.repo.Issue(issueID)
			if !ok {
				return nil, "", issueID, fmt.Errorf("未找到需求工单 (issueId=%s)", issueID)
			}
			if authRequired() && !vis[iss.ProjectID] {
				return nil, iss.ProjectID, issueID, fmt.Errorf("无权访问目标项目的需求工单 (projectId=%s)", iss.ProjectID)
			}
			if ok, reason := pol.allowsProject(iss.ProjectID); !ok {
				return nil, iss.ProjectID, issueID, fmt.Errorf("%s", reason)
			}
			var latestRun any
			if runs := h.repo.Runs(); len(runs) > 0 {
				var best *domain.Run
				for i := range runs {
					if runs[i].ExecutionContext.IssueID == iss.ID {
						if best == nil || runs[i].UpdatedAt.After(best.UpdatedAt) {
							rCopy := runs[i]
							best = &rCopy
						}
					}
				}
				if best != nil {
					latestRun = map[string]any{
						"runId":      best.ID,
						"status":     best.Status,
						"workflowId": best.WorkflowID,
						"updatedAt":  best.UpdatedAt,
					}
				}
			}
			var latestReview any
			if h.codeReview != nil && h.codeReview.svc != nil {
				for _, rec := range h.codeReview.svc.ListReviews("", 100) {
					if rec.IssueID == iss.ID {
						latestReview = map[string]any{
							"reviewId": rec.ID,
							"round":    max(1, rec.Round),
							"verdict":  rec.Verdict,
							"title":    rec.Title,
						}
						break
					}
				}
			}
			reqDocCtx := ""
			if h.codeReview != nil {
				reqDocCtx = h.codeReview.projectRequirementDocContext(iss.ProjectID)
			}
			return map[string]any{
				"ok": true,
				"issue": map[string]any{
					"id":          iss.ID,
					"number":      iss.Number,
					"projectId":   iss.ProjectID,
					"title":       iss.Title,
					"description": iss.Description,
					"status":      iss.Status,
					"priority":    iss.Priority,
					"workflowId":  iss.WorkflowID,
					"baseBranch":  iss.BaseBranch,
					"updatedAt":   iss.UpdatedAt,
				},
				"latestRun":       latestRun,
				"latestReview":    latestReview,
				"requirementDocs": reqDocCtx,
			}, iss.ProjectID, iss.ID, nil
		}
		// List mode: optional projectId/repoRemote, status, query, limit
		filterPID := ""
		if strArg("projectId") != "" || strArg("repoRemote") != "" {
			tgt, err := h.resolveAuthorizedTarget(httpReq, args, false)
			if err != nil {
				return nil, "", "", err
			}
			filterPID = tgt.ProjectID
		}
		statusFilter := strings.ToLower(strArg("status"))
		q := strings.ToLower(strArg("query"))
		limit := intArg("limit")
		if limit <= 0 {
			limit = 20
		}
		if limit > 50 {
			limit = 50
		}
		allIssues := h.repo.Issues()
		sort.Slice(allIssues, func(i, j int) bool {
			return allIssues[i].UpdatedAt.After(allIssues[j].UpdatedAt)
		})
		statusCounts := map[string]int{}
		items := make([]map[string]any, 0, limit)
		for _, iss := range allIssues {
			if authRequired() && !vis[iss.ProjectID] {
				continue
			}
			if ok, _ := pol.allowsProject(iss.ProjectID); !ok {
				continue
			}
			if filterPID != "" && iss.ProjectID != filterPID {
				continue
			}
			st := strings.ToLower(strings.TrimSpace(iss.Status))
			statusCounts[st]++
			if statusFilter == "active" {
				if st == "done" || st == "closed" || st == "cancelled" {
					continue
				}
			} else if statusFilter != "" && st != statusFilter {
				continue
			}
			if q != "" && !strings.Contains(strings.ToLower(iss.ID+" "+iss.Title+" "+iss.Description), q) {
				continue
			}
			if len(items) < limit {
				items = append(items, map[string]any{
					"id":        iss.ID,
					"number":    iss.Number,
					"projectId": iss.ProjectID,
					"title":     iss.Title,
					"status":    iss.Status,
					"priority":  iss.Priority,
					"updatedAt": iss.UpdatedAt,
				})
			}
		}
		return map[string]any{
			"ok":           true,
			"mode":         "list",
			"projectId":    filterPID,
			"count":        len(items),
			"statusCounts": statusCounts,
			"issues":       items,
		}, filterPID, firstNonEmpty(statusFilter, q), nil

	case "context_save":
		tgt, err := h.resolveAuthorizedTarget(httpReq, args, false)
		if err != nil {
			return nil, "", "", err
		}
		key := strArg("key")
		content := strArg("content")
		if key == "" || content == "" {
			return nil, tgt.ProjectID, key, fmt.Errorf("context_save 需要提供 key（如需求号/任务标识）与 content")
		}
		var tags []string
		if rawTags, ok := args["tags"].([]any); ok {
			for _, t := range rawTags {
				if ts, ok := t.(string); ok && strings.TrimSpace(ts) != "" {
					tags = append(tags, strings.TrimSpace(ts))
				}
			}
		}
		entry, err := defaultMCPv2Store.saveContext(tgt.ProjectID, key, content, tags, intArg("expected_revision"), actor, clientInfo)
		if err != nil {
			return map[string]any{"conflict": true, "latest": entry}, tgt.ProjectID, key, err
		}
		return map[string]any{"ok": true, "context": entry}, tgt.ProjectID, key, nil

	case "context_get":
		tgt, err := h.resolveAuthorizedTarget(httpReq, args, false)
		if err != nil {
			return nil, "", "", err
		}
		key := strArg("key")
		query := strArg("query")
		entries, found := defaultMCPv2Store.getContext(tgt.ProjectID, key, query)
		return map[string]any{
			"ok":        true,
			"projectId": tgt.ProjectID,
			"found":     found,
			"entries":   entries,
		}, tgt.ProjectID, firstNonEmpty(key, query), nil

	case "kb_search", "kb_impact", "kb_chain":
		tgt, err := h.resolveAuthorizedTarget(httpReq, args, true)
		if err != nil {
			return nil, "", "", err
		}
		svc := webuddykb.NewService()
		var raw json.RawMessage
		switch name {
		case "kb_search":
			raw, err = svc.Search(ctx, tgt.RepoPath, strArg("query"), intArg("limit"))
		case "kb_impact":
			raw, err = svc.Impact(ctx, tgt.RepoPath, strArg("target"), intArg("depth"))
		case "kb_chain":
			raw, err = svc.Chain(ctx, tgt.RepoPath, strArg("query"), intArg("flows"))
		}
		if err != nil {
			return nil, tgt.ProjectID, tgt.RepoPath, err
		}
		var parsed any
		_ = json.Unmarshal(raw, &parsed)
		return map[string]any{
			"ok":        true,
			"projectId": tgt.ProjectID,
			"repoId":    tgt.RepoID,
			"data":      parsed,
		}, tgt.ProjectID, firstNonEmpty(strArg("query"), strArg("target")), nil

	case "review_run":
		mode := strings.ToLower(firstNonEmpty(strArg("mode"), "preflight"))
		tgt, err := h.resolveAuthorizedTarget(httpReq, args, mode != "preflight")
		if err != nil {
			return nil, "", "", err
		}
		if mode == "preflight" {
			diffText := strArg("diff")
			if diffText == "" {
				return nil, tgt.ProjectID, "", fmt.Errorf("mode=preflight 需要提供本地 diff 文本；如需服务端基于真实提交审查，请传 mode=commit 及 baseRef/headRef")
			}
			// Fast deterministic preflight: 14K split + binary check + hardcoded secret scan + changed file summary
			parts := codereview.PackDiffParts(diffText, codereview.PartSize)
			var preFindings []StructuredFindingBrief
			secretRe := regexp.MustCompile(`(?i)(sk-[a-z0-9]{20,}|ghp_[a-z0-9]{20,}|AKIA[0-9A-Z]{16}|-----BEGIN [A-Z ]*PRIVATE KEY-----)`)
			for i, p := range parts {
				if secretRe.MatchString(p.Text) {
					preFindings = append(preFindings, StructuredFindingBrief{
						ID:       fmt.Sprintf("preflight-secret:%d", i),
						Severity: "blocking",
						File:     strings.TrimPrefix(p.Header, "diff --git "),
						Detail:   "检测到疑似硬编码密钥或私钥内容，请立即移除并改用环境变量/密钥管理",
					})
				}
			}
			return map[string]any{
				"ok":               true,
				"tier":             "preflight",
				"canUnlockDeliver": false,
				"projectId":        tgt.ProjectID,
				"totalParts":       len(parts),
				"binaryDetected":   codereview.DetectBinary(diffText),
				"findings":         preFindings,
				"note":             "本地预检仅作开发期快速提示，不可作为正式交付门禁凭证；Push 后调用 review_run(mode=commit) 获取可信审查凭证。",
			}, tgt.ProjectID, "preflight", nil
		}
		// Commit-bound authoritative review (strictly forbids client-supplied diff!)
		if strArg("diff") != "" {
			return nil, tgt.ProjectID, "", fmt.Errorf("mode=commit 必须基于服务端真实 Git 提交范围（baseRef/headRef），禁止传入客户端自定义 diff")
		}
		baseRef := strArg("baseRef")
		parentReviewID := strArg("parentReviewId")
		headRef := firstNonEmpty(strArg("headRef"), "HEAD")
		defBranch := ""
		if h.repo != nil && tgt.ProjectID != "" {
			for _, rp := range h.repo.Repositories() {
				if rp.ProjectID == tgt.ProjectID && strings.TrimSpace(rp.DefaultBranch) != "" {
					if tgt.RepoPath == "" || strings.TrimRight(strings.TrimSpace(rp.LocalPath), "/") == strings.TrimRight(strings.TrimSpace(tgt.RepoPath), "/") {
						defBranch = strings.TrimSpace(rp.DefaultBranch)
						break
					}
				}
			}
		}
		issueID := strArg("issueId")
		reqCtx := ""
		if issueID != "" && h.repo != nil {
			if iss, ok := h.repo.Issue(issueID); ok {
				reqCtx = fmt.Sprintf("关联需求 [%s] %s\n%s", iss.ID, strings.TrimSpace(iss.Title), strings.TrimSpace(iss.Description))
			}
		} else if parentReviewID != "" && h.codeReview != nil && h.codeReview.svc != nil && h.repo != nil {
			if pdet, perr := h.codeReview.svc.GetReview(parentReviewID); perr == nil && pdet.Review.IssueID != "" {
				if iss, ok := h.repo.Issue(pdet.Review.IssueID); ok {
					reqCtx = fmt.Sprintf("关联需求 [%s] %s\n%s", iss.ID, strings.TrimSpace(iss.Title), strings.TrimSpace(iss.Description))
				}
			}
		}
		if reqCtx == "" && h.codeReview != nil {
			reqCtx = h.codeReview.projectRequirementDocContext(tgt.ProjectID)
		}
		expCtx := ""
		if h.codeReview != nil {
			expCtx = h.codeReview.teamExperienceContext(tgt.ProjectID)
		}
		rec, err := h.codeReview.svc.RunAutomatedReview(ctx, codereview.RunAutomatedReviewInput{
			ProjectID:             tgt.ProjectID,
			IssueID:               issueID,
			RunID:                 strArg("runId"),
			ParentReviewID:        parentReviewID,
			RequirementContext:    reqCtx,
			TeamExperienceContext: expCtx,
			RepoPath:              tgt.RepoPath,
			DefaultBranch:         defBranch,
			BaseRef:               baseRef,
			HeadRef:               headRef,
			Title:                 strArg("title"),
			Writer:                actor,
		}, actor, h.codeReview.diagnoser)
		if err != nil {
			return nil, tgt.ProjectID, headRef, err
		}
		return map[string]any{
			"ok":             true,
			"tier":           "commit_bound",
			"reviewId":       rec.ID,
			"round":          max(1, rec.Round),
			"parentReviewId": rec.ParentReviewID,
			"issueId":        rec.IssueID,
			"baseCommit":     rec.BaseCommit,
			"headCommit":     rec.HeadCommit,
			"verdict":        rec.Verdict,
			"complete":       rec.Complete,
			"delta":          rec.Delta,
			"carry":          rec.Carry,
			"binding":        rec.Binding,
			"findings":       enrichFindingsWithJumpLinks(rec.RepoPath, rec.Blocking, rec.Advisory),
			"signoffUrl":     fmt.Sprintf("/#/codereview?reviewId=%s", rec.ID),
		}, tgt.ProjectID, rec.ID, nil

	case "review_get":
		rid := strArg("reviewId")
		issueFilter := strArg("issueId")
		if rid == "" && issueFilter != "" {
			// Allow querying the latest review by issueId so Agents can pick up rework without memorizing reviewId.
			vis := h.visibleProjectIDSetForRequest(httpReq)
			for _, rec := range h.codeReview.svc.ListReviews("", 200) {
				if rec.IssueID != issueFilter {
					continue
				}
				if authRequired() && !vis[rec.ProjectID] {
					continue
				}
				if ok, _ := h.requestTokenPolicy(httpReq).allowsProject(rec.ProjectID); !ok {
					continue
				}
				rid = rec.ID
				break
			}
			if rid == "" {
				return nil, "", issueFilter, fmt.Errorf("未找到工单 %s 关联的代码审查记录", issueFilter)
			}
		}
		if rid == "" {
			// List mode: return recent authorized code reviews (optionally filtered by projectId/repoRemote/state)
			filterPID := ""
			if strArg("projectId") != "" || strArg("repoRemote") != "" {
				tgt, err := h.resolveAuthorizedTarget(httpReq, args, false)
				if err != nil {
					return nil, "", "", err
				}
				filterPID = tgt.ProjectID
			}
			stateFilter := strings.ToLower(strArg("state"))
			limit := intArg("limit")
			if limit <= 0 {
				limit = 10
			}
			if limit > 30 {
				limit = 30
			}
			vis := h.visibleProjectIDSetForRequest(httpReq)
			pol := h.requestTokenPolicy(httpReq)
			var list []map[string]any
			for _, rec := range h.codeReview.svc.ListReviews("", 200) {
				if authRequired() && !vis[rec.ProjectID] {
					continue
				}
				if ok, _ := pol.allowsProject(rec.ProjectID); !ok {
					continue
				}
				if filterPID != "" && rec.ProjectID != filterPID {
					continue
				}
				det, derr := h.codeReview.svc.GetReview(rec.ID)
				if derr != nil {
					continue
				}
				ev := h.codeReview.evaluateReviewState(ctx, det)
				if stateFilter != "" && strings.ToLower(ev.State) != stateFilter {
					continue
				}
				list = append(list, map[string]any{
					"reviewId":      rec.ID,
					"projectId":     rec.ProjectID,
					"issueId":       rec.IssueID,
					"title":         rec.Title,
					"round":         max(1, rec.Round),
					"verdict":       rec.Verdict,
					"state":         ev.State,
					"gatePassed":    ev.GatePassed,
					"stale":         ev.Stale,
					"blockingCount": len(rec.Blocking),
					"createdAt":     rec.CreatedAt,
				})
				if len(list) >= limit {
					break
				}
			}
			return map[string]any{
				"ok":        true,
				"mode":      "list",
				"projectId": filterPID,
				"count":     len(list),
				"reviews":   list,
			}, filterPID, stateFilter, nil
		}
		detail, err := h.codeReview.svc.GetReview(rid)
		if err != nil {
			return nil, "", rid, err
		}
		if authRequired() {
			vis := h.visibleProjectIDSetForRequest(httpReq)
			if !vis[detail.Review.ProjectID] {
				return nil, detail.Review.ProjectID, rid, fmt.Errorf("无权查看目标项目的代码审查记录")
			}
		}
		if ok, reason := h.requestTokenPolicy(httpReq).allowsProject(detail.Review.ProjectID); !ok {
			return nil, detail.Review.ProjectID, rid, fmt.Errorf("%s", reason)
		}
		eval := h.codeReview.evaluateReviewState(ctx, detail)
		brief := h.codeReview.buildReworkBrief(ctx, detail)
		var latestVerify any
		if runs, bindKind := defaultAutoTestStore.findRunsForReview(detail.Review.ProjectID, detail.Review.ID, detail.Review.HeadCommit); len(runs) > 0 && bindKind == "review_linked" {
			latestVerify = map[string]any{
				"runId":      runs[0].ID,
				"caseTitle":  runs[0].CaseTitle,
				"status":     runs[0].Status,
				"engine":     runs[0].EngineUsed,
				"durationMs": runs[0].DurationMs,
			}
		}
		return map[string]any{
			"ok":             true,
			"reviewId":       detail.Review.ID,
			"projectId":      detail.Review.ProjectID,
			"issueId":        detail.Review.IssueID,
			"round":          max(1, detail.Review.Round),
			"parentReviewId": detail.Review.ParentReviewID,
			"supersededBy":   detail.Review.SupersededBy,
			"state":          eval.State,
			"verdict":        detail.Review.Verdict,
			"complete":       detail.Review.Complete,
			"stale":          eval.Stale,
			"staleReason":    func() string { if eval.Stale { return eval.Reason }; return "" }(),
			"gate": map[string]any{
				"passed":                   eval.GatePassed,
				"reason":                   eval.Reason,
				"hasQualifyingPeerSignoff": eval.HasQualifyingPeerSignoff,
			},
			"delta":        detail.Review.Delta,
			"carry":        detail.Review.Carry,
			"rework":       brief,
			"latestVerify": latestVerify,
			"binding":      detail.Review.Binding,
			"findings":     enrichFindingsWithJumpLinks(detail.Review.RepoPath, detail.Review.Blocking, detail.Review.Advisory),
			"signoffUrl":   fmt.Sprintf("/#/codereview?reviewId=%s", detail.Review.ID),
		}, detail.Review.ProjectID, rid, nil

	case "verify_run":
		tgt, err := h.resolveAuthorizedTarget(httpReq, args, false)
		if err != nil {
			return nil, "", "", err
		}
		tid := defaultTenantStore.projectTenant(tgt.ProjectID)
		cases := defaultAutoTestStore.listCases(tid, tgt.ProjectID)
		if len(cases) == 0 {
			return nil, tgt.ProjectID, "", fmt.Errorf("当前项目尚未固化任何自动化回归用例，请先在「自动化测试」工作台生成首条用例")
		}
		sel := strArg("caseId")
		var chosen AutoTestCase
		found := false
		// Exact caseId match first; fall back to title substring only when no exact ID matches.
		if sel != "" {
			for _, tc := range cases {
				if tc.ID == sel {
					chosen = tc
					found = true
					break
				}
			}
		}
		if !found {
			for _, tc := range cases {
				if sel == "" || strings.Contains(strings.ToLower(tc.Title), strings.ToLower(sel)) {
					chosen = tc
					found = true
					break
				}
			}
		}
		if !found {
			return nil, tgt.ProjectID, sel, fmt.Errorf("未找到匹配 %q 的自动化回归用例", sel)
		}
		reviewID := strArg("reviewId")
		commitSHA := ""
		if reviewID != "" {
			if h.codeReview == nil || h.codeReview.svc == nil {
				return nil, tgt.ProjectID, reviewID, fmt.Errorf("代码审查服务未就绪，无法绑定 reviewId")
			}
			det, derr := h.codeReview.svc.GetReview(reviewID)
			if derr != nil {
				return nil, tgt.ProjectID, reviewID, fmt.Errorf("未找到指定的审查记录 (reviewId=%s)", reviewID)
			}
			if det.Review.ProjectID != tgt.ProjectID {
				return nil, tgt.ProjectID, reviewID, fmt.Errorf("无权绑定跨项目的审查记录 (reviewId=%s)", reviewID)
			}
			if stale, sreason := h.codeReview.svc.VerifyFreshness(ctx, det.Review); stale {
				return nil, tgt.ProjectID, reviewID, fmt.Errorf("目标审查快照已过期，请先发起新一轮复审后再执行回归绑定：%s", sreason)
			}
			commitSHA = strings.TrimSpace(det.Review.HeadCommit)
		}
		run, _, err := h.autoTest.executeCase(ctx, chosen, "replay_zero_token", actor, false, true)
		if err != nil {
			return nil, tgt.ProjectID, chosen.ID, err
		}
		if reviewID != "" {
			updated, ok, berr := defaultAutoTestStore.bindRunEvidence(run.ID, reviewID, commitSHA)
			if berr != nil {
				return nil, tgt.ProjectID, run.ID, fmt.Errorf("保存真机回归与审查绑定证据失败: %w", berr)
			}
			if ok {
				run = updated
			}
		}
		return map[string]any{
			"ok":           true,
			"testedTarget": chosen.BaseURL,
			"runId":      run.ID,
			"caseId":     run.CaseID,
			"caseTitle":  run.CaseTitle,
			"status":     run.Status,
			"engine":     run.EngineUsed,
			"durationMs": run.DurationMs,
			"tokensUsed": run.TokensUsed,
			"reviewId":   run.ReviewID,
			"commitSha":  run.CommitSHA,
			"steps":      run.StepResults,
		}, tgt.ProjectID, run.ID, nil

	case "issue_create":
		tgt, err := h.resolveAuthorizedTarget(httpReq, args, false)
		if err != nil {
			return nil, "", "", err
		}
		title := strArg("title")
		if title == "" {
			return nil, tgt.ProjectID, "", fmt.Errorf("缺少需求标题 title")
		}
		desc := strArg("description")
		kind := strArg("kind")
		if kind == "" {
			kind = "requirement"
		}
		prio := strArg("priority")
		if prio == "" {
			prio = "medium"
		}
		wfID := strArg("workflowId")
		if wfID == "" {
			if p, ok := h.repo.Project(tgt.ProjectID); ok && strings.TrimSpace(p.WorkflowID) != "" {
				wfID = strings.TrimSpace(p.WorkflowID)
			} else {
				wfID = "pstack-verifiable-delivery"
			}
		}
		now := time.Now().UTC()
		issueID := fmt.Sprintf("iss-%d", now.UnixNano())
		var projKey string
		if p, ok := h.repo.Project(tgt.ProjectID); ok {
			projKey = strings.ToUpper(strings.TrimSpace(p.Key))
		}
		nextNum := 1
		for _, existing := range h.repo.Issues() {
			if existing.ProjectID == tgt.ProjectID && existing.Number >= nextNum {
				nextNum = existing.Number + 1
			}
		}
		key := fmt.Sprintf("#%d", nextNum)
		if projKey != "" {
			key = fmt.Sprintf("%s-%d", projKey, nextNum)
		}
		iss := domain.Issue{
			ID:           issueID,
			ProjectID:    tgt.ProjectID,
			Number:       nextNum,
			Title:        title,
			Description:  desc,
			Kind:         kind,
			Priority:     prio,
			Status:       "todo",
			WorkflowID:   wfID,
			RepositoryID: tgt.RepoID,
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if err := h.repo.PutIssue(iss); err != nil {
			return nil, tgt.ProjectID, "", fmt.Errorf("创建需求失败: %w", err)
		}
		defaultEventHub.publish("issue_changed", tgt.ProjectID, iss.ID)
		return map[string]any{
			"ok":         true,
			"issueId":    iss.ID,
			"key":        key,
			"projectId":  iss.ProjectID,
			"title":      iss.Title,
			"status":     iss.Status,
			"workflowId": iss.WorkflowID,
			"message":    fmt.Sprintf("已创建需求 %s（%s），本地开发与测试完成后可用 review_run + verify_report_local 回传证据。", key, iss.Title),
		}, tgt.ProjectID, iss.ID, nil

	case "workbench_brief":
		tgt, err := h.resolveAuthorizedTarget(httpReq, args, false)
		if err != nil {
			return nil, "", "", err
		}
		proj, _ := h.repo.Project(tgt.ProjectID)
		projKey := strings.ToUpper(strings.TrimSpace(proj.Key))
		issueKeyOf := func(iss domain.Issue) string {
			if projKey != "" && iss.Number > 0 {
				return fmt.Sprintf("%s-%d", projKey, iss.Number)
			}
			if iss.Number > 0 {
				return fmt.Sprintf("#%d", iss.Number)
			}
			return iss.ID
		}
		issueID := strArg("issueId")
		query := strArg("query")
		var targetIssue map[string]any
		var activeIssues []map[string]any
		for _, iss := range h.repo.Issues() {
			if iss.ProjectID != tgt.ProjectID {
				continue
			}
			ikey := issueKeyOf(iss)
			if issueID != "" && (iss.ID == issueID || strings.EqualFold(ikey, issueID)) {
				targetIssue = map[string]any{
					"id":            iss.ID,
					"key":           ikey,
					"title":         iss.Title,
					"description":   iss.Description,
					"status":        iss.Status,
					"workflowId":    iss.WorkflowID,
					"deliveryState": iss.DeliveryState,
					"deliveryMrUrl": iss.DeliveryMRURL,
				}
				if query == "" {
					query = iss.Title
				}
			} else if iss.Status != "done" && iss.Status != "closed" && len(activeIssues) < 8 {
				activeIssues = append(activeIssues, map[string]any{
					"id":     iss.ID,
					"key":    ikey,
					"title":  iss.Title,
					"status": iss.Status,
				})
			}
		}
		var kbSummary any
		if tgt.RepoPath != "" {
			svc := webuddykb.NewService()
			if query != "" {
				if raw, kerr := svc.Search(ctx, tgt.RepoPath, query, 8); kerr == nil {
					_ = json.Unmarshal(raw, &kbSummary)
				}
			} else {
				if raw, kerr := svc.Overview(ctx, tgt.RepoPath); kerr == nil {
					_ = json.Unmarshal(raw, &kbSummary)
				}
			}
		}
		tid := defaultTenantStore.projectTenant(tgt.ProjectID)
		var sharedNotes []map[string]any
		for _, item := range defaultSharedKBStore.listForProject(tid, tgt.ProjectID, query, "") {
			if strings.EqualFold(item.SourceType, "collab_rule") && !isSharedKBApproved(item) {
				continue
			}
			if len(sharedNotes) >= 6 {
				break
			}
			sharedNotes = append(sharedNotes, map[string]any{
				"id":              item.ID,
				"title":           item.Title,
				"version":         max(1, item.Version),
				"scope":           effectiveSharedKBScope(item),
				"sourceType":      item.SourceType,
				"sourceProjectId": item.SourceProjectID,
				"approved":        isSharedKBApproved(item),
				"acceptanceCheck": item.AcceptanceCheck,
				"summary":         truncateRunes(firstNonEmpty(item.Summary, item.Content), 300),
			})
		}
		var sops []map[string]any
		for _, wf := range h.repo.Workflows() {
			if wf.Status != "published" && wf.Status != "" {
				continue
			}
			if wf.ProjectID != "" && wf.ProjectID != tgt.ProjectID && !wf.Shared && !wf.Generic {
				continue
			}
			if len(sops) < 6 {
				sops = append(sops, map[string]any{
					"id":    wf.ID,
					"name":  wf.Name,
					"scene": classifySkillScene(wf),
					"steps": len(wf.Nodes),
				})
			}
		}
		return map[string]any{
			"ok":            true,
			"executionMode": "local_first",
			"project": map[string]any{
				"id":          proj.ID,
				"key":         proj.Key,
				"name":        proj.Name,
				"description": proj.Description,
				"workflowId":  proj.WorkflowID,
			},
			"targetIssue":     targetIssue,
			"activeIssues":    activeIssues,
			"knowledgeGraph":  kbSummary,
			"sharedKnowledge": sharedNotes,
			"recommendedSops": sops,
			"localGuidance":   "云端 Webuddy Server 已为你分发项目知识图谱、需求与团队规范；请在当前本机环境完成代码修改、本地启动与测试，随后调用 review_run(mode=preflight/commit) 与 verify_report_local 将本地验证实证回传至云端证据卡。",
		}, tgt.ProjectID, issueID, nil

	case "verify_report_local":
		tgt, err := h.resolveAuthorizedTarget(httpReq, args, false)
		if err != nil {
			return nil, "", "", err
		}
		title := strArg("title")
		if title == "" {
			title = "本地终端验证报告"
		}
		status := strings.ToLower(strArg("status"))
		if status != "passed" && status != "failed" {
			return nil, tgt.ProjectID, "", fmt.Errorf("status 必须为 passed 或 failed")
		}
		command := strArg("command")
		summary := strArg("summary")
		durationMs := int64(intArg("durationMs"))
		if durationMs < 0 {
			durationMs = 0
		}
		reviewID := strArg("reviewId")
		commitSHA := strArg("commitSha")
		if reviewID != "" && h.codeReview != nil && h.codeReview.svc != nil {
			det, derr := h.codeReview.svc.GetReview(reviewID)
			if derr != nil {
				return nil, tgt.ProjectID, reviewID, fmt.Errorf("未找到指定的审查记录 (reviewId=%s)", reviewID)
			}
			if det.Review.ProjectID != tgt.ProjectID {
				return nil, tgt.ProjectID, reviewID, fmt.Errorf("无权绑定跨项目的审查记录 (reviewId=%s)", reviewID)
			}
			if commitSHA == "" {
				commitSHA = strings.TrimSpace(det.Review.HeadCommit)
			}
		}
		now := time.Now().UTC()
		tid := defaultTenantStore.projectTenant(tgt.ProjectID)
		run := AutoTestRun{
			ID:           fmt.Sprintf("atr-local-%d", now.UnixNano()),
			TenantID:     tid,
			ProjectID:    tgt.ProjectID,
			CaseID:       "local-mcp-verify",
			CaseTitle:    title,
			CaseRevision: 1,
			Mode:         "local_verify",
			EngineUsed:   "local-mcp-agent",
			Status:       status,
			DurationMs:   durationMs,
			TokensUsed:   0,
			TriggerBy:    actor,
			ReviewID:     reviewID,
			CommitSHA:    commitSHA,
			StepResults: []AutoTestStepResult{
				{
					StepIndex:     1,
					StepID:        "local-1",
					Name:          title,
					Action:        "local_command",
					SelectorUsed:  firstNonEmpty(command, "local test suite"),
					Status:        status,
					DurationMs:    durationMs,
					ActualSummary: firstNonEmpty(summary, "已由开发者本机 Agent 完成本地验证并回传"),
				},
			},
			StartedAt:  now,
			FinishedAt: now,
		}
		if err := defaultAutoTestStore.appendRun(run); err != nil {
			return nil, tgt.ProjectID, "", fmt.Errorf("保存本地验证报告失败: %w", err)
		}
		return map[string]any{
			"ok":        true,
			"runId":     run.ID,
			"projectId": run.ProjectID,
			"status":    run.Status,
			"engine":    run.EngineUsed,
			"reviewId":  run.ReviewID,
			"commitSha": run.CommitSHA,
			"message":   "本地验证结果已成功回传至 Webuddy 云端证据中心（无需在服务端启动应用）。",
		}, tgt.ProjectID, run.ID, nil

	case "verify_get":
		runID := strArg("runId")
		if runID == "" {
			// List mode: return saved regression cases + recent runs for authorized project(s)
			var targetProjects []string
			if strArg("projectId") != "" || strArg("repoRemote") != "" {
				tgt, err := h.resolveAuthorizedTarget(httpReq, args, false)
				if err != nil {
					return nil, "", "", err
				}
				targetProjects = []string{tgt.ProjectID}
			} else {
				for _, p := range h.listAuthorizedProjects(httpReq, "") {
					targetProjects = append(targetProjects, p.ProjectID)
				}
			}
			caseFilter := strArg("caseId")
			limit := intArg("limit")
			if limit <= 0 {
				limit = 10
			}
			if limit > 30 {
				limit = 30
			}
			var casesOut []map[string]any
			var runsOut []map[string]any
			for _, pid := range targetProjects {
				tid := defaultTenantStore.projectTenant(pid)
				for _, tc := range defaultAutoTestStore.listCases(tid, pid) {
					if caseFilter != "" && tc.ID != caseFilter {
						continue
					}
					casesOut = append(casesOut, map[string]any{
						"caseId":    tc.ID,
						"projectId": tc.ProjectID,
						"title":     tc.Title,
						"baseUrl":   tc.BaseURL,
						"stepCount": len(tc.Steps),
					})
				}
				for _, rn := range defaultAutoTestStore.listRuns(tid, pid, caseFilter, limit) {
					runsOut = append(runsOut, map[string]any{
						"runId":      rn.ID,
						"projectId":  rn.ProjectID,
						"caseId":     rn.CaseID,
						"caseTitle":  rn.CaseTitle,
						"status":     rn.Status,
						"engine":     rn.EngineUsed,
						"durationMs": rn.DurationMs,
						"reviewId":   rn.ReviewID,
						"createdAt":  rn.StartedAt,
					})
				}
			}
			if len(runsOut) > limit {
				runsOut = runsOut[:limit]
			}
			firstPID := ""
			if len(targetProjects) == 1 {
				firstPID = targetProjects[0]
			}
			return map[string]any{
				"ok":         true,
				"mode":       "list",
				"projectId":  firstPID,
				"cases":      casesOut,
				"recentRuns": runsOut,
			}, firstPID, caseFilter, nil
		}
		run, ok := defaultAutoTestStore.getRun(runID)
		if !ok {
			return nil, "", runID, fmt.Errorf("未找到测试运行记录 %s", runID)
		}
		if authRequired() {
			vis := h.visibleProjectIDSetForRequest(httpReq)
			if !vis[run.ProjectID] {
				return nil, run.ProjectID, runID, fmt.Errorf("无权访问目标项目的测试运行记录")
			}
		}
		if ok, reason := h.requestTokenPolicy(httpReq).allowsProject(run.ProjectID); !ok {
			return nil, run.ProjectID, runID, fmt.Errorf("%s", reason)
		}
		return map[string]any{"ok": true, "run": run}, run.ProjectID, runID, nil

	default:
		return nil, "", "", fmt.Errorf("unknown webuddy mcp v2 tool: %s", name)
	}
}

func webuddyMCPv2ToolSpecs() []map[string]any {
	return []map[string]any{
		{
			"name":        "project_list",
			"description": "列出当前账号/密钥有权访问的所有 Webuddy 项目（含 projectId、项目名称、描述、已登记代码仓库地址，以及当前连接身份与权限范围），无需手动询问用户项目 ID。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "可选关键词，按项目名称、ID 或仓库地址过滤"},
				},
			},
		},
		{
			"name":        "skill_list",
			"description": "列出当前项目及平台内置的场景化 Skill / SOP 清单（已内化 Pstack 研发方法论，含阶段数与人工拍板门禁），供外部 IDE 或 Agent 按团队标准执行任务。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"projectId": map[string]any{"type": "string", "description": "可选项目 ID，过滤项目专属及共享 Skill"},
					"query":     map[string]any{"type": "string", "description": "可选场景或关键词过滤（如：调试、重构、审查、交付）"},
				},
			},
		},
		{
			"name":        "skill_get",
			"description": "读取指定场景 Skill / SOP 的完整内化规范（包含各阶段说明、角色要求、人工确认门禁及可直接执行的 instructionsMarkdown）。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"skillId": map[string]any{"type": "string", "description": "Skill / SOP ID（可从 skill_list 获取）"},
				},
				"required": []string{"skillId"},
			},
		},
		{
			"name":        "env_self_heal",
			"description": "受控环境自愈与异常上报工具：当 Agent 在执行过程中遇到仓库默认分支与远端不一致（如 main/master 错配）、缺少共享沙箱或需要登记可复盘的逻辑漏洞时调用，自动在授权项目范围内修复并记入团队定期复盘台账。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":        map[string]any{"type": "string", "description": "自愈动作：scan（全量巡检并自动修复）| sync_repo_default_branch | ensure_shared_sandbox | record_incident（登记待复盘异常）"},
					"projectId":     map[string]any{"type": "string", "description": "可选项目 ID，限定自愈范围"},
					"symptom":       map[string]any{"type": "string", "description": "异常现象描述（record_incident 时使用）"},
					"rootCause":     map[string]any{"type": "string", "description": "初步根因分析"},
					"autoFixAction": map[string]any{"type": "string", "description": "已采取的规避或修复措施"},
				},
			},
		},
		{
			"name":        "issue_get",
			"description": "查询需求工单：不传 issueId 时列出当前已授权项目的需求工单列表与状态统计（可按 projectId、status=active/in_progress/todo/blocked/done、query 筛选）；传入 issueId 时返回需求详情、验收标准、最近一次运行与审查状态以及项目确认的需求文档。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"issueId":    map[string]any{"type": "string", "description": "可选工单 ID；留空返回工单列表"},
					"projectId":  map[string]any{"type": "string", "description": "可选项目 ID 或项目名称"},
					"repoRemote": map[string]any{"type": "string", "description": "可选 git remote URL"},
					"status":     map[string]any{"type": "string", "description": "可选状态过滤：active（未完成）、todo、in_progress、in_review、blocked、done"},
					"query":      map[string]any{"type": "string", "description": "可选标题/描述关键词"},
					"limit":      map[string]any{"type": "integer", "description": "列表最大返回条数（默认 20，最大 50）"},
				},
			},
		},
		{
			"name":        "context_save",
			"description": "保存或更新团队共享的轻量上下文（需求结论、架构约定、避坑要点），供任意其他 Agent（Cursor/WorkBuddy/Claude Code/Codex）接力读取。支持 expected_revision 防并发覆盖。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"projectId":         map[string]any{"type": "string", "description": "项目 ID（可留空并传 repoRemote 自动匹配）"},
					"repoRemote":        map[string]any{"type": "string", "description": "本地 git remote URL，用于自动识别所属项目"},
					"key":               map[string]any{"type": "string", "description": "上下文标识（如需求单号 TAPD-1042 或主题名）"},
					"content":           map[string]any{"type": "string", "description": "结构化需求、验收标准或技术约定正文"},
					"tags":              map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"expected_revision": map[string]any{"type": "integer", "description": "可选并发乐观锁版本号"},
				},
				"required": []string{"key", "content"},
			},
		},
		{
			"name":        "context_get",
			"description": "读取其他 Agent 保存的共享上下文（按 key 精确读取或按 query 检索），实现多 Agent 零复制粘贴接力。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"projectId":  map[string]any{"type": "string"},
					"repoRemote": map[string]any{"type": "string"},
					"key":        map[string]any{"type": "string"},
					"query":      map[string]any{"type": "string"},
				},
			},
		},
		{
			"name":        "kb_search",
			"description": "检索项目的 TMH 代码图谱（业务域、流程、数据表）、知识页与团队共享经验（带 file:line 源码定位）。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"projectId":  map[string]any{"type": "string"},
					"repoRemote": map[string]any{"type": "string"},
					"query":      map[string]any{"type": "string"},
					"limit":      map[string]any{"type": "integer"},
				},
				"required": []string{"query"},
			},
		},
		{
			"name":        "kb_impact",
			"description": "查询修改指定文件、函数、接口或数据表后的上下游调用链与业务影响面。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"projectId":  map[string]any{"type": "string"},
					"repoRemote": map[string]any{"type": "string"},
					"target":     map[string]any{"type": "string"},
					"depth":      map[string]any{"type": "integer"},
				},
				"required": []string{"target"},
			},
		},
		{
			"name":        "kb_chain",
			"description": "追溯业务问题的端到端证据链（入口 → 核心流程 → 数据表 → 源码行号）。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"projectId":  map[string]any{"type": "string"},
					"repoRemote": map[string]any{"type": "string"},
					"query":      map[string]any{"type": "string"},
					"flows":      map[string]any{"type": "integer"},
				},
				"required": []string{"query"},
			},
		},
		{
			"name":        "review_run",
			"description": "发起代码审查：mode=preflight 对本地未提交 diff 做快速风险预检（不可解锁门禁）；mode=commit 针对服务端真实 Git 提交范围发起独立可信审查。返工修复后传入 parentReviewId 即可自动继承原基准提交与人工打回清单并生成第 N+1 轮差量复审。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"projectId":      map[string]any{"type": "string"},
					"repoRemote":     map[string]any{"type": "string"},
					"mode":           map[string]any{"type": "string", "enum": []string{"preflight", "commit"}},
					"diff":           map[string]any{"type": "string", "description": "仅 mode=preflight 时传入"},
					"parentReviewId": map[string]any{"type": "string", "description": "返工复审时传入上一轮被拒绝/过期的 reviewId，服务端自动继承原基准提交与人工打回项"},
					"issueId":        map[string]any{"type": "string", "description": "可选关联的需求工单 ID"},
					"runId":          map[string]any{"type": "string", "description": "可选关联的工作流运行 ID"},
					"baseRef":        map[string]any{"type": "string", "description": "mode=commit 时的基准提交（传 parentReviewId 时自动继承父基准）"},
					"headRef":        map[string]any{"type": "string", "description": "mode=commit 时的目标提交（默认 HEAD）"},
					"title":          map[string]any{"type": "string"},
				},
			},
		},
		{
			"name":        "review_get",
			"description": "查询代码审查记录：传入 reviewId 或 issueId 返回该审查的详细门禁结论、人工打回返工清单（rework）与 Findings；两者均留空时返回最近的代码审查历史列表（可按 projectId 或 state 过滤）。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"reviewId":   map[string]any{"type": "string", "description": "可选审查记录 ID"},
					"issueId":    map[string]any{"type": "string", "description": "可选按工单 ID 查询最新一轮审查"},
					"projectId":  map[string]any{"type": "string", "description": "列表模式下可选项目 ID 或项目名称"},
					"repoRemote": map[string]any{"type": "string", "description": "列表模式下可选 git remote URL"},
					"state":      map[string]any{"type": "string", "description": "列表模式下可选状态过滤（如 needs_rework / stale / passed / pending_signoff）"},
					"limit":      map[string]any{"type": "integer", "description": "列表模式下最大返回条数（默认 10）"},
				},
			},
		},
		{
			"name":        "verify_run",
			"description": "在服务端启动 0-Token 真机 Headless Chrome 回归测试（遇 UI 定位漂移自动五步诊断自愈），返回真实步骤截图与断言结果。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"projectId":  map[string]any{"type": "string"},
					"repoRemote": map[string]any{"type": "string"},
					"caseId":     map[string]any{"type": "string", "description": "可选用例 ID 或关键词，留空跑项目首个固化用例"},
					"reviewId":   map[string]any{"type": "string", "description": "可选绑定本次回归结果到指定审查记录（Commit SHA 由服务端从审查记录自动读取），生成三合一交付证据卡"},
				},
			},
		},
		{
			"name":        "verify_get",
			"description": "查询自动化回归测试：传入 runId 返回该次运行的详细步骤、五步诊断结论与真机截图；留空 runId 时返回项目的已固化回归用例列表（cases）与最近运行历史（recentRuns）。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"runId":      map[string]any{"type": "string", "description": "可选运行记录 ID；留空返回用例清单与最近运行历史"},
					"projectId":  map[string]any{"type": "string", "description": "列表模式下可选项目 ID 或项目名称"},
					"repoRemote": map[string]any{"type": "string", "description": "列表模式下可选 git remote URL"},
					"caseId":     map[string]any{"type": "string", "description": "列表模式下可选按用例 ID 过滤"},
					"limit":      map[string]any{"type": "integer", "description": "列表模式下最大返回运行条数（默认 10）"},
				},
			},
		},
		{
			"name":        "issue_create",
			"description": "在 Webuddy 云端创建一条项目需求单（与网页工作台 Chatbox 建单同源），供团队跟踪、评审与沉淀。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"projectId":   map[string]any{"type": "string", "description": "项目 ID（可留空并传 repoRemote 自动匹配）"},
					"repoRemote":  map[string]any{"type": "string", "description": "本地 git remote URL"},
					"title":       map[string]any{"type": "string", "description": "规范化需求标题"},
					"description": map[string]any{"type": "string", "description": "需求背景、改动范围与验收标准"},
					"kind":        map[string]any{"type": "string", "description": "requirement | bug | task"},
					"priority":    map[string]any{"type": "string", "description": "low | medium | high"},
					"workflowId":  map[string]any{"type": "string", "description": "可选绑定 SOP ID，留空自动使用项目默认 SOP"},
				},
				"required": []string{"title"},
			},
		},
		{
			"name":        "workbench_brief",
			"description": "一键获取与 Webuddy 工作台 Chatbox 同源的上下文简报：一次性下发项目概况、目标/进行中需求、TMH 代码图谱摘要、团队共享经验与推荐 SOP 清单，并引导在本地机器完成构建与测试。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"projectId":  map[string]any{"type": "string"},
					"repoRemote": map[string]any{"type": "string"},
					"issueId":    map[string]any{"type": "string", "description": "可选目标需求单号或 ID"},
					"query":      map[string]any{"type": "string", "description": "可选口语化问题或关键词，用于精准检索 TMH 图谱与团队经验"},
				},
			},
		},
		{
			"name":        "verify_report_local",
			"description": "本地测试实证上报：开发者/Agent 在个人机器本地跑完单测、启动本地服务或完成 E2E 验证后，将命令、通过状态与日志摘要回传给 Webuddy Server（可选绑定 reviewId 写入三合一交付证据卡，无需在云端服务器启动应用）。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"projectId":  map[string]any{"type": "string"},
					"repoRemote": map[string]any{"type": "string"},
					"title":      map[string]any{"type": "string", "description": "本次本地验证名称（如：本地单测 + 登录流程验证）"},
					"command":    map[string]any{"type": "string", "description": "本地执行的命令（如 npm test / go test ./...）"},
					"status":     map[string]any{"type": "string", "enum": []string{"passed", "failed"}},
					"summary":    map[string]any{"type": "string", "description": "关键验证结果与输出摘要"},
					"durationMs": map[string]any{"type": "integer", "description": "本地执行耗时（毫秒）"},
					"reviewId":   map[string]any{"type": "string", "description": "可选关联代码审查 ID，直接点亮三合一证据卡"},
					"commitSha":  map[string]any{"type": "string", "description": "可选本地测试对应的 Git Commit SHA"},
				},
				"required": []string{"status"},
			},
		},
	}
}

func classifySkillScene(wf domain.WorkflowDefinition) string {
	hay := strings.ToLower(wf.ID + " " + wf.Name + " " + wf.Description)
	switch {
	case strings.Contains(hay, "debug") || strings.Contains(hay, "排障") || strings.Contains(hay, "缺陷") || strings.Contains(hay, "bug"):
		return "线上缺陷定位与速修"
	case strings.Contains(hay, "subtract") || strings.Contains(hay, "refactor") || strings.Contains(hay, "减法") || strings.Contains(hay, "重构"):
		return "架构减法与安全重构"
	case strings.Contains(hay, "prove") || strings.Contains(hay, "audit") || strings.Contains(hay, "review") || strings.Contains(hay, "审查") || strings.Contains(hay, "体检"):
		return "发版前独立体检"
	case strings.Contains(hay, "intake") || strings.Contains(hay, "recall") || strings.Contains(hay, "grill") || strings.Contains(hay, "澄清") || strings.Contains(hay, "需求"):
		return "需求澄清定型"
	default:
		return "存量功能开发交付"
	}
}
