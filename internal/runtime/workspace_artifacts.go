package runtime

import (
	"agentflow/internal/domain"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"unicode/utf8"
)

var ErrStaleArtifactOutput = errors.New("产物仍是上一次执行留下的文件，请为本次执行重新生成")

// ArtifactOutputBaseline records the files that a rerun might inherit from
// an earlier attempt. Change time also detects writes that preserve mtime.
type ArtifactOutputBaseline map[string]os.FileInfo

func SnapshotArtifactOutputs(workspace string, paths []string) (ArtifactOutputBaseline, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	baseline := make(ArtifactOutputBaseline, len(paths))
	for _, rel := range paths {
		if !domain.SafeWorkspaceRelPath(rel) {
			return nil, fmt.Errorf("unsafe output path %q", rel)
		}
		info, err := root.Stat(rel)
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		baseline[rel] = info
	}
	return baseline, nil
}

func (b ArtifactOutputBaseline) Unchanged(rel string, info os.FileInfo) bool {
	before := b[rel]
	return before != nil && os.SameFile(before, info) && before.Size() == info.Size() &&
		before.ModTime().Equal(info.ModTime()) && artifactChangeTime(before) == artifactChangeTime(info)
}

// RemoveArtifactInputs retires handoff files in the runtime-owned input directory.
func RemoveArtifactInputs(workspace string, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	base, err := os.OpenRoot(workspace)
	if err != nil {
		return err
	}
	defer base.Close()
	for _, rel := range paths {
		if !domain.SafeWorkspaceRelPath(rel) || !strings.HasPrefix(rel, ".agentflow/inputs/") {
			return fmt.Errorf("unsafe input path %q", rel)
		}
		info, err := base.Lstat(rel)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("artifact input path is not a regular file: %s", rel)
		}
		segments := strings.Split(filepath.ToSlash(filepath.Dir(rel)), "/")
		if _, err := EnsureControlDirectory(workspace, segments[1:]...); err != nil {
			return err
		}
		if err := base.Remove(rel); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove stale input %s: %w", rel, err)
		}
	}
	return nil
}

// RestoreMissingWorkspaceArtifacts publishes complete archived files atomically.
// Link is create-only: concurrent Agent writes, files, directories and symlinks
// already at the destination always win. Neither credentials nor Git metadata
// may be supplied as archived output paths.
func RestoreMissingWorkspaceArtifacts(root string, files []domain.WorkspaceArtifactFile) ([]string, error) {
	if len(files) == 0 {
		return nil, nil
	}
	total := 0
	for _, f := range files {
		rel := filepath.Clean(filepath.FromSlash(f.Path))
		if rel == "." || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("invalid archived artifact path: %s", f.Path)
		}
		for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
			if strings.HasPrefix(part, ".") {
				return nil, fmt.Errorf("hidden archived artifact path: %s", f.Path)
			}
		}
		total += len(f.Content)
		if len(f.Content) > 1<<20 || total > WorkspaceCheckpointMaxBytes || !utf8.ValidString(f.Content) || strings.ContainsRune(f.Content, 0) || f.SHA256 == "" || WorkspaceContentSHA(f.Content) != f.SHA256 {
			return nil, fmt.Errorf("archived artifact failed validation: %s", f.Path)
		}
	}
	base, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer base.Close()
	var restored []string
	for _, f := range files {
		rel := filepath.Clean(filepath.FromSlash(f.Path))
		if _, err := base.Lstat(rel); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			return restored, err
		}
		parent := filepath.Dir(rel)
		safe := true
		for current := parent; current != "."; current = filepath.Dir(current) {
			st, err := base.Lstat(current)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return restored, err
			}
			if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
				safe = false
				break
			}
		}
		if !safe {
			continue
		}
		if err := base.MkdirAll(parent, 0755); err != nil {
			return restored, err
		}
		// Stage privately, then link without replacing the destination. os.Root
		// confines every operation even if a parent directory changes concurrently.
		temp, err := stageArchivedArtifact(base, parent, f.Content)
		if err != nil {
			return restored, err
		}
		err = base.Link(temp, rel)
		_ = base.Remove(temp)
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			return restored, err
		}
		restored = append(restored, filepath.ToSlash(rel))
	}
	return restored, nil
}

// stageArchivedArtifact writes content to a fresh private temp file under
// parent (0644 after sync) and returns its root-relative path. It retries name
// collisions up to 10 times; any write failure removes the partial temp file.
func stageArchivedArtifact(base *os.Root, parent, content string) (string, error) {
	for attempt := 0; attempt < 10; attempt++ {
		candidate := filepath.Join(parent, fmt.Sprintf(".agentflow-artifact-%d-%d", os.Getpid(), artifactTempSequence.Add(1)))
		out, err := base.OpenFile(candidate, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, err = out.WriteString(content)
		if err == nil {
			err = out.Chmod(0644)
		}
		if err == nil {
			err = out.Sync()
		}
		closeErr := out.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil {
			_ = base.Remove(candidate)
			return "", err
		}
		return candidate, nil
	}
	return "", fmt.Errorf("cannot stage archived artifact")
}

var artifactTempSequence atomic.Uint64
