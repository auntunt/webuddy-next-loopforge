package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/textmatch"

	"github.com/gin-gonic/gin"
)

// SharedKnowledgeRevision archives a previous value of a SharedKnowledgeItem
// so teams can inspect old vs new versions without losing history.
type SharedKnowledgeRevision struct {
	Version   int    `json:"version"`
	Summary   string `json:"summary,omitempty"`
	Content   string `json:"content"`
	Commit    string `json:"commit,omitempty"`
	Author    string `json:"author,omitempty"`
	UpdatedAt string `json:"updatedAt"`
}

// SharedKnowledgeItem is a cross-project knowledge entry shared across all projects
// inside one tenant (sourced from verified project KB pages, code reviews, team experience, or requirement docs).
type SharedKnowledgeItem struct {
	ID                string                    `json:"id"`
	TenantID          string                    `json:"tenantId"`
	Title             string                    `json:"title"`
	Summary           string                    `json:"summary"`
	Content           string                    `json:"content"`
	SourceType        string                    `json:"sourceType"` // kb_page | code_review | experience | sop_lesson | requirement_doc
	SourceProjectID   string                    `json:"sourceProjectId,omitempty"`
	SourceProjectName string                    `json:"sourceProjectName,omitempty"`
	SourceRelPath     string                    `json:"sourceRelPath,omitempty"`
	Commit            string                    `json:"commit,omitempty"`
	EvidenceRefs      []string                  `json:"evidenceRefs,omitempty"`
	Tags              []string                  `json:"tags,omitempty"`
	Author            string                    `json:"author,omitempty"`
	Version           int                       `json:"version,omitempty"`
	History           []SharedKnowledgeRevision `json:"history,omitempty"`
	Conflict          bool                      `json:"conflict,omitempty"`
	ConflictNote      string                    `json:"conflictNote,omitempty"`
	VerifiedByHuman   bool                      `json:"verifiedByHuman,omitempty"`
	VerifiedBy        string                    `json:"verifiedBy,omitempty"`
	Scope             string                    `json:"scope,omitempty"`          // project | org (default: project when SourceProjectID != "")
	ApprovalStatus    string                    `json:"approvalStatus,omitempty"` // draft | approved | revoked
	ApprovedBy        string                    `json:"approvedBy,omitempty"`
	ApprovedAt        string                    `json:"approvedAt,omitempty"`
	Revoked           bool                      `json:"revoked,omitempty"`
	RevokedBy         string                    `json:"revokedBy,omitempty"`
	RevokedAt         string                    `json:"revokedAt,omitempty"`
	RevokeReason      string                    `json:"revokeReason,omitempty"`
	ExpiresAt         string                    `json:"expiresAt,omitempty"`
	SourceTopicID     string                    `json:"sourceTopicId,omitempty"`
	SourceEntryID     string                    `json:"sourceEntryId,omitempty"`
	SourceKind        string                    `json:"sourceKind,omitempty"` // decision | acceptance | manual
	AcceptanceCheck   string                    `json:"acceptanceCheck,omitempty"`
	Mandatory         bool                      `json:"mandatory,omitempty"`
	DedupKey          string                    `json:"dedupKey,omitempty"`
	HitCount          int                       `json:"hitCount,omitempty"`
	CreatedAt         string                    `json:"createdAt"`
	UpdatedAt         string                    `json:"updatedAt"`
}

type ruleFixWakeHub struct {
	mu          sync.Mutex
	seq         uint64
	projectSeq  map[string]uint64
	wildcardSeq uint64
}

var defaultRuleFixWakeHub = &ruleFixWakeHub{
	projectSeq: map[string]uint64{},
}

func (w *ruleFixWakeHub) notify(scope, projectID string) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seq++
	pid := strings.TrimSpace(projectID)
	if strings.TrimSpace(scope) == "project" && pid != "" {
		w.projectSeq[pid] = w.seq
	} else {
		w.wildcardSeq = w.seq
	}
}

type projectWakeEntry struct {
	projectID string
	seq       uint64
}

func (w *ruleFixWakeHub) pendingProjects(ackedProjectSeq map[string]uint64, ackedWildcard uint64) (projects []projectWakeEntry, wildcard bool, curWildcard uint64) {
	if w == nil {
		return nil, false, ackedWildcard
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	curWildcard = w.wildcardSeq
	if w.wildcardSeq > ackedWildcard {
		wildcard = true
	}
	for pid, seq := range w.projectSeq {
		if ackedProjectSeq == nil || seq > ackedProjectSeq[pid] {
			projects = append(projects, projectWakeEntry{projectID: pid, seq: seq})
		}
	}
	sort.Slice(projects, func(i, j int) bool {
		if projects[i].seq != projects[j].seq {
			return projects[i].seq > projects[j].seq
		}
		return projects[i].projectID < projects[j].projectID
	})
	return projects, wildcard, curWildcard
}

type sharedKBStore struct {
	mu     sync.RWMutex
	loaded bool
	path   string
	items  []SharedKnowledgeItem
}

var defaultSharedKBStore = &sharedKBStore{}

func (s *sharedKBStore) resetForTest(baseDir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loaded = false
	s.items = nil
	if strings.TrimSpace(baseDir) != "" {
		s.path = filepath.Join(baseDir, ".webuddy-shared-kb.json")
	} else {
		s.path = ""
	}
}

var webuddyTestFallbackDir string

func resetFileBackedStoresForTest(baseDir string) {
	if strings.TrimSpace(baseDir) == "" {
		baseDir = webuddyTestFallbackDir
	}
	defaultSharedKBStore.resetForTest(baseDir)
	defaultTenantStore.resetForTest(baseDir)
	defaultGovStore.resetForTest(baseDir)
}

func (s *sharedKBStore) ensureLoadedWithError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path == "" {
		home, _ := os.UserHomeDir()
		if home == "" {
			home = os.TempDir()
		}
		s.path = filepath.Join(home, ".webuddy-shared-kb.json")
	}
	if s.loaded {
		return nil
	}
	raw, found, err := loadADEPlatformStateJSON("shared_kb", s.path)
	if err != nil {
		return fmt.Errorf("read shared kb store %s: %w", s.path, err)
	}
	if !found {
		s.loaded = true
		return nil
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return fmt.Errorf("parse shared kb store %s: empty or truncated file", s.path)
	}
	var list []SharedKnowledgeItem
	if err := json.Unmarshal(raw, &list); err != nil {
		return fmt.Errorf("parse shared kb store %s: %w", s.path, err)
	}
	s.items = list
	s.loaded = true
	return nil
}

func (s *sharedKBStore) ensureLoaded() {
	_ = s.ensureLoadedWithError()
}

func (s *sharedKBStore) saveLocked() error {
	return saveADEPlatformStateJSON("shared_kb", s.items)
}

func (s *sharedKBStore) list(tenantID, q, sourceType string) []SharedKnowledgeItem {
	out, err := s.listWithError(tenantID, q, sourceType)
	if err != nil {
		return []SharedKnowledgeItem{}
	}
	return out
}

func (s *sharedKBStore) listWithError(tenantID, q, sourceType string) ([]SharedKnowledgeItem, error) {
	if err := s.ensureLoadedWithError(); err != nil {
		return nil, err
	}
	tid := strings.TrimSpace(tenantID)
	if tid == "" {
		tid = DefaultTenantID
	}
	needle := strings.ToLower(strings.TrimSpace(q))
	st := strings.ToLower(strings.TrimSpace(sourceType))

	s.mu.RLock()
	out := make([]SharedKnowledgeItem, 0, len(s.items))
	for _, it := range s.items {
		if it.TenantID != tid {
			continue
		}
		if st != "" && strings.ToLower(it.SourceType) != st {
			continue
		}
		if needle != "" {
			hay := strings.ToLower(it.Title + " " + it.Summary + " " + it.Content + " " + it.SourceProjectName + " " + strings.Join(it.Tags, " "))
			if !strings.Contains(hay, needle) {
				continue
			}
		}
		out = append(out, it)
	}
	s.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt > out[j].UpdatedAt
	})
	return out, nil
}

func effectiveSharedKBScope(it SharedKnowledgeItem) string {
	switch strings.ToLower(strings.TrimSpace(it.Scope)) {
	case "org":
		return "org"
	case "project":
		return "project"
	}
	if strings.TrimSpace(it.SourceProjectID) != "" {
		return "project"
	}
	return "org"
}

func isSharedKBApproved(it SharedKnowledgeItem) bool {
	if it.Revoked || strings.EqualFold(it.ApprovalStatus, "revoked") {
		return false
	}
	if strings.EqualFold(it.ApprovalStatus, "approved") {
		return true
	}
	if strings.EqualFold(it.ApprovalStatus, "draft") {
		return false
	}
	return it.VerifiedByHuman
}

