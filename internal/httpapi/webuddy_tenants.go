package httpapi

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
)

const DefaultTenantID = "default"

// TenantMember represents a user's membership and role inside a tenant workspace.
type TenantMember struct {
	UserID   int64  `json:"userId"`
	Role     string `json:"role"` // owner | admin | member | viewer
	JoinedAt string `json:"joinedAt,omitempty"`
}

// Tenant represents an isolated team workspace with its own projects, custom SOPs,
// team members, invite code, and platform preset SOP policy.
type Tenant struct {
	ID                  string         `json:"id"`
	Name                string         `json:"name"`
	Slug                string         `json:"slug"`
	Description         string         `json:"description,omitempty"`
	OwnerID             int64          `json:"ownerId,omitempty"`
	Members             []TenantMember `json:"members"`
	InviteCode          string         `json:"inviteCode,omitempty"`
	PresetSOPPolicy     string         `json:"presetSopPolicy"` // inherit_all | selected
	EnabledPresetSOPIDs []string       `json:"enabledPresetSopIds,omitempty"`
	CreatedAt           string         `json:"createdAt,omitempty"`
	UpdatedAt           string         `json:"updatedAt,omitempty"`
}

type tenantStateSnapshot struct {
	Tenants          map[string]Tenant `json:"tenants"`
	ProjectTenants   map[string]string `json:"projectTenants"`
	WorkflowTenants  map[string]string `json:"workflowTenants"`
	UserActiveTenant map[int64]string  `json:"userActiveTenant"`
}

type tenantStore struct {
	mu         sync.RWMutex
	loaded     atomic.Bool
	loadedPath string
	loadedRaw  []byte
	snapCache  *tenantStateSnapshot
	loadErr    error
	path       string
	state      tenantStateSnapshot
}

var defaultTenantStore = &tenantStore{}

func (s *tenantStore) resetForTest(baseDir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loaded.Store(false)
	s.loadedPath, s.loadErr = "", nil
	s.loadedRaw, s.snapCache = nil, nil
	s.state = tenantStateSnapshot{}
	if strings.TrimSpace(baseDir) != "" {
		s.path = filepath.Join(baseDir, ".webuddy-tenants.json")
	} else {
		s.path = ""
	}
}

func randomInviteCode() string {
	var b [5]byte
	if _, err := rand.Read(b[:]); err == nil {
		return strings.ToUpper(hex.EncodeToString(b[:]))
	}
	return strings.ToUpper(strconv.FormatInt(time.Now().UnixNano()%100000000, 36))
}

func (s *tenantStore) legacyPath() string { return legacyHomePath(s.path, ".webuddy-tenants.json") }

func (s *tenantStore) ensureLoaded() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLoadedLocked()
}

func (s *tenantStore) snapshot() (tenantStateSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLoadedLocked()
	if s.loadErr != nil {
		return tenantStateSnapshot{}, s.loadErr
	}
	if s.snapCache != nil {
		return *s.snapCache, nil
	}
	cp := cloneTenantStateSnapshot(s.state)
	s.snapCache = &cp
	return cp, nil
}

func cloneTenantStateSnapshot(in tenantStateSnapshot) tenantStateSnapshot {
	out := tenantStateSnapshot{
		Tenants:          make(map[string]Tenant, len(in.Tenants)),
		ProjectTenants:   make(map[string]string, len(in.ProjectTenants)),
		WorkflowTenants:  make(map[string]string, len(in.WorkflowTenants)),
		UserActiveTenant: make(map[int64]string, len(in.UserActiveTenant)),
	}
	for k, v := range in.Tenants {
		cp := v
		if len(v.Members) > 0 {
			cp.Members = append([]TenantMember(nil), v.Members...)
		}
		if len(v.EnabledPresetSOPIDs) > 0 {
			cp.EnabledPresetSOPIDs = append([]string(nil), v.EnabledPresetSOPIDs...)
		}
		out.Tenants[k] = cp
	}
	for k, v := range in.ProjectTenants {
		out.ProjectTenants[k] = v
	}
	for k, v := range in.WorkflowTenants {
		out.WorkflowTenants[k] = v
	}
	for k, v := range in.UserActiveTenant {
		out.UserActiveTenant[k] = v
	}
	return out
}

func (snap tenantStateSnapshot) projectTenant(projectID string) string {
	pid := strings.TrimSpace(projectID)
	if pid == "" {
		return DefaultTenantID
	}
	if tid := strings.TrimSpace(snap.ProjectTenants[pid]); tid != "" {
		return tid
	}
	return DefaultTenantID
}

func (snap tenantStateSnapshot) workflowTenant(wf domain.WorkflowDefinition) string {
	if wf.Generic || isCanonicalPresetWorkflowID(wf.ID) {
		return ""
	}
	if tid := strings.TrimSpace(snap.WorkflowTenants[wf.ID]); tid != "" {
		return tid
	}
	if strings.TrimSpace(wf.ProjectID) != "" {
		return snap.projectTenant(wf.ProjectID)
	}
	return DefaultTenantID
}

func (snap tenantStateSnapshot) presetSOPEnabled(tenantID, workflowID string) bool {
	t, ok := snap.Tenants[strings.TrimSpace(tenantID)]
	if !ok || t.PresetSOPPolicy != "selected" {
		return true
	}
	for _, id := range t.EnabledPresetSOPIDs {
		if id == workflowID {
			return true
		}
	}
	return false
}

func (snap tenantStateSnapshot) userInAnyTenant(userID int64) bool {
	if userID <= 0 {
		return false
	}
	for _, t := range snap.Tenants {
		if _, ok := tenantMemberRole(t, userID); ok {
			return true
		}
	}
	return false
}

