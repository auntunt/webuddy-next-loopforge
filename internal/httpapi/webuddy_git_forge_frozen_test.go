package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"agentflow/internal/domain"
)

func TestFrozenPRVerification_BaseBranchHeadTreeDriftAndDuplicateGuard(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	bareDir := filepath.Join(tmp, "origin.git")
	workDir := filepath.Join(tmp, "wexam")

	runGitCmd(t, tmp, "init", "--bare", "--initial-branch=vnet", bareDir)
	runGitCmd(t, tmp, "clone", "file://"+bareDir, workDir)
	runGitCmd(t, workDir, "config", "user.email", "linxi@webuddy.local")
	runGitCmd(t, workDir, "config", "user.name", "Linxi")

	// Commit 0: baseline on registered target branch `vnet`.
	if err := os.WriteFile(filepath.Join(workDir, "grading.js"), []byte("exports.floor = 0.5;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, workDir, "add", "grading.js")
	runGitCmd(t, workDir, "commit", "-m", "baseline vnet")
	runGitCmd(t, workDir, "push", "-u", "origin", "vnet")

	// Commit 1 (V2 signed off by Yimo): checkout feature branch & record frozen commit + tree SHA.
	runGitCmd(t, workDir, "checkout", "-b", "feat/wexam-drop-guard")
	if err := os.WriteFile(filepath.Join(workDir, "grading.js"), []byte("exports.floor = (cn >= 10 ? 0.5 : 0);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, workDir, "add", "grading.js")
	runGitCmd(t, workDir, "commit", "-m", "V2 signed off fix")
	signedCommitSHA := runGitCmd(t, workDir, "rev-parse", "HEAD")
	signedTreeSHA := runGitCmd(t, workDir, "rev-parse", "HEAD^{tree}")

	// Commit 2 (UNAPPROVED local work committed AFTER signoff!): move local HEAD forward!
	if err := os.WriteFile(filepath.Join(workDir, "experimental.js"), []byte("// UNAPPROVED AFTER SIGNOFF\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, workDir, "add", "experimental.js")
	runGitCmd(t, workDir, "commit", "-m", "unapproved post-signoff local commit")
	laterLocalHEAD := runGitCmd(t, workDir, "rev-parse", "HEAD")
	if laterLocalHEAD == signedCommitSHA {
		t.Fatal("expected local HEAD to move past signedCommitSHA")
	}

	// Mock Gitea/GitHub forge server tracking how many times POST /pulls is invoked.
	var mu sync.Mutex
	prCreateCount := 0
	var createdBase, createdHeadRef string
	forgeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/cloudwave/wexam/pulls":
			if prCreateCount == 0 {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			// Return actual pushed remote SHA from bare repo!
			remoteHead := runGitCmd(t, bareDir, "rev-parse", "refs/heads/"+createdHeadRef)
			_, _ = w.Write([]byte(fmt.Sprintf(`[{"number":42,"html_url":"http://%s/cloudwave/wexam/pulls/42","state":"open","head":{"ref":%q,"sha":%q},"base":{"ref":%q}}]`, r.Host, createdHeadRef, remoteHead, createdBase)))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/cloudwave/wexam/pulls":
			var in map[string]string
			_ = json.NewDecoder(r.Body).Decode(&in)
			prCreateCount++
			createdBase = in["base"]
			createdHeadRef = in["head"]
			remoteHead := runGitCmd(t, bareDir, "rev-parse", "refs/heads/"+createdHeadRef)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(fmt.Sprintf(`{"number":42,"html_url":"http://%s/cloudwave/wexam/pulls/42","head":{"ref":%q,"sha":%q},"base":{"ref":%q}}`, r.Host, createdHeadRef, remoteHead, createdBase)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer forgeSrv.Close()

	u, _ := url.Parse(forgeSrv.URL)
	fr := &gitForgeRepo{
		Provider: "gitea",
		Origin:   forgeSrv.URL,
		Host:     u.Host,
		Owner:    "cloudwave",
		Repo:     "wexam",
		FullPath: "cloudwave/wexam",
		CloneURL: "file://" + bareDir,
	}

	// 1. Negative Control: Wrong base branch (`main` instead of registered `vnet`) MUST be rejected!
	_, err := VerifyOrCreateFrozenPR(ctx, FrozenPRVerifyRequest{
		CandidateID:            "cand-v2",
		RegisteredTargetBranch: "vnet",
		RequestedBaseBranch:    "main",
		SourceBranch:           "feat/wexam-drop-guard",
		SignoffFrozenCommitSHA: signedCommitSHA,
		SignoffFrozenTreeSHA:   signedTreeSHA,
		SignedOff:              true,
		RepoPath:               workDir,
		CreateRemotePR:         true,
		ForgeRepo:              fr,
		GitToken:               "test-pat",
	})
	if err == nil || !strings.Contains(err.Error(), "vnet") {
		t.Fatalf("expected base branch mismatch error referencing vnet, got %v", err)
	}
	if prCreateCount != 0 {
		t.Fatalf("rejected base branch must create 0 PRs, got %d", prCreateCount)
	}

	// 2. Negative Control: Observed PR pointing to newer local HEAD (drift after signoff!) MUST be rejected!
	_, err = VerifyOrCreateFrozenPR(ctx, FrozenPRVerifyRequest{
		CandidateID:            "cand-v2",
		RegisteredTargetBranch: "vnet",
		SignoffFrozenCommitSHA: signedCommitSHA,
		SignoffFrozenTreeSHA:   signedTreeSHA,
		SignedOff:              true,
		RepoPath:               workDir,
		ObservedPRURL:          "https://github.com/cloudwaveai/wexam/pull/99",
		ObservedPRBaseBranch:   "vnet",
		ObservedPRHeadSHA:      laterLocalHEAD,
	})
	if err == nil || !strings.Contains(err.Error(), "head SHA") {
		t.Fatalf("expected PR head SHA drift rejection, got %v", err)
	}

	// 3. Positive Control: Even though local HEAD moved to Commit 2 (laterLocalHEAD),
	//    VerifyOrCreateFrozenPR pushes ONLY signedCommitSHA to origin and verifies base==vnet, head==signedCommitSHA, tree==signedTreeSHA!
	st1, err := VerifyOrCreateFrozenPR(ctx, FrozenPRVerifyRequest{
		CandidateID:            "cand-v2",
		TopicID:                "topic-wexam",
		ProjectID:              "proj-wexam",
		RegisteredTargetBranch: "vnet",
		SourceBranch:           "feat/wexam-drop-guard",
		SignoffFrozenCommitSHA: signedCommitSHA,
		SignoffFrozenTreeSHA:   signedTreeSHA,
		SignedOff:              true,
		SignedOffAt:            "2026-12-23T10:00:00Z",
		RepoPath:               workDir,
		Title:                  "fix(exam): block drag-drop & enforce 10-hanzi floor",
		CreateRemotePR:         true,
		ForgeRepo:              fr,
		GitToken:               "test-pat",
	})
	if err != nil {
		t.Fatalf("VerifyOrCreateFrozenPR positive failed: %v", err)
	}
	if !st1.Verified || !st1.RemoteStepVerified || st1.PRBaseBranch != "vnet" || st1.PRHeadSHA != signedCommitSHA || st1.PRTreeSHA != signedTreeSHA {
		t.Fatalf("unexpected verified PR status: %+v", st1)
	}
	if st1.CurrentStage != domain.DeliveryProgressPROpened || st1.CurrentStageLabel != "已提 PR" {
		t.Fatalf("expected 已提 PR stage, got %s (%s)", st1.CurrentStage, st1.CurrentStageLabel)
	}
	// Confirm remote branch on bareDir points strictly to signedCommitSHA (NOT laterLocalHEAD!).
	remoteBranchSHA := runGitCmd(t, bareDir, "rev-parse", "refs/heads/feat/wexam-drop-guard")
	if remoteBranchSHA != signedCommitSHA {
		t.Fatalf("remote PR branch MUST point to signedCommitSHA (%s), NOT later local HEAD (%s); got %s", signedCommitSHA, laterLocalHEAD, remoteBranchSHA)
	}
	if prCreateCount != 1 {
		t.Fatalf("expected exactly 1 PR created, got %d", prCreateCount)
	}

	// 4. Duplicate PR prevention: calling again (both with ExistingStatus AND against live forge) MUST NOT create a 2nd PR!
	stDup1, err := VerifyOrCreateFrozenPR(ctx, FrozenPRVerifyRequest{
		CandidateID:            "cand-v2",
		RegisteredTargetBranch: "vnet",
		SourceBranch:           "feat/wexam-drop-guard",
		SignoffFrozenCommitSHA: signedCommitSHA,
		SignoffFrozenTreeSHA:   signedTreeSHA,
		SignedOff:              true,
		RepoPath:               workDir,
		CreateRemotePR:         true,
		ForgeRepo:              fr,
		GitToken:               "test-pat",
		ExistingStatus:         &st1,
	})
	if err != nil || !stDup1.DuplicateBlocked || prCreateCount != 1 {
		t.Fatalf("duplicate PR must be blocked via ExistingStatus: err=%v dup=%v creates=%d", err, stDup1.DuplicateBlocked, prCreateCount)
	}
	stDup2, err := VerifyOrCreateFrozenPR(ctx, FrozenPRVerifyRequest{
		CandidateID:            "cand-v2",
		RegisteredTargetBranch: "vnet",
		SourceBranch:           "feat/wexam-drop-guard",
		SignoffFrozenCommitSHA: signedCommitSHA,
		SignoffFrozenTreeSHA:   signedTreeSHA,
		SignedOff:              true,
		RepoPath:               workDir,
		CreateRemotePR:         true,
		ForgeRepo:              fr,
		GitToken:               "test-pat",
	})
	if err != nil || !stDup2.DuplicateBlocked || prCreateCount != 1 {
		t.Fatalf("duplicate PR must also be blocked via live forge lookup: err=%v dup=%v creates=%d", err, stDup2.DuplicateBlocked, prCreateCount)
	}

	// 5. Authentic delivery progress: 已签收 -> 已提 PR -> 已合入 -> 已上线.
	stMerged, err := VerifyOrCreateFrozenPR(ctx, FrozenPRVerifyRequest{
		CandidateID:            "cand-v2",
		RegisteredTargetBranch: "vnet",
		SignoffFrozenCommitSHA: signedCommitSHA,
		SignoffFrozenTreeSHA:   signedTreeSHA,
		SignedOff:              true,
		ExistingStatus:         &st1,
		MarkMerged:             true,
	})
	if err != nil || stMerged.CurrentStage != domain.DeliveryProgressMerged || stMerged.CurrentStageLabel != "已合入" {
		t.Fatalf("expected 已合入 stage, got %+v err=%v", stMerged, err)
	}
	stDeployed, err := VerifyOrCreateFrozenPR(ctx, FrozenPRVerifyRequest{
		CandidateID:            "cand-v2",
		RegisteredTargetBranch: "vnet",
		SignoffFrozenCommitSHA: signedCommitSHA,
		SignoffFrozenTreeSHA:   signedTreeSHA,
		SignedOff:              true,
		ExistingStatus:         &stMerged,
		MarkMerged:             true,
		MarkDeployed:           true,
		DeployedDetail:         "vnet-prod-release-20261223",
	})
	if err != nil || stDeployed.CurrentStage != domain.DeliveryProgressDeployed || stDeployed.CurrentStageLabel != "已上线" {
		t.Fatalf("expected 已上线 stage, got %+v err=%v", stDeployed, err)
	}
	if len(stDeployed.Steps) != 4 || stDeployed.Steps[0].Label != "已签收" || stDeployed.Steps[1].Label != "已提 PR" || stDeployed.Steps[2].Label != "已合入" || stDeployed.Steps[3].Label != "已上线" {
		t.Fatalf("unexpected 4-step progress labels: %+v", stDeployed.Steps)
	}

	// 6. Local-only verification mode (when remote PR auth is absent): verifies frozen SHA locally & honestly marks RemoteStepVerified=false.
	stLocal, err := VerifyOrCreateFrozenPR(ctx, FrozenPRVerifyRequest{
		CandidateID:            "cand-v2-local",
		RegisteredTargetBranch: "vnet",
		SignoffFrozenCommitSHA: signedCommitSHA,
		SignoffFrozenTreeSHA:   signedTreeSHA,
		SignedOff:              true,
		RepoPath:               workDir,
		CreateRemotePR:         false,
	})
	if err != nil || !stLocal.LocalVerified || stLocal.RemoteStepVerified || stLocal.CurrentStageLabel != "已签收" {
		t.Fatalf("expected local-only verification with RemoteStepVerified=false & stage 已签收, got %+v err=%v", stLocal, err)
	}
}
