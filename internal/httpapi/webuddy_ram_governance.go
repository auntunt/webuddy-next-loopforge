package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
)

// ---------- AWS-Style Permission Boundaries & Role Rank ----------

func governanceRoleRank(role string, isPlatformAdmin bool) int {
	if isPlatformAdmin {
		return 100
	}
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "platform_admin", "root":
		return 100
	case "owner":
		return 80
	case "admin":
		return 70
	case "maintainer":
		return 50
	case "member":
		return 30
	case "viewer":
		return 10
	default:
		return 0
	}
}

// canDelegateRole enforces AWS-style Permission Boundaries (No Privilege Escalation):
// an actor can only assign a role strictly <= their own rank, and cannot modify a
// user whose current role is >= their own rank (except L0 platform_admin).
func canDelegateRole(actorRole string, actorPlatformAdmin bool, targetCurrentRole, desiredRole string) (bool, string) {
	actorRank := governanceRoleRank(actorRole, actorPlatformAdmin)
	desiredRank := governanceRoleRank(desiredRole, false)
	currentRank := governanceRoleRank(targetCurrentRole, false)
	if desiredRank == 0 {
		return false, fmt.Sprintf("不支持的角色类型：%q（支持 owner/admin/maintainer/member/viewer）", desiredRole)
	}
	if actorRank < governanceRoleRank("maintainer", false) {
		return false, "Permission Boundary：当前角色无权向他人委派权限"
	}
	if !actorPlatformAdmin && desiredRank > actorRank {
		return false, fmt.Sprintf("Permission Boundary：严禁越权授权（当前角色 %s 不能授予更高角色 %s）", actorRole, desiredRole)
	}
	if !actorPlatformAdmin && currentRank >= actorRank && currentRank > 0 {
		return false, fmt.Sprintf("Permission Boundary：不能修改同级或上级成员（当前目标角色 %s）的权限", targetCurrentRole)
	}
	return true, ""
}

// enforceTokenScopeBoundary prevents read-only viewers from minting write-capable MCP tokens.
func enforceTokenScopeBoundary(role string, isPlatformAdmin bool, scopes []string) (bool, string) {
	if isPlatformAdmin || governanceRoleRank(role, false) >= governanceRoleRank("member", false) {
		return true, ""
	}
	if len(scopes) == 0 {
		return false, "Permission Boundary：只读成员（viewer）必须显式限定只读作用域（kb:read/context:read/review:read/verify:read），不可签发全权限密钥"
	}
	for _, sc := range scopes {
		low := strings.ToLower(strings.TrimSpace(sc))
		if low == "*" || low == "all" || strings.HasSuffix(low, ":write") || strings.HasSuffix(low, ":run") {
			return false, fmt.Sprintf("Permission Boundary：只读成员（viewer）不可签发包含写/执行权限（%s）的密钥", sc)
		}
	}
	return true, ""
}

// ---------- Persistent Governance Store (AWS RAM Shares + SOP Releases + Audit) ----------

type ResourceShare struct {
	ID              string   `json:"id"`
	ResourceType    string   `json:"resourceType"` // kb_item | kb_project | sop | skill
	ResourceID      string   `json:"resourceId"`
	ResourceTitle   string   `json:"resourceTitle,omitempty"`
	SourceTenantID  string   `json:"sourceTenantId"`
	TargetTenantIDs []string `json:"targetTenantIds"` // tenant IDs or ["*"] for org-wide readonly baseline
	Access          string   `json:"access"`          // readonly
	GrantedBy       string   `json:"grantedBy"`
	CreatedAt       string   `json:"createdAt"`
}

type SOPReleaseRecord struct {
	ID           string `json:"id"`
	TenantID     string `json:"tenantId"`
	WorkflowID   string `json:"workflowId"`
	Kind         string `json:"kind"` // sop | skill
	Name         string `json:"name"`
	Version      string `json:"version"` // v1, v2, ...
	Changelog    string `json:"changelog,omitempty"`
	Status       string `json:"status"` // pending_approval | published | rejected
	SubmittedBy  string `json:"submittedBy"`
	ApprovedBy   string `json:"approvedBy,omitempty"`
	RejectReason string `json:"rejectReason,omitempty"`
	CreatedAt    string `json:"createdAt"`
	UpdatedAt    string `json:"updatedAt"`
}