func isSharedKBExpired(it SharedKnowledgeItem, now time.Time) bool {
	raw := strings.TrimSpace(it.ExpiresAt)
	if raw == "" {
		return false
	}
	ts, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return false
	}
	return now.After(ts)
}

func isSharedKBInactive(it SharedKnowledgeItem, now time.Time) bool {
	return it.Revoked || strings.EqualFold(it.ApprovalStatus, "revoked") || isSharedKBExpired(it, now)
}

func sharedKBMatchScore(it SharedKnowledgeItem, q string, tokens []string) int {
	if len(tokens) == 0 && strings.TrimSpace(q) == "" {
		return 1
	}
	hay := strings.ToLower(it.Title + " " + it.Summary + " " + it.Content + " " + it.AcceptanceCheck + " " + it.SourceProjectName + " " + strings.Join(it.Tags, " "))
	sc := 0
	for _, tok := range tokens {
		if tok != "" && strings.Contains(hay, tok) {
			sc += 2
		}
	}
	if sc == 0 {
		needle := strings.ToLower(strings.TrimSpace(q))
		if needle != "" && strings.Contains(hay, needle) {
			return 1
		}
		runes := []rune(needle)
		for i := 0; i+1 < len(runes); i++ {
			if runes[i] >= 0x4e00 && runes[i+1] >= 0x4e00 {
				if strings.Contains(hay, string(runes[i:i+2])) {
					sc++
				}
			}
		}
	}
	return sc
}

func (s *sharedKBStore) get(tenantID, id string) (SharedKnowledgeItem, bool) {
	s.ensureLoaded()
	tid := strings.TrimSpace(tenantID)
	if tid == "" {
		tid = DefaultTenantID
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, it := range s.items {
		if it.TenantID == tid && it.ID == id {
			return it, true
		}
	}
	return SharedKnowledgeItem{}, false
}

// listForProject returns non-revoked, non-expired items visible to projectID
// within tenantID, matching tokenized CJK/ASCII query terms across title,
// summary, content, and tags. Project-scoped items never leak across projects.
func (s *sharedKBStore) listForProject(tenantID, projectID, q, sourceType string) []SharedKnowledgeItem {
	s.ensureLoaded()
	tid := strings.TrimSpace(tenantID)
	if tid == "" {
		tid = DefaultTenantID
	}
	pid := strings.TrimSpace(projectID)
	st := strings.ToLower(strings.TrimSpace(sourceType))
	tokens := textmatch.Tokens(strings.ToLower(strings.TrimSpace(q)))
	now := time.Now().UTC()

	type scored struct {
		item  SharedKnowledgeItem
		score int
	}
	s.mu.RLock()
	var matches []scored
	for _, it := range s.items {
		if it.TenantID != tid {
			continue
		}
		if it.Revoked || strings.EqualFold(it.ApprovalStatus, "revoked") || isSharedKBExpired(it, now) {
			continue
		}
		if st != "" && strings.ToLower(it.SourceType) != st {
			continue
		}
		scope := effectiveSharedKBScope(it)
		if scope == "project" && (pid == "" || it.SourceProjectID != pid) {
			continue
		}
		sc := 1
		if len(tokens) > 0 {
			hay := strings.ToLower(it.Title + " " + it.Summary + " " + it.Content + " " + it.AcceptanceCheck + " " + strings.Join(it.Tags, " "))
			sc = 0
			for _, tok := range tokens {
				if tok == "" {
					continue
				}
				if strings.Contains(hay, tok) {
					sc += 2
				}
			}
			// Fallback to CJK bigram overlap for concise Chinese queries (e.g. "定时导出" vs "仅导出已核验").
			if sc == 0 {
				rawQ := strings.ToLower(strings.TrimSpace(q))
				runes := []rune(rawQ)
				for i := 0; i+1 < len(runes); i++ {
					if runes[i] >= 0x4e00 && runes[i+1] >= 0x4e00 {
						bg := string(runes[i : i+2])
						if strings.Contains(hay, bg) {
							sc++
						}
					}
				}
			}
			if sc == 0 {
				continue
			}
		}
		matches = append(matches, scored{item: it, score: sc})
	}
	s.mu.RUnlock()

	sort.Slice(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		return matches[i].item.UpdatedAt > matches[j].item.UpdatedAt
	})
	out := make([]SharedKnowledgeItem, len(matches))
	for i, m := range matches {
		out[i] = m.item
	}
	return out
}

func cloneSharedKnowledgeItem(it SharedKnowledgeItem) SharedKnowledgeItem {
	cp := it
	if it.Tags != nil {
		cp.Tags = append([]string(nil), it.Tags...)
	}
	if it.EvidenceRefs != nil {
		cp.EvidenceRefs = append([]string(nil), it.EvidenceRefs...)
	}
	if it.History != nil {
		cp.History = append([]SharedKnowledgeRevision(nil), it.History...)
	}
	return cp
}

func (s *sharedKBStore) restoreItemsStrict(tenantID string, prevItems []SharedKnowledgeItem) error {
	if len(prevItems) == 0 {
		return nil
	}
	if err := s.ensureLoadedWithError(); err != nil {
		return err
	}
	tid := strings.TrimSpace(tenantID)
	if tid == "" {
		tid = DefaultTenantID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot := make([]SharedKnowledgeItem, len(s.items))
	copy(snapshot, s.items)
	for _, prev := range prevItems {
		replaced := false
		for i := range s.items {
			if s.items[i].TenantID == tid && s.items[i].ID == prev.ID {
				s.items[i] = cloneSharedKnowledgeItem(prev)
				replaced = true
				break
			}
		}
		if !replaced {
			s.items = append(s.items, cloneSharedKnowledgeItem(prev))
		}
	}
	if err := s.saveLocked(); err != nil {
		s.items = snapshot
		return err
	}
	return nil
}

func isTasteManagedSharedKBItem(it SharedKnowledgeItem) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(it.SourceRelPath)), "taste/")
}

func (s *sharedKBStore) revokeByHuman(tenantID, id, actor, reason string) (SharedKnowledgeItem, bool) {
	if err := s.ensureLoadedWithError(); err != nil {
		return SharedKnowledgeItem{}, false
	}
	now := time.Now().UTC().Format(time.RFC3339)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.items {
		if s.items[i].TenantID == tenantID && s.items[i].ID == id {
			if isTasteManagedSharedKBItem(s.items[i]) {
				return s.items[i], false
			}
			prev := s.items[i]
			s.items[i].Revoked = true
			s.items[i].ApprovalStatus = "revoked"
			s.items[i].RevokedBy = strings.TrimSpace(actor)
			s.items[i].RevokedAt = now
			s.items[i].RevokeReason = strings.TrimSpace(reason)
			s.items[i].UpdatedAt = now
			if err := s.saveLocked(); err != nil {
				s.items[i] = prev
				return prev, false
			}
			defaultRuleFixWakeHub.notify(effectiveSharedKBScope(s.items[i]), s.items[i].SourceProjectID)
			return s.items[i], true
		}
	}
	return SharedKnowledgeItem{}, false
}

