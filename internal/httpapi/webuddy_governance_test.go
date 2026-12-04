package httpapi

import (
	"path/filepath"
	"testing"
)

func TestGovernancePermissionBoundaries(t *testing.T) {
	// L0 platform admin can delegate any role including owner
	if ok, msg := canDelegateRole("platform_admin", true, "owner", "admin"); !ok {
		t.Fatalf("L0 should delegate freely, got: %s", msg)
	}
	// L1 tenant admin can delegate member/viewer, but CANNOT escalate to owner or touch another admin
	if ok, msg := canDelegateRole("admin", false, "member", "maintainer"); !ok {
		t.Fatalf("admin should promote member to maintainer, got: %s", msg)
	}
	if ok, _ := canDelegateRole("admin", false, "member", "owner"); ok {
		t.Fatalf("admin must NOT escalate member to owner")
	}
	if ok, _ := canDelegateRole("admin", false, "owner", "viewer"); ok {
		t.Fatalf("admin must NOT demote owner")
	}
	// L3 member cannot delegate at all
	if ok, _ := canDelegateRole("member", false, "viewer", "member"); ok {
		t.Fatalf("member must NOT delegate roles")
	}

	// Token Permission Boundary: viewer cannot mint write/run or wildcard tokens
	if ok, _ := enforceTokenScopeBoundary("viewer", false, nil); ok {
		t.Fatalf("viewer must NOT mint unrestricted wildcard token")
	}
	if ok, _ := enforceTokenScopeBoundary("viewer", false, []string{"kb:read", "context:write"}); ok {
		t.Fatalf("viewer must NOT mint write scope token")
	}
	if ok, msg := enforceTokenScopeBoundary("viewer", false, []string{"kb:read", "context:read", "review:read"}); !ok {
		t.Fatalf("viewer should mint readonly token, got: %s", msg)
	}
	if ok, msg := enforceTokenScopeBoundary("member", false, []string{"kb:read", "context:write", "verify:run"}); !ok {
		t.Fatalf("member should mint write/verify token, got: %s", msg)
	}
}

func TestGovernanceRAMShareInboundKB(t *testing.T) {
	tmp := t.TempDir()
	prevGovPath := defaultGovernanceStore.path
	prevGovSnap := defaultGovernanceStore.snap
	defaultGovernanceStore.mu.Lock()
	defaultGovernanceStore.path = filepath.Join(tmp, "gov.json")
	defaultGovernanceStore.snap = governanceSnapshot{}
	defaultGovernanceStore.loaded.Store(true)
	defaultGovernanceStore.mu.Unlock()
	defer func() {
		defaultGovernanceStore.mu.Lock()
		defaultGovernanceStore.path = prevGovPath
		defaultGovernanceStore.snap = prevGovSnap
		defaultGovernanceStore.mu.Unlock()
	}()

	prevKBPath := defaultSharedKBStore.path
	prevKBItems := defaultSharedKBStore.items
	defaultSharedKBStore.mu.Lock()
	defaultSharedKBStore.path = filepath.Join(tmp, "kb.json")
	defaultSharedKBStore.items = nil
	defaultSharedKBStore.loaded = true
	defaultSharedKBStore.mu.Unlock()
	defer func() {
		defaultSharedKBStore.mu.Lock()
		defaultSharedKBStore.path = prevKBPath
		defaultSharedKBStore.items = prevKBItems
		defaultSharedKBStore.mu.Unlock()
	}()

	saved, err := defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID:   "tenant-arch",
		Title:      "企业网关鉴权基线",
		Summary:    "所有外部请求必须经过 OAuth2 + HMAC 校验",
		Content:    "网关鉴权基线正文",
		SourceType: "experience",
	})
	if err != nil {
		t.Fatalf("upsert shared kb: %v", err)
	}

	defaultGovernanceStore.mu.Lock()
	defaultGovernanceStore.snap.Shares = append(defaultGovernanceStore.snap.Shares, ResourceShare{
		ID:              "ram-test-1",
		ResourceType:    "kb_item",
		ResourceID:      saved.ID,
		SourceTenantID:  "tenant-arch",
		TargetTenantIDs: []string{"tenant-biz"},
		Access:          "readonly",
		GrantedBy:       "arch-admin",
	})
	defaultGovernanceStore.mu.Unlock()

	got := defaultGovernanceStore.inboundSharedKBItems("tenant-biz", "鉴权", "")
	if len(got) != 1 || got[0].ID != saved.ID {
		t.Fatalf("expected 1 inbound RAM KB item for tenant-biz, got %+v", got)
	}
	other := defaultGovernanceStore.inboundSharedKBItems("tenant-other", "鉴权", "")
	if len(other) != 0 {
		t.Fatalf("tenant-other must NOT see unshared RAM KB item, got %+v", other)
	}
}