func (s *tenantStore) ensureLoadedLocked() {
	path := s.legacyPath()
	ps := adePlatformStateRepo()
	if ps == nil {
		if s.loaded.Load() && s.loadedPath == path {
			return
		}
		s.loadedPath = path
		s.loadedRaw = nil
		s.state, s.loadErr = decodeADEPlatformState[tenantStateSnapshot]("tenants", path)
		if s.loadErr == nil {
			initTenantSnapshot(&s.state)
			cp := cloneTenantStateSnapshot(s.state)
			s.snapCache = &cp
		} else {
			s.state = tenantStateSnapshot{}
			s.snapCache = nil
		}
		s.loaded.Store(s.loadErr == nil)
		return
	}

	raw, found, err := ps.Load("tenants")
	if err != nil {
		s.loadErr = err
		s.state = tenantStateSnapshot{}
		s.loadedRaw = nil
		s.snapCache = nil
		s.loaded.Store(false)
		return
	}
	if found {
		if s.loaded.Load() && s.loadErr == nil && s.snapCache != nil && len(s.loadedRaw) > 0 && bytes.Equal(raw, s.loadedRaw) {
			return
		}
		s.state, s.loadErr = decodeADESnapshot[tenantStateSnapshot]("tenants", raw)
		if s.loadErr == nil {
			initTenantSnapshot(&s.state)
			s.loadedRaw = bytes.Clone(raw)
			cp := cloneTenantStateSnapshot(s.state)
			s.snapCache = &cp
		} else {
			s.state = tenantStateSnapshot{}
			s.loadedRaw = nil
			s.snapCache = nil
		}
		s.loaded.Store(s.loadErr == nil)
		return
	}
	s.loadedPath = path
	s.loadedRaw = nil
	s.state, s.loadErr = legacySnapshot[tenantStateSnapshot]("tenants", path)
	if s.loadErr == nil {
		initTenantSnapshot(&s.state)
		cp := cloneTenantStateSnapshot(s.state)
		s.snapCache = &cp
	} else {
		s.state = tenantStateSnapshot{}
		s.snapCache = nil
	}
	s.loaded.Store(s.loadErr == nil)
}

func initTenantSnapshot(state *tenantStateSnapshot) {
	if state.Tenants == nil {
		state.Tenants = make(map[string]Tenant)
	}
	if state.ProjectTenants == nil {
		state.ProjectTenants = make(map[string]string)
	}
	if state.WorkflowTenants == nil {
		state.WorkflowTenants = make(map[string]string)
	}
	if state.UserActiveTenant == nil {
		state.UserActiveTenant = make(map[int64]string)
	}

	if _, ok := state.Tenants[DefaultTenantID]; !ok {
		now := time.Now().UTC().Format(time.RFC3339)
		state.Tenants[DefaultTenantID] = Tenant{
			ID:              DefaultTenantID,
			Name:            "默认团队空间",
			Slug:            "default",
			Description:     "平台默认团队工作空间，兼容历史项目与内置预设 SOP",
			InviteCode:      randomInviteCode(),
			PresetSOPPolicy: "inherit_all",
			CreatedAt:       now,
			UpdatedAt:       now,
		}
	}
}

func (s *tenantStore) mutateTenantState(fn func(*tenantStateSnapshot) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if adePlatformStateRepo() == nil {
		s.ensureLoadedLocked()
		if s.loadErr != nil {
			return s.loadErr
		}
	}
	err := mutateADEPlatformState("tenants", s.legacyPath(), &s.state, func(state *tenantStateSnapshot) error {
		initTenantSnapshot(state)
		return fn(state)
	})
	if err == nil {
		s.loadedRaw = nil
		cp := cloneTenantStateSnapshot(s.state)
		s.snapCache = &cp
		s.loaded.Store(true)
	}
	return err
}

func normalizeTenantRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "owner":
		return "owner"
	case "admin":
		return "admin"
	case "viewer":
		return "viewer"
	default:
		return "member"
	}
}

func tenantMemberRole(t Tenant, userID int64) (string, bool) {
	if userID <= 0 {
		return "", false
	}
	if t.OwnerID > 0 && t.OwnerID == userID {
		return "owner", true
	}
	for _, m := range t.Members {
		if m.UserID == userID {
			return normalizeTenantRole(m.Role), true
		}
	}
	return "", false
}

// ensureUserInDefaultTenant lazily adds legacy or admin users who belong to no
// tenant yet into the default tenant. When teamFullAccessEnabled() is true, it
// also ensures every authenticated team member belongs to DefaultTenantID as
// admin (preserving existing owner role) and switches personal-only active tenants
// back to DefaultTenantID.
func (s *tenantStore) ensureUserInDefaultTenant(userID int64, isPlatformAdmin bool) {
	if userID <= 0 {
		return
	}
	fullAccess := teamFullAccessEnabled()
	if snap, err := s.snapshot(); err == nil {
		if !fullAccess && snap.userInAnyTenant(userID) {
			return
		}
		def := snap.Tenants[DefaultTenantID]
		existingRole, inDefault := tenantMemberRole(def, userID)
		active := strings.TrimSpace(snap.UserActiveTenant[userID])
		roleSatisfied := inDefault && (!fullAccess || existingRole == "owner" || existingRole == "admin")
		activeSatisfied := active != "" && (!fullAccess || !strings.HasPrefix(active, "tenant-personal-"))
		if roleSatisfied && activeSatisfied {
			return
		}
	}
	_ = s.mutateTenantState(func(state *tenantStateSnapshot) error {
		if !fullAccess {
			for _, t := range state.Tenants {
				if _, ok := tenantMemberRole(t, userID); ok {
					return errADEUnchanged
				}
			}
		}
		def := state.Tenants[DefaultTenantID]
		changed := false
		existingRole, inDefault := tenantMemberRole(def, userID)
		if !inDefault {
			role := "member"
			if isPlatformAdmin || fullAccess {
				role = "admin"
				if isPlatformAdmin && def.OwnerID == 0 {
					role = "owner"
					def.OwnerID = userID
				} else if isPlatformAdmin && def.OwnerID == userID {
					role = "owner"
				}
			}
			def.Members = append(def.Members, TenantMember{
				UserID:   userID,
				Role:     role,
				JoinedAt: time.Now().UTC().Format(time.RFC3339),
			})
			def.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			state.Tenants[DefaultTenantID] = def
			changed = true
		} else if fullAccess && existingRole != "owner" && existingRole != "admin" {
			for i := range def.Members {
				if def.Members[i].UserID == userID {
					def.Members[i].Role = "admin"
					def.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
					state.Tenants[DefaultTenantID] = def
					changed = true
					break
				}
			}
		}
		active := strings.TrimSpace(state.UserActiveTenant[userID])
		if active == "" || (fullAccess && strings.HasPrefix(active, "tenant-personal-")) {
			state.UserActiveTenant[userID] = DefaultTenantID
			changed = true
		}
		if !changed {
			return errADEUnchanged
		}
		return nil
	})
}

