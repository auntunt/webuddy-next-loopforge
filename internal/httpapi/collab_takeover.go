package httpapi

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

// Non-route internal takeover snapshot store retained for webuddy_preview.go /
// webuddy_preview_test.go compatibility until M2 migrates preview launch onto WorkItemsRepo.

type storedTakeoverSnapshot struct {
	Manifest            domain.CandidateFreezeManifest    `json:"manifest"`
	SnapshotArchivePath string                            `json:"snapshotArchivePath,omitempty"`
	GitBundlePath       string                            `json:"gitBundlePath,omitempty"`
	BaselinePatchPath   string                            `json:"baselinePatchPath,omitempty"`
	PRStatus            *domain.CandidatePRDeliveryStatus `json:"prStatus,omitempty"`
	VerifiedTakeover    bool                              `json:"verifiedTakeover,omitempty"`
	LastVerifiedAt      *time.Time                        `json:"lastVerifiedAt,omitempty"`
	UpdatedAt           time.Time                         `json:"updatedAt"`
}

type takeoverSnapshotStore struct {
	mu         sync.RWMutex
	baseDir    string
	loadedRepo *repo.PlatformStateRepo
	records    map[string]*storedTakeoverSnapshot
}

var defaultTakeoverStore = &takeoverSnapshotStore{
	records: map[string]*storedTakeoverSnapshot{},
}

func (s *takeoverSnapshotStore) rootDir() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.rootDirLocked()
}

func (s *takeoverSnapshotStore) rootDirLocked() string {
	d := s.baseDir
	if strings.TrimSpace(d) != "" {
		return d
	}
	if env := strings.TrimSpace(os.Getenv("WEBUDDY_TAKEOVER_SNAPSHOT_DIR")); env != "" {
		return env
	}
	if up := strings.TrimSpace(os.Getenv("WEBUDDY_UPLOADED_REPOS_DIR")); up != "" {
		return filepath.Join(filepath.Dir(up), "takeover-snapshots")
	}
	return filepath.Join(os.TempDir(), "webuddy-takeover-snapshots")
}

func takeoverRecordKey(topicID, candidateID string) string {
	return strings.TrimSpace(topicID) + "|" + strings.TrimSpace(candidateID)
}

func safeTakeoverFilename(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "item"
	}
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if len(out) > 64 {
		out = out[:64]
	}
	return out
}

func takeoverNamespace(key string) string {
	const prefix = "takeover_manifest:"
	if len(prefix)+len(key) > 191 {
		return fmt.Sprintf("%s%x", prefix, sha256.Sum256([]byte(key)))
	}
	return prefix + key
}

func cloneTakeoverSnapshot(rec *storedTakeoverSnapshot) *storedTakeoverSnapshot {
	cp := *rec
	cp.Manifest.ChangedFiles = slices.Clone(rec.Manifest.ChangedFiles)
	cp.Manifest.KeyFileDigests = maps.Clone(rec.Manifest.KeyFileDigests)
	cp.Manifest.ReviewComments = slices.Clone(rec.Manifest.ReviewComments)
	cp.Manifest.AppliedRules = slices.Clone(rec.Manifest.AppliedRules)
	if rec.PRStatus != nil {
		status := *rec.PRStatus
		status.Steps = slices.Clone(status.Steps)
		cp.PRStatus = &status
	}
	if rec.LastVerifiedAt != nil {
		verified := *rec.LastVerifiedAt
		cp.LastVerifiedAt = &verified
	}
	return &cp
}

func (s *takeoverSnapshotStore) ensureCacheLocked() {
	if ps := adePlatformStateRepo(); s.loadedRepo != ps || s.records == nil {
		s.loadedRepo = ps
		s.records = make(map[string]*storedTakeoverSnapshot)
	}
}

func (s *takeoverSnapshotStore) get(topicID, candidateID string) (*storedTakeoverSnapshot, bool) {
	key := takeoverRecordKey(topicID, candidateID)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureCacheLocked()
	if rec := s.records[key]; s.loadedRepo == nil && rec != nil {
		return cloneTakeoverSnapshot(rec), true
	}
	metaPath := filepath.Join(s.rootDirLocked(), safeTakeoverFilename(topicID), safeTakeoverFilename(candidateID), "manifest.json")
	loaded, err := decodeADEPlatformState[*storedTakeoverSnapshot](takeoverNamespace(key), metaPath)
	if err != nil || loaded == nil {
		delete(s.records, key)
		return nil, false
	}
	s.records[key] = loaded
	return cloneTakeoverSnapshot(loaded), true
}