func (s *sharedKBStore) findExistingForUpsert(tenantID, id, sourceProjectID, sourceRelPath string) (SharedKnowledgeItem, bool) {
	s.ensureLoaded()
	tid := strings.TrimSpace(tenantID)
	if tid == "" {
		tid = DefaultTenantID
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if strings.TrimSpace(id) != "" {
		for _, it := range s.items {
			if it.TenantID == tid && it.ID == id {
				return it, true
			}
		}
	}
	if strings.TrimSpace(sourceProjectID) != "" && strings.TrimSpace(sourceRelPath) != "" {
		for _, it := range s.items {
			if it.TenantID == tid && it.SourceProjectID == sourceProjectID && it.SourceRelPath == sourceRelPath {
				return it, true
			}
		}
	}
	return SharedKnowledgeItem{}, false
}

func (s *sharedKBStore) restoreOrDeleteOnRollback(tenantID, createdID string, prev SharedKnowledgeItem, hadPrev bool) error {
	s.ensureLoaded()
	tid := strings.TrimSpace(tenantID)
	if tid == "" {
		tid = DefaultTenantID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot := make([]SharedKnowledgeItem, len(s.items))
	copy(snapshot, s.items)

	if hadPrev {
		replaced := false
		for i := range s.items {
			if s.items[i].TenantID == tid && s.items[i].ID == prev.ID {
				s.items[i] = prev
				replaced = true
				break
			}
		}
		if !replaced {
			s.items = append(s.items, prev)
		}
	} else {
		filtered := make([]SharedKnowledgeItem, 0, len(s.items))
		for _, it := range s.items {
			if it.TenantID == tid && it.ID == createdID {
				continue
			}
			filtered = append(filtered, it)
		}
		s.items = filtered
	}
	if err := s.saveLocked(); err != nil {
		s.items = snapshot
		return err
	}
	return nil
}

func (s *sharedKBStore) revokeByHumanStrict(tenantID, id, actor, reason string) error {
	if err := s.ensureLoadedWithError(); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.items {
		if s.items[i].TenantID == tenantID && s.items[i].ID == id {
			prev := s.items[i]
			s.items[i].Revoked = true
			s.items[i].ApprovalStatus = "revoked"
			s.items[i].RevokedBy = strings.TrimSpace(actor)
			s.items[i].RevokedAt = now
			s.items[i].RevokeReason = strings.TrimSpace(reason)
			s.items[i].UpdatedAt = now
			if err := s.saveLocked(); err != nil {
				s.items[i] = prev
				return err
			}
			defaultRuleFixWakeHub.notify(effectiveSharedKBScope(s.items[i]), s.items[i].SourceProjectID)
			return nil
		}
	}
	return nil
}

func normalizeSharedDedupKey(item SharedKnowledgeItem) string {
	if strings.TrimSpace(item.DedupKey) != "" {
		return strings.ToLower(strings.TrimSpace(item.DedupKey))
	}
	base := strings.TrimSpace(item.Title)
	if base == "" {
		base = strings.TrimSpace(item.Summary)
	}
	if base == "" {
		base = strings.TrimSpace(item.Content)
	}
	var b strings.Builder
	for _, r := range strings.ToLower(base) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r >= 0x4e00 {
			b.WriteRune(r)
		}
	}
	norm := b.String()
	runes := []rune(norm)
	if len(runes) > 48 {
		norm = string(runes[:48])
	}
	if norm == "" {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(item.SourceProjectID)) + ":" + strings.ToLower(strings.TrimSpace(item.SourceType)) + ":" + norm
}

func detectSharedKBConflict(oldItem, newItem SharedKnowledgeItem) (bool, string) {
	oldText := strings.TrimSpace(oldItem.Content)
	newText := strings.TrimSpace(newItem.Content)
	if oldText == "" || newText == "" || oldText == newText {
		return false, ""
	}
	// High-precision schema/security contradictions ONLY (prefer under-reporting over false alarms;
	// never flag mere different-author edits as conflicts).
	pairs := [][2]string{
		{"唯一索引", "非唯一"},
		{"唯一索引", "普通索引"},
		{"强制唯一", "应用层检查"},
		{"必须鉴权", "无需登录"},
		{"必须鉴权", "公开访问"},
		{"禁止匿名", "匿名访问"},
		{"仅导出已核验", "全部导出"},
		{"只导出已核验", "全部导出"},
		{"排除未核验", "包含未核验"},
	}
	for _, p := range pairs {
		if (strings.Contains(oldText, p[0]) && strings.Contains(newText, p[1])) ||
			(strings.Contains(oldText, p[1]) && strings.Contains(newText, p[0])) {
			if oldItem.VerifiedByHuman && !newItem.VerifiedByHuman {
				return true, fmt.Sprintf("新内容与人工已确认的 v%d 存在规则冲突（%s vs %s），当前暂以人工确认版本为准，待核实", max(1, oldItem.Version), p[0], p[1])
			}
			return true, fmt.Sprintf("新旧内容存在核心规则冲突（%s vs %s），已保留历史版本 v%d 供核对", p[0], p[1], max(1, oldItem.Version))
		}
	}
	return false, ""
}

func mergeUniqueStrings(a, b []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(a)+len(b))
	for _, s := range append(append([]string{}, a...), b...) {
		t := strings.TrimSpace(s)
		if t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

func (s *sharedKBStore) upsert(item SharedKnowledgeItem) (SharedKnowledgeItem, error) {
	saved, _, err := s.upsertInternalWithRollback(item, false)
	return saved, err
}

func (s *sharedKBStore) upsertWithRollback(item SharedKnowledgeItem) (SharedKnowledgeItem, func() error, error) {
	return s.upsertInternalWithRollback(item, false)
}

func (s *sharedKBStore) upsertTasteManagedWithRollback(item SharedKnowledgeItem) (SharedKnowledgeItem, func() error, error) {
	return s.upsertInternalWithRollback(item, true)
}

// upsertInternalWithRollback fails closed if the backing store cannot be read/parsed,
// reserves taste/* entries exclusively for the taste coordinator, captures the exact
// matched row under the same write lock, and returns a rollback closure.
func (s *sharedKBStore) upsertInternalWithRollback(item SharedKnowledgeItem, allowTasteManaged bool) (SharedKnowledgeItem, func() error, error) {
	if err := s.ensureLoadedWithError(); err != nil {
		return SharedKnowledgeItem{}, nil, err
	}
	if !allowTasteManaged && isTasteManagedSharedKBItem(item) {
		return SharedKnowledgeItem{}, nil, fmt.Errorf("taste_managed_kb: taste/* entries must be mutated through the taste coordinator")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if item.TenantID == "" {
		item.TenantID = DefaultTenantID
	}
	if item.SourceType == "" {
		item.SourceType = "experience"
	}
	sourceRel := strings.TrimSpace(item.SourceRelPath)
	item.SourceRelPath = sourceRel
	isTasteItem := strings.HasPrefix(sourceRel, "taste/")
	var dedupKey string
	if isTasteItem {
		dedupKey = "taste:" + strings.TrimSpace(strings.TrimPrefix(sourceRel, "taste/"))
	} else {
		dedupKey = normalizeSharedDedupKey(item)
	}
	item.DedupKey = dedupKey
	s.mu.Lock()
	defer s.mu.Unlock()

	matchIdx := -1
	if isTasteItem {
		// Each TasteAtom has a distinct 1:1 SharedKB entry so archiving one atom never disables another with the same title.
		for i := range s.items {
			if s.items[i].TenantID != item.TenantID {
				continue
			}
			if (item.ID != "" && s.items[i].ID == item.ID) || strings.TrimSpace(s.items[i].SourceRelPath) == sourceRel {
				matchIdx = i
				break
			}
		}
	} else {
		// 1. Exact project KB page match
		if item.SourceProjectID != "" && sourceRel != "" {
			for i := range s.items {
				if s.items[i].TenantID == item.TenantID &&
					s.items[i].SourceProjectID == item.SourceProjectID &&
					s.items[i].SourceRelPath == sourceRel {
					matchIdx = i
					break
				}
			}
		}
		// 2. Experience / requirement_doc / sop_lesson deduplication by normalized key (never merge into taste/* entries).
		if matchIdx < 0 && dedupKey != "" && (item.SourceType == "experience" || item.SourceType == "sop_lesson" || item.SourceType == "requirement_doc" || item.SourceType == "code_review" || item.SourceType == "collab_rule") {
			for i := range s.items {
				if s.items[i].TenantID != item.TenantID || strings.HasPrefix(strings.TrimSpace(s.items[i].SourceRelPath), "taste/") {
					continue
				}
				existingKey := s.items[i].DedupKey
				if existingKey == "" {
					existingKey = normalizeSharedDedupKey(s.items[i])
				}
				if existingKey == dedupKey {
					matchIdx = i
					break
				}
			}
		}
	}

	if matchIdx >= 0 {
		old := cloneSharedKnowledgeItem(s.items[matchIdx])
		oldVer := max(1, old.Version)
		item.ID = old.ID
		item.CreatedAt = old.CreatedAt
		item.UpdatedAt = now
		item.Tags = mergeUniqueStrings(old.Tags, item.Tags)
		item.EvidenceRefs = mergeUniqueStrings(old.EvidenceRefs, item.EvidenceRefs)

		// Identical content: deduplicate cleanly & bump hit count
		if strings.TrimSpace(old.Content) == strings.TrimSpace(item.Content) && strings.TrimSpace(old.Summary) == strings.TrimSpace(item.Summary) {
			item.Version = oldVer
			item.History = old.History
			item.Conflict = old.Conflict
			item.ConflictNote = old.ConflictNote
			item.HitCount = max(1, old.HitCount) + 1
			s.items[matchIdx] = item
			err := s.saveLocked()
			if err != nil {
				s.items[matchIdx] = old
				return old, nil, err
			}
			if effectiveSharedKBScope(old) != effectiveSharedKBScope(item) || old.Mandatory != item.Mandatory || old.ApprovalStatus != item.ApprovalStatus || old.Revoked != item.Revoked || old.ExpiresAt != item.ExpiresAt || old.SourceProjectID != item.SourceProjectID {
				defaultRuleFixWakeHub.notify(effectiveSharedKBScope(item), item.SourceProjectID)
				if old.SourceProjectID != "" && old.SourceProjectID != item.SourceProjectID {
					defaultRuleFixWakeHub.notify(effectiveSharedKBScope(old), old.SourceProjectID)
				}
			}
			tid := item.TenantID
			createdID := item.ID
			return item, func() error {
				return s.restoreOrDeleteOnRollback(tid, createdID, old, true)
			}, nil
		}

		// Content changed: archive old revision into History (preserve old & new values!) and detect conflicts
		hist := append([]SharedKnowledgeRevision{{
			Version:   oldVer,
			Summary:   old.Summary,
			Content:   old.Content,
			Commit:    old.Commit,
			Author:    old.Author,
			UpdatedAt: old.UpdatedAt,
		}}, old.History...)
		if len(hist) > 10 {
			hist = hist[:10]
		}
		item.Version = oldVer + 1
		item.History = hist
		item.HitCount = max(1, old.HitCount) + 1
		if isConflict, note := detectSharedKBConflict(old, item); isConflict {
			item.Conflict = true
			item.ConflictNote = note
		} else {
			item.Conflict = old.Conflict
			item.ConflictNote = old.ConflictNote
		}
		s.items[matchIdx] = item
		err := s.saveLocked()
		if err != nil {
			s.items[matchIdx] = old
			return old, nil, err
		}
		defaultRuleFixWakeHub.notify(effectiveSharedKBScope(item), item.SourceProjectID)
		if old.SourceProjectID != "" && old.SourceProjectID != item.SourceProjectID {
			defaultRuleFixWakeHub.notify(effectiveSharedKBScope(old), old.SourceProjectID)
		}
		tid := item.TenantID
		createdID := item.ID
		return item, func() error {
			return s.restoreOrDeleteOnRollback(tid, createdID, old, true)
		}, nil
	}

	if item.ID == "" {
		suffix := randomID()
		if len(suffix) > 8 {
			suffix = suffix[:8]
		}
		item.ID = "skb-" + suffix
	}
	if item.CreatedAt == "" {
		item.CreatedAt = now
	}
	item.Version = 1
	item.HitCount = 1
	item.UpdatedAt = now
	s.items = append(s.items, item)
	err := s.saveLocked()
	if err != nil {
		s.items = s.items[:len(s.items)-1]
		return SharedKnowledgeItem{}, nil, err
	}
	defaultRuleFixWakeHub.notify(effectiveSharedKBScope(item), item.SourceProjectID)
	tid := item.TenantID
	createdID := item.ID
	return item, func() error {
		return s.restoreOrDeleteOnRollback(tid, createdID, SharedKnowledgeItem{}, false)
	}, nil
}

func (s *sharedKBStore) resolveConflict(tenantID, id string) (SharedKnowledgeItem, bool) {
	if err := s.ensureLoadedWithError(); err != nil {
		return SharedKnowledgeItem{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.items {
		if s.items[i].TenantID == tenantID && s.items[i].ID == id {
			if isTasteManagedSharedKBItem(s.items[i]) {
				return s.items[i], false
			}
			prev := s.items[i]
			s.items[i].Conflict = false
			s.items[i].ConflictNote = ""
			if err := s.saveLocked(); err != nil {
				s.items[i] = prev
				return prev, false
			}
			return s.items[i], true
		}
	}
	return SharedKnowledgeItem{}, false
}

func (s *sharedKBStore) markConflict(tenantID, id, note string) {
	if err := s.ensureLoadedWithError(); err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.items {
		if s.items[i].TenantID == tenantID && s.items[i].ID == id {
			prev := s.items[i]
			s.items[i].Conflict = true
			s.items[i].ConflictNote = note
			if err := s.saveLocked(); err != nil {
				s.items[i] = prev
			}
			return
		}
	}
}

// teamExperiencePrompt returns top recent team experience / review lessons for automatic injection into Code Review.
func (s *sharedKBStore) teamExperiencePrompt(tenantID, projectID string, limit int) string {
	if limit <= 0 {
		limit = 6
	}
	now := time.Now().UTC()
	items := s.list(tenantID, "", "experience")
	var picked []SharedKnowledgeItem
	for _, it := range items {
		if isSharedKBInactive(it, now) {
			continue
		}
		if projectID != "" && it.SourceProjectID != "" && it.SourceProjectID != projectID {
			continue
		}
		picked = append(picked, it)
		if len(picked) >= limit {
			break
		}
	}
	if len(picked) == 0 {
		return ""
	}
	var b strings.Builder
	for i, it := range picked {
		txt := strings.TrimSpace(it.Summary)
		if txt == "" {
			txt = strings.TrimSpace(it.Content)
		}
		if len([]rune(txt)) > 200 {
			txt = string([]rune(txt)[:200]) + "…"
		}
		fmt.Fprintf(&b, "%d. %s：%s（命中 %d 次）\n", i+1, strings.TrimSpace(it.Title), txt, max(1, it.HitCount))
	}
	return b.String()
}

// requirementDocPrompt returns ONLY human-confirmed requirement docs for Code Review injection,
// preventing unverified uploads from acting as mandatory review constraints.
func (s *sharedKBStore) requirementDocPrompt(tenantID, projectID string) string {
	if strings.TrimSpace(projectID) == "" {
		return ""
	}
	now := time.Now().UTC()
	items := s.list(tenantID, "", "requirement_doc")
	var b strings.Builder
	count := 0
	for _, it := range items {
		if isSharedKBInactive(it, now) || it.SourceProjectID != projectID || !it.VerifiedByHuman {
			continue
		}
		body := strings.TrimSpace(it.Content)
		if len([]rune(body)) > 800 {
			body = string([]rune(body)[:800]) + "…"
		}
		fmt.Fprintf(&b, "【已人工确认的项目需求文档：%s】\n%s\n\n", strings.TrimSpace(it.Title), body)
		count++
		if count >= 2 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func (s *sharedKBStore) confirmByHuman(tenantID, id, actor string) (SharedKnowledgeItem, bool) {
	if err := s.ensureLoadedWithError(); err != nil {
		return SharedKnowledgeItem{}, false
	}
	now := time.Now().UTC().Format(time.RFC3339)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.items {
		if s.items[i].TenantID == tenantID && s.items[i].ID == id {
			if isTasteManagedSharedKBItem(s.items[i]) {
				return s.items[i], false
			}
			prev := s.items[i]
			s.items[i].VerifiedByHuman = true
			s.items[i].VerifiedBy = strings.TrimSpace(actor)
			s.items[i].ApprovalStatus = "approved"
			s.items[i].ApprovedBy = strings.TrimSpace(actor)
			s.items[i].ApprovedAt = now
			s.items[i].Revoked = false
			s.items[i].RevokeReason = ""
			s.items[i].Conflict = false
			s.items[i].ConflictNote = ""
			s.items[i].UpdatedAt = now
			if err := s.saveLocked(); err != nil {
				s.items[i] = prev
				return prev, false
			}
			defaultRuleFixWakeHub.notify(effectiveSharedKBScope(s.items[i]), s.items[i].SourceProjectID)
			return s.items[i], true
		}
	}
	return SharedKnowledgeItem{}, false
}

func (s *sharedKBStore) remove(tenantID, id string) bool {
	if err := s.ensureLoadedWithError(); err != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, it := range s.items {
		if it.TenantID == tenantID && it.ID == id {
			if isTasteManagedSharedKBItem(it) {
				return false
			}
			prev := append([]SharedKnowledgeItem(nil), s.items...)
			s.items = append(s.items[:i], s.items[i+1:]...)
			if err := s.saveLocked(); err != nil {
				s.items = prev
				return false
			}
			defaultRuleFixWakeHub.notify(effectiveSharedKBScope(it), it.SourceProjectID)
			return true
		}
	}
	return false
}

// ---------- HTTP Handlers ----------

func (h *webuddyEnvHandlers) sharedKBItemVisible(tid string, userID int64, isAdmin bool, it SharedKnowledgeItem) bool {
	if effectiveSharedKBScope(it) == "project" && strings.TrimSpace(it.SourceProjectID) != "" {
		if !isAdmin && defaultTenantStore.projectTenant(it.SourceProjectID) != tid {
			return false
		}
		if authRequired() && !isAdmin {
			if userID == 0 || !h.projectMemberReads(it.SourceProjectID, userID) {
				return false
			}
		}
	}
	return true
}

func (h *webuddyEnvHandlers) canMutateSharedKB(c *gin.Context, tid, id string) (SharedKnowledgeItem, bool) {
	item, found := defaultSharedKBStore.get(tid, id)
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "共享知识条目不存在"})
		return SharedKnowledgeItem{}, false
	}
	if !authRequired() || h.isPlatformAdmin(c.Request) {
		return item, true
	}
	u, ok := h.requestUser(c.Request, true)
	if !ok || u == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return SharedKnowledgeItem{}, false
	}
	scope := effectiveSharedKBScope(item)
	if scope == "org" || strings.TrimSpace(item.SourceProjectID) == "" {
		role, in := defaultTenantStore.userTenantRole(tid, u.ID)
		if !in || role == "viewer" {
			c.JSON(http.StatusForbidden, gin.H{"error": "无权修改团队共享知识"})
			return SharedKnowledgeItem{}, false
		}
		if strings.EqualFold(item.SourceType, "collab_rule") && role != "owner" && role != "admin" {
			c.JSON(http.StatusForbidden, gin.H{"error": "只有组织管理员或平台管理员可以修改组织级规则"})
			return SharedKnowledgeItem{}, false
		}
		return item, true
	}
	if defaultTenantStore.projectTenant(item.SourceProjectID) != tid || !h.projectWriterAllowed(c, item.SourceProjectID, u.ID) {
		c.JSON(http.StatusForbidden, gin.H{"error": "无权修改其他项目的共享知识"})
		return SharedKnowledgeItem{}, false
	}
	return item, true
}

// GET /api/webuddy/kb/shared?q=...&sourceType=...&projectId=...
func (h *webuddyEnvHandlers) listSharedKB(c *gin.Context) {
	tid := h.currentActiveTenant(c.Request)
	isAdmin := h.isPlatformAdmin(c.Request)
	u, loggedIn := h.requestUser(c.Request, true)
	if authRequired() && (!loggedIn || u == nil) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return
	}
	if authRequired() && !isAdmin {
		if _, in := defaultTenantStore.userTenantRole(tid, u.ID); !in {
			c.JSON(http.StatusForbidden, gin.H{"error": "您不是该租户成员，无权查看共享知识"})
			return
		}
	}
	q := c.Query("q")
	st := c.Query("sourceType")
	pid := strings.TrimSpace(c.Query("projectId"))
	wantInactive := c.Query("includeInactive") == "1" || c.Query("includeRevoked") == "1"
	includeInactive := false
	if wantInactive {
		if !authRequired() || isAdmin {
			includeInactive = true
		} else if pid != "" && h.projectWriterAllowed(c, pid, u.ID) {
			includeInactive = true
		} else if role, in := defaultTenantStore.userTenantRole(tid, u.ID); in && (role == "owner" || role == "admin") {
			includeInactive = true
		}
	}
	now := time.Now().UTC()
	var items []SharedKnowledgeItem
	if pid != "" {
		if authRequired() && !isAdmin {
			if defaultTenantStore.projectTenant(pid) != tid || !h.projectMemberReads(pid, u.ID) {
				c.JSON(http.StatusForbidden, gin.H{"error": "无权查看该项目的共享知识"})
				return
			}
		}
		if includeInactive {
			tokens := textmatch.Tokens(strings.ToLower(strings.TrimSpace(q)))
			for _, it := range defaultSharedKBStore.list(tid, "", st) {
				scope := effectiveSharedKBScope(it)
				if scope == "project" && it.SourceProjectID != pid {
					continue
				}
				if sharedKBMatchScore(it, q, tokens) > 0 {
					items = append(items, it)
				}
			}
		} else {
			items = defaultSharedKBStore.listForProject(tid, pid, q, st)
		}
	} else {
		var uid int64
		if u != nil {
			uid = u.ID
		}
		tokens := textmatch.Tokens(strings.ToLower(strings.TrimSpace(q)))
		for _, it := range defaultSharedKBStore.list(tid, "", st) {
			if !includeInactive && isSharedKBInactive(it, now) {
				continue
			}
			if !h.sharedKBItemVisible(tid, uid, isAdmin, it) {
				continue
			}
			if sharedKBMatchScore(it, q, tokens) > 0 {
				items = append(items, it)
			}
		}
	}
	if c.Query("executableOnly") == "1" {
		filtered := make([]SharedKnowledgeItem, 0, len(items))
		for _, it := range items {
			if isSharedKBApproved(it) {
				filtered = append(filtered, it)
			}
		}
		items = filtered
	}
	inbound := defaultGovernanceStore.inboundSharedKBItems(tid, q, st)
	if len(inbound) > 0 {
		execOnly := c.Query("executableOnly") == "1"
		for _, it := range inbound {
			if !includeInactive && isSharedKBInactive(it, now) {
				continue
			}
			if execOnly && !isSharedKBApproved(it) {
				continue
			}
			items = append(items, it)
		}
	}
	if items == nil {
		items = []SharedKnowledgeItem{}
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":           true,
		"tenantId":     tid,
		"items":        items,
		"inboundCount": len(inbound),
	})
}

// POST /api/webuddy/kb/shared
func (h *webuddyEnvHandlers) publishSharedKB(c *gin.Context) {
	tid := h.currentActiveTenant(c.Request)
	actor := "平台成员"
	if user, ok := h.requestUser(c.Request, true); ok && user != nil {
		if authRequired() && !h.isPlatformAdmin(c.Request) {
			if role, in := defaultTenantStore.userTenantRole(tid, user.ID); !in || role == "viewer" {
				c.JSON(http.StatusForbidden, gin.H{"error": "只读访客无法发布团队共享知识"})
				return
			}
		}
		if strings.TrimSpace(user.LoginName) != "" {
			actor = strings.TrimSpace(user.LoginName)
		}
	}
	var req struct {
		Title             string   `json:"title"`
		Summary           string   `json:"summary"`
		Content           string   `json:"content"`
		SourceType        string   `json:"sourceType"`
		SourceProjectID   string   `json:"sourceProjectId"`
		SourceProjectName string   `json:"sourceProjectName"`
		SourceRelPath     string   `json:"sourceRelPath"`
		Commit            string   `json:"commit"`
		EvidenceRefs      []string `json:"evidenceRefs"`
		Tags              []string `json:"tags"`
		Scope             string   `json:"scope"`
		SourceTopicID     string   `json:"sourceTopicId"`
		SourceEntryID     string   `json:"sourceEntryId"`
		SourceKind        string   `json:"sourceKind"`
		AcceptanceCheck   string   `json:"acceptanceCheck"`
		Mandatory         bool     `json:"mandatory"`
		ExpiresAt         string   `json:"expiresAt"`
		Approve           bool     `json:"approve"`
	}
	if !decode(c, &req) {
		return
	}
	if strings.TrimSpace(req.Title) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "共享知识标题不能为空"})
		return
	}
	srcPid := strings.TrimSpace(req.SourceProjectID)
	scope := strings.ToLower(strings.TrimSpace(req.Scope))
	if scope == "" {
		if srcPid != "" {
			scope = "project"
		} else {
			scope = "org"
		}
	}
	if scope != "project" && scope != "org" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "scope 必须为 project 或 org"})
		return
	}
	explicitOrg := strings.EqualFold(strings.TrimSpace(req.Scope), "org")
	if scope == "org" && (explicitOrg || strings.EqualFold(strings.TrimSpace(req.SourceType), "collab_rule")) && authRequired() && !h.isPlatformAdmin(c.Request) {
		if user, ok := h.requestUser(c.Request, true); ok && user != nil {
			if role, in := defaultTenantStore.userTenantRole(tid, user.ID); !in || (role != "owner" && role != "admin") {
				c.JSON(http.StatusForbidden, gin.H{"error": "只有组织管理员或平台管理员可以发布组织级规则"})
				return
			}
		}
	}
	if srcPid != "" && authRequired() {
		if defaultTenantStore.projectTenant(srcPid) != tid {
			c.JSON(http.StatusForbidden, gin.H{"error": "项目不属于当前租户，无权发布共享知识"})
			return
		}
		if !h.requireProjectWriter(c, srcPid) {
			return
		}
	}
	projName := strings.TrimSpace(req.SourceProjectName)
	if projName == "" && srcPid != "" {
		if p, ok := h.repo.Project(srcPid); ok {
			projName = p.Name
		}
	}
	approvalStatus := ""
	verified := false
	approvedBy, approvedAt := "", ""
	if strings.EqualFold(strings.TrimSpace(req.SourceType), "collab_rule") {
		if req.Approve {
			approvalStatus = "approved"
			verified = true
			approvedBy = actor
			approvedAt = time.Now().UTC().Format(time.RFC3339)
		} else {
			approvalStatus = "draft"
		}
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(req.SourceRelPath)), "taste/") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "taste/* 路径由项目经验系统托管，请通过项目经验接口发布"})
		return
	}
	item, err := defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID:          tid,
		Title:             strings.TrimSpace(req.Title),
		Summary:           strings.TrimSpace(req.Summary),
		Content:           strings.TrimSpace(req.Content),
		SourceType:        strings.TrimSpace(req.SourceType),
		SourceProjectID:   srcPid,
		SourceProjectName: projName,
		SourceRelPath:     strings.TrimSpace(req.SourceRelPath),
		Commit:            strings.TrimSpace(req.Commit),
		EvidenceRefs:      req.EvidenceRefs,
		Tags:              req.Tags,
		Author:            actor,
		Scope:             scope,
		ApprovalStatus:    approvalStatus,
		VerifiedByHuman:   verified,
		VerifiedBy:        approvedBy,
		ApprovedBy:        approvedBy,
		ApprovedAt:        approvedAt,
		SourceTopicID:     strings.TrimSpace(req.SourceTopicID),
		SourceEntryID:     strings.TrimSpace(req.SourceEntryID),
		SourceKind:        strings.TrimSpace(req.SourceKind),
		AcceptanceCheck:   strings.TrimSpace(req.AcceptanceCheck),
		Mandatory:         req.Mandatory,
		ExpiresAt:         strings.TrimSpace(req.ExpiresAt),
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "item": item})
}