// ensurePersonalTenantForUser creates an isolated personal workspace tenant for
// a newly registered / non-default user who belongs to no tenant yet.
func (s *tenantStore) ensurePersonalTenantForUser(userID int64, loginName string) string {
	if userID <= 0 {
		return DefaultTenantID
	}
	var fallbackExistingTenant string
	if snap, err := s.snapshot(); err != nil {
		return activeTenantUnavailableID
	} else {
		if active := strings.TrimSpace(snap.UserActiveTenant[userID]); active != "" {
			if at, ok := snap.Tenants[active]; ok {
				if _, mem := tenantMemberRole(at, userID); mem {
					return active
				}
			}
		}
		ids := make([]string, 0, len(snap.Tenants))
		for id := range snap.Tenants {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			if _, mem := tenantMemberRole(snap.Tenants[id], userID); mem {
				fallbackExistingTenant = id
				break
			}
		}
	}
	var selected string
	err := s.mutateTenantState(func(state *tenantStateSnapshot) error {
		for id, t := range state.Tenants {
			if _, ok := tenantMemberRole(t, userID); ok {
				if active := strings.TrimSpace(state.UserActiveTenant[userID]); active != "" {
					if at, okActive := state.Tenants[active]; okActive {
						if _, mem := tenantMemberRole(at, userID); mem {
							selected = active
							return errADEUnchanged
						}
					}
				}
				state.UserActiveTenant[userID] = id
				selected = id
				return nil
			}
		}
		tid := fmt.Sprintf("tenant-personal-%d", userID)
		now := time.Now().UTC().Format(time.RFC3339)
		label := strings.TrimSpace(loginName)
		if label == "" {
			label = fmt.Sprintf("user-%d", userID)
		}
		if existing, exists := state.Tenants[tid]; exists {
			existing.OwnerID = userID
			existing.Members = append(existing.Members, TenantMember{UserID: userID, Role: "owner", JoinedAt: now})
			existing.UpdatedAt = now
			state.Tenants[tid] = existing
		} else {
			state.Tenants[tid] = Tenant{
				ID:              tid,
				Name:            label + " 的个人空间",
				Slug:            fmt.Sprintf("personal-%d", userID),
				Description:     "个人隔离工作空间",
				OwnerID:         userID,
				Members:         []TenantMember{{UserID: userID, Role: "owner", JoinedAt: now}},
				InviteCode:      randomInviteCode(),
				PresetSOPPolicy: "inherit_all",
				CreatedAt:       now,
				UpdatedAt:       now,
			}
		}
		state.UserActiveTenant[userID] = tid
		selected = tid
		return nil
	})
	if err != nil {
		if fallbackExistingTenant != "" {
			return fallbackExistingTenant
		}
		return activeTenantUnavailableID
	}
	return selected
}

// ensureUserTenantMembership places platform admins and legacy default-project
// owners/members into default if they have no tenant yet; everyone else gets
// an isolated personal tenant instead of joining default.
func (s *tenantStore) ensureUserTenantMembership(userID int64, loginName string, isPlatformAdmin, hasDefaultProject bool) string {
	if userID <= 0 {
		return DefaultTenantID
	}
	if isPlatformAdmin || hasDefaultProject || teamFullAccessEnabled() {
		s.ensureUserInDefaultTenant(userID, isPlatformAdmin)
		return s.activeTenantForUser(userID, isPlatformAdmin)
	}
	return s.ensurePersonalTenantForUser(userID, loginName)
}

// Distinct sentinels ensure currentActiveTenant(r) == projectTenant(pid)
// NEVER evaluates to true when tenant state fails to load.
const (
	tenantStateUnavailableID  = "__tenant_state_unavailable__"
	activeTenantUnavailableID = "__active_tenant_unavailable__"
)

func isUnavailableTenantID(id string) bool {
	return id == tenantStateUnavailableID || id == activeTenantUnavailableID
}

func (s *tenantStore) projectTenant(projectID string) string {
	snap, err := s.snapshot()
	if err != nil {
		return tenantStateUnavailableID
	}
	return snap.projectTenant(projectID)
}

func (s *tenantStore) bindProjectTenant(projectID, tenantID string) error {
	pid := strings.TrimSpace(projectID)
	tid := strings.TrimSpace(tenantID)
	if pid == "" || tid == "" {
		return nil
	}
	if isUnavailableTenantID(tid) {
		return errors.New("tenant state unavailable")
	}
	return s.mutateTenantState(func(state *tenantStateSnapshot) error {
		state.ProjectTenants[pid] = tid
		return nil
	})
}

// reserveProjectTenant atomically claims an unreserved project ID inside the
// locked tenant state before PutProject runs. A competing concurrent creator
// fails immediately with 409 Conflict instead of running PutProject or deleting
// the winner's tenant mapping on rollback.
func (s *tenantStore) reserveProjectTenant(repoStore *repo.Store, projectID, tenantID string) (func(), error) {
	pid := strings.TrimSpace(projectID)
	tid := strings.TrimSpace(tenantID)
	if pid == "" || tid == "" {
		return func() {}, nil
	}
	if isUnavailableTenantID(tid) {
		return nil, errors.New("tenant state unavailable")
	}
	// Check repo outside mutateTenantState so single-connection SQLite tests never deadlock inside ps.Mutate's transaction.
	if repoStore != nil {
		if _, exists := repoStore.Project(pid); exists {
			return nil, adeMutationError{http.StatusConflict, "项目标识已被占用，请更换其他标识后重试"}
		}
	}
	err := s.mutateTenantState(func(state *tenantStateSnapshot) error {
		if existing := strings.TrimSpace(state.ProjectTenants[pid]); existing != "" {
			return adeMutationError{http.StatusConflict, "项目标识已被占用，请更换其他标识后重试"}
		}
		state.ProjectTenants[pid] = tid
		return nil
	})
	if err != nil {
		return nil, err
	}
	return func() {
		if repoStore != nil {
			if _, exists := repoStore.Project(pid); exists {
				return
			}
		}
		_ = s.mutateTenantState(func(state *tenantStateSnapshot) error {
			if state.ProjectTenants[pid] != tid {
				return errADEUnchanged
			}
			delete(state.ProjectTenants, pid)
			return nil
		})
	}, nil
}

func (s *tenantStore) workflowTenant(wf domain.WorkflowDefinition) string {
	if wf.Generic || isCanonicalPresetWorkflowID(wf.ID) {
		return "" // platform preset SOP
	}
	snap, err := s.snapshot()
	if err != nil {
		return tenantStateUnavailableID
	}
	return snap.workflowTenant(wf)
}