func (s *takeoverSnapshotStore) mutate(topicID, candidateID string, fn func(*storedTakeoverSnapshot) error) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureCacheLocked()
	key := takeoverRecordKey(topicID, candidateID)
	path := filepath.Join(s.rootDirLocked(), safeTakeoverFilename(topicID), safeTakeoverFilename(candidateID), "manifest.json")
	var snapshot storedTakeoverSnapshot
	if s.loadedRepo == nil {
		if cached := s.records[key]; cached != nil {
			snapshot = *cloneTakeoverSnapshot(cached)
		} else {
			var err error
			snapshot, err = legacySnapshot[storedTakeoverSnapshot](takeoverNamespace(key), path)
			if err != nil {
				return time.Time{}, err
			}
		}
	}
	err := mutateADEPlatformState(takeoverNamespace(key), path, &snapshot, func(current *storedTakeoverSnapshot) error {
		if err := fn(current); err != nil {
			return err
		}
		current.UpdatedAt = time.Now().UTC()
		return nil
	})
	if err != nil {
		return time.Time{}, err
	}
	s.records[key] = cloneTakeoverSnapshot(&snapshot)
	return snapshot.UpdatedAt, nil
}

func (s *takeoverSnapshotStore) put(rec *storedTakeoverSnapshot) error {
	if rec == nil {
		return errors.New("nil snapshot record")
	}
	updated, err := s.mutate(rec.Manifest.TopicID, rec.Manifest.CandidateID, func(current *storedTakeoverSnapshot) error {
		if !current.UpdatedAt.IsZero() && !current.UpdatedAt.Equal(rec.UpdatedAt) {
			return errors.New("takeover snapshot changed")
		}
		*current = *cloneTakeoverSnapshot(rec)
		return nil
	})
	if err == nil {
		rec.UpdatedAt = updated
	}
	return err
}

// Preview requests may know only the candidate ID. Consult SQL even when
// this process has never handled the corresponding topic.
func (s *takeoverSnapshotStore) projectForCandidate(cid string) string {
	if ps := adePlatformStateRepo(); ps != nil {
		raw, found, err := ps.TakeoverManifestForCandidate(cid)
		if err != nil {
			return ""
		}
		if found {
			rec, err := decodeADESnapshot[storedTakeoverSnapshot]("takeover_manifest", raw)
			if err != nil || strings.TrimSpace(rec.Manifest.CandidateID) != cid {
				return ""
			}
			return strings.TrimSpace(rec.Manifest.ProjectID)
		}
	}
	// A cached topic can also identify an unimported legacy file. Re-read it
	// through get so a stale cached manifest never supplies authorization.
	s.mu.RLock()
	var topic string
	for _, rec := range s.records {
		if rec != nil && strings.TrimSpace(rec.Manifest.CandidateID) == cid {
			topic = rec.Manifest.TopicID
			break
		}
	}
	s.mu.RUnlock()
	if topic != "" {
		if rec, ok := s.get(topic, cid); ok {
			return strings.TrimSpace(rec.Manifest.ProjectID)
		}
	}
	return ""
}

func validateBusinessArchiveTarGz(raw []byte) error {
	gzr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("无效的快照压缩包 (tar.gz): %w", err)
	}
	defer gzr.Close()
	tr := tar.NewReader(gzr)
	fileCount := 0
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("解析快照归档失败: %w", err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeXHeader {
			continue
		}
		rel := filepath.ToSlash(filepath.Clean(hdr.Name))
		rel = strings.TrimPrefix(rel, "./")
		if rel == "" || rel == "." {
			continue
		}
		if strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "../") || strings.Contains(rel, "/../") || rel == ".." {
			return fmt.Errorf("快照归档包含非法路径: %s", hdr.Name)
		}
		if rel == ".webuddy-handoff.md" || rel == ".webuddy-tmh-mcp.json" || rel == ".git" || strings.HasPrefix(rel, ".git/") {
			return fmt.Errorf("交接说明或 .git 元数据不能混入业务快照归档: %s", rel)
		}
		fileCount++
	}
	if fileCount == 0 {
		return errors.New("快照归档为空")
	}
	return nil
}

func takeoverSHA256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
