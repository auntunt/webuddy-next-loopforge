package httpapi

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"

	"agentflow/internal/repo"
)

var (
	adePlatformStateMu sync.RWMutex
	adePlatformState   *repo.PlatformStateRepo
)

// BindADEPlatformStateRepo selects the backing database at startup. Rebinding
// even the same database drops all cached snapshots. Nil selects memory only.
func BindADEPlatformStateRepo(r *repo.Store) {
	adePlatformStateMu.Lock()
	if r == nil {
		adePlatformState = nil
	} else {
		adePlatformState = r.PlatformState
	}
	adePlatformStateMu.Unlock()

	// Store methods look up the binding while holding their own locks.
	resetAllADEPlatformStoresForBind()
}

func adePlatformStateRepo() *repo.PlatformStateRepo {
	adePlatformStateMu.RLock()
	defer adePlatformStateMu.RUnlock()
	return adePlatformState
}

func resetAllADEPlatformStoresForBind() {
	tenants := defaultTenantStore
	tenants.mu.Lock()
	tenants.loaded.Store(false)
	tenants.loadErr = nil
	tenants.loadedPath = ""
	tenants.state = tenantStateSnapshot{}
	tenants.mu.Unlock()

	gov := defaultGovStore
	gov.mu.Lock()
	gov.loaded = false
	gov.loadErr = nil
	gov.policy = PlatformPolicy{}
	gov.users = nil
	gov.mu.Unlock()

	ram := defaultGovernanceStore
	ram.mu.Lock()
	ram.loaded.Store(false)
	ram.loadErr = nil
	ram.snap = governanceSnapshot{}
	ram.mu.Unlock()

	mcp := defaultMCPv2Store
	mcp.mu.Lock()
	mcp.resetLocked()
	mcp.mu.Unlock()

	heal := defaultSelfHealStore
	heal.mu.Lock()
	heal.ready = false
	heal.loadErr = nil
	heal.items = nil
	heal.mu.Unlock()

	takeover := defaultTakeoverStore
	takeover.mu.Lock()
	takeover.records = make(map[string]*storedTakeoverSnapshot)
	takeover.loadedRepo = nil
	takeover.mu.Unlock()

	auto := defaultAutoTestStore
	auto.mu.Lock()
	auto.loaded = false
	auto.loadErr = nil
	auto.loadedPath = ""
	auto.data = autoTestStoreData{}
	auto.mu.Unlock()

	kb := defaultSharedKBStore
	kb.mu.Lock()
	kb.loaded = false
	kb.items = nil
	kb.mu.Unlock()
}

// A legacy file is only an import source for a missing row. Never fall back
// to disk after a database error, even if the file still exists.
func loadADEPlatformStateJSON(namespace, legacyPath string) ([]byte, bool, error) {
	ps := adePlatformStateRepo()
	if ps != nil {
		raw, found, err := ps.Load(namespace)
		if err != nil || found {
			return raw, found, err
		}
	}
	if strings.TrimSpace(legacyPath) == "" {
		return nil, false, nil
	}
	raw, err := os.ReadFile(legacyPath)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if ps == nil {
		return raw, true, nil
	}
	if !json.Valid(raw) {
		return nil, false, fmt.Errorf("invalid or empty JSON in %s", legacyPath)
	}
	imported, err := ps.Mutate(namespace, func(existing []byte, exists bool) ([]byte, error) {
		if exists {
			return existing, nil
		}
		return raw, nil
	})
	if err != nil {
		return nil, false, err
	}
	return imported, true, nil
}

// Decode into a temporary value so a type error cannot leave partial state.
// Stores with legacy void load methods retain the error and refuse to save
// their defaults over an unreadable snapshot.
func decodeADEPlatformState[T any](namespace, path string) (T, error) {
	var value T
	raw, found, err := loadADEPlatformStateJSON(namespace, path)
	if err != nil || !found {
		return value, err
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		var zero T
		return zero, fmt.Errorf("decode %s: %w", namespace, err)
	}
	return value, nil
}

func saveADEPlatformStateJSON(namespace string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if ps := adePlatformStateRepo(); ps != nil {
		return ps.Save(namespace, raw)
	}
	return nil
}

// mutateADEPlatformState applies fn to the latest locked SQL snapshot when
// bound, preventing stale in-memory caches on separate instances from
// overwriting concurrent updates. When unbound it returns (zero, false, nil)
// so callers fall back to updating their in-memory state under their own lock.
func mutateADEPlatformState[T any](namespace string, fn func(existing T, found bool) (T, error)) (T, bool, error) {
	ps := adePlatformStateRepo()
	if ps == nil {
		var zero T
		return zero, false, nil
	}
	var committed T
	_, err := ps.Mutate(namespace, func(existing []byte, found bool) ([]byte, error) {
		var cur T
		if found {
			if err := json.Unmarshal(existing, &cur); err != nil {
				return nil, fmt.Errorf("decode %s: %w", namespace, err)
			}
		}
		next, err := fn(cur, found)
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(next)
		if err != nil {
			return nil, err
		}
		committed = next
		return raw, nil
	})
	if err != nil {
		var zero T
		return zero, true, err
	}
	return committed, true, nil
}