func (s *tenantStore) bindWorkflowTenant(workflowID, tenantID string) error {
	wid := strings.TrimSpace(workflowID)
	tid := strings.TrimSpace(tenantID)
	if wid == "" || tid == "" {
		return nil
	}
	if isUnavailableTenantID(tid) {
		return errors.New("tenant state unavailable")
	}
	return s.mutateTenantState(func(state *tenantStateSnapshot) error {
		state.WorkflowTenants[wid] = tid
		return nil
	})
}

func (s *tenantStore) reserveWorkflowTenant(repoStore *repo.Store, workflowID, tenantID string) (func(), error) {
	wid := strings.TrimSpace(workflowID)
	tid := strings.TrimSpace(tenantID)
	if wid == "" || tid == "" {
		return func() {}, nil
	}
	if isUnavailableTenantID(tid) {
		return nil, errors.New("tenant state unavailable")
	}
	if repoStore != nil {
		if _, exists := repoStore.Workflow(wid); exists {
			return nil, adeMutationError{http.StatusConflict, "SOP 标识已被占用，请更换其他标识后重试"}
		}
	}
	err := s.mutateTenantState(func(state *tenantStateSnapshot) error {
		if existing := strings.TrimSpace(state.WorkflowTenants[wid]); existing != "" {
			return adeMutationError{http.StatusConflict, "SOP 标识已被占用，请更换其他标识后重试"}
		}
		state.WorkflowTenants[wid] = tid
		return nil
	})
	if err != nil {
		return nil, err
	}
	return func() {
		if repoStore != nil {
			if _, exists := repoStore.Workflow(wid); exists {
				return
			}
		}
		_ = s.mutateTenantState(func(state *tenantStateSnapshot) error {
			if state.WorkflowTenants[wid] != tid {
				return errADEUnchanged
			}
			delete(state.WorkflowTenants, wid)
			return nil
		})
	}, nil
}

func (s *tenantStore) getTenant(tenantID string) (Tenant, bool) {
	tid := strings.TrimSpace(tenantID)
	if tid == "" || isUnavailableTenantID(tid) {
		return Tenant{}, false
	}
	snap, err := s.snapshot()
	if err != nil {
		return Tenant{}, false
	}
	t, ok := snap.Tenants[tid]
	return t, ok
}

func (s *tenantStore) activeTenantForUser(userID int64, isPlatformAdmin bool) string {
	if userID <= 0 {
		return DefaultTenantID
	}
	snap, err := s.snapshot()
	if err != nil {
		return activeTenantUnavailableID
	}
	if active := strings.TrimSpace(snap.UserActiveTenant[userID]); active != "" {
		if t, ok := snap.Tenants[active]; ok {
			if isPlatformAdmin {
				return active
			}
			if _, mem := tenantMemberRole(t, userID); mem {
				return active
			}
		}
	}
	// Fallback to first tenant the user belongs to
	ids := make([]string, 0, len(snap.Tenants))
	for id := range snap.Tenants {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if _, mem := tenantMemberRole(snap.Tenants[id], userID); mem {
			return id
		}
	}
	if isPlatformAdmin {
		return DefaultTenantID
	}
	return ""
}

func (s *tenantStore) userTenantRole(tenantID string, userID int64) (string, bool) {
	tid := strings.TrimSpace(tenantID)
	if tid == "" || isUnavailableTenantID(tid) {
		return "", false
	}
	snap, err := s.snapshot()
	if err != nil {
		return "", false
	}
	t, ok := snap.Tenants[tid]
	if !ok {
		return "", false
	}
	return tenantMemberRole(t, userID)
}

func (s *tenantStore) switchActiveTenant(uid int64, tid string, requireMembership bool) (Tenant, error) {
	var selected Tenant
	err := s.mutateTenantState(func(state *tenantStateSnapshot) error {
		current, exists := state.Tenants[tid]
		if !exists {
			return adeMutationError{http.StatusNotFound, "目标租户不存在"}
		}
		if _, member := tenantMemberRole(current, uid); requireMembership && !member {
			return adeMutationError{http.StatusForbidden, "您不是该租户成员，无法切换"}
		}
		selected = current
		state.UserActiveTenant[uid] = tid
		return nil
	})
	return selected, err
}

func (s *tenantStore) removeMember(tid string, targetUID int64) error {
	return s.mutateTenantState(func(state *tenantStateSnapshot) error {
		t, ok := state.Tenants[tid]
		if !ok {
			return adeMutationError{http.StatusNotFound, "租户不存在"}
		}
		if t.OwnerID == targetUID {
			return adeMutationError{http.StatusBadRequest, "不能移除租户 Owner"}
		}
		next := make([]TenantMember, 0, len(t.Members))
		for _, m := range t.Members {
			if m.UserID != targetUID {
				next = append(next, m)
			}
		}
		t.Members = next
		t.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		state.Tenants[tid] = t
		return nil
	})
}

func (s *tenantStore) upsertMember(tenantID string, userID int64, role string) error {
	return s.mutateTenantState(func(state *tenantStateSnapshot) error {
		tid := strings.TrimSpace(tenantID)
		t, ok := state.Tenants[tid]
		if !ok {
			return adeMutationError{http.StatusNotFound, "租户不存在"}
		}
		now := time.Now().UTC().Format(time.RFC3339)
		found := false
		for i := range t.Members {
			if t.Members[i].UserID == userID {
				t.Members[i].Role = role
				found = true
				break
			}
		}
		if !found {
			t.Members = append(t.Members, TenantMember{UserID: userID, Role: role, JoinedAt: now})
		}
		t.UpdatedAt = now
		state.Tenants[tid] = t
		return nil
	})
}

func (s *tenantStore) presetSOPEnabledInTenant(tenantID, workflowID string) bool {
	if isUnavailableTenantID(tenantID) {
		return false
	}
	snap, err := s.snapshot()
	if err != nil {
		return false
	}
	return snap.presetSOPEnabled(tenantID, workflowID)
}

func isCanonicalPresetWorkflowID(id string) bool {
	switch strings.TrimSpace(id) {
	case repo.PstackRecallIntakeWorkflowID,
		repo.PstackVerifiableDeliveryWorkflowID,
		repo.PstackProveAuditWorkflowID,
		repo.PstackSubtractRefactorWorkflowID:
		return true
	default:
		return false
	}
}

