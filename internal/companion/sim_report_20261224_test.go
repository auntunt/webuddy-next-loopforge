package companion

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestSim20261224_WB01_LocalOnlyExcludedAndTeamWorktreeBoundResolves(t *testing.T) {
	home := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", home)
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	repoWexam := filepath.Join(t.TempDir(), "wexam-repo")
	initTestBranchRepo(t, repoWexam, "https://git.local.test/acme/wexam.git")
	repoOther := filepath.Join(t.TempDir(), "other-repo")
	initTestBranchRepo(t, repoOther, "https://git.local.test/acme/other.git")

	var serverRepos []RepoItem
	var topicRepoID string
	var topicBoundWT string

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/repositories":
			_ = json.NewEncoder(w).Encode(serverRepos)
		case "/api/collab/topics/ct_wb01":
			_ = json.NewEncoder(w).Encode(CollabTopicDetail{
				Topic: domain.CollabTopic{
					ID:               "ct_wb01",
					Title:            "WB-01 派发路由测试",
					ProjectID:        "proj-wexam",
					RepositoryID:     topicRepoID,
					BoundWorkspaceID: topicBoundWT,
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	cfg := DefaultConfig()
	cfg.ServerURL = ts.URL
	cfg.APIToken = "tok-wb01"
	cfg.WorktreeRoot = filepath.Join(home, "worktrees")
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}

	// Control: with zero worktrees and zero repo mapping, core missing-path error has no pure-local suffix.
	serverRepos = []RepoItem{}
	if _, err := svc.resolveLoop(context.Background(), "ct_wb01", loopRequest{
		ProjectID:  "proj-wexam",
		Tool:       "codex",
		GoalPrompt: "verify",
	}); err == nil {
		t.Fatal("expected error when no workspace exists")
	} else if !strings.Contains(err.Error(), "缺少本机工作区路径，请指定 workspacePath、有效 worktreeId 或配置项目仓库路径") {
		t.Fatalf("expected core missing-path phrase, got: %v", err)
	} else if strings.Contains(err.Error(), "检测到本机仅有纯本地工作区") {
		t.Fatalf("did not expect pure-local guidance when no localOnly worktree exists, got: %v", err)
	}

	// Create a pure-local worktree on the same repo -> MUST remain strictly excluded from team resolveLoop.
	localWT, err := svc.Worktrees.EnsureWorktree(context.Background(), EnsureWorktreeRequest{
		RepoPath:   repoWexam,
		Branch:     "local-scratch",
		BaseBranch: "main",
		LocalOnly:  true,
		Title:      "纯本地草稿",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Case A (no registered repo on server): keeps core error phrase AND appends pure-local guidance.
	if _, err := svc.resolveLoop(context.Background(), "ct_wb01", loopRequest{
		ProjectID:  "proj-wexam",
		Tool:       "codex",
		GoalPrompt: "verify",
	}); err == nil {
		t.Fatal("expected pure-local worktree to be excluded from team resolveLoop")
	} else {
		msg := err.Error()
		if !strings.Contains(msg, "缺少本机工作区路径，请指定 workspacePath、有效 worktreeId 或配置项目仓库路径") {
			t.Fatalf("core phrase missing: %s", msg)
		}
		if !strings.Contains(msg, "检测到本机仅有纯本地工作区，团队派发不会自动写入纯本地工作区；请为该项目关联本机仓库目录或新建关联项目的团队工作区") {
			t.Fatalf("expected pure-local guidance in error, got: %s", msg)
		}
	}

	// Case B (explicitly passing pure-local worktreeId): MUST still reject.
	if _, err := svc.resolveLoop(context.Background(), "ct_wb01", loopRequest{
		ProjectID:  "proj-wexam",
		WorktreeID: localWT.ID,
		Tool:       "codex",
		GoalPrompt: "verify",
	}); err == nil || !strings.Contains(err.Error(), "纯本地工作区") {
		t.Fatalf("expected explicit localOnly worktreeId rejection, got: %v", err)
	}

	// Case C: create another project's team worktree AND a wexam team-bound worktree.
	// Dispatching with wexam's team worktreeId MUST resolve cleanly to that exact path without touching other project.
	otherWT, err := svc.Worktrees.EnsureWorktree(context.Background(), EnsureWorktreeRequest{
		ProjectID:  "proj-other",
		RepoID:     "repo-other",
		RepoPath:   repoOther,
		Branch:     "monthly-export",
		BaseBranch: "main",
		Title:      "其他项目",
	})
	if err != nil {
		t.Fatal(err)
	}
	teamWT, err := svc.Worktrees.EnsureWorktree(context.Background(), EnsureWorktreeRequest{
		ProjectID:  "proj-wexam",
		RepoID:     "repo-wexam",
		RepoPath:   repoWexam,
		Branch:     "monthly-export",
		BaseBranch: "main",
		Title:      "WExam 团队工作区",
	})
	if err != nil {
		t.Fatal(err)
	}
	if teamWT.LocalOnly {
		t.Fatalf("expected team worktree to have LocalOnly=false")
	}

	serverRepos = []RepoItem{
		{ID: "repo-wexam", ProjectID: "proj-wexam", Name: "wexam", CloneURL: "https://git.local.test/acme/wexam.git"},
		{ID: "repo-other", ProjectID: "proj-other", Name: "other", CloneURL: "https://git.local.test/acme/other.git"},
	}
	topicRepoID = "repo-wexam"
	topicBoundWT = teamWT.ID

	resolved, err := svc.resolveLoop(context.Background(), "ct_wb01", loopRequest{
		ProjectID:    "proj-wexam",
		RepositoryID: "repo-wexam",
		WorktreeID:   teamWT.ID,
		Tool:         "codex",
		GoalPrompt:   "verify",
	})
	if err != nil {
		t.Fatalf("expected team-bound worktree to resolve cleanly, got: %v", err)
	}
	if canonicalPath(resolved.WorkspacePath) != canonicalPath(teamWT.Path) || resolved.WorktreeID != teamWT.ID {
		t.Fatalf("expected exact team worktree %s (%s), got %s (%s)", teamWT.ID, teamWT.Path, resolved.WorktreeID, resolved.WorkspacePath)
	}
	if canonicalPath(resolved.WorkspacePath) == canonicalPath(localWT.Path) || canonicalPath(resolved.WorkspacePath) == canonicalPath(otherWT.Path) {
		t.Fatalf("team dispatch leaked into wrong workspace: %s", resolved.WorkspacePath)
	}
}

func TestSim20261224_WB03_LocalOnlyKBIsolationAndMaterializeGuard(t *testing.T) {
	home := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", home)
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	now := time.Now().UTC().Format(time.RFC3339Nano)
	central := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/webuddy/kb/shared":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"items": []SharedKBItem{
					{
						ID:              "skb-intel-1",
						Title:           "情报系统规范",
						Content:         "INTEL-SHARED-SECRET-01",
						SourceType:      "collab_rule",
						SourceProjectID: "intel-system",
						Scope:           "project",
						ApprovalStatus:  "approved",
						VerifiedByHuman: true,
						Version:         1,
						UpdatedAt:       now,
					},
					{
						ID:              "skb-org-1",
						Title:           "全团队通用规范",
						Content:         "ORG-SHARED-RULE-01",
						SourceType:      "collab_rule",
						Scope:           "org",
						ApprovalStatus:  "approved",
						VerifiedByHuman: true,
						Version:         1,
						UpdatedAt:       now,
					},
				},
			})
		case "/api/projects/intel-system/knowledge":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"items": []SharedKBItem{
					{
						ID:              "pkb-intel-1",
						Title:           "情报项目专属",
						Content:         "INTEL-PROJ-SECRET-02",
						SourceType:      "project",
						SourceProjectID: "intel-system",
						Scope:           "project",
						ApprovalStatus:  "approved",
						VerifiedByHuman: true,
						Version:         1,
						UpdatedAt:       now,
					},
				},
			})
		case "/api/rules":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"rules": []RuleItem{
					{
						ID:        "rule-team-1",
						ProjectID: "intel-system",
						Name:      "团队规则",
						Content:   "TEAM-RULE-SECRET-03",
						Scope:     "project",
						Enabled:   true,
					},
					{
						ID:      "rule-org-1",
						Name:    "全局团队规则",
						Content: "ORG-RULE-SECRET-04",
						Scope:   "org",
						Enabled: true,
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer central.Close()

	cfg := DefaultConfig()
	cfg.ServerURL = central.URL
	cfg.APIToken = "tok-wb03"
	cfg.WorktreeRoot = filepath.Join(home, "worktrees")
	cfg.GitKBLocalPath = filepath.Join(home, "team-kb")
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.PTYs.CloseAll()

	// Seed local GitKB (both org and project-scoped) + local approved taste.
	store := GitKBStore{cfg: svc.Config()}
	if _, err := store.Publish(t.Context(), GitKBPublishRequest{
		Title:     "GitKB Org Rule",
		Category:  "rules",
		Content:   "GIT-KB-ORG-BODY",
		Scope:     "org",
		ProjectID: "",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Publish(t.Context(), GitKBPublishRequest{
		Title:     "GitKB Intel Rule",
		Category:  "rules",
		Content:   "GIT-KB-INTEL-BODY",
		Scope:     "project",
		ProjectID: "intel-system",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := UpsertTasteAtom(TasteAtom{
		ID:         "taste-local-1",
		Dimension:  "coding_taste",
		SourceTool: "manual",
		Status:     "approved",
		Title:      "个人本地品味",
		Rule:       "LOCAL-TASTE-ONLY-01",
	}); err != nil {
		t.Fatal(err)
	}

	repoDir := initTempGitRepo(t)
	localWT, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		RepoPath:   repoDir,
		Branch:     "wb03-local-only",
		BaseBranch: "main",
		LocalOnly:  true,
		Title:      "纯本地工作区",
	})
	if err != nil {
		t.Fatal(err)
	}
	wexamWT, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		RepoPath:   repoDir,
		Branch:     "wb03-wexam",
		BaseBranch: "main",
		ProjectID:  "wexam",
		Title:      "WExam 团队工作区",
	})
	if err != nil {
		t.Fatal(err)
	}

	h := NewServer(svc)

	// 1. GET /api/kb?worktreeId=<localOnlyWt> (with or without projectId) returns ONLY taste snippets.
	for _, urlPath := range []string{
		"/api/kb?worktreeId=" + localWT.ID,
		"/api/kb?projectId=intel-system&worktreeId=" + localWT.ID,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, urlPath, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", urlPath, rec.Code, rec.Body.String())
		}
		var kbResp struct {
			Snippets []ContextSnippet `json:"snippets"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &kbResp); err != nil {
			t.Fatal(err)
		}
		if len(kbResp.Snippets) != 1 || kbResp.Snippets[0].Source != "taste" || kbResp.Snippets[0].ID != "taste-local-1" {
			t.Fatalf("GET %s leaked non-taste snippets into localOnly worktree: %+v", urlPath, kbResp.Snippets)
		}
	}

	postMat := func(req MaterializeContextRequest) (int, map[string]any) {
		raw, _ := json.Marshal(req)
		rec := httptest.NewRecorder()
		httpReq := httptest.NewRequest(http.MethodPost, "/api/context/materialize", bytes.NewReader(raw))
		httpReq.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, httpReq)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	tasteSnip := ContextSnippet{
		ID:      "taste-local-1",
		Source:  "taste",
		Title:   "个人本地品味",
		Content: "LOCAL-TASTE-ONLY-01",
	}

	// 2. POST /api/context/materialize rejects localOnly worktree with projectId="intel-system" (both verifyCatalog=false and true).
	for _, verify := range []bool{false, true} {
		code, out := postMat(MaterializeContextRequest{
			WorktreeID:    localWT.ID,
			ProjectID:     "intel-system",
			VerifyCatalog: verify,
			Snippets:      []ContextSnippet{tasteSnip},
		})
		if code != http.StatusConflict || out["code"] != "worktree_project_mismatch" || out["fileModified"] != false {
			t.Fatalf("verify=%v: expected 409 worktree_project_mismatch for localOnly + projectId, got code=%d out=%+v", verify, code, out)
		}
	}

	// 3. Rejects cross-project SourceProjectID snippet on localOnly worktree even when req.ProjectID == "".
	code, out := postMat(MaterializeContextRequest{
		WorktreeID: localWT.ID,
		Snippets: []ContextSnippet{{
			ID:              "skb-intel-1",
			Source:          "shared_kb",
			Title:           "情报系统规范",
			Content:         "INTEL-SHARED-SECRET-01",
			Scope:           "project",
			SourceProjectID: "intel-system",
		}},
	})
	if code != http.StatusConflict || out["code"] != "worktree_project_mismatch" {
		t.Fatalf("expected 409 worktree_project_mismatch for SourceProjectID snippet on localOnly, got code=%d out=%+v", code, out)
	}

	// 4. Rejects cross-project SourceProjectID snippet on team worktree (wexam <- intel-system) even when verifyCatalog=false.
	code, out = postMat(MaterializeContextRequest{
		WorktreeID: wexamWT.ID,
		ProjectID:  "wexam",
		Snippets: []ContextSnippet{{
			ID:              "skb-intel-1",
			Source:          "shared_kb",
			Title:           "情报系统规范",
			Content:         "INTEL-SHARED-SECRET-01",
			Scope:           "project",
			SourceProjectID: "intel-system",
		}},
	})
	if code != http.StatusConflict || out["code"] != "worktree_project_mismatch" {
		t.Fatalf("expected 409 worktree_project_mismatch for cross-project snippet on wexam, got code=%d out=%+v", code, out)
	}
	if _, err := os.Stat(filepath.Join(localWT.Path, contextDirName, contextFileName)); !os.IsNotExist(err) {
		t.Fatalf("localOnly context.md should not have been created on rejected requests")
	}

	// 5. Control: localOnly worktree accepts pure local taste snippet with empty projectId.
	code, out = postMat(MaterializeContextRequest{
		WorktreeID:    localWT.ID,
		VerifyCatalog: true,
		Snippets:      []ContextSnippet{tasteSnip},
	})
	if code != http.StatusOK {
		t.Fatalf("control: expected localOnly worktree to accept local taste snippet, got code=%d out=%+v", code, out)
	}
}

func TestSim20261224_WB04_GitKBProjectScopeAndNonDestructivePublish(t *testing.T) {
	home := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", home)
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	central := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/webuddy/kb/shared", "/api/projects/intel-system/knowledge", "/api/projects/wexam/knowledge":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "items": []SharedKBItem{}})
		case "/api/rules":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "rules": []RuleItem{}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer central.Close()

	cfg := DefaultConfig()
	cfg.ServerURL = central.URL
	cfg.APIToken = "tok-wb04"
	cfg.WorktreeRoot = filepath.Join(home, "worktrees")
	cfg.GitKBLocalPath = filepath.Join(home, "team-kb")
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.PTYs.CloseAll()

	repoDir := initTempGitRepo(t)
	wtIntel, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		RepoPath:   repoDir,
		Branch:     "wb04-intel",
		BaseBranch: "main",
		ProjectID:  "intel-system",
		Title:      "Intel WT",
	})
	if err != nil {
		t.Fatal(err)
	}
	wtWexam, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		RepoPath:   repoDir,
		Branch:     "wb04-wexam",
		BaseBranch: "main",
		ProjectID:  "wexam",
		Title:      "WExam WT",
	})
	if err != nil {
		t.Fatal(err)
	}
	wtLocal, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		RepoPath:   repoDir,
		Branch:     "wb04-local",
		BaseBranch: "main",
		LocalOnly:  true,
		Title:      "Pure Local WT",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Sentinel AGENTS.md and .webuddy/context.md in worktrees to ensure Publish NEVER mutates them.
	intelAgents := filepath.Join(wtIntel.Path, "AGENTS.md")
	if err := os.WriteFile(intelAgents, []byte("SENTINEL-AGENTS-INTEL\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wexamCtx := filepath.Join(wtWexam.Path, contextDirName, contextFileName)
	if err := os.MkdirAll(filepath.Dir(wexamCtx), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wexamCtx, []byte("SENTINEL-CONTEXT-WEXAM\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	store := GitKBStore{cfg: svc.Config()}

	// Legacy unscoped file (no projectId, no scope) remains visible to team projects, excluded from localOnly.
	writeKBTestFile(t, cfg.GitKBLocalPath, "legacy/common.md", "---\ntitle: Legacy Org Rule\ncategory: legacy\n---\nLEGACY-BODY\n")

	// Validation: scope="project" without projectId is rejected.
	if _, err := store.Publish(t.Context(), GitKBPublishRequest{
		Title:   "Bad Project Rule",
		Content: "Missing projectId",
		Scope:   "project",
	}); err == nil {
		t.Fatal("expected error when publishing scope=project without projectId")
	}

	// Publish project-scoped rule via HTTP endpoint to exercise full JSON contract.
	h := NewServer(svc)
	pubBody, _ := json.Marshal(GitKBPublishRequest{
		Title:     "情报系统采集规范",
		Category:  "rules",
		Content:   "INTEL-ONLY-GITKB-RULE",
		ProjectID: "intel-system",
		Scope:     "project",
	})
	recPub := httptest.NewRecorder()
	reqPub := httptest.NewRequest(http.MethodPost, "/api/kb/git/publish", bytes.NewReader(pubBody))
	reqPub.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(recPub, reqPub)
	if recPub.Code != http.StatusOK {
		t.Fatalf("POST /api/kb/git/publish status=%d body=%s", recPub.Code, recPub.Body.String())
	}
	var pubResp struct {
		OK     bool               `json:"ok"`
		Result GitKBPublishResult `json:"result"`
	}
	if err := json.Unmarshal(recPub.Body.Bytes(), &pubResp); err != nil {
		t.Fatal(err)
	}
	if pubResp.Result.ProjectID != "intel-system" || pubResp.Result.Scope != "project" {
		t.Fatalf("unexpected publish result metadata: %+v", pubResp.Result)
	}
	rawMD, err := os.ReadFile(pubResp.Result.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawMD), "projectId: intel-system") || !strings.Contains(string(rawMD), "scope: project") {
		t.Fatalf("expected projectId and scope in frontmatter, got:\n%s", string(rawMD))
	}

	// Publish explicit org-scoped rule.
	if _, err := store.Publish(t.Context(), GitKBPublishRequest{
		Title:    "全团队代码审查基线",
		Category: "rules",
		Content:  "ORG-WIDE-GITKB-RULE",
		Scope:    "org",
	}); err != nil {
		t.Fatal(err)
	}

	hasTitle := func(items []ContextSnippet, title string) bool {
		for _, sn := range items {
			if sn.Title == title {
				return true
			}
		}
		return false
	}

	// 1. intel-system sees its project-scoped rule + org rule + legacy rule.
	intelSnips, _ := svc.aggregateKB(t.Context(), "intel-system", "")
	if !hasTitle(intelSnips, "情报系统采集规范") || !hasTitle(intelSnips, "全团队代码审查基线") || !hasTitle(intelSnips, "Legacy Org Rule") {
		t.Fatalf("intel-system missing expected git_kb rules: %+v", intelSnips)
	}
	for _, sn := range intelSnips {
		if sn.Title == "情报系统采集规范" && (sn.SourceProjectID != "intel-system" || sn.Scope != "project") {
			t.Fatalf("expected parsed SourceProjectID/Scope on git_kb snippet, got %+v", sn)
		}
	}

	// 2. wexam sees org + legacy rule, MUST NOT see intel-system project-scoped rule.
	wexamSnips, _ := svc.aggregateKB(t.Context(), "wexam", "")
	if hasTitle(wexamSnips, "情报系统采集规范") {
		t.Fatalf("WB-04 leak: intel-system project git_kb rule leaked into wexam: %+v", wexamSnips)
	}
	if !hasTitle(wexamSnips, "全团队代码审查基线") || !hasTitle(wexamSnips, "Legacy Org Rule") {
		t.Fatalf("wexam missing expected org/legacy git_kb rules: %+v", wexamSnips)
	}

	// 3. Unscoped aggregateKB(pid="") MUST NOT leak project-scoped rule.
	allSnips, _ := svc.aggregateKB(t.Context(), "", "")
	if hasTitle(allSnips, "情报系统采集规范") {
		t.Fatalf("WB-04 leak: project-scoped git_kb rule leaked into pid='' catalog: %+v", allSnips)
	}
	if !hasTitle(allSnips, "全团队代码审查基线") {
		t.Fatalf("expected org git_kb rule in pid='' catalog: %+v", allSnips)
	}

	// 4. localOnly worktree MUST NOT see ANY git_kb rule (neither project nor org nor legacy).
	recLocalKB := httptest.NewRecorder()
	h.ServeHTTP(recLocalKB, httptest.NewRequest(http.MethodGet, "/api/kb?worktreeId="+wtLocal.ID, nil))
	if recLocalKB.Code != http.StatusOK {
		t.Fatalf("GET /api/kb localOnly status=%d", recLocalKB.Code)
	}
	var localKB struct {
		Snippets []ContextSnippet `json:"snippets"`
	}
	if err := json.Unmarshal(recLocalKB.Body.Bytes(), &localKB); err != nil {
		t.Fatal(err)
	}
	if len(localKB.Snippets) != 0 {
		t.Fatalf("localOnly worktree must not receive any git_kb rules, got: %+v", localKB.Snippets)
	}

	// 5. Publishing to GitKB MUST NOT modify .webuddy/context.md or AGENTS.md in any worktree!
	if got, _ := os.ReadFile(intelAgents); string(got) != "SENTINEL-AGENTS-INTEL\n" {
		t.Fatalf("AGENTS.md in intel worktree was modified: %q", string(got))
	}
	if _, err := os.Stat(filepath.Join(wtIntel.Path, contextDirName, contextFileName)); !os.IsNotExist(err) {
		t.Fatalf("intel worktree .webuddy/context.md should not be created by GitKB publish")
	}
	if got, _ := os.ReadFile(wexamCtx); string(got) != "SENTINEL-CONTEXT-WEXAM\n" {
		t.Fatalf(".webuddy/context.md in wexam worktree was modified: %q", string(got))
	}
	if _, err := os.Stat(filepath.Join(wtLocal.Path, "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatalf("local worktree AGENTS.md should not be created by GitKB publish")
	}
	if _, err := os.Stat(filepath.Join(wtLocal.Path, contextDirName, contextFileName)); !os.IsNotExist(err) {
		t.Fatalf("local worktree .webuddy/context.md should not be created by GitKB publish")
	}
}

func TestSim20261224_WorktreeBranchVsBaseBranchSelection(t *testing.T) {
	wt := WorktreeStatus{
		WorktreeEntry: WorktreeEntry{
			ID:         "wt-wexam-sim-0618",
			ProjectID:  "wexam-team-sim-20261224-0618",
			Path:       "/tmp/wt/wexam-team-sim-20261224-0618",
			Branch:     "Webuddy-team-sim-20261224-0618",
			BaseBranch: "webuddy-simulation-20261224",
		},
		CurrentBranch: "Webuddy-team-sim-20261224-0618",
		Exists:        true,
	}

	// Dispatching with the worktree's working branch succeeds cleanly.
	picked, err := selectManagedWorktreeCandidate(t.Context(), domain.CollabTopic{
		ID:               "ct_wts_ok",
		ProjectID:        "wexam-team-sim-20261224-0618",
		BoundWorkspaceID: wt.ID,
		BaseBranch:       "Webuddy-team-sim-20261224-0618",
	}, "", wt.ID, []WorktreeStatus{wt})
	if err != nil {
		t.Fatalf("expected working branch match to succeed, got err=%v", err)
	}
	if picked.ID != wt.ID {
		t.Fatalf("expected worktree %s, got %s", wt.ID, picked.ID)
	}

	// Passing the fork baseBranch instead of the working branch remains strictly rejected.
	if _, err := selectManagedWorktreeCandidate(t.Context(), domain.CollabTopic{
		ID:               "ct_wts_fork_base",
		ProjectID:        "wexam-team-sim-20261224-0618",
		BoundWorkspaceID: wt.ID,
		BaseBranch:       "webuddy-simulation-20261224",
	}, "", wt.ID, []WorktreeStatus{wt}); err == nil || !strings.Contains(err.Error(), "与任务要求分支") {
		t.Fatalf("expected fork baseBranch mismatch to be rejected, got err=%v", err)
	}

	// Case-sensitive branch check remains enforced.
	if _, err := selectManagedWorktreeCandidate(t.Context(), domain.CollabTopic{
		ID:               "ct_wts_case",
		ProjectID:        "wexam-team-sim-20261224-0618",
		BoundWorkspaceID: wt.ID,
		BaseBranch:       "webuddy-team-sim-20261224-0618",
	}, "", wt.ID, []WorktreeStatus{wt}); err == nil || !strings.Contains(err.Error(), "与任务要求分支") {
		t.Fatalf("expected case-mismatched working branch to be rejected, got err=%v", err)
	}
}