func (d *deps) syncProjectKBFilesToShared(projectID, actor string) int {
	pid, projName, repoPath := d.resolveProjectAndRepoPath(projectID)
	if pid == "" || repoPath == "" {
		return 0
	}
	tid := defaultTenantStore.projectTenant(pid)
	if strings.TrimSpace(actor) == "" {
		actor = "自动同步"
	}
	synced := 0
	for _, folder := range []string{"modules", "flows", "entities", "domains"} {
		dir := filepath.Join(repoPath, ".tmh", "knowledge", folder)
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".md") {
				continue
			}
			rawBytes, err := os.ReadFile(filepath.Join(dir, ent.Name()))
			if err != nil {
				continue
			}
			text := string(rawBytes)
			// Skip unanalyzed stubs cleanly (proper parenthesized boolean logic!)
			if strings.Contains(text, "status: pending") || strings.Contains(text, "status: 未分析") || (strings.Contains(text, "未分析") && len(text) < 400) {
				continue
			}
			title, summary, commit, body := parseKBMdFrontmatter(text, strings.TrimSuffix(ent.Name(), ".md"))
			if strings.TrimSpace(body) == "" {
				continue
			}
			if title == "" {
				title = fmt.Sprintf("%s · %s", projName, strings.TrimSuffix(ent.Name(), ".md"))
			}
			relPath := filepath.ToSlash(filepath.Join(".tmh/knowledge", folder, ent.Name()))
			_, err = defaultSharedKBStore.upsert(SharedKnowledgeItem{
				TenantID:          tid,
				Title:             title,
				Summary:           summary,
				Content:           body,
				SourceType:        "kb_page",
				SourceProjectID:   pid,
				SourceProjectName: projName,
				SourceRelPath:     relPath,
				Commit:            commit,
				Tags:              []string{projName, "项目知识库", folder},
				Author:            actor,
			})
			if err == nil {
				synced++
			}
		}
	}
	return synced
}

