package companion

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestWExamP1_3SameBasenameArtifactUploadDisambiguation(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	var mu sync.Mutex
	seenNames := map[string]bool{}
	uploadedNames := []string{}

	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/sources") {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			fn, _ := body["fileName"].(string)
			mu.Lock()
			dup := seenNames[fn]
			if !dup {
				seenNames[fn] = true
				uploadedNames = append(uploadedNames, fn)
			}
			mu.Unlock()
			if dup {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":"fileName already attached"}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":          "cs_" + fn,
				"fileName":    fn,
				"downloadUrl": "/api/collab/topics/ct_wexam/sources/cs_" + fn + "/raw",
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer apiSrv.Close()

	svc, err := NewService(Config{ServerURL: apiSrv.URL, APIToken: "tok-test"})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.PTYs.CloseAll()

	ws := t.TempDir()
	for _, rel := range []string{"frontend/js/learn.js", "backend/routes/learn.js"} {
		full := filepath.Join(ws, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("// "+rel+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	st := CollabLoopState{
		TopicID:       "ct_wexam",
		WorkspacePath: ws,
		Round:         1,
		LeaseID:       "lease-wexam-01",
		Tool:          "codex",
	}
	files := []OutcomeFile{
		{Path: "frontend/js/learn.js", Change: "modified"},
		{Path: "backend/routes/learn.js", Change: "modified"},
	}

	arts := svc.Loops.buildUploadedArtifacts(context.Background(), st, files, st.LeaseID)
	if len(arts) != 2 {
		t.Fatalf("expected 2 artifacts, got %d", len(arts))
	}
	for i, a := range arts {
		if a.URL == "" {
			t.Fatalf("artifact[%d] (%s) failed upload (empty URL); uploadedNames=%v", i, a.Path, uploadedNames)
		}
	}
	if len(uploadedNames) != 2 || uploadedNames[0] == uploadedNames[1] {
		t.Fatalf("expected 2 distinct uploaded filenames, got %v", uploadedNames)
	}
}

func TestWExamP1_2CompanionSSEProxyForwardsCollabChanged(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/webuddy/events" {
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("event: connected\ndata: {\"ok\":true}\n\nevent: collab_changed\ndata: {\"type\":\"collab_changed\",\"projectId\":\"proj-wexam\",\"id\":\"ct_1\"}\n\n"))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			return
		}
		http.NotFound(w, r)
	}))
	defer upstream.Close()

	svc, err := NewService(Config{ServerURL: upstream.URL, APIToken: "tok-sse"})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.PTYs.CloseAll()

	localSrv := httptest.NewServer(NewServer(svc))
	defer localSrv.Close()

	resp, err := http.Get(localSrv.URL + "/api/webuddy/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 SSE proxy, got %d", resp.StatusCode)
	}
	buf := make([]byte, 2048)
	n, _ := resp.Body.Read(buf)
	body := string(buf[:n])
	if !strings.Contains(body, "collab_changed") {
		t.Fatalf("expected proxied collab_changed event, got %q", body)
	}
}

func TestWExamAef37e72LargeDeliveryUploadAndPatchFallback(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	var mu sync.Mutex
	uploadedFiles := map[string]string{}
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/sources") {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			fn, _ := body["fileName"].(string)
			mu.Lock()
			uploadedFiles[fn], _ = body["contentBase64"].(string)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":          "cs_" + fn,
				"fileName":    fn,
				"downloadUrl": "/api/collab/topics/ct_large/sources/cs_" + fn + "/raw",
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer apiSrv.Close()

	svc, err := NewService(Config{ServerURL: apiSrv.URL, APIToken: "tok-large"})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.PTYs.CloseAll()

	ws := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", ws}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit("init", "-q")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(ws, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-q", "-m", "init")

	// 1. 14 changed files (> old cap of 10): ALL 14 must get direct download URLs!
	files14 := make([]OutcomeFile, 0, 14)
	for i := 1; i <= 14; i++ {
		rel := fmt.Sprintf("wesearch/mod_%02d.py", i)
		full := filepath.Join(ws, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		_ = os.WriteFile(full, []byte(fmt.Sprintf("VALUE = %d\n", i)), 0o644)
		files14 = append(files14, OutcomeFile{Path: rel, Change: "added"})
	}
	st := CollabLoopState{TopicID: "ct_large", WorkspacePath: ws, Round: 1, LeaseID: "lease-large1", Tool: "codex"}
	arts14 := svc.Loops.buildUploadedArtifacts(context.Background(), st, files14, st.LeaseID)
	missing14 := 0
	for _, a := range arts14 {
		if a.URL == "" {
			missing14++
		}
	}
	if missing14 != 0 {
		t.Fatalf("P1-5 REPRODUCED: 14-file delivery left %d files without download URLs", missing14)
	}

	// 2. 45 changed files (> new per-file cap of 40): overflow MUST attach a downloadable changes.patch!
	files45 := make([]OutcomeFile, 0, 45)
	for i := 1; i <= 45; i++ {
		rel := fmt.Sprintf("bulk/f_%02d.txt", i)
		full := filepath.Join(ws, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		_ = os.WriteFile(full, []byte(fmt.Sprintf("line %d\n", i)), 0o644)
		files45 = append(files45, OutcomeFile{Path: rel, Change: "added"})
	}
	runGit("add", "bulk")
	st2 := CollabLoopState{TopicID: "ct_large", WorkspacePath: ws, Round: 2, LeaseID: "lease-large2", Tool: "codex"}
	arts45 := svc.Loops.buildUploadedArtifacts(context.Background(), st2, files45, st2.LeaseID)
	hasPatch := false
	for _, a := range arts45 {
		if a.Change == "patch" && strings.HasSuffix(a.Path, ".patch") && a.URL != "" {
			hasPatch = true
		}
	}
	if !hasPatch {
		t.Fatalf("P1-5 REPRODUCED: 45-file overflow delivery missing downloadable unified changes.patch artifact; got %d artifacts", len(arts45))
	}
}