type SOPPinBinding struct {
	ProjectID     string `json:"projectId"`
	WorkflowID    string `json:"workflowId"`
	Mode          string `json:"mode"` // pinned | latest
	PinnedVersion string `json:"pinnedVersion,omitempty"`
	UpdatedBy     string `json:"updatedBy,omitempty"`
	UpdatedAt     string `json:"updatedAt"`
}

type GovernanceAuditEntry struct {
	ID        string `json:"id"`
	TenantID  string `json:"tenantId"`
	Actor     string `json:"actor"`
	ActorRole string `json:"actorRole"`
	Action    string `json:"action"` // role.delegate | share.grant | share.revoke | sop.release_submit | sop.release_approve | sop.pin
	Target    string `json:"target"`
	Detail    string `json:"detail"`
	CreatedAt string `json:"createdAt"`
}

type governanceSnapshot struct {
	Shares      []ResourceShare        `json:"shares"`
	SOPReleases []SOPReleaseRecord     `json:"sopReleases"`
	SOPPins     []SOPPinBinding        `json:"sopPins"`
	Audits      []GovernanceAuditEntry `json:"audits"`
}

type ramGovernanceStore struct {
	mu     sync.RWMutex
	loaded atomic.Bool
	path   string
	snap   governanceSnapshot
}

var defaultGovernanceStore = &ramGovernanceStore{}

func (s *ramGovernanceStore) ensureLoadedLocked() {
	if s.loaded.Load() {
		return
	}
	if s.path == "" {
		dir := strings.TrimSpace(os.Getenv("WEBUDDY_DATA_DIR"))
		if dir == "" {
			dir, _ = os.UserHomeDir()
		}
		if dir == "" {
			dir = os.TempDir()
		}
		s.path = filepath.Join(dir, "webuddy-governance.json")
	}
	if raw, err := os.ReadFile(s.path); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &s.snap)
	}
	s.loaded.Store(true)
}