// POST /api/webuddy/kb/shared/sync-project
// Publishes all analyzed .tmh/knowledge/{modules,flows,entities,domains}/*.md pages from a project into the active tenant's Shared Knowledge Hub.
func (h *webuddyEnvHandlers) syncProjectKBToShared(c *gin.Context) {
	var req struct {
		ProjectID string `json:"projectId"`
	}
	_ = c.ShouldBindJSON(&req)
	rawPid := strings.TrimSpace(req.ProjectID)
	if authRequired() && rawPid == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请指定 projectId"})
		return
	}
	pid, _, repoPath := h.resolveProjectAndRepoPath(rawPid)
	if pid == "" || repoPath == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "当前项目尚未挂载本地知识库目录"})
		return
	}
	if authRequired() && !h.requireProjectWriter(c, pid) {
		return
	}
	tid := defaultTenantStore.projectTenant(pid)
	actor := "自动同步"
	if user, ok := h.requestUser(c.Request, true); ok && user != nil && strings.TrimSpace(user.LoginName) != "" {
		actor = strings.TrimSpace(user.LoginName)
	}
	synced := h.deps.syncProjectKBFilesToShared(pid, actor)
	c.JSON(http.StatusOK, gin.H{
		"ok":        true,
		"projectId": pid,
		"tenantId":  tid,
		"synced":    synced,
	})
}