// ---------- deps tenant-aware scoping helpers ----------

func (d deps) userHasDefaultTenantProject(userID int64) bool {
	if userID <= 0 || d.repo == nil {
		return false
	}
	snap, err := defaultTenantStore.snapshot()
	if err != nil {
		return false
	}
	return userHasDefaultTenantProjectInSnapshot(snap, d.repo.Projects(), userID)
}

func userHasDefaultTenantProjectInSnapshot(snap tenantStateSnapshot, projects []domain.Project, userID int64) bool {
	for _, p := range projects {
		if snap.projectTenant(p.ID) != DefaultTenantID {
			continue
		}
		if p.OwnerID == userID {
			return true
		}
		for _, m := range p.Members {
			if m.UserID == userID {
				return true
			}
		}
	}
	return false
}

func (d deps) currentActiveTenant(r *http.Request) string {
	if !authRequired() {
		return DefaultTenantID
	}
	user, ok := d.requestUser(r, true)
	if !ok || user == nil || user.ID <= 0 {
		return DefaultTenantID
	}
	snap, err := defaultTenantStore.snapshot()
	if err != nil {
		return activeTenantUnavailableID
	}
	isAdmin := d.isPlatformAdmin(r)
	hasDefaultProj := false
	if !isAdmin && !teamFullAccessEnabled() && !snap.userInAnyTenant(user.ID) && d.repo != nil {
		hasDefaultProj = userHasDefaultTenantProjectInSnapshot(snap, d.repo.Projects(), user.ID)
	}
	return defaultTenantStore.ensureUserTenantMembership(user.ID, user.LoginName, isAdmin, hasDefaultProj)
}

func (d deps) userCanAccessTenant(userID int64, isPlatformAdmin bool, tenantID string) bool {
	if isUnavailableTenantID(tenantID) {
		return false
	}
	if !authRequired() || isPlatformAdmin {
		return true
	}
	if userID <= 0 {
		return true // service token without user identity
	}
	snap, err := defaultTenantStore.snapshot()
	if err != nil {
		return false
	}
	hasDefaultProj := false
	if !teamFullAccessEnabled() && !snap.userInAnyTenant(userID) && d.repo != nil {
		hasDefaultProj = userHasDefaultTenantProjectInSnapshot(snap, d.repo.Projects(), userID)
	}
	defaultTenantStore.ensureUserTenantMembership(userID, "", false, hasDefaultProj)
	_, ok := defaultTenantStore.userTenantRole(tenantID, userID)
	return ok
}

func (d deps) userCanManageTenant(userID int64, isPlatformAdmin bool, tenantID string) bool {
	if isUnavailableTenantID(tenantID) {
		return false
	}
	if !authRequired() || isPlatformAdmin {
		return true
	}
	if userID <= 0 {
		return false
	}
	role, ok := defaultTenantStore.userTenantRole(tenantID, userID)
	return ok && (role == "owner" || role == "admin")
}

func (d deps) visibleProjectIDSetForRequest(r *http.Request) map[string]bool {
	out := make(map[string]bool)
	activeTID := d.currentActiveTenant(r)
	if activeTID == "" || isUnavailableTenantID(activeTID) {
		return out
	}
	snap, err := defaultTenantStore.snapshot()
	if err != nil {
		return out
	}
	if !authRequired() || d.isPlatformAdmin(r) {
		for _, p := range d.repo.Projects() {
			if snap.projectTenant(p.ID) == activeTID {
				out[p.ID] = true
			}
		}
		return out
	}
	u, ok := d.requestUser(r, true)
	if !ok || u == nil || u.ID <= 0 {
		return out
	}
	teamAccess := false
	if teamFullAccessEnabled() {
		rec, _, rbacErr := defaultGovStore.getUserRecordChecked(u.ID)
		if rbacErr != nil {
			return out
		}
		teamAccess = !rec.Disabled
	}
	for _, p := range d.repo.Projects() {
		if snap.projectTenant(p.ID) == activeTID && (teamAccess || projectMemberReadsInSnapshot(p, snap, u.ID)) {
			out[p.ID] = true
		}
	}
	return out
}

func (d deps) visibleProjectsForRequest(r *http.Request, all []domain.Project) []domain.Project {
	if !authRequired() {
		return all
	}
	activeTID := d.currentActiveTenant(r)
	if activeTID == "" || isUnavailableTenantID(activeTID) {
		return []domain.Project{}
	}
	snap, err := defaultTenantStore.snapshot()
	if err != nil {
		return []domain.Project{}
	}
	out := make([]domain.Project, 0, len(all))
	for _, p := range all {
		if snap.projectTenant(p.ID) == activeTID {
			out = append(out, p)
		}
	}
	return out
}

func (d deps) visibleWorkflowsForRequest(r *http.Request, all []domain.WorkflowDefinition) []domain.WorkflowDefinition {
	if !authRequired() {
		return all
	}
	activeTID := d.currentActiveTenant(r)
	if activeTID == "" || isUnavailableTenantID(activeTID) {
		return []domain.WorkflowDefinition{}
	}
	snap, err := defaultTenantStore.snapshot()
	if err != nil {
		return []domain.WorkflowDefinition{}
	}
	out := make([]domain.WorkflowDefinition, 0, len(all))
	for _, wf := range all {
		if wf.Generic || isCanonicalPresetWorkflowID(wf.ID) {
			if snap.presetSOPEnabled(activeTID, wf.ID) {
				out = append(out, wf)
			}
			continue
		}
		if snap.workflowTenant(wf) == activeTID {
			out = append(out, wf)
		}
	}
	return out
}

func (d deps) visibleUsersForTenant(r *http.Request, all []domain.User) []domain.User {
	if !authRequired() {
		return all
	}
	activeTID := d.currentActiveTenant(r)
	t, ok := defaultTenantStore.getTenant(activeTID)
	if !ok {
		return []domain.User{}
	}
	memberSet := make(map[int64]bool, len(t.Members)+1)
	if t.OwnerID > 0 {
		memberSet[t.OwnerID] = true
	}
	for _, m := range t.Members {
		memberSet[m.UserID] = true
	}
	out := make([]domain.User, 0, len(all))
	for _, u := range all {
		if memberSet[u.ID] || (activeTID == DefaultTenantID && d.repo.IsPlatformAdmin(u.LoginName)) {
			out = append(out, u)
		}
	}
	return out
}

