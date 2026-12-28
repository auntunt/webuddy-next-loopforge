package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
)

var (
	adePlatformStateMu sync.RWMutex
	adePlatformState   *repo.PlatformStateRepo
)

// BindADEPlatformStateRepo selects the backing database at startup. Rebinding
// even the same database drops all cached snapshots. Nil selects memory only.
func BindADEPlatformStateRepo(r *repo.Store) {
	var next *repo.PlatformStateRepo
	if r != nil {
		next = r.PlatformState
	}

	adePlatformStateMu.Lock()
	adePlatformState = next
	adePlatformStateMu.Unlock()

	if next != nil {
		ps := next
		ps.SetTestCloseHook(func() {
			if adePlatformStateRepo() == ps {
				BindADEPlatformStateRepo(nil)
			}
		})
	}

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
	tenants.loadedRaw = nil
	tenants.snapCache = nil
	tenants.state = tenantStateSnapshot{}
	tenants.mu.Unlock()

	gov := defaultGovStore
	gov.mu.Lock()
	gov.loaded = false
	gov.loadErr = nil
	gov.loadedPolicyRaw = nil
	gov.hasPolicyCache = false
	gov.loadedUsersRaw = nil
	gov.hasUsersCache = false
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

func legacyJSONFallbackEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("AGENTFLOW_LEGACY_JSON_FALLBACK"))) {
	case "0", "false", "off":
		return false
	}
	return true
}

func legacyHomePath(path, name string) string {
	if path != "" {
		return path
	}
	home, _ := os.UserHomeDir()
	if home == "" {
		home = os.TempDir()
	}
	return filepath.Join(home, name)
}

func readLegacyJSON(namespace, path string) ([]byte, bool, error) {
	if path == "" {
		return nil, false, nil
	}
	raw, err := os.ReadFile(path)
	// An explicit MCP override must never inherit another file's token policies.
	if os.IsNotExist(err) && namespace == "mcp_v2" && strings.TrimSpace(os.Getenv("AGENTFLOW_MCP_V2_STORE")) == "" {
		if home, e := os.UserHomeDir(); e == nil && home != "" {
			if legacy := filepath.Join(home, ".webuddy-mcp-v2.json"); legacy != path {
				raw, err = os.ReadFile(legacy)
			}
		}
	}
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	return raw, err == nil, err
}

// Reject unknown fields so a read-modify-write cannot silently discard them.
// A top-level null would otherwise look like a missing namespace.
func decodeADESnapshot[T any](namespace string, raw []byte) (T, error) {
	var value T
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return value, fmt.Errorf("decode %s: null snapshot", namespace)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil {
		var zero T
		return zero, fmt.Errorf("decode %s: %w", namespace, err)
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		var zero T
		return zero, fmt.Errorf("decode %s: trailing JSON data", namespace)
	}
	return value, nil
}

func legacySnapshot[T any](namespace, path string) (T, error) {
	var zero T
	if !legacyJSONFallbackEnabled() {
		return zero, nil
	}
	raw, found, err := readLegacyJSON(namespace, path)
	if err != nil || !found {
		return zero, err
	}
	return decodeADESnapshot[T](namespace, raw)
}

// A passive read never imports a file and never falls back after a SQL error.
func decodeADEPlatformState[T any](namespace, path string) (T, error) {
	return decodeADEPlatformStateFrom[T](adePlatformStateRepo(), namespace, path)
}

func decodeADEPlatformStateFrom[T any](ps *repo.PlatformStateRepo, namespace, path string) (T, error) {
	if ps != nil {
		raw, found, err := ps.Load(namespace)
		if err != nil {
			var zero T
			return zero, err
		}
		if found {
			return decodeADESnapshot[T](namespace, raw)
		}
	}
	return legacySnapshot[T](namespace, path)
}

// Runtime writes must never implicitly migrate local legacy files into SQL
// (AGENTS.md:49-52), nor silently overwrite an unmigrated or unreadable legacy file.
func requireNoUnmigratedLegacySnapshot[T any](namespace, path string) error {
	if !legacyJSONFallbackEnabled() {
		return nil
	}
	raw, found, err := readLegacyJSON(namespace, path)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	if _, err := decodeADESnapshot[T](namespace, raw); err != nil {
		return err
	}
	return fmt.Errorf("%s has unmigrated legacy snapshot %s: complete manual 049 SQL cutover before writing", namespace, path)
}

var errADEUnchanged = errors.New("ADE state unchanged")