// DELETE /api/webuddy/kb/shared/:id
func (h *webuddyEnvHandlers) deleteSharedKB(c *gin.Context) {
	tid := h.currentActiveTenant(c.Request)
	id := strings.TrimSpace(c.Param("id"))
	if _, ok := h.canMutateSharedKB(c, tid, id); !ok {
		return
	}
	if existing, ok := defaultSharedKBStore.get(tid, id); ok && isTasteManagedSharedKBItem(existing) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "该知识条目由项目经验规则托管，请通过项目经验接口停用"})
		return
	}
	if !defaultSharedKBStore.remove(tid, id) {
		c.JSON(http.StatusNotFound, gin.H{"error": "共享知识条目不存在"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func parseKBMdFrontmatter(raw, fallbackTitle string) (title, summary, commit, body string) {
	body = raw
	if strings.HasPrefix(raw, "---\n") {
		if end := strings.Index(raw[4:], "\n---"); end >= 0 {
			fm := raw[4 : 4+end]
			body = strings.TrimSpace(raw[4+end+4:])
			for _, line := range strings.Split(fm, "\n") {
				parts := strings.SplitN(line, ":", 2)
				if len(parts) != 2 {
					continue
				}
				k := strings.ToLower(strings.TrimSpace(parts[0]))
				v := strings.Trim(strings.TrimSpace(parts[1]), `"'`)
				switch k {
				case "title":
					title = v
				case "summary":
					summary = v
				case "commit":
					commit = v
				}
			}
		}
	}
	if title == "" {
		for _, line := range strings.Split(body, "\n") {
			if strings.HasPrefix(line, "# ") {
				title = strings.TrimSpace(strings.TrimPrefix(line, "# "))
				break
			}
		}
	}
	if title == "" {
		title = fallbackTitle
	}
	if summary == "" && len(body) > 0 {
		s := strings.ReplaceAll(body, "\n", " ")
		if len([]rune(s)) > 120 {
			summary = string([]rune(s)[:120]) + "…"
		} else {
			summary = s
		}
	}
	return title, summary, commit, body
}

// POST /api/webuddy/kb/shared/:id/resolve-conflict
func (h *webuddyEnvHandlers) resolveSharedKBConflict(c *gin.Context) {
	tid := h.currentActiveTenant(c.Request)
	id := strings.TrimSpace(c.Param("id"))
	if _, ok := h.canMutateSharedKB(c, tid, id); !ok {
		return
	}
	if existing, ok := defaultSharedKBStore.get(tid, id); ok && isTasteManagedSharedKBItem(existing) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "该知识条目由项目经验规则托管，请通过项目经验接口维护"})
		return
	}
	item, ok := defaultSharedKBStore.resolveConflict(tid, id)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "知识条目不存在"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "item": item})
}

// POST /api/webuddy/kb/shared/:id/confirm
func (h *webuddyEnvHandlers) confirmSharedKB(c *gin.Context) {
	tid := h.currentActiveTenant(c.Request)
	id := strings.TrimSpace(c.Param("id"))
	if _, ok := h.canMutateSharedKB(c, tid, id); !ok {
		return
	}
	if existing, ok := defaultSharedKBStore.get(tid, id); ok && isTasteManagedSharedKBItem(existing) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "该知识条目由项目经验规则托管，请通过项目经验接口发布"})
		return
	}
	actor := "平台成员"
	if user, ok := h.requestUser(c.Request, true); ok && user != nil && strings.TrimSpace(user.LoginName) != "" {
		actor = strings.TrimSpace(user.LoginName)
	}
	item, ok := defaultSharedKBStore.confirmByHuman(tid, id, actor)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "知识条目不存在"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "item": item})
}

// POST /api/webuddy/kb/shared/:id/revoke
func (h *webuddyEnvHandlers) revokeSharedKB(c *gin.Context) {
	tid := h.currentActiveTenant(c.Request)
	id := strings.TrimSpace(c.Param("id"))
	if _, ok := h.canMutateSharedKB(c, tid, id); !ok {
		return
	}
	if existing, ok := defaultSharedKBStore.get(tid, id); ok && isTasteManagedSharedKBItem(existing) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "该知识条目由项目经验规则托管，请通过项目经验接口停用"})
		return
	}
	actor := "平台成员"
	if user, ok := h.requestUser(c.Request, true); ok && user != nil && strings.TrimSpace(user.LoginName) != "" {
		actor = strings.TrimSpace(user.LoginName)
	}
	var req struct {
		Reason string `json:"reason"`
	}
	_ = c.ShouldBindJSON(&req)
	item, ok := defaultSharedKBStore.revokeByHuman(tid, id, actor, req.Reason)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "知识条目不存在"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "item": item})
}