// ---------- HTTP Handlers for Tenant & Team Collaboration ----------

type tenantSummaryDTO struct {
	ID                  string             `json:"id"`
	Name                string             `json:"name"`
	Slug                string             `json:"slug"`
	Description         string             `json:"description,omitempty"`
	OwnerID             int64              `json:"ownerId,omitempty"`
	MyRole              string             `json:"myRole"`
	MemberCount         int                `json:"memberCount"`
	ProjectCount        int                `json:"projectCount"`
	InviteCode          string             `json:"inviteCode,omitempty"`
	PresetSOPPolicy     string             `json:"presetSopPolicy"`
	EnabledPresetSOPIDs []string           `json:"enabledPresetSopIds,omitempty"`
	Members             []tenantMemberView `json:"members,omitempty"`
	CreatedAt           string             `json:"createdAt,omitempty"`
	UpdatedAt           string             `json:"updatedAt,omitempty"`
}

type tenantMemberView struct {
	UserID      int64  `json:"userId"`
	LoginName   string `json:"loginName"`
	ChineseName string `json:"chineseName"`
	Role        string `json:"role"`
	JoinedAt    string `json:"joinedAt,omitempty"`
}

func (h *webuddyEnvHandlers) buildTenantSummaries(r *http.Request) ([]tenantSummaryDTO, string) {
	user, hasUser := h.requestUser(r, true)
	isAdmin := h.isPlatformAdmin(r)
	var uid int64
	if hasUser && user != nil {
		uid = user.ID
		defaultTenantStore.ensureUserTenantMembership(uid, user.LoginName, isAdmin, h.userHasDefaultTenantProject(uid))
	}
	activeTID := h.currentActiveTenant(r)
	snap, snapErr := defaultTenantStore.snapshot()
	if snapErr != nil || isUnavailableTenantID(activeTID) {
		return []tenantSummaryDTO{}, activeTID
	}

	userMap := make(map[int64]domain.User)
	for _, u := range h.repo.Users() {
		userMap[u.ID] = u
	}
	projCounts := make(map[string]int)
	for _, p := range h.repo.Projects() {
		projCounts[snap.projectTenant(p.ID)]++
	}

	tenants := make([]Tenant, 0, len(snap.Tenants))
	for _, t := range snap.Tenants {
		tenants = append(tenants, t)
	}

	sort.Slice(tenants, func(i, j int) bool {
		if tenants[i].ID == DefaultTenantID {
			return true
		}
		if tenants[j].ID == DefaultTenantID {
			return false
		}
		return tenants[i].ID < tenants[j].ID
	})

	out := make([]tenantSummaryDTO, 0, len(tenants))
	for _, t := range tenants {
		role, isMember := tenantMemberRole(t, uid)
		if !isMember && !isAdmin && authRequired() {
			continue
		}
		if !isMember && isAdmin {
			role = "platform_admin"
		}
		canManage := isAdmin || role == "owner" || role == "admin"
		dto := tenantSummaryDTO{
			ID:                  t.ID,
			Name:                t.Name,
			Slug:                t.Slug,
			Description:         t.Description,
			OwnerID:             t.OwnerID,
			MyRole:              role,
			MemberCount:         len(t.Members),
			ProjectCount:        projCounts[t.ID],
			PresetSOPPolicy:     t.PresetSOPPolicy,
			EnabledPresetSOPIDs: t.EnabledPresetSOPIDs,
			CreatedAt:           t.CreatedAt,
			UpdatedAt:           t.UpdatedAt,
		}
		if canManage {
			dto.InviteCode = t.InviteCode
			members := make([]tenantMemberView, 0, len(t.Members))
			for _, m := range t.Members {
				u := userMap[m.UserID]
				members = append(members, tenantMemberView{
					UserID:      m.UserID,
					LoginName:   u.LoginName,
					ChineseName: u.ChineseName,
					Role:        normalizeTenantRole(m.Role),
					JoinedAt:    m.JoinedAt,
				})
			}
			dto.Members = members
		}
		out = append(out, dto)
	}
	return out, activeTID
}

// GET /api/tenants
func (h *webuddyEnvHandlers) listTenants(c *gin.Context) {
	items, activeTID := h.buildTenantSummaries(c.Request)
	var presets []gin.H
	for _, wf := range h.repo.Workflows() {
		if wf.Generic || isCanonicalPresetWorkflowID(wf.ID) {
			presets = append(presets, gin.H{
				"id":          wf.ID,
				"name":        wf.Name,
				"description": wf.Description,
				"steps":       len(wf.Nodes),
			})
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":             true,
		"activeTenantId": activeTID,
		"tenants":        items,
		"presetSops":     presets,
	})
}

// POST /api/tenants
func (h *webuddyEnvHandlers) createTenant(c *gin.Context) {
	user, ok := h.requestUser(c.Request, true)
	if authRequired() && (!ok || user == nil || user.ID <= 0) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return
	}
	var req struct {
		Name            string `json:"name"`
		Description     string `json:"description"`
		PresetSOPPolicy string `json:"presetSopPolicy"`
	}
	if !decode(c, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "租户名称不能为空"})
		return
	}
	slug := sanitizeRepoSlug(name)
	if slug == "" {
		slug = "team"
	}
	suffix := randomID()
	if len(suffix) > 6 {
		suffix = suffix[:6]
	}
	tid := "tenant-" + slug + "-" + suffix
	policy := "inherit_all"
	if req.PresetSOPPolicy == "selected" {
		policy = "selected"
	}
	now := time.Now().UTC().Format(time.RFC3339)
	var ownerID int64
	var members []TenantMember
	if user != nil && user.ID > 0 {
		ownerID = user.ID
		members = []TenantMember{{UserID: user.ID, Role: "owner", JoinedAt: now}}
	}
	t := Tenant{
		ID:              tid,
		Name:            name,
		Slug:            slug,
		Description:     strings.TrimSpace(req.Description),
		OwnerID:         ownerID,
		Members:         members,
		InviteCode:      randomInviteCode(),
		PresetSOPPolicy: policy,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := defaultTenantStore.mutateTenantState(func(state *tenantStateSnapshot) error {
		state.Tenants[tid] = t
		if ownerID > 0 {
			state.UserActiveTenant[ownerID] = tid
		}
		return nil
	}); err != nil {
		writeADEMutationError(c, err)
		return
	}
	items, activeTID := h.buildTenantSummaries(c.Request)
	c.JSON(http.StatusOK, gin.H{"ok": true, "tenant": t, "activeTenantId": activeTID, "tenants": items})
}