func (s *ramGovernanceStore) saveLocked() error {
	if len(s.snap.Audits) > 500 {
		s.snap.Audits = s.snap.Audits[len(s.snap.Audits)-500:]
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(s.snap, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *ramGovernanceStore) recordAuditLocked(tenantID, actor, actorRole, action, target, detail string) {
	s.snap.Audits = append(s.snap.Audits, GovernanceAuditEntry{
		ID:        fmt.Sprintf("gov-%d", time.Now().UTC().UnixNano()),
		TenantID:  tenantID,
		Actor:     actor,
		ActorRole: actorRole,
		Action:    action,
		Target:    target,
		Detail:    detail,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *ramGovernanceStore) listSharesForTenant(tid string) (outbound []ResourceShare, inbound []ResourceShare) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.loaded.Load() {
		s.mu.RUnlock()
		s.mu.Lock()
		s.ensureLoadedLocked()
		s.mu.Unlock()
		s.mu.RLock()
	}
	for _, sh := range s.snap.Shares {
		if sh.SourceTenantID == tid {
			outbound = append(outbound, sh)
			continue
		}
		for _, tgt := range sh.TargetTenantIDs {
			if tgt == "*" || tgt == tid {
				inbound = append(inbound, sh)
				break
			}
		}
	}
	return outbound, inbound
}

// inboundSharedKBItems returns cross-tenant read-only shared KB items granted to targetTenantID via AWS RAM shares.
func (s *ramGovernanceStore) inboundSharedKBItems(targetTenantID, q, sourceType string) []SharedKnowledgeItem {
	_, inbound := s.listSharesForTenant(targetTenantID)
	if len(inbound) == 0 {
		return nil
	}
	now := time.Now().UTC()
	seen := map[string]bool{}
	var out []SharedKnowledgeItem
	for _, sh := range inbound {
		if sh.ResourceType != "kb_item" && sh.ResourceType != "kb_project" {
			continue
		}
		srcItems := defaultSharedKBStore.list(sh.SourceTenantID, q, sourceType)
		for _, it := range srcItems {
			if isSharedKBInactive(it, now) {
				continue
			}
			if sh.ResourceType == "kb_item" && it.ID != sh.ResourceID {
				continue
			}
			if sh.ResourceType == "kb_project" && it.SourceProjectID != sh.ResourceID {
				continue
			}
			if seen[it.ID] {
				continue
			}
			seen[it.ID] = true
			copyItem := it
			copyItem.Tags = append(append([]string(nil), it.Tags...), "RAM只读共享:"+sh.SourceTenantID)
			out = append(out, copyItem)
		}
	}
	return out
}

// ---------- HTTP Handlers ----------

func (h *webuddyEnvHandlers) governanceContext(c *gin.Context) (tid, actor, role string, isAdmin bool, ok bool) {
	tid = h.currentActiveTenant(c.Request)
	isAdmin = h.isPlatformAdmin(c.Request)
	user, loggedIn := h.requestUser(c.Request, true)
	if !loggedIn || user == nil {
		if authRequired() {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
			return "", "", "", false, false
		}
		return tid, "local-admin", "owner", true, true
	}
	actor = firstNonEmpty(strings.TrimSpace(user.LoginName), fmt.Sprintf("user-%d", user.ID))
	if isAdmin {
		return tid, actor, "platform_admin", true, true
	}
	r, in := defaultTenantStore.userTenantRole(tid, user.ID)
	if !in {
		c.JSON(http.StatusForbidden, gin.H{"error": "当前账号不属于该租户空间"})
		return "", "", "", false, false
	}
	return tid, actor, r, false, true
}

// POST /api/webuddy/governance/delegate — AWS Permission Boundary subordinate role delegation.
func (h *webuddyEnvHandlers) governanceDelegateRole(c *gin.Context) {
	tid, actor, actorRole, isAdmin, ok := h.governanceContext(c)
	if !ok {
		return
	}
	var req struct {
		TargetUserID int64  `json:"targetUserId"`
		Role         string `json:"role"`
	}
	if !decodeLimit(c, &req, 16<<10) || req.TargetUserID <= 0 || strings.TrimSpace(req.Role) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请提供有效的 targetUserId 与 role"})
		return
	}
	targetCurrentRole, _ := defaultTenantStore.userTenantRole(tid, req.TargetUserID)
	if allowed, reason := canDelegateRole(actorRole, isAdmin, targetCurrentRole, req.Role); !allowed {
		c.JSON(http.StatusForbidden, gin.H{"error": reason})
		return
	}
	normRole := strings.ToLower(strings.TrimSpace(req.Role))
	if err := defaultTenantStore.upsertMember(tid, req.TargetUserID, normRole); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	defaultGovernanceStore.mu.Lock()
	defaultGovernanceStore.ensureLoadedLocked()
	defaultGovernanceStore.recordAuditLocked(tid, actor, actorRole, "role.delegate", fmt.Sprintf("user:%d", req.TargetUserID), fmt.Sprintf("%s -> %s", firstNonEmpty(targetCurrentRole, "none"), normRole))
	_ = defaultGovernanceStore.saveLocked()
	defaultGovernanceStore.mu.Unlock()
	c.JSON(http.StatusOK, gin.H{"ok": true, "tenantId": tid, "targetUserId": req.TargetUserID, "role": normRole})
}

// GET /api/webuddy/governance/shares
func (h *webuddyEnvHandlers) governanceListShares(c *gin.Context) {
	tid, _, _, _, ok := h.governanceContext(c)
	if !ok {
		return
	}
	outbound, inbound := defaultGovernanceStore.listSharesForTenant(tid)
	c.JSON(http.StatusOK, gin.H{
		"ok":       true,
		"tenantId": tid,
		"outbound": outbound,
		"inbound":  inbound,
	})
}

// POST /api/webuddy/governance/shares — AWS RAM-style cross-tenant read-only sharing.
func (h *webuddyEnvHandlers) governanceCreateShare(c *gin.Context) {
	tid, actor, actorRole, isAdmin, ok := h.governanceContext(c)
	if !ok {
		return
	}
	if !isAdmin && governanceRoleRank(actorRole, false) < governanceRoleRank("admin", false) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Permission Boundary：仅租户管理员或平台超管可发起跨租户 RAM 只读分享"})
		return
	}
	var req struct {
		ResourceType    string   `json:"resourceType"`
		ResourceID      string   `json:"resourceId"`
		ResourceTitle   string   `json:"resourceTitle"`
		TargetTenantIDs []string `json:"targetTenantIds"`
	}
	if !decodeLimit(c, &req, 32<<10) {
		return
	}
	rt := strings.ToLower(strings.TrimSpace(req.ResourceType))
	rid := strings.TrimSpace(req.ResourceID)
	if (rt != "kb_item" && rt != "kb_project" && rt != "sop" && rt != "skill") || rid == "" || len(req.TargetTenantIDs) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请指定合法的 resourceType (kb_item/kb_project/sop/skill)、resourceId 与 targetTenantIds"})
		return
	}
	sh := ResourceShare{
		ID:              fmt.Sprintf("ram-%d", time.Now().UTC().UnixNano()),
		ResourceType:    rt,
		ResourceID:      rid,
		ResourceTitle:   strings.TrimSpace(req.ResourceTitle),
		SourceTenantID:  tid,
		TargetTenantIDs: req.TargetTenantIDs,
		Access:          "readonly",
		GrantedBy:       actor,
		CreatedAt:       time.Now().UTC().Format(time.RFC3339),
	}
	defaultGovernanceStore.mu.Lock()
	defaultGovernanceStore.ensureLoadedLocked()
	defaultGovernanceStore.snap.Shares = append(defaultGovernanceStore.snap.Shares, sh)
	defaultGovernanceStore.recordAuditLocked(tid, actor, actorRole, "share.grant", rt+":"+rid, "targets="+strings.Join(req.TargetTenantIDs, ","))
	err := defaultGovernanceStore.saveLocked()
	defaultGovernanceStore.mu.Unlock()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusCreated, gin.H{"ok": true, "share": sh})
}