// RequirementCodeConflict mismatch between a project's uploaded/linked
// Requirement Document and its scanned TMH code knowledge base.
type RequirementCodeConflict struct {
	ID                string `json:"id"`
	Severity          string `json:"severity"` // high | medium
	RequirementDocID  string `json:"requirementDocId"`
	RequirementTitle  string `json:"requirementTitle"`
	RequirementClause string `json:"requirementClause"`
	CodeFact          string `json:"codeFact"`
	EvidenceRef       string `json:"evidenceRef,omitempty"`
	Suggestion        string `json:"suggestion"`
}

func (h *webuddyEnvHandlers) detectRequirementCodeConflicts(tid, projectID string) ([]RequirementCodeConflict, []SharedKnowledgeItem) {
	reqDocs := []SharedKnowledgeItem{}
	for _, it := range defaultSharedKBStore.list(tid, "", "requirement_doc") {
		if projectID == "" || it.SourceProjectID == projectID {
			reqDocs = append(reqDocs, it)
		}
	}
	if len(reqDocs) == 0 {
		return []RequirementCodeConflict{}, reqDocs
	}

	// Build searchable code-fact corpus from synced kb_page items + local .tmh/knowledge/*.md
	type codeDoc struct {
		ref  string
		text string
	}
	var codeDocs []codeDoc
	for _, kb := range defaultSharedKBStore.list(tid, "", "kb_page") {
		if projectID != "" && kb.SourceProjectID != projectID {
			continue
		}
		ref := kb.SourceRelPath
		if ref == "" {
			ref = kb.Title
		}
		codeDocs = append(codeDocs, codeDoc{ref: ref, text: kb.Title + "\n" + kb.Summary + "\n" + kb.Content})
	}
	if projectID != "" {
		if _, _, repoPath := h.resolveProjectAndRepoPath(projectID); repoPath != "" {
			for _, folder := range []string{"modules", "flows", "entities", "domains"} {
				dir := filepath.Join(repoPath, ".tmh", "knowledge", folder)
				if entries, err := os.ReadDir(dir); err == nil {
					for _, ent := range entries {
						if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".md") {
							continue
						}
						if raw, rerr := os.ReadFile(filepath.Join(dir, ent.Name())); rerr == nil {
							codeDocs = append(codeDocs, codeDoc{
								ref:  filepath.ToSlash(filepath.Join(".tmh/knowledge", folder, ent.Name())),
								text: string(raw),
							})
						}
					}
				}
			}
		}
	}

	var allCode strings.Builder
	for _, cd := range codeDocs {
		allCode.WriteString(cd.text)
		allCode.WriteString("\n")
	}
	allCodeLower := strings.ToLower(allCode.String())

	type ruleCheck struct {
		reqKeywords []string
		conflictKw  []string
		label       string
		suggestion  string
	}
	rules := []ruleCheck{
		{
			reqKeywords: []string{"唯一索引", "数据库唯一", "强制唯一", "unique index"},
			conflictKw:  []string{"非唯一", "普通索引", "应用层检查", "未建唯一索引"},
			label:       "数据库唯一约束冲突",
			suggestion:  "需求要求数据库层强制唯一约束，但代码知识显示当前仅为普通索引或应用层检查，存在并发重复写入风险。",
		},
		{
			reqKeywords: []string{"必须鉴权", "管理员权限", "禁止匿名", "需要登录", "requireauth"},
			conflictKw:  []string{"公开接口", "无需登录", "未鉴权", "匿名访问"},
			label:       "权限鉴权边界冲突",
			suggestion:  "需求要求严格鉴权/角色校验，但代码知识中存在公开或未鉴权路径，请核对路由中间件。",
		},
		{
			reqKeywords: []string{"禁止负数", "金额必须大于", "非负", "负数校验"},
			conflictKw:  []string{"未校验负数", "允许负数"},
			label:       "金额/边界校验冲突",
			suggestion:  "需求要求拦截负数或非法边界值，但代码知识显示缺少对应校验。",
		},
		{
			reqKeywords: []string{"异步", "队列", "后台任务"},
			conflictKw:  []string{"同步阻塞", "同步执行"},
			label:       "同步/异步执行方式冲突",
			suggestion:  "需求约定异步处理，但代码实现为同步阻塞路径，请核对是否需要调整。",
		},
	}

	var conflicts []RequirementCodeConflict
	seen := map[string]bool{}
	for _, doc := range reqDocs {
		docHasConflict := false
		docText := doc.Title + "\n" + doc.Content
		lines := strings.Split(docText, "\n")

		// 1. Contradiction rule checks against scanned code knowledge
		for _, rl := range rules {
			matchedLine := ""
			for _, ln := range lines {
				low := strings.ToLower(ln)
				for _, kw := range rl.reqKeywords {
					if strings.Contains(low, strings.ToLower(kw)) {
						matchedLine = strings.TrimSpace(ln)
						break
					}
				}
				if matchedLine != "" {
					break
				}
			}
			if matchedLine == "" {
				continue
			}
			for _, cd := range codeDocs {
				cdLow := strings.ToLower(cd.text)
				for _, ckw := range rl.conflictKw {
					if strings.Contains(cdLow, strings.ToLower(ckw)) {
						key := doc.ID + ":" + rl.label + ":" + cd.ref
						if !seen[key] {
							seen[key] = true
							docHasConflict = true
							conflicts = append(conflicts, RequirementCodeConflict{
								ID:                fmt.Sprintf("rc-%d", len(conflicts)+1),
								Severity:          "high",
								RequirementDocID:  doc.ID,
								RequirementTitle:  doc.Title,
								RequirementClause: matchedLine,
								CodeFact:          fmt.Sprintf("代码图谱 %s 中检测到「%s」", cd.ref, ckw),
								EvidenceRef:       cd.ref,
								Suggestion:        rl.suggestion,
							})
						}
					}
				}
			}
		}

		// 2. Missing API endpoint checks: if requirement doc specifies /api/... routes not seen in code knowledge
		if len(codeDocs) > 0 {
			for _, ln := range lines {
				idx := strings.Index(ln, "/api/")
				if idx < 0 {
					continue
				}
				rest := ln[idx:]
				end := strings.IndexAny(rest, " \t`\"'，。,;；)）]】")
				route := rest
				if end > 0 {
					route = rest[:end]
				}
				route = strings.TrimSpace(route)
				if len(route) >= 6 && !strings.Contains(allCodeLower, strings.ToLower(route)) {
					key := doc.ID + ":missing:" + route
					if !seen[key] {
						seen[key] = true
						docHasConflict = true
						conflicts = append(conflicts, RequirementCodeConflict{
							ID:                fmt.Sprintf("rc-%d", len(conflicts)+1),
							Severity:          "medium",
							RequirementDocID:  doc.ID,
							RequirementTitle:  doc.Title,
							RequirementClause: strings.TrimSpace(ln),
							CodeFact:          fmt.Sprintf("代码图谱中未检索到接口 %s 的实现记录", route),
							Suggestion:        "请确认该需求接口是否尚未实现、路径已变更，或重新扫描代码图谱。",
						})
					}
				}
			}
		}

		if docHasConflict {
			defaultSharedKBStore.markConflict(tid, doc.ID, fmt.Sprintf("检测到 %d 处需求与代码图谱不一致，请核对需求或修复代码", len(conflicts)))
		}
	}
	if conflicts == nil {
		conflicts = []RequirementCodeConflict{}
	}
	return conflicts, reqDocs
}

// POST /api/webuddy/kb/requirements
// Uploads or links a project's Requirement Document and immediately runs Requirement vs Code conflict detection.
func (h *webuddyEnvHandlers) upsertRequirementDoc(c *gin.Context) {
	tid := h.currentActiveTenant(c.Request)
	var req struct {
		ProjectID string `json:"projectId"`
		Title     string `json:"title"`
		Content   string `json:"content"`
		DocURL    string `json:"docUrl"`
	}
	if !decode(c, &req) {
		return
	}
	pid := strings.TrimSpace(req.ProjectID)
	title := strings.TrimSpace(req.Title)
	content := strings.TrimSpace(req.Content)
	if title == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请填写需求文档标题"})
		return
	}
	if content == "" && strings.TrimSpace(req.DocURL) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请上传或粘贴需求文档内容（或填写文档链接）"})
		return
	}
	if pid != "" && authRequired() {
		if defaultTenantStore.projectTenant(pid) != tid {
			c.JSON(http.StatusForbidden, gin.H{"error": "当前租户无权访问目标项目的需求文档"})
			return
		}
		if !h.requireProjectWriter(c, pid) {
			return
		}
	}
	actor := "平台成员"
	if user, ok := h.requestUser(c.Request, true); ok && user != nil && strings.TrimSpace(user.LoginName) != "" {
		actor = strings.TrimSpace(user.LoginName)
	}
	projName := ""
	if pid != "" && h.repo != nil {
		if p, ok := h.repo.Project(pid); ok {
			projName = p.Name
		}
	}
	body := content
	if strings.TrimSpace(req.DocURL) != "" {
		body = fmt.Sprintf("关联文档链接：%s\n\n%s", strings.TrimSpace(req.DocURL), content)
	}
	summary := body
	if len([]rune(summary)) > 120 {
		summary = string([]rune(summary)[:120]) + "…"
	}
	item, err := defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID:          tid,
		Title:             title,
		Summary:           summary,
		Content:           body,
		SourceType:        "requirement_doc",
		SourceProjectID:   pid,
		SourceProjectName: projName,
		Tags:              []string{"需求文档", projName},
		Author:            actor,
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	conflicts, _ := h.detectRequirementCodeConflicts(tid, pid)
	c.JSON(http.StatusOK, gin.H{
		"ok":        true,
		"item":      item,
		"conflicts": conflicts,
	})
}