// POST /api/tenants/switch
func (h *webuddyEnvHandlers) switchTenant(c *gin.Context) {
	user, ok := h.requestUser(c.Request, true)
	if authRequired() && (!ok || user == nil || user.ID <= 0) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return
	}
	var req struct {
		TenantID string `json:"tenantId"`
	}
	if !decode(c, &req) {
		return
	}
	tid := strings.TrimSpace(req.TenantID)
	t, exists := defaultTenantStore.getTenant(tid)
	if !exists {
		c.JSON(http.StatusNotFound, gin.H{"error": "目标租户不存在"})
		return
	}
	var uid int64
	if user != nil {
		uid = user.ID
	}
	if !h.userCanAccessTenant(uid, h.isPlatformAdmin(c.Request), t.ID) {
		c.JSON(http.StatusForbidden, gin.H{"error": "您不是该租户成员，无法切换"})
		return
	}
	if user != nil && user.ID > 0 {
		requireMembership := authRequired() && !h.isPlatformAdmin(c.Request)
		var err error
		t, err = defaultTenantStore.switchActiveTenant(uid, tid, requireMembership)
		if err != nil {
			writeADEMutationError(c, err)
			return
		}
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "activeTenantId": t.ID, "tenantName": t.Name})
}

// POST /api/tenants/join
func (h *webuddyEnvHandlers) joinTenantByInvite(c *gin.Context) {
	user, ok := h.requestUser(c.Request, true)
	if authRequired() && (!ok || user == nil || user.ID <= 0) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return
	}
	var req struct {
		InviteCode string `json:"inviteCode"`
	}
	if !decode(c, &req) {
		return
	}
	code := strings.ToUpper(strings.TrimSpace(req.InviteCode))
	if code == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请输入邀请码"})
		return
	}
	var matchedID string
	var t Tenant
	if err := defaultTenantStore.mutateTenantState(func(state *tenantStateSnapshot) error {
		matchedID = ""
		for id, t := range state.Tenants {
			if strings.EqualFold(strings.TrimSpace(t.InviteCode), code) {
				matchedID = id
				break
			}
		}
		if matchedID == "" {
			return adeMutationError{http.StatusNotFound, "邀请码无效或已过期"}
		}
		t = state.Tenants[matchedID]
		if user != nil && user.ID > 0 {
			if _, already := tenantMemberRole(t, user.ID); !already {
				t.Members = append(t.Members, TenantMember{
					UserID:   user.ID,
					Role:     "member",
					JoinedAt: time.Now().UTC().Format(time.RFC3339),
				})
				t.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
				state.Tenants[matchedID] = t
			}
			state.UserActiveTenant[user.ID] = matchedID

		} else {
			return errADEUnchanged
		}
		return nil
	}); err != nil {
		writeADEMutationError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "activeTenantId": matchedID, "tenantName": t.Name})
}

// PUT /api/tenants/:id
func (h *webuddyEnvHandlers) updateTenant(c *gin.Context) {
	user, _ := h.requestUser(c.Request, true)
	tid := strings.TrimSpace(c.Param("id"))
	var uid int64
	if user != nil {
		uid = user.ID
	}
	if !h.userCanManageTenant(uid, h.isPlatformAdmin(c.Request), tid) {
		c.JSON(http.StatusForbidden, gin.H{"error": "只有租户管理员或平台管理员可以修改租户设置"})
		return
	}
	var req struct {
		Name                *string  `json:"name"`
		Description         *string  `json:"description"`
		PresetSOPPolicy     *string  `json:"presetSopPolicy"`
		EnabledPresetSOPIDs []string `json:"enabledPresetSopIds"`
	}
	if !decode(c, &req) {
		return
	}
	var t Tenant
	if err := defaultTenantStore.mutateTenantState(func(state *tenantStateSnapshot) error {
		var ok bool
		t, ok = state.Tenants[tid]
		if !ok {
			return adeMutationError{http.StatusNotFound, "租户不存在"}
		}
		if req.Name != nil && strings.TrimSpace(*req.Name) != "" {
			t.Name = strings.TrimSpace(*req.Name)
		}
		if req.Description != nil {
			t.Description = strings.TrimSpace(*req.Description)
		}
		if req.PresetSOPPolicy != nil {
			if *req.PresetSOPPolicy == "selected" {
				t.PresetSOPPolicy = "selected"
			} else {
				t.PresetSOPPolicy = "inherit_all"
			}
		}
		if req.EnabledPresetSOPIDs != nil {
			t.EnabledPresetSOPIDs = req.EnabledPresetSOPIDs
		}
		t.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		state.Tenants[tid] = t
		return nil
	}); err != nil {
		writeADEMutationError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "tenant": t})
}

// POST /api/tenants/:id/invite/rotate
func (h *webuddyEnvHandlers) rotateTenantInvite(c *gin.Context) {
	user, _ := h.requestUser(c.Request, true)
	tid := strings.TrimSpace(c.Param("id"))
	var uid int64
	if user != nil {
		uid = user.ID
	}
	if !h.userCanManageTenant(uid, h.isPlatformAdmin(c.Request), tid) {
		c.JSON(http.StatusForbidden, gin.H{"error": "只有租户管理员或平台管理员可以刷新邀请码"})
		return
	}
	var t Tenant
	if err := defaultTenantStore.mutateTenantState(func(state *tenantStateSnapshot) error {
		var ok bool
		t, ok = state.Tenants[tid]
		if !ok {
			return adeMutationError{http.StatusNotFound, "租户不存在"}
		}
		t.InviteCode = randomInviteCode()
		t.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		state.Tenants[tid] = t
		return nil
	}); err != nil {
		writeADEMutationError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "inviteCode": t.InviteCode})
}