// The caller holds the store lock and initializes cache for memory-only use.
// SQL can retry fn. Publish the cache and perform external effects only after commit.
func mutateADEPlatformState[T any](namespace, path string, cache *T, fn func(*T) error) error {
	ps := adePlatformStateRepo()
	if ps == nil {
		err := fn(cache)
		if err == errADEUnchanged {
			return nil
		}
		return err
	}
	var next T
	_, err := ps.Mutate(namespace, func(raw []byte, found bool) ([]byte, error) {
		var err error
		if found {
			next, err = decodeADESnapshot[T](namespace, raw)
		} else if err = requireNoUnmigratedLegacySnapshot[T](namespace, path); err == nil {
			var zero T
			next = zero
		}
		if err != nil {
			return nil, err
		}
		if err = fn(&next); err != nil {
			return nil, err
		}
		encoded, err := json.Marshal(next)
		if err == nil && bytes.Equal(encoded, []byte("null")) {
			return nil, fmt.Errorf("encode %s: null snapshot", namespace)
		}
		return encoded, err
	})
	if err != nil && err != errADEUnchanged {
		return err
	}
	*cache = next
	return nil
}

type adeMutationError struct {
	status  int
	message string
}

func (e adeMutationError) Error() string { return e.message }
func writeADEMutationError(c *gin.Context, err error) {
	status := http.StatusInternalServerError
	if e, ok := err.(adeMutationError); ok {
		status = e.status
	}
	c.JSON(status, gin.H{"error": err.Error()})
}

type adeLegacyImport struct {
	namespace, path string
	canonical       func(string, []byte) ([]byte, error)
}

func legacyImport[T any](ns, path string) adeLegacyImport {
	return adeLegacyImport{ns, path, func(name string, raw []byte) ([]byte, error) {
		v, err := decodeADESnapshot[T](name, raw)
		if err != nil {
			return nil, err
		}
		return json.Marshal(v)
	}}
}

func adeLegacyImportSpecs() []adeLegacyImport {
	base := defaultGovStore.resolvedBaseDir()
	auto, _ := defaultAutoTestStore.resolvePaths()
	return []adeLegacyImport{
		legacyImport[tenantStateSnapshot]("tenants", defaultTenantStore.legacyPath()),
		legacyImport[PlatformPolicy]("platform_policy", filepath.Join(base, ".webuddy-platform-policy.json")),
		legacyImport[map[int64]UserRBACRecord]("user_rbac", filepath.Join(base, ".webuddy-user-rbac.json")),
		legacyImport[governanceSnapshot]("ram_governance", defaultGovernanceStore.legacyPath()),
		legacyImport[mcpV2Snapshot]("mcp_v2", defaultMCPv2Store.resolvePath()),
		legacyImport[[]SelfHealIncident]("selfheal_incidents", defaultSelfHealStore.dataFilePath()),
		legacyImport[autoTestStoreData]("autotest", auto),
		legacyImport[[]SharedKnowledgeItem]("shared_kb", defaultSharedKBStore.legacyPath()),
	}
}

// collectValidatedLegacyADEPlatformStates reads and schema-validates all local
// legacy JSON state files without opening or writing to any database.
func collectValidatedLegacyADEPlatformStates() ([]string, map[string][]byte, error) {
	pending := map[string][]byte{}
	var order []string
	for _, f := range adeLegacyImportSpecs() {
		raw, ok, err := readLegacyJSON(f.namespace, f.path)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			continue
		}
		if _, err := f.canonical(f.namespace, raw); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", f.path, err)
		}
		pending[f.namespace] = raw
		order = append(order, f.namespace)
	}
	root := defaultTakeoverStore.rootDir()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == root && os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if !d.Type().IsRegular() || d.Name() != "manifest.json" {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rec, err := decodeADESnapshot[storedTakeoverSnapshot](path, raw)
		if err != nil {
			return err
		}
		if strings.TrimSpace(rec.Manifest.TopicID) == "" || strings.TrimSpace(rec.Manifest.CandidateID) == "" {
			return fmt.Errorf("%s: missing takeover identity", path)
		}
		ns := takeoverNamespace(takeoverRecordKey(rec.Manifest.TopicID, rec.Manifest.CandidateID))
		if _, exists := pending[ns]; exists {
			return fmt.Errorf("duplicate legacy snapshot: %s", ns)
		}
		pending[ns] = raw
		order = append(order, ns)
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return order, pending, nil
}

// ExportValidatedLegacyADEPlatformStatesTSVFile validates every local legacy JSON
// snapshot and writes the TSV export to outPath with strict owner-only 0600 permissions
// (refusing symlinks and regardless of caller umask) so sensitive tenant/RBAC/KB/MCP
// data is never exposed in a world-readable temporary file.
func ExportValidatedLegacyADEPlatformStatesTSVFile(outPath string) error {
	clean := strings.TrimSpace(outPath)
	if clean == "" {
		return errors.New("empty export output path")
	}
	var buf bytes.Buffer
	if err := ExportValidatedLegacyADEPlatformStatesTSV(&buf); err != nil {
		return err
	}
	if info, err := os.Lstat(clean); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("refusing non-regular export path: %s", clean)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(clean), ".ade-platform-states-*.tsv")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, clean); err != nil {
		return err
	}
	cleanup = false
	return os.Chmod(clean, 0o600)
}