// GET /api/webuddy/kb/requirements/conflicts?projectId=...
func (h *webuddyEnvHandlers) listRequirementConflicts(c *gin.Context) {
	tid := h.currentActiveTenant(c.Request)
	pid := strings.TrimSpace(c.Query("projectId"))
	if pid != "" && authRequired() {
		if defaultTenantStore.projectTenant(pid) != tid {
			c.JSON(http.StatusForbidden, gin.H{"error": "当前租户无权查看目标项目的需求冲突"})
			return
		}
		if !h.requireProjectReader(c, pid) {
			return
		}
	}
	conflicts, docs := h.detectRequirementCodeConflicts(tid, pid)
	c.JSON(http.StatusOK, gin.H{
		"ok":        true,
		"projectId": pid,
		"docs":      docs,
		"conflicts": conflicts,
	})
}

// GET /api/webuddy/kb/project-knowledge?projectId=...&q=...
// Aggregates project-scoped shared KB entries (experience, sop_lesson, code_review, kb_page,
// requirement_doc with revision/conflict metadata) together with project-bound Rules & Skills.
func (h *webuddyEnvHandlers) projectKnowledge(c *gin.Context) {
	tid := h.currentActiveTenant(c.Request)
	pid := strings.TrimSpace(c.Query("projectId"))
	if pid == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请指定 projectId"})
		return
	}
	if authRequired() {
		if defaultTenantStore.projectTenant(pid) != tid {
			c.JSON(http.StatusForbidden, gin.H{"error": "当前租户无权查看目标项目的知识空间"})
			return
		}
		if !h.requireProjectReader(c, pid) {
			return
		}
	}
	projName := ""
	if h.repo != nil {
		if p, ok := h.repo.Project(pid); ok {
			projName = p.Name
		}
	}
	q := c.Query("q")
	wantInactive := c.Query("includeInactive") == "1" || c.Query("includeRevoked") == "1"
	includeInactive := false
	if wantInactive {
		if !authRequired() || h.isPlatformAdmin(c.Request) {
			includeInactive = true
		} else if u, uOK := h.requestUser(c.Request, true); uOK && u != nil {
			if h.projectWriterAllowed(c, pid, u.ID) {
				includeInactive = true
			} else if role, in := defaultTenantStore.userTenantRole(tid, u.ID); in && (role == "owner" || role == "admin") {
				includeInactive = true
			}
		}
	}
	now := time.Now().UTC()
	allItems := defaultSharedKBStore.list(tid, q, "")
	experiences := make([]SharedKnowledgeItem, 0)
	kbPages := make([]SharedKnowledgeItem, 0)
	requirementDocs := make([]SharedKnowledgeItem, 0)
	scopedItems := make([]SharedKnowledgeItem, 0)
	conflictsCount := 0
	revisionCount := 0

	execOnly := c.Query("executableOnly") == "1"
	for _, it := range allItems {
		if it.SourceProjectID != pid {
			continue
		}
		if !includeInactive && isSharedKBInactive(it, now) {
			continue
		}
		if execOnly && !isSharedKBApproved(it) {
			continue
		}
		scopedItems = append(scopedItems, it)
		if it.Conflict {
			conflictsCount++
		}
		revisionCount += len(it.History)
		switch strings.ToLower(strings.TrimSpace(it.SourceType)) {
		case "experience", "sop_lesson", "code_review":
			experiences = append(experiences, it)
		case "kb_page":
			kbPages = append(kbPages, it)
		case "requirement_doc":
			requirementDocs = append(requirementDocs, it)
		default:
			experiences = append(experiences, it)
		}
	}

	rules := []domain.RuleDefinition{}
	skills := []domain.SkillDefinition{}
	if h.repo != nil {
		for _, r := range h.repo.Rules() {
			if r.ProjectID == pid {
				rules = append(rules, r)
			}
		}
		for _, sk := range h.repo.Skills() {
			if sk.ProjectID == pid {
				skills = append(skills, sk)
			}
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"ok":              true,
		"tenantId":        tid,
		"projectId":       pid,
		"projectName":     projName,
		"experiences":     experiences,
		"kbPages":         kbPages,
		"requirementDocs": requirementDocs,
		"items":           scopedItems,
		"conflictsCount":  conflictsCount,
		"revisionCount":   revisionCount,
		"rules":           rules,
		"skills":          skills,
	})
}

// POST /api/webuddy/kb/shared/pin-baseline
// Business 1-click "Pin as Permanent Redline" endpoint: stores a human-verified
// experience baseline in SharedKB and binds a permanent project Rule when projectId is set.
func (h *webuddyEnvHandlers) pinSharedBaseline(c *gin.Context) {
	tid := h.currentActiveTenant(c.Request)
	actor := "业务核验人"
	if user, ok := h.requestUser(c.Request, true); ok && user != nil {
		if authRequired() && !h.isPlatformAdmin(c.Request) {
			if role, in := defaultTenantStore.userTenantRole(tid, user.ID); !in || role == "viewer" {
				c.JSON(http.StatusForbidden, gin.H{"error": "只读访客无法钉选永久业务底线"})
				return
			}
		}
		if strings.TrimSpace(user.LoginName) != "" {
			actor = strings.TrimSpace(user.LoginName)
		}
	} else if authRequired() {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return
	}

	var req struct {
		ProjectID    string   `json:"projectId"`
		Title        string   `json:"title"`
		Summary      string   `json:"summary"`
		Content      string   `json:"content"`
		CaseID       string   `json:"caseId"`
		ReviewID     string   `json:"reviewId"`
		EvidenceRefs []string `json:"evidenceRefs"`
		Tags         []string `json:"tags"`
	}
	if !decode(c, &req) {
		return
	}
	pid := strings.TrimSpace(req.ProjectID)
	title := strings.TrimSpace(req.Title)
	if title == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "底线规则标题不能为空"})
		return
	}
	if pid != "" && authRequired() {
		if defaultTenantStore.projectTenant(pid) != tid || !h.requireProjectWriter(c, pid) {
			return
		}
	}
	projName := ""
	if pid != "" && h.repo != nil {
		if p, ok := h.repo.Project(pid); ok {
			projName = p.Name
		}
	}
	summary := strings.TrimSpace(req.Summary)
	content := strings.TrimSpace(req.Content)
	if summary == "" {
		summary = title
	}
	if content == "" {
		content = summary
	}
	tags := mergeUniqueStrings(req.Tags, []string{"永久业务底线", "pinned-baseline", "redline"})
	if projName != "" {
		tags = mergeUniqueStrings(tags, []string{projName})
	}
	refs := append([]string(nil), req.EvidenceRefs...)
	if cid := strings.TrimSpace(req.CaseID); cid != "" {
		refs = mergeUniqueStrings(refs, []string{"case:" + cid})
	}
	if rid := strings.TrimSpace(req.ReviewID); rid != "" {
		refs = mergeUniqueStrings(refs, []string{"review:" + rid})
	}

	item, err := defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID:          tid,
		Title:             title,
		Summary:           summary,
		Content:           content,
		SourceType:        "experience",
		SourceProjectID:   pid,
		SourceProjectName: projName,
		EvidenceRefs:      refs,
		Tags:              tags,
		Author:            actor,
		VerifiedByHuman:   true,
		VerifiedBy:        actor,
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	var rulePtr *domain.RuleDefinition
	if pid != "" && h.repo != nil {
		if _, exists := h.repo.Project(pid); exists {
			ruleID := "redline-" + strings.TrimPrefix(item.ID, "skb-")
			rule := domain.RuleDefinition{
				ID:          ruleID,
				Name:        title,
				ProjectID:   pid,
				Description: summary,
				Content:     content,
				Priority:    100,
				UpdatedAt:   time.Now().UTC(),
			}
			if putErr := h.repo.PutRule(rule); putErr == nil {
				rulePtr = &rule
			}
		}
	}

	resp := gin.H{
		"ok":   true,
		"item": item,
	}
	if rulePtr != nil {
		resp["rule"] = rulePtr
	}
	c.JSON(http.StatusOK, resp)
}