// POST /api/tenants/:id/members
func (h *webuddyEnvHandlers) upsertTenantMember(c *gin.Context) {
	user, _ := h.requestUser(c.Request, true)
	tid := strings.TrimSpace(c.Param("id"))
	var uid int64
	if user != nil {
		uid = user.ID
	}
	if !h.userCanManageTenant(uid, h.isPlatformAdmin(c.Request), tid) {
		c.JSON(http.StatusForbidden, gin.H{"error": "只有租户管理员或平台管理员可以管理团队成员"})
		return
	}
	var req struct {
		UserID    int64  `json:"userId"`
		LoginName string `json:"loginName"`
		Role      string `json:"role"`
	}
	if !decode(c, &req) {
		return
	}
	targetUID := req.UserID
	if targetUID <= 0 && strings.TrimSpace(req.LoginName) != "" {
		login := strings.TrimSpace(req.LoginName)
		for _, u := range h.repo.Users() {
			if strings.EqualFold(u.LoginName, login) {
				targetUID = u.ID
				break
			}
		}
	}
	if targetUID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "未找到目标用户，请确认用户名或 ID"})
		return
	}
	role := normalizeTenantRole(req.Role)
	if err := defaultTenantStore.upsertMember(tid, targetUID, role); err != nil {
		writeADEMutationError(c, err)
		return
	}
	items, activeTID := h.buildTenantSummaries(c.Request)
	c.JSON(http.StatusOK, gin.H{"ok": true, "activeTenantId": activeTID, "tenants": items})
}

// DELETE /api/tenants/:id/members/:userId
func (h *webuddyEnvHandlers) removeTenantMember(c *gin.Context) {
	user, _ := h.requestUser(c.Request, true)
	tid := strings.TrimSpace(c.Param("id"))
	var uid int64
	if user != nil {
		uid = user.ID
	}
	if !h.userCanManageTenant(uid, h.isPlatformAdmin(c.Request), tid) {
		c.JSON(http.StatusForbidden, gin.H{"error": "只有租户管理员或平台管理员可以移除团队成员"})
		return
	}
	targetUID, err := strconv.ParseInt(strings.TrimSpace(c.Param("userId")), 10, 64)
	if err != nil || targetUID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无效的用户 ID"})
		return
	}
	if err := defaultTenantStore.removeMember(tid, targetUID); err != nil {
		writeADEMutationError(c, err)
		return
	}
	items, activeTID := h.buildTenantSummaries(c.Request)
	c.JSON(http.StatusOK, gin.H{"ok": true, "activeTenantId": activeTID, "tenants": items})
}

// POST /api/tenants/:id/sops/:sopId/clone
// Clones a read-only platform preset SOP into a tenant-owned customizable SOP
// (Generic=false, Shared=false, fresh ID, cloned Codex stage agents).
func (h *webuddyEnvHandlers) clonePresetSOPToTenant(c *gin.Context) {
	user, _ := h.requestUser(c.Request, true)
	tid := strings.TrimSpace(c.Param("id"))
	sopID := strings.TrimSpace(c.Param("sopId"))
	var uid int64
	if user != nil {
		uid = user.ID
	}
	if !h.userCanManageTenant(uid, h.isPlatformAdmin(c.Request), tid) {
		c.JSON(http.StatusForbidden, gin.H{"error": "只有租户管理员或平台管理员可以定制预设 SOP"})
		return
	}
	t, exists := defaultTenantStore.getTenant(tid)
	if !exists {
		c.JSON(http.StatusNotFound, gin.H{"error": "租户不存在"})
		return
	}
	src, ok := h.repo.Workflow(sopID)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "预设 SOP 不存在"})
		return
	}
	if !src.Generic && !isCanonicalPresetWorkflowID(src.ID) && defaultTenantStore.workflowTenant(src) != tid {
		c.JSON(http.StatusForbidden, gin.H{"error": "无权复制其他租户的私有 SOP"})
		return
	}
	var req struct {
		Name      string `json:"name"`
		ProjectID string `json:"projectId"`
	}
	_ = c.ShouldBindJSON(&req)
	targetProjectID := strings.TrimSpace(req.ProjectID)
	if targetProjectID != "" && defaultTenantStore.projectTenant(targetProjectID) != tid {
		c.JSON(http.StatusForbidden, gin.H{"error": "目标项目不属于当前租户"})
		return
	}

	suffix := randomID()
	if len(suffix) > 6 {
		suffix = suffix[:6]
	}
	newWfID := fmt.Sprintf("%s-%s-%s", sanitizeRepoSlug(t.Slug), sanitizeRepoSlug(src.ID), suffix)
	newName := strings.TrimSpace(req.Name)
	if newName == "" {
		newName = fmt.Sprintf("%s（%s 定制版）", src.Name, t.Name)
	}
	actor := t.Name
	if user != nil && strings.TrimSpace(user.LoginName) != "" {
		actor = strings.TrimSpace(user.LoginName)
	}

	rollbackBind, err := defaultTenantStore.reserveWorkflowTenant(h.repo, newWfID, tid)
	if err != nil {
		writeADEMutationError(c, err)
		return
	}
	createdAgentIDs := make([]string, 0, len(src.Nodes))
	cleanupClone := func() {
		for _, aid := range createdAgentIDs {
			_ = h.repo.DeleteAgent(aid)
		}
		rollbackBind()
	}

	// Clone stage agents cleanly into fresh IDs so tenant edits never mutate platform presets
	clonedNodes := make([]domain.WorkflowNode, len(src.Nodes))
	for i, n := range src.Nodes {
		clonedNodes[i] = n
		if n.AgentID != "" {
			if srcAg, found := h.repo.Agent(n.AgentID); found {
				newAg := srcAg
				newAg.ID = fmt.Sprintf("%s-ag-%d", newWfID, i+1)
				newAg.ProjectID = targetProjectID
				if newAg.ExecutorID == "" {
					newAg.ExecutorID = "codex"
				}
				if err := h.repo.PutAgent(newAg); err != nil {
					cleanupClone()
					c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("保存克隆阶段 Agent 失败: %v", err)})
					return
				}
				createdAgentIDs = append(createdAgentIDs, newAg.ID)
				clonedNodes[i].AgentID = newAg.ID
			}
		}
	}

	now := time.Now().UTC()
	cloned := src
	cloned.ID = newWfID
	cloned.Name = newName
	cloned.ProjectID = targetProjectID
	cloned.Generic = false
	cloned.Shared = false
	cloned.Status = "published"
	cloned.Owner = actor
	cloned.Version = 1
	cloned.Revision = 1
	cloned.Nodes = clonedNodes
	cloned.CreatedAt = now
	cloned.UpdatedAt = now

	if err := h.repo.PutWorkflow(cloned); err != nil {
		cleanupClone()
		c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("保存租户定制 SOP 失败: %v", err)})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "workflow": cloned})
}