// ExportValidatedLegacyADEPlatformStatesTSV validates every local legacy JSON
// snapshot against its Go schema and writes tab-separated `namespace\t<compact-json>\n`
// data rows for the operator's manual `LOAD DATA LOCAL INFILE` cutover in
// migrations/049_ade_platform_states.sql. It generates no SQL and performs no DB I/O.
func ExportValidatedLegacyADEPlatformStatesTSV(w io.Writer) error {
	if w == nil {
		return errors.New("nil export writer")
	}
	order, pending, err := collectValidatedLegacyADEPlatformStates()
	if err != nil {
		return err
	}
	for _, ns := range order {
		var compact bytes.Buffer
		if err := json.Compact(&compact, pending[ns]); err != nil {
			return fmt.Errorf("compact %s: %w", ns, err)
		}
		if strings.ContainsAny(ns, "\t\r\n") || bytes.ContainsAny(compact.Bytes(), "\t\r\n") {
			return fmt.Errorf("unexpected control character in compacted %s payload", ns)
		}
		if _, err := fmt.Fprintf(w, "%s\t%s\n", ns, compact.Bytes()); err != nil {
			return err
		}
	}
	return nil
}

// VerifyLegacyADEPlatformStatesImported confirms (read-only) that every existing
// local legacy JSON file has a corresponding schema-valid row in SQL whose
// decoded content matches the local snapshot before disabling AGENTFLOW_LEGACY_JSON_FALLBACK.
func VerifyLegacyADEPlatformStatesImported(r *repo.Store) error {
	if r == nil || r.PlatformState == nil {
		return errors.New("missing ADE platform state repository")
	}
	for _, f := range adeLegacyImportSpecs() {
		diskRaw, diskFound, err := readLegacyJSON(f.namespace, f.path)
		if err != nil {
			return err
		}
		var diskCanon []byte
		if diskFound {
			diskCanon, err = f.canonical(f.namespace, diskRaw)
			if err != nil {
				return fmt.Errorf("%s: %w", f.path, err)
			}
		}
		sqlRaw, sqlFound, err := r.PlatformState.Load(f.namespace)
		if err != nil {
			return err
		}
		if diskFound && !sqlFound {
			return fmt.Errorf("%s (%s) is not yet imported into ade_platform_states", f.namespace, f.path)
		}
		if sqlFound {
			sqlCanon, err := f.canonical(f.namespace, sqlRaw)
			if err != nil {
				return fmt.Errorf("ade_platform_states[%s]: %w", f.namespace, err)
			}
			if diskFound && !bytes.Equal(diskCanon, sqlCanon) {
				return fmt.Errorf("ade_platform_states[%s] conflicts with local legacy snapshot %s: reconcile before disabling AGENTFLOW_LEGACY_JSON_FALLBACK", f.namespace, f.path)
			}
		}
	}
	root := defaultTakeoverStore.rootDir()
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == root && os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if !d.Type().IsRegular() || d.Name() != "manifest.json" {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		diskRec, err := decodeADESnapshot[storedTakeoverSnapshot](path, raw)
		if err != nil {
			return err
		}
		if strings.TrimSpace(diskRec.Manifest.TopicID) == "" || strings.TrimSpace(diskRec.Manifest.CandidateID) == "" {
			return fmt.Errorf("%s: missing takeover identity", path)
		}
		ns := takeoverNamespace(takeoverRecordKey(diskRec.Manifest.TopicID, diskRec.Manifest.CandidateID))
		sqlRaw, sqlFound, err := r.PlatformState.Load(ns)
		if err != nil {
			return err
		}
		if !sqlFound {
			return fmt.Errorf("%s (%s) is not yet imported into ade_platform_states", ns, path)
		}
		sqlRec, err := decodeADESnapshot[storedTakeoverSnapshot](ns, sqlRaw)
		if err != nil {
			return fmt.Errorf("ade_platform_states[%s]: %w", ns, err)
		}
		diskCanon, _ := json.Marshal(diskRec)
		sqlCanon, _ := json.Marshal(sqlRec)
		if !bytes.Equal(diskCanon, sqlCanon) {
			return fmt.Errorf("ade_platform_states[%s] conflicts with local legacy snapshot %s: reconcile before disabling AGENTFLOW_LEGACY_JSON_FALLBACK", ns, path)
		}
		return nil
	})
}
