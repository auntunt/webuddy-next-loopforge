package engine

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"
)

var (
	errOutputNotRegular = errors.New("is not a regular file")
	errOutputTooLarge   = errors.New("exceeds artifact size limit")
)

// nodeOutputs is where the engine reads what a node produced: the
// control-plane sandbox workspace, or what the execution machine reported.
// Paths are workspace-relative and slash-separated.
type nodeOutputs interface {
	readFile(rel string) ([]byte, error)
	repositoryPatch(dir string) ([]byte, error)
}

type workspaceOutputs struct {
	root     string
	baseline runtime.ArtifactOutputBaseline
}

func newWorkspaceOutputs(root string) workspaceOutputs {
	return workspaceOutputs{root: root}
}

func (w workspaceOutputs) readFile(rel string) ([]byte, error) {
	full := filepath.Join(w.root, filepath.FromSlash(rel))
	info, err := os.Stat(full)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errOutputNotRegular
	}
	if info.Size() > maxArtifactBytes {
		return nil, errOutputTooLarge
	}
	if w.baseline[rel] != nil && w.baseline.Unchanged(rel, info) {
		return nil, runtime.ErrStaleArtifactOutput
	}
	return os.ReadFile(full)
}

func (w workspaceOutputs) repositoryPatch(dir string) ([]byte, error) {
	return collectRepositoryPatch(repositoryWorkspacePath(w.root, domain.RepositoryContext{WorkspaceDir: dir}))
}

func recoverNodeOutputs(outputs nodeOutputs, workspace, hostLocalPath string, node domain.WorkflowNode) []string {
	switch out := outputs.(type) {
	case *reportedOutputs:
		return out.takeRecovered()
	case workspaceOutputs:
		if len(out.baseline) != 0 {
			// A same-named file elsewhere in the shared workspace has no
			// evidence that it was written for this replay.
			return nil
		}
	}
	return recoverMisplacedArtifacts(workspace, hostLocalPath, node)
}

// reportedOutputs holds what the execution machine reported for the current
// invocation of one node. It replaces the control-plane copy of the
// workspace for artifact validation, registration, and the gate result.
type reportedOutputs struct {
	inputs          []domain.RunnerInputFile
	staleInputs     []string
	previousOutputs map[string]map[string]bool
	freshOutputs    map[string]string

	mu        sync.Mutex
	files     map[string]string
	tooLarge  map[string]bool
	errors    map[string]string
	patches   map[string]string
	recovered []string
}

func newReportedOutputs(inputs []domain.RunnerInputFile) *reportedOutputs {
	r := &reportedOutputs{inputs: inputs, freshOutputs: map[string]string{}}
	r.reset()
	return r
}

// reset forgets the previous invocation; the runner reports the full current
// state of the workspace every time.
func (r *reportedOutputs) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.files = map[string]string{}
	r.tooLarge = map[string]bool{}
	r.errors = map[string]string{}
	r.patches = map[string]string{}
	r.recovered = nil
}

// absorb merges one task report. Script nodes dispatch one task per
// repository target, so reports of the same invocation accumulate.
func (r *reportedOutputs) absorb(outputs *domain.RunnerTaskOutputs) {
	if outputs == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	fresh := make(map[string]bool, len(outputs.FreshOutputFiles))
	for _, rel := range outputs.FreshOutputFiles {
		fresh[rel] = true
	}
	for rel, content := range outputs.Files {
		r.clearFile(rel)
		if r.outputIsStale(rel, runtime.WorkspaceContentSHA(content), fresh[rel]) {
			r.errors[rel] = runtime.ErrStaleArtifactOutput.Error()
		} else {
			r.files[rel] = content
		}
	}
	for rel, message := range outputs.FileErrors {
		r.clearFile(rel)
		r.errors[rel] = message
	}
	for _, rel := range outputs.TooLarge {
		r.clearFile(rel)
		r.tooLarge[rel] = true
	}
	for dir, patch := range outputs.Patches {
		r.patches[dir] = patch
	}
	r.recovered = append(r.recovered, outputs.Recovered...)
}

// Older runners do not report file identity. An unchanged digest from a
// previous attempt is insufficient evidence that they produced a new output.
func (r *reportedOutputs) outputIsStale(rel, digest string, fresh bool) bool {
	if fresh {
		r.freshOutputs[rel] = digest
		return false
	}
	return r.previousOutputs[rel][digest] && r.freshOutputs[rel] != digest
}

func (r *reportedOutputs) requireFreshOutputs(inv *domain.RunnerInvocation) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rel := range inv.OutputFiles {
		if _, tracked := r.previousOutputs[rel]; !tracked {
			continue
		}
		inv.FreshOutputFiles = append(inv.FreshOutputFiles, rel)
		if digest := r.freshOutputs[rel]; digest != "" {
			if inv.RetainedOutputSHA256 == nil {
				inv.RetainedOutputSHA256 = map[string]string{}
			}
			inv.RetainedOutputSHA256[rel] = digest
		}
	}
}