// DELETE /api/webuddy/governance/shares/:id
func (h *webuddyEnvHandlers) governanceRevokeShare(c *gin.Context) {
	tid, actor, actorRole, isAdmin, ok := h.governanceContext(c)
	if !ok {
		return
	}
	if !isAdmin && governanceRoleRank(actorRole, false) < governanceRoleRank("admin", false) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Permission Boundary：仅租户管理员或平台超管可撤销跨租户分享"})
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	defaultGovernanceStore.mu.Lock()
	defaultGovernanceStore.ensureLoadedLocked()
	foundIdx := -1
	for i, sh := range defaultGovernanceStore.snap.Shares {
		if sh.ID == id {
			if !isAdmin && sh.SourceTenantID != tid {
				defaultGovernanceStore.mu.Unlock()
				c.JSON(http.StatusForbidden, gin.H{"error": "无权撤销其他租户创建的分享"})
				return
			}
			foundIdx = i
			break
		}
	}
	if foundIdx < 0 {
		defaultGovernanceStore.mu.Unlock()
		c.JSON(http.StatusNotFound, gin.H{"error": "分享记录不存在"})
		return
	}
	removed := defaultGovernanceStore.snap.Shares[foundIdx]
	defaultGovernanceStore.snap.Shares = append(defaultGovernanceStore.snap.Shares[:foundIdx], defaultGovernanceStore.snap.Shares[foundIdx+1:]...)
	defaultGovernanceStore.recordAuditLocked(tid, actor, actorRole, "share.revoke", removed.ResourceType+":"+removed.ResourceID, "shareId="+id)
	_ = defaultGovernanceStore.saveLocked()
	defaultGovernanceStore.mu.Unlock()
	c.JSON(http.StatusOK, gin.H{"ok": true, "revoked": id})
}

