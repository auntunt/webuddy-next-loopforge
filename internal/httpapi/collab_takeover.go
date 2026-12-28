package httpapi

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	if rec := s.records[key]; rec != nil {
		return cloneTakeoverSnapshot(rec), true
	}
	metaPath := filepath.Join(s.rootDirLocked(), safeTakeoverFilename(topicID), safeTakeoverFilename(candidateID), "manifest.json")
	raw, found, err := loadADEPlatformStateJSON(takeoverNamespace(key), metaPath)
	if err != nil || !found {
		return nil, false
	}
	var loaded storedTakeoverSnapshot
	if err := json.Unmarshal(raw, &loaded); err != nil {
		return nil, false
	}
	s.records[key] = &loaded
	return cloneTakeoverSnapshot(&loaded), true
}

func (s *takeoverSnapshotStore) put(rec *storedTakeoverSnapshot) error {
	if rec == nil {
		return errors.New("nil snapshot record")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureCacheLocked()
	key := takeoverRecordKey(rec.Manifest.TopicID, rec.Manifest.CandidateID)
	rec.UpdatedAt = time.Now().UTC()
	if err := saveADEPlatformStateJSON(takeoverNamespace(key), rec); err != nil {
		return err
	}
	s.records[key] = cloneTakeoverSnapshot(rec)
	return nil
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
