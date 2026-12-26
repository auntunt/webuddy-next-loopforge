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
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"agentflow/internal/domain"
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
	mu      sync.RWMutex
	baseDir string
	records map[string]*storedTakeoverSnapshot
}

var defaultTakeoverStore = &takeoverSnapshotStore{
	records: map[string]*storedTakeoverSnapshot{},
}

func (s *takeoverSnapshotStore) rootDir() string {
	s.mu.RLock()
	d := s.baseDir
	s.mu.RUnlock()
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

func (s *takeoverSnapshotStore) get(topicID, candidateID string) (*storedTakeoverSnapshot, bool) {
	key := takeoverRecordKey(topicID, candidateID)
	s.mu.RLock()
	rec, ok := s.records[key]
	s.mu.RUnlock()
	if ok && rec != nil {
		cp := *rec
		return &cp, true
	}
	metaPath := filepath.Join(s.rootDir(), safeTakeoverFilename(topicID), safeTakeoverFilename(candidateID), "manifest.json")
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, false
	}
	var loaded storedTakeoverSnapshot
	if err := json.Unmarshal(raw, &loaded); err != nil {
		return nil, false
	}
	s.mu.Lock()
	s.records[key] = &loaded
	s.mu.Unlock()
	cp := loaded
	return &cp, true
}

func (s *takeoverSnapshotStore) put(rec *storedTakeoverSnapshot) error {
	if rec == nil {
		return errors.New("nil snapshot record")
	}
	dir := filepath.Join(s.rootDir(), safeTakeoverFilename(rec.Manifest.TopicID), safeTakeoverFilename(rec.Manifest.CandidateID))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	rec.UpdatedAt = time.Now().UTC()
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0o600); err != nil {
		return err
	}
	cp := *rec
	s.mu.Lock()
	s.records[takeoverRecordKey(rec.Manifest.TopicID, rec.Manifest.CandidateID)] = &cp
	s.mu.Unlock()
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
