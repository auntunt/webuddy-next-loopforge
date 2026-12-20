package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRetestBecbc05f_ServerProvenanceAndCopyFixes(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "0")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())
	t.Setenv("WEBUDDY_TEAM_KB_DIR", t.TempDir())

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })

	tmp := t.TempDir()
	repoP := filepath.Join(tmp, "project-c")
	repoQ := filepath.Join(tmp, "orders-q")
	if err := os.MkdirAll(repoP, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(repoQ, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v in %s failed: %v (%s)", args, dir, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit(repoP, "init", "-b", "main")
	runGit(repoP, "config", "user.email", "qa@git.local.test")
	runGit(repoP, "config", "user.name", "QA")
	_ = os.WriteFile(filepath.Join(repoP, "rows.json"), []byte(`[{"id":"BASE"}]`), 0o644)
	runGit(repoP, "add", ".")
	runGit(repoP, "commit", "-m", "base")
	commonAnc := runGit(repoP, "rev-parse", "HEAD")

	runGit(repoP, "checkout", "-b", "monthly-export")
	_ = os.WriteFile(filepath.Join(repoP, "rows.json"), []byte(`[{"id":"A"},{"id":"C"}]`), 0o644)
	runGit(repoP, "add", ".")
	runGit(repoP, "commit", "-m", "monthly")
	monthlyHead := runGit(repoP, "rev-parse", "HEAD")

	runGit(repoP, "checkout", "main")
	runGit(repoP, "checkout", "-b", "v2-dev")
	_ = os.WriteFile(filepath.Join(repoP, "rows.json"), []byte(`[{"id":"DEV-01"}]`), 0o644)
	runGit(repoP, "add", ".")
	runGit(repoP, "commit", "-m", "dev")
	devHead := runGit(repoP, "rev-parse", "HEAD")

	_ = store.PutProject(domain.Project{ID: "proj-p", Key: "EXP", Name: "P", DefaultRepositoryID: "repo-p"})
	_ = store.PutProject(domain.Project{ID: "proj-q", Key: "OTH", Name: "Q", DefaultRepositoryID: "repo-q"})
	_ = store.PutRepository(domain.Repository{ID: "repo-p", ProjectID: "proj-p", Name: "export", LocalPath: repoP, CloneURL: "https://git.local.test/acme/export-sample.git"})
	_ = store.PutRepository(domain.Repository{ID: "repo-q", ProjectID: "proj-q", Name: "orders-q", LocalPath: repoQ, CloneURL: "https://git.local.test/acme/orders-q.git"})

	h := &collabHandlers{deps: &deps{repo: store}}
	baseCand := domain.DeliveryCandidate{
		ID:                 "dc_v1",
		VersionLabel:       "V1",
		SourceKind:         "loop_verified",
		VerificationStatus: domain.VerificationPassed,
		EvidenceComplete:   true,
		RepositoryID:       "repo-p",
		RepoOrigin:         "https://git.local.test/acme/export-sample.git",
		WorktreeID:         "wt_monthly",
		Branch:             "monthly-export",
		ExpectedBranch:     "monthly-export",
		HeadCommit:         monthlyHead,
		BaselineCommit:     monthlyHead[:8],
		AncestorCommits:    []string{monthlyHead, commonAnc},
		TargetEnv:          domain.DeliveryEnvLocalSample,
		CreatedAt:          time.Now().UTC(),
	}

	// P0-3: Case-sensitive branch check rejects monthly-export when topic requires Monthly-Export.
	if reason := h.deliveryProvenanceMismatchReason(store, domain.CollabTopic{
		ID: "ct_1", ProjectID: "proj-p", RepositoryID: "repo-p", BaseBranch: "Monthly-Export",
	}, baseCand); !strings.Contains(reason, "Monthly-Export") {
		t.Fatalf("P0-3: expected case-sensitive branch mismatch, got %q", reason)
	}

	// P0-2 & P0-5: BoundWorkspaceID mismatch or empty WorktreeID rejected; matching WorktreeID allowed.
	if reason := h.deliveryProvenanceMismatchReason(store, domain.CollabTopic{
		ID: "ct_2", ProjectID: "proj-p", RepositoryID: "repo-p", BoundWorkspaceID: "wt_dev",
	}, baseCand); !strings.Contains(reason, "wt_dev") {
		t.Fatalf("P0-5: expected boundWorkspaceId mismatch, got %q", reason)
	}
	rootCand := baseCand
	rootCand.WorktreeID = ""
	if reason := h.deliveryProvenanceMismatchReason(store, domain.CollabTopic{
		ID: "ct_2b", ProjectID: "proj-p", RepositoryID: "repo-p", BoundWorkspaceID: "wt_monthly",
	}, rootCand); !strings.Contains(reason, "wt_monthly") {
		t.Fatalf("P0-2: expected empty WorktreeID rejected when boundWorkspaceId is set, got %q", reason)
	}
	if reason := h.deliveryProvenanceMismatchReason(store, domain.CollabTopic{
		ID: "ct_2c", ProjectID: "proj-p", RepositoryID: "repo-p", BoundWorkspaceID: "wt_monthly",
	}, baseCand); reason != "" {
		t.Fatalf("P0-5 control: matching boundWorkspaceId should pass, got %q", reason)
	}

	// P0-5: HeadCommitSHA checks (diverged devHead -> reject; same monthlyHead -> pass; commonAnc -> pass).
	if reason := h.deliveryProvenanceMismatchReason(store, domain.CollabTopic{
		ID: "ct_3", ProjectID: "proj-p", RepositoryID: "repo-p", HeadCommitSHA: devHead,
	}, baseCand); !strings.Contains(reason, devHead[:8]) {
		t.Fatalf("P0-5: diverged HeadCommitSHA must reject old candidate, got %q", reason)
	}
	if reason := h.deliveryProvenanceMismatchReason(store, domain.CollabTopic{
		ID: "ct_3b", ProjectID: "proj-p", RepositoryID: "repo-p", HeadCommitSHA: monthlyHead,
	}, baseCand); reason != "" {
		t.Fatalf("P0-5 control: same HeadCommitSHA should pass, got %q", reason)
	}
	if reason := h.deliveryProvenanceMismatchReason(store, domain.CollabTopic{
		ID: "ct_3c", ProjectID: "proj-p", RepositoryID: "repo-p", HeadCommitSHA: commonAnc,
	}, baseCand); reason != "" {
		t.Fatalf("P0-5 control: ancestor HeadCommitSHA should pass, got %q", reason)
	}

	// P0-6: git:// different path rejected, git:// same path passed, cross-project local repo path rejected.
	gitWrong := baseCand
	gitWrong.RepoOrigin = "git://git.local.test/acme/other.git"
	if reason := h.deliveryProvenanceMismatchReason(store, domain.CollabTopic{
		ID: "ct_4", ProjectID: "proj-p", RepositoryID: "repo-p",
	}, gitWrong); reason == "" {
		t.Fatalf("P0-6: git:// with different path must be rejected")
	}
	gitSame := baseCand
	gitSame.RepoOrigin = "git://git.local.test/acme/export-sample.git"
	if reason := h.deliveryProvenanceMismatchReason(store, domain.CollabTopic{
		ID: "ct_4b", ProjectID: "proj-p", RepositoryID: "repo-p",
	}, gitSame); reason != "" {
		t.Fatalf("P0-6 control: git:// with same path must pass, got %q", reason)
	}
	localCross := baseCand
	localCross.RepoOrigin = repoQ
	if reason := h.deliveryProvenanceMismatchReason(store, domain.CollabTopic{
		ID: "ct_4c", ProjectID: "proj-p", RepositoryID: "repo-p",
	}, localCross); !strings.Contains(reason, "repo-q") {
		t.Fatalf("P0-6: cross-project local repo path must be rejected, got %q", reason)
	}

	// P2-1 & P2-4: Inbox returns needs_reverify (not failed/证据待补齐) for stale passed candidate,
	// and ready_for_acceptance headline does not duplicate 可验收.
	srv := NewWithNotifications(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "", notification.New(store))
	topicReady, err := store.CreateCollabTopic(domain.CollabTopic{
		ID: "ct_p24", Slug: "ct_p24", Title: "P2-4 检查", Status: "active", ProjectID: "proj-p", RepositoryID: "repo-p", CreatedBy: "alice", UpdatedBy: "alice", ContextVersion: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	rawReady, _ := json.Marshal(baseCand)
	if _, err := store.CreateCollabEntry(domain.CollabEntry{
		ID: "ce_ready", TopicID: topicReady.ID, Kind: domain.CollabEntryKindDeliveryCandidate, MetaJSON: string(rawReady),
	}); err != nil {
		t.Fatal(err)
	}
	topicStale, err := store.CreateCollabTopic(domain.CollabTopic{
		ID: "ct_p21", Slug: "ct_p21", Title: "P2-1 检查", Status: "active", ProjectID: "proj-p", RepositoryID: "repo-p", HeadCommitSHA: devHead, CreatedBy: "alice", UpdatedBy: "alice", ContextVersion: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateCollabEntry(domain.CollabEntry{
		ID: "ce_stale", TopicID: topicStale.ID, Kind: domain.CollabEntryKindDeliveryCandidate, MetaJSON: string(rawReady),
	}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest("GET", "http://127.0.0.1/api/collab/inbox?projectId=proj-p", nil)
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("inbox GET failed: %d %s", w.Code, w.Body.String())
	}
	var inbox struct {
		NeedsAction []struct {
			TopicID  string `json:"topicId"`
			Category string `json:"category"`
			Headline string `json:"headline"`
		} `json:"needsAction"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &inbox); err != nil {
		t.Fatal(err)
	}
	var foundReady, foundStale bool
	for _, it := range inbox.NeedsAction {
		if it.TopicID == topicReady.ID {
			foundReady = true
			if strings.Count(it.Headline, "可验收") != 1 {
				t.Fatalf("P2-4: expected 可验收 once in headline, got %q", it.Headline)
			}
		}
		if it.TopicID == topicStale.ID {
			foundStale = true
			if it.Category != "needs_reverify" {
				t.Fatalf("P2-1: expected stale passed candidate inbox category=needs_reverify, got %q (%q)", it.Category, it.Headline)
			}
			if strings.Contains(it.Headline, "证据待补齐") {
				t.Fatalf("P2-1: stale passed candidate must not say 证据待补齐, got %q", it.Headline)
			}
		}
	}
	if !foundReady || !foundStale {
		t.Fatalf("expected both inbox items (ready=%v stale=%v), got %+v", foundReady, foundStale, inbox.NeedsAction)
	}
}