func (r *reportedOutputs) clearFile(rel string) {
	delete(r.files, rel)
	delete(r.tooLarge, rel)
	delete(r.errors, rel)
}

func (r *reportedOutputs) takeRecovered() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.recovered
	r.recovered = nil
	return out
}

func (r *reportedOutputs) readFile(rel string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if message := r.errors[rel]; message != "" {
		return nil, errors.New(message)
	}
	if r.tooLarge[rel] {
		return nil, errOutputTooLarge
	}
	content, ok := r.files[rel]
	if !ok {
		return nil, &fs.PathError{Op: "read", Path: rel, Err: fs.ErrNotExist}
	}
	return []byte(content), nil
}

func (r *reportedOutputs) repositoryPatch(dir string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if patch := r.patches[dir]; patch != "" {
		return []byte(patch), nil
	}
	return nil, nil
}

// artifactRelPath is the workspace-relative path of a contract output for
// one repository target ("" is the workspace root). ok is false for paths
// that escape the target.
func artifactRelPath(repositoryDir, contractPath string) (string, bool) {
	clean := path.Clean(filepath.ToSlash(strings.TrimSpace(contractPath)))
	if clean == "." || clean == ".." || path.IsAbs(clean) || strings.HasPrefix(clean, "../") {
		return "", false
	}
	if dir := strings.Trim(filepath.ToSlash(strings.TrimSpace(repositoryDir)), "/"); dir != "" {
		return path.Join(dir, clean), true
	}
	return clean, true
}

// artifactOutputFiles lists every workspace-relative path the node's
// contracts resolve to, using the same targets as artifact validation.
func artifactOutputFiles(run domain.Run, node domain.WorkflowNode) []string {
	targets := []domain.RepositoryContext{{}}
	if normalizeExecutionScope(node.ExecutionScope) == domain.ExecutionScopeRepositories {
		targets = run.RepositoryContexts()
	}
	var out []string
	for _, rc := range targets {
		for _, contract := range node.ArtifactOutputs {
			if rel, ok := artifactRelPath(rc.WorkspaceDir, contract.Path); ok {
				out = append(out, rel)
			}
		}
	}
	return out
}

func trackReplayedOutputs(outputs nodeOutputs, run domain.Run, node domain.WorkflowNode) (nodeOutputs, error) {
	nr := run.Nodes[node.ID]
	if nr == nil || nr.Attempt < 2 || len(node.ArtifactOutputs) == 0 {
		return outputs, nil
	}
	// A cancelled execution can leave an output on disk without archiving it.
	paths := artifactOutputFiles(run, node)
	switch out := outputs.(type) {
	case workspaceOutputs:
		baseline, err := runtime.SnapshotArtifactOutputs(out.root, paths)
		out.baseline = baseline
		return out, err
	case *reportedOutputs:
		out.previousOutputs = make(map[string]map[string]bool, len(paths))
		for _, path := range paths {
			out.previousOutputs[path] = make(map[string]bool)
		}
		for _, artifact := range run.Artifacts {
			if artifact.NodeID != node.ID || artifact.Attempt >= nr.Attempt || artifact.Name == "repository-patch" {
				continue
			}
			rel, ok := artifactRelPath(artifact.RepositoryDir, artifact.Path)
			if digests := out.previousOutputs[rel]; ok && digests != nil {
				digest := artifact.SHA256
				if digest == "" {
					digest = runtime.WorkspaceContentSHA(artifact.Content)
				}
				digests[digest] = true
			}
		}
	}
	return outputs, nil
}

// runnerArtifactInputs is materializeInputs for an execution machine: the
// same selection and prompt manifest, returned as files for the runner to
// write instead of being written into a control-plane workspace. Repository
// patches are never applied; the runner's checkout is the source of truth.
func runnerArtifactInputs(wf domain.WorkflowDefinition, node domain.WorkflowNode, run domain.Run) (string, []domain.RunnerInputFile, []string) {
	sources, selected, stale := selectArtifactInputs(wf, node, run)
	var manifest strings.Builder
	var files []domain.RunnerInputFile
	for _, artifact := range selected {
		if artifact.Name == "repository-patch" {
			if !sources[artifact.NodeID] {
				continue
			}
			manifest.WriteString("## " + artifact.NodeID + " / repository-patch (" + artifact.RepositoryDir + ")\n\nNo full diff is stored. The run workspace is the source of truth.\n\n" + repositoryPatchSummary(artifact) + "\n\n")
			continue
		}
		rel := artifactInputRelPath(run, artifact)
		files = append(files, domain.RunnerInputFile{Path: rel, Content: artifact.Content})
		writeInputManifestEntry(&manifest, artifact, rel)
	}
	handoffManifest, handoffFiles := sopHandoffInputs(run)
	manifest.WriteString(handoffManifest)
	files = append(files, handoffFiles...)
	return strings.TrimSpace(manifest.String()), files, stale
}