// POST /api/webuddy/governance/sop-releases — submit a versioned SOP/Skill release for approval.
func (h *webuddyEnvHandlers) governanceSubmitSOPRelease(c *gin.Context) {
	tid, actor, actorRole, isAdmin, ok := h.governanceContext(c)
	if !ok {
		return
	}
	if !isAdmin && governanceRoleRank(actorRole, false) < governanceRoleRank("member", false) {
		c.JSON(http.StatusForbidden, gin.H{"error": "只读访客无法提交 SOP/Skill 发布申请"})
		return
	}
	var req struct {
		WorkflowID string `json:"workflowId"`
		Kind       string `json:"kind"` // sop | skill
		Name       string `json:"name"`
		Changelog  string `json:"changelog"`
	}
	if !decodeLimit(c, &req, 32<<10) || strings.TrimSpace(req.WorkflowID) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请提供 workflowId"})
		return
	}
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind != "skill" {
		kind = "sop"
	}
	now := time.Now().UTC().Format(time.RFC3339)
	defaultGovernanceStore.mu.Lock()
	defaultGovernanceStore.ensureLoadedLocked()
	verNum := 1
	for _, r := range defaultGovernanceStore.snap.SOPReleases {
		if r.TenantID == tid && r.WorkflowID == strings.TrimSpace(req.WorkflowID) {
			verNum++
		}
	}
	status := "pending_approval"
	approvedBy := ""
	if isAdmin || governanceRoleRank(actorRole, false) >= governanceRoleRank("admin", false) {
		status = "published"
		approvedBy = actor
	}
	rec := SOPReleaseRecord{
		ID:          fmt.Sprintf("rel-%d", time.Now().UTC().UnixNano()),
		TenantID:    tid,
		WorkflowID:  strings.TrimSpace(req.WorkflowID),
		Kind:        kind,
		Name:        firstNonEmpty(strings.TrimSpace(req.Name), strings.TrimSpace(req.WorkflowID)),
		Version:     fmt.Sprintf("v%d", verNum),
		Changelog:   strings.TrimSpace(req.Changelog),
		Status:      status,
		SubmittedBy: actor,
		ApprovedBy:  approvedBy,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	defaultGovernanceStore.snap.SOPReleases = append(defaultGovernanceStore.snap.SOPReleases, rec)
	defaultGovernanceStore.recordAuditLocked(tid, actor, actorRole, "sop.release_submit", rec.WorkflowID+"@"+rec.Version, "status="+status)
	_ = defaultGovernanceStore.saveLocked()
	defaultGovernanceStore.mu.Unlock()
	c.JSON(http.StatusCreated, gin.H{"ok": true, "release": rec})
}

// POST /api/webuddy/governance/sop-releases/:id/approve
func (h *webuddyEnvHandlers) governanceApproveSOPRelease(c *gin.Context) {
	tid, actor, actorRole, isAdmin, ok := h.governanceContext(c)
	if !ok {
		return
	}
	if !isAdmin && governanceRoleRank(actorRole, false) < governanceRoleRank("admin", false) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Permission Boundary：仅租户管理员或平台超管可审批发布 SOP/Skill 版本"})
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	var req struct {
		Decision string `json:"decision"` // approve | reject
		Reason   string `json:"reason"`
	}
	_ = decodeLimit(c, &req, 16<<10)
	reject := strings.EqualFold(strings.TrimSpace(req.Decision), "reject")

	defaultGovernanceStore.mu.Lock()
	defaultGovernanceStore.ensureLoadedLocked()
	for i := range defaultGovernanceStore.snap.SOPReleases {
		r := &defaultGovernanceStore.snap.SOPReleases[i]
		if r.ID == id {
			if !isAdmin && r.TenantID != tid {
				defaultGovernanceStore.mu.Unlock()
				c.JSON(http.StatusForbidden, gin.H{"error": "无权审批其他租户的发布记录"})
				return
			}
			if reject {
				r.Status = "rejected"
				r.RejectReason = strings.TrimSpace(req.Reason)
			} else {
				r.Status = "published"
				r.ApprovedBy = actor
			}
			r.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			updated := *r
			defaultGovernanceStore.recordAuditLocked(tid, actor, actorRole, "sop.release_approve", r.WorkflowID+"@"+r.Version, "status="+r.Status)
			_ = defaultGovernanceStore.saveLocked()
			defaultGovernanceStore.mu.Unlock()
			c.JSON(http.StatusOK, gin.H{"ok": true, "release": updated})
			return
		}
	}
	defaultGovernanceStore.mu.Unlock()
	c.JSON(http.StatusNotFound, gin.H{"error": "发布记录不存在"})
}

// GET /api/webuddy/governance/sop-releases
func (h *webuddyEnvHandlers) governanceListSOPReleases(c *gin.Context) {
	tid, _, _, isAdmin, ok := h.governanceContext(c)
	if !ok {
		return
	}
	_, inbound := defaultGovernanceStore.listSharesForTenant(tid)
	sharedWF := map[string]bool{}
	for _, sh := range inbound {
		if sh.ResourceType == "sop" || sh.ResourceType == "skill" {
			sharedWF[sh.ResourceID] = true
		}
	}
	defaultGovernanceStore.mu.RLock()
	if !defaultGovernanceStore.loaded.Load() {
		defaultGovernanceStore.mu.RUnlock()
		defaultGovernanceStore.mu.Lock()
		defaultGovernanceStore.ensureLoadedLocked()
		defaultGovernanceStore.mu.Unlock()
		defaultGovernanceStore.mu.RLock()
	}
	var out []SOPReleaseRecord
	for _, r := range defaultGovernanceStore.snap.SOPReleases {
		if isAdmin || r.TenantID == tid || (r.Status == "published" && sharedWF[r.WorkflowID]) {
			out = append(out, r)
		}
	}
	pins := append([]SOPPinBinding(nil), defaultGovernanceStore.snap.SOPPins...)
	defaultGovernanceStore.mu.RUnlock()
	c.JSON(http.StatusOK, gin.H{"ok": true, "releases": out, "pins": pins})
}

