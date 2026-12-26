package companion

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestListAssignedProjectsAggregatesTopicsReposAndDiscoversLocalPath(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	wsRoot := t.TempDir()
	localIntel := filepath.Join(wsRoot, "intel-system")
	if err := os.MkdirAll(filepath.Join(localIntel, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	gitCfg := "[remote \"origin\"]\n\turl = https://github.com/auntunt/intel-system.git\n"
	if err := os.WriteFile(filepath.Join(localIntel, ".git", "config"), []byte(gitCfg), 0644); err != nil {
		t.Fatal(err)
	}

	prevScan := workspaceScanRoots
	workspaceScanRoots = func() []string { return []string{wsRoot} }
	defer func() { workspaceScanRoots = prevScan }()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/projects":
			_ = json.NewEncoder(w).Encode([]ProjectItem{
				{ID: "proj-gitea", Name: "Gitea Core", Description: "内部服务"},
			})
		case "/api/repositories":
			_ = json.NewEncoder(w).Encode([]RepoItem{
				{ID: "r1", ProjectID: "proj-gitea", Provider: "gitea", Name: "gitea-core", CloneURL: "https://git.cloudwaveai.cn/team/gitea-core.git", DefaultBranch: "main"},
			})
		case "/api/v1/work-items":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"id": "t1", "projectId": "intel-system", "title": "intel 审查", "intentMarkdown": "仓库：auntunt/intel-system"},
					{"id": "t2", "projectId": "intel-system", "title": "intel 需求", "intentMarkdown": "目标分析"},
					{"id": "t3", "projectId": "", "title": "inbox"},
				},
				"total": 3,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	svc, err := NewService(Config{ServerURL: upstream.URL})
	if err != nil {
		t.Fatal(err)
	}
	router := NewServer(svc)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil)
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var out struct {
		OK       bool                    `json:"ok"`
		Projects []CollabAssignedProject `json:"projects"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.OK || len(out.Projects) != 2 {
		t.Fatalf("expected 2 assigned projects, got %+v", out.Projects)
	}
	// intel-system must sort first because it was discovered locally and has 2 topics.
	first := out.Projects[0]
	if first.ID != "intel-system" || first.LocalPath != localIntel || first.TopicCount != 2 || first.RepoFullName != "auntunt/intel-system" || first.Provider != "github" {
		t.Fatalf("unexpected first project: %+v", first)
	}
	second := out.Projects[1]
	if second.ID != "proj-gitea" || second.Provider != "gitea" || second.CloneURL != "https://git.cloudwaveai.cn/team/gitea-core.git" || second.LocalPath != "" {
		t.Fatalf("unexpected second project: %+v", second)
	}
}