// PUT /api/webuddy/governance/sop-pins — bind project to pinned version vs latest.
func (h *webuddyEnvHandlers) governanceSetSOPPin(c *gin.Context) {
	tid, actor, actorRole, isAdmin, ok := h.governanceContext(c)
	if !ok {
		return
	}
	var req struct {
		ProjectID     string `json:"projectId"`
		WorkflowID    string `json:"workflowId"`
		Mode          string `json:"mode"` // pinned | latest
		PinnedVersion string `json:"pinnedVersion"`
	}
	if !decodeLimit(c, &req, 16<<10) || strings.TrimSpace(req.ProjectID) == "" || strings.TrimSpace(req.WorkflowID) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请提供 projectId 与 workflowId"})
		return
	}
	if authRequired() && !isAdmin && !h.requireProjectWriter(c, req.ProjectID) {
		return
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "pinned" {
		mode = "latest"
	}
	binding := SOPPinBinding{
		ProjectID:     strings.TrimSpace(req.ProjectID),
		WorkflowID:    strings.TrimSpace(req.WorkflowID),
		Mode:          mode,
		PinnedVersion: strings.TrimSpace(req.PinnedVersion),
		UpdatedBy:     actor,
		UpdatedAt:     time.Now().UTC().Format(time.RFC3339),
	}
	defaultGovernanceStore.mu.Lock()
	defaultGovernanceStore.ensureLoadedLocked()
	replaced := false
	for i := range defaultGovernanceStore.snap.SOPPins {
		if defaultGovernanceStore.snap.SOPPins[i].ProjectID == binding.ProjectID && defaultGovernanceStore.snap.SOPPins[i].WorkflowID == binding.WorkflowID {
			defaultGovernanceStore.snap.SOPPins[i] = binding
			replaced = true
			break
		}
	}
	if !replaced {
		defaultGovernanceStore.snap.SOPPins = append(defaultGovernanceStore.snap.SOPPins, binding)
	}
	defaultGovernanceStore.recordAuditLocked(tid, actor, actorRole, "sop.pin", binding.ProjectID+":"+binding.WorkflowID, mode+" "+binding.PinnedVersion)
	_ = defaultGovernanceStore.saveLocked()
	defaultGovernanceStore.mu.Unlock()
	c.JSON(http.StatusOK, gin.H{"ok": true, "pin": binding})
}

// GET /api/webuddy/governance/audit
func (h *webuddyEnvHandlers) governanceListAudit(c *gin.Context) {
	tid, _, actorRole, isAdmin, ok := h.governanceContext(c)
	if !ok {
		return
	}
	if !isAdmin && governanceRoleRank(actorRole, false) < governanceRoleRank("admin", false) {
		c.JSON(http.StatusForbidden, gin.H{"error": "仅租户管理员或平台超管可查看治理审计日志"})
		return
	}
	defaultGovernanceStore.mu.RLock()
	if !defaultGovernanceStore.loaded.Load() {
		defaultGovernanceStore.mu.RUnlock()
		defaultGovernanceStore.mu.Lock()
		defaultGovernanceStore.ensureLoadedLocked()
		defaultGovernanceStore.mu.Unlock()
		defaultGovernanceStore.mu.RLock()
	}
	var out []GovernanceAuditEntry
	for i := len(defaultGovernanceStore.snap.Audits) - 1; i >= 0 && len(out) < 100; i-- {
		a := defaultGovernanceStore.snap.Audits[i]
		if isAdmin || a.TenantID == tid {
			out = append(out, a)
		}
	}
	defaultGovernanceStore.mu.RUnlock()
	c.JSON(http.StatusOK, gin.H{"ok": true, "audits": out})
}
