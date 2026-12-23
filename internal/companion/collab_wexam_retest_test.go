package companion

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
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

func TestWExamD254528fLargePatchAllThreeGitStates(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	for _, mode := range []string{"staged45", "committed45", "mixed45"} {
		t.Run(mode, func(t *testing.T) {
			var mu sync.Mutex
			uploadedB64 := map[string]string{}
			apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/sources") {
					var body map[string]any
					_ = json.NewDecoder(r.Body).Decode(&body)
					fn, _ := body["fileName"].(string)
					mu.Lock()
					uploadedB64[fn], _ = body["contentBase64"].(string)
					mu.Unlock()
					w.WriteHeader(http.StatusCreated)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"id":          "cs_" + fn,
						"fileName":    fn,
						"downloadUrl": "/api/collab/topics/ct_patch/sources/cs_" + fn + "/raw",
					})
					return
				}
				http.NotFound(w, r)
			}))
			defer apiSrv.Close()

			svc, err := NewService(Config{ServerURL: apiSrv.URL, APIToken: "tok-patch"})
			if err != nil {
				t.Fatal(err)
			}
			defer svc.PTYs.CloseAll()

			ws := t.TempDir()
			runGit := func(dir string, args ...string) string {
				t.Helper()
				cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
				}
				return strings.TrimSpace(string(out))
			}
			runGit(ws, "init", "-q")
			runGit(ws, "config", "user.email", "test@example.com")
			runGit(ws, "config", "user.name", "Test")

			// Seed 12 tracked baseline files + 1 unrelated baseline file.
			for i := 1; i <= 12; i++ {
				rel := fmt.Sprintf("wesearch/mod_%02d.py", i)
				full := filepath.Join(ws, filepath.FromSlash(rel))
				_ = os.MkdirAll(filepath.Dir(full), 0o755)
				_ = os.WriteFile(full, []byte(fmt.Sprintf("# base %d\nVALUE = %d\n", i, i)), 0o644)
			}
			_ = os.WriteFile(filepath.Join(ws, "README.md"), []byte("baseline\n"), 0o644)
			runGit(ws, "add", "-A")
			runGit(ws, "commit", "-q", "-m", "baseline")
			baseHead := runGit(ws, "rev-parse", "HEAD")

			// Make a clean clone of baseHead BEFORE changes to verify patch restoration independently.
			cleanClone := filepath.Join(t.TempDir(), "clean-base")
			runGit(t.TempDir(), "clone", "-q", ws, cleanClone)

			// Apply 12 tracked modifications + 33 new files = 45 total changed files!
			files := make([]OutcomeFile, 0, 45)
			expectedSHA := map[string]string{}
			for i := 1; i <= 12; i++ {
				rel := fmt.Sprintf("wesearch/mod_%02d.py", i)
				full := filepath.Join(ws, filepath.FromSlash(rel))
				content := []byte(fmt.Sprintf("# updated %d (%s)\nVALUE = %d\n", i, mode, i*10))
				_ = os.WriteFile(full, content, 0o644)
				sum := sha256.Sum256(content)
				expectedSHA[rel] = hex.EncodeToString(sum[:])
				files = append(files, OutcomeFile{Path: rel, Change: "modified"})
			}
			for i := 1; i <= 33; i++ {
				rel := fmt.Sprintf("zextra/sample-%02d.txt", i)
				full := filepath.Join(ws, filepath.FromSlash(rel))
				_ = os.MkdirAll(filepath.Dir(full), 0o755)
				content := []byte(fmt.Sprintf("sample %02d (%s)\n", i, mode))
				_ = os.WriteFile(full, content, 0o644)
				sum := sha256.Sum256(content)
				expectedSHA[rel] = hex.EncodeToString(sum[:])
				files = append(files, OutcomeFile{Path: rel, Change: "added"})
			}

			switch mode {
			case "staged45":
				runGit(ws, "add", "-A")
			case "committed45":
				runGit(ws, "add", "-A")
				runGit(ws, "commit", "-q", "-m", "deliver all 45")
			case "mixed45":
				// 12 unstaged tracked modifications + 33 untracked new files (leave untouched in git)
			}

			st := CollabLoopState{
				TopicID:       "ct_patch",
				WorkspacePath: ws,
				Round:         1,
				LeaseID:       "lease-" + mode,
				Tool:          "codex",
				baseline:      &RunBaseline{Head: baseHead},
			}
			arts := svc.Loops.buildUploadedArtifacts(context.Background(), st, files, st.LeaseID)
			var patchB64 string
			mu.Lock()
			for fn, b64 := range uploadedB64 {
				if strings.HasSuffix(fn, "-changes.patch") {
					patchB64 = b64
					break
				}
			}
			mu.Unlock()
			if patchB64 == "" {
				t.Fatalf("[%s] missing uploaded changes.patch (arts=%d)", mode, len(arts))
			}
			patchBytes, err := base64.StdEncoding.DecodeString(patchB64)
			if err != nil {
				t.Fatal(err)
			}
			patchPath := filepath.Join(t.TempDir(), mode+".patch")
			if err := os.WriteFile(patchPath, patchBytes, 0o644); err != nil {
				t.Fatal(err)
			}

			// Verify git apply --check and git apply on cleanClone restore ALL 45/45 files byte-for-byte!
			checkCmd := exec.Command("git", "-C", cleanClone, "apply", "--check", patchPath)
			if out, err := checkCmd.CombinedOutput(); err != nil {
				t.Fatalf("P1-1 REPRODUCED [%s]: git apply --check failed: %v\n%s", mode, err, string(out))
			}
			applyCmd := exec.Command("git", "-C", cleanClone, "apply", patchPath)
			if out, err := applyCmd.CombinedOutput(); err != nil {
				t.Fatalf("P1-1 REPRODUCED [%s]: git apply failed: %v\n%s", mode, err, string(out))
			}
			restored := 0
			for rel, want := range expectedSHA {
				raw, err := os.ReadFile(filepath.Join(cleanClone, filepath.FromSlash(rel)))
				if err != nil {
					continue
				}
				sum := sha256.Sum256(raw)
				if hex.EncodeToString(sum[:]) == want {
					restored++
				}
			}
			if restored != 45 {
				t.Fatalf("P1-1 REPRODUCED [%s]: patch only restored %d/45 files on clean base", mode, restored)
			}
		})
	}
}

func TestWExam9360d8bfOversized45LargeVsPublished(t *testing.T) {
	for _, tc := range []struct {
		name           string
		commitAll      bool
		wantCommitted  bool
		wantUnretCount int
	}{
		{"large45", false, false, 5},
		{"published45", true, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repoDir := t.TempDir()
			runGit := func(args ...string) string {
				t.Helper()
				cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
				}
				return strings.TrimSpace(string(out))
			}
			runGit("init", "-q")
			runGit("config", "user.email", "test@example.com")
			runGit("config", "user.name", "Test")
			if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("base\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			runGit("add", "README.md")
			runGit("commit", "-q", "-m", "base")
			baseHead := runGit("rev-parse", "HEAD")

			// Create 12 committed files + 32 small files + 1x 4.25 MiB random binary (>4 MiB patch cap).
			zdir := filepath.Join(repoDir, "zextra")
			if err := os.MkdirAll(zdir, 0o755); err != nil {
				t.Fatal(err)
			}
			files := make([]OutcomeFile, 0, 45)
			for i := 1; i <= 12; i++ {
				rel := fmt.Sprintf("zextra/base-%02d.txt", i)
				if err := os.WriteFile(filepath.Join(repoDir, rel), []byte(fmt.Sprintf("committed-%02d\n", i)), 0o644); err != nil {
					t.Fatal(err)
				}
				files = append(files, OutcomeFile{Path: rel, Change: "added"})
			}
			runGit("add", ".")
			runGit("commit", "-q", "-m", "initial 12")

			for i := 1; i <= 32; i++ {
				rel := fmt.Sprintf("zextra/sample-%02d.txt", i)
				if err := os.WriteFile(filepath.Join(repoDir, rel), []byte(fmt.Sprintf("sample-%02d\n", i)), 0o644); err != nil {
					t.Fatal(err)
				}
				files = append(files, OutcomeFile{Path: rel, Change: "added"})
			}
			// Deterministic incompressible 4.25 MiB binary so git diff --binary exceeds 4 MiB patch cap.
			bigBuf := make([]byte, 4*1024*1024+256*1024)
			var x uint32 = 0x12345678
			for i := range bigBuf {
				x ^= x << 13
				x ^= x >> 17
				x ^= x << 5
				bigBuf[i] = byte(x)
			}
			if err := os.WriteFile(filepath.Join(repoDir, "zextra/z-large.dat"), bigBuf, 0o644); err != nil {
				t.Fatal(err)
			}
			files = append(files, OutcomeFile{Path: "zextra/z-large.dat", Change: "added"})

			if tc.commitAll {
				runGit("add", ".")
				runGit("commit", "-q", "-m", "commit all 45")
			}
			liveHead := runGit("rev-parse", "HEAD")

			var mu sync.Mutex
			uploadedCount := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				mu.Lock()
				uploadedCount++
				n := uploadedCount
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id":          fmt.Sprintf("src_%d", n),
					"downloadUrl": fmt.Sprintf("/api/collab/topics/ct_1/sources/src_%d/raw", n),
				})
			}))
			defer srv.Close()

			svc, err := NewService(Config{ServerURL: srv.URL, APIToken: "tok-oversized"})
			if err != nil {
				t.Fatal(err)
			}
			defer svc.PTYs.CloseAll()
			st := CollabLoopState{
				ID:            "loop_45_" + tc.name,
				TopicID:       "ct_1",
				Round:         1,
				LeaseID:       "lease45",
				Tool:          "codex",
				WorkspacePath: repoDir,
				baseline:      &RunBaseline{Head: baseHead},
			}
			rep := svc.Loops.buildUploadedArtifactsReport(context.Background(), st, files, st.LeaseID, baseHead, liveHead, "main")
			if len(rep.Artifacts) != 45 {
				t.Fatalf("[%s] expected 45 artifacts (no >4MiB patch), got %d", tc.name, len(rep.Artifacts))
			}
			if rep.OmittedCommittedInHead != tc.wantCommitted {
				t.Fatalf("[%s] expected omittedFilesCommittedInHead=%v, got %v (unret=%v)", tc.name, tc.wantCommitted, rep.OmittedCommittedInHead, rep.Unretrievable)
			}
			// Without a shared remote, published45 in this local-only test is committed locally but unpushed on remote.
			if tc.name == "large45" && len(rep.Unretrievable) != tc.wantUnretCount {
				t.Fatalf("[%s] expected %d unretrievable artifacts, got %d: %v", tc.name, tc.wantUnretCount, len(rep.Unretrievable), rep.Unretrievable)
			}
		})
	}
}

func TestWExamF71eff00OversizedRemotePublishCheck(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	makeBigBuf := func() []byte {
		bigBuf := make([]byte, 4*1024*1024+256*1024)
		var x uint32 = 0x87654321
		for i := range bigBuf {
			x ^= x << 13
			x ^= x >> 17
			x ^= x << 5
			bigBuf[i] = byte(x)
		}
		return bigBuf
	}
	bigBytes := makeBigBuf()

	cases := []struct {
		name              string
		singleOnly        bool
		pushBranch        bool
		pushFinalCommit   bool
		peerAdvanceBranch bool
		amendAfterCommit  bool
		wantCommitted     bool
		wantPublished     bool
		wantReason        string
		wantUnretCount    int
	}{
		{name: "private45", pushBranch: false, pushFinalCommit: false, wantCommitted: true, wantPublished: false, wantReason: "unpushed_commit", wantUnretCount: 5},
		{name: "stale45", pushBranch: true, pushFinalCommit: false, wantCommitted: true, wantPublished: false, wantReason: "unpushed_commit", wantUnretCount: 5},
		{name: "published45", pushBranch: true, pushFinalCommit: true, wantCommitted: true, wantPublished: true, wantReason: "", wantUnretCount: 0},
		{name: "advanced45", pushBranch: true, pushFinalCommit: true, peerAdvanceBranch: true, wantCommitted: true, wantPublished: true, wantReason: "", wantUnretCount: 0},
		{name: "amended45", pushBranch: true, pushFinalCommit: true, amendAfterCommit: true, wantCommitted: false, wantPublished: false, wantReason: "uncommitted_files", wantUnretCount: 1},
		{name: "single_unpushed", singleOnly: true, pushBranch: true, pushFinalCommit: false, wantCommitted: true, wantPublished: false, wantReason: "unpushed_commit", wantUnretCount: 1},
		{name: "single_pushed", singleOnly: true, pushBranch: true, pushFinalCommit: true, wantCommitted: true, wantPublished: true, wantReason: "", wantUnretCount: 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			bareDir := filepath.Join(root, "origin.git")
			repoDir := filepath.Join(root, "work")
			runGitIn := func(dir string, args ...string) string {
				t.Helper()
				cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
				cmd.Env = append(os.Environ(),
					"GIT_AUTHOR_NAME=Tester", "GIT_AUTHOR_EMAIL=test@example.com",
					"GIT_COMMITTER_NAME=Tester", "GIT_COMMITTER_EMAIL=test@example.com",
				)
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
				}
				return strings.TrimSpace(string(out))
			}
			if err := os.MkdirAll(bareDir, 0o755); err != nil {
				t.Fatal(err)
			}
			runGitIn(bareDir, "init", "--bare", "-q", "-b", "main")
			if err := os.MkdirAll(repoDir, 0o755); err != nil {
				t.Fatal(err)
			}
			runGitIn(repoDir, "init", "-q", "-b", "main")
			runGitIn(repoDir, "remote", "add", "origin", bareDir)
			if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("init\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			runGitIn(repoDir, "add", ".")
			runGitIn(repoDir, "commit", "-q", "-m", "base")
			runGitIn(repoDir, "push", "-q", "-u", "origin", "main")
			baseHead := runGitIn(repoDir, "rev-parse", "HEAD")

			branch := "feat/retest-" + tc.name
			runGitIn(repoDir, "checkout", "-q", "-b", branch)

			zdir := filepath.Join(repoDir, "zextra")
			if err := os.MkdirAll(zdir, 0o755); err != nil {
				t.Fatal(err)
			}
			var files []OutcomeFile
			if tc.singleOnly {
				if tc.pushBranch {
					runGitIn(repoDir, "push", "-q", "-u", "origin", branch)
				}
				if err := os.WriteFile(filepath.Join(repoDir, "zextra/z-large.dat"), bigBytes, 0o644); err != nil {
					t.Fatal(err)
				}
				files = append(files, OutcomeFile{Path: "zextra/z-large.dat", Change: "added"})
				runGitIn(repoDir, "add", ".")
				runGitIn(repoDir, "commit", "-q", "-m", "add single large")
			} else {
				for i := 1; i <= 12; i++ {
					rel := fmt.Sprintf("zextra/base-%02d.txt", i)
					if err := os.WriteFile(filepath.Join(repoDir, rel), []byte(fmt.Sprintf("committed-%02d\n", i)), 0o644); err != nil {
						t.Fatal(err)
					}
					files = append(files, OutcomeFile{Path: rel, Change: "added"})
				}
				runGitIn(repoDir, "add", ".")
				runGitIn(repoDir, "commit", "-q", "-m", "commit first 12")
				if tc.pushBranch {
					runGitIn(repoDir, "push", "-q", "-u", "origin", branch)
				}
				for i := 1; i <= 32; i++ {
					rel := fmt.Sprintf("zextra/sample-%02d.txt", i)
					if err := os.WriteFile(filepath.Join(repoDir, rel), []byte(fmt.Sprintf("sample-%02d\n", i)), 0o644); err != nil {
						t.Fatal(err)
					}
					files = append(files, OutcomeFile{Path: rel, Change: "added"})
				}
				if err := os.WriteFile(filepath.Join(repoDir, "zextra/z-large.dat"), bigBytes, 0o644); err != nil {
					t.Fatal(err)
				}
				files = append(files, OutcomeFile{Path: "zextra/z-large.dat", Change: "added"})
				runGitIn(repoDir, "add", ".")
				runGitIn(repoDir, "commit", "-q", "-m", "commit all 45")
			}

			if tc.pushFinalCommit {
				runGitIn(repoDir, "push", "-q", "-u", "origin", branch)
			}
			liveHead := runGitIn(repoDir, "rev-parse", "HEAD")

			if tc.peerAdvanceBranch {
				peerDir := filepath.Join(root, "peer")
				runGitIn(root, "clone", "-q", "-b", branch, bareDir, peerDir)
				if err := os.WriteFile(filepath.Join(peerDir, "zextra/sample-31.txt"), []byte("peer-updated-v2\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				runGitIn(peerDir, "add", ".")
				runGitIn(peerDir, "commit", "-q", "-m", "peer advance branch")
				runGitIn(peerDir, "push", "-q", "origin", branch)
			}
			if tc.amendAfterCommit {
				if err := os.WriteFile(filepath.Join(repoDir, "zextra/sample-31.txt"), []byte("edited-after-commit\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			var mu sync.Mutex
			uploadedCount := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				mu.Lock()
				uploadedCount++
				n := uploadedCount
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id":          fmt.Sprintf("src_%d", n),
					"downloadUrl": fmt.Sprintf("/api/collab/topics/ct_1/sources/src_%d/raw", n),
				})
			}))
			defer srv.Close()

			svc, err := NewService(Config{ServerURL: srv.URL, APIToken: "tok-remote"})
			if err != nil {
				t.Fatal(err)
			}
			defer svc.PTYs.CloseAll()
			st := CollabLoopState{
				ID:                 "loop_remote_" + tc.name,
				TopicID:            "ct_1",
				Round:              1,
				LeaseID:            "leaseR1",
				Tool:               "codex",
				WorkspacePath:      repoDir,
				ExpectedRepoOrigin: bareDir,
				baseline:           &RunBaseline{Head: baseHead},
			}
			rep := svc.Loops.buildUploadedArtifactsReport(context.Background(), st, files, st.LeaseID, baseHead, liveHead, branch)
			if rep.OmittedCommittedInHead != tc.wantCommitted {
				t.Fatalf("[%s] committedInHead=%v want=%v (unret=%v)", tc.name, rep.OmittedCommittedInHead, tc.wantCommitted, rep.Unretrievable)
			}
			if rep.OmittedPublishedOnRemote != tc.wantPublished {
				t.Fatalf("[%s] publishedOnRemote=%v want=%v (reason=%q unret=%v)", tc.name, rep.OmittedPublishedOnRemote, tc.wantPublished, rep.IncompleteReason, rep.Unretrievable)
			}
			if rep.IncompleteReason != tc.wantReason {
				t.Fatalf("[%s] reason=%q want=%q", tc.name, rep.IncompleteReason, tc.wantReason)
			}
			if len(rep.Unretrievable) != tc.wantUnretCount {
				t.Fatalf("[%s] unretrievable count=%d want=%d (%v)", tc.name, len(rep.Unretrievable), tc.wantUnretCount, rep.Unretrievable)
			}
		})
	}
}

func TestWExam964fdf09PublishedRefOtherBranchAndTag(t *testing.T) {
	runGitIn := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Tester",
			"GIT_AUTHOR_EMAIL=tester@example.com",
			"GIT_COMMITTER_NAME=Tester",
			"GIT_COMMITTER_EMAIL=tester@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}

	for _, mode := range []string{"otherbranch45", "tag45_lightweight", "tag45_annotated"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			bareDir := filepath.Join(root, "shared.git")
			if err := os.MkdirAll(bareDir, 0o755); err != nil {
				t.Fatal(err)
			}
			runGitIn(bareDir, "init", "--bare", "-q")
			repoDir := filepath.Join(root, "work")
			runGitIn(root, "clone", "-q", bareDir, repoDir)
			if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("init\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			runGitIn(repoDir, "add", ".")
			runGitIn(repoDir, "commit", "-q", "-m", "base")
			branch := runGitIn(repoDir, "rev-parse", "--abbrev-ref", "HEAD")
			runGitIn(repoDir, "push", "-q", "-u", "origin", branch)

			if err := os.WriteFile(filepath.Join(repoDir, "deliver.txt"), []byte("payload-"+mode+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			runGitIn(repoDir, "add", ".")
			runGitIn(repoDir, "commit", "-q", "-m", "delivery")
			liveHead := runGitIn(repoDir, "rev-parse", "HEAD")

			wantRef := ""
			switch mode {
			case "otherbranch45":
				runGitIn(repoDir, "push", "-q", "origin", "HEAD:refs/heads/release-alt")
				wantRef = "refs/heads/release-alt"
			case "tag45_lightweight":
				runGitIn(repoDir, "tag", "deliver-v1")
				runGitIn(repoDir, "push", "-q", "origin", "refs/tags/deliver-v1")
				wantRef = "refs/tags/deliver-v1"
			case "tag45_annotated":
				runGitIn(repoDir, "tag", "-a", "deliver-ann-v1", "-m", "annotated delivery")
				runGitIn(repoDir, "push", "-q", "origin", "refs/tags/deliver-ann-v1")
				wantRef = "refs/tags/deliver-ann-v1"
			}

			pub, pubRef := verifyCommitPublishedOnRemote(context.Background(), repoDir, bareDir, branch, liveHead)
			if !pub || pubRef != wantRef {
				t.Fatalf("[%s] got pub=%v ref=%q want pub=true ref=%q", mode, pub, pubRef, wantRef)
			}
		})
	}
}

func TestWExam4f4c1a59DeltaPatchBaseClassification(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	makeBigBuf := func(size int) []byte {
		buf := make([]byte, size)
		var x uint32 = 0x13579bdf
		for i := range buf {
			x ^= x << 13
			x ^= x >> 17
			x ^= x << 5
			buf[i] = byte(x)
		}
		return buf
	}
	runGitIn := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Tester", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Tester", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}

	for _, tc := range []struct {
		name               string
		pushBase           bool
		wantDelta          bool
		wantBasePublished  bool
	}{
		{name: "unpushed_delta_base", pushBase: false, wantDelta: true, wantBasePublished: false},
		{name: "pushed_delta_base", pushBase: true, wantDelta: true, wantBasePublished: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			bareDir := filepath.Join(root, "origin.git")
			repoDir := filepath.Join(root, "work")
			_ = os.MkdirAll(bareDir, 0o755)
			runGitIn(bareDir, "init", "--bare", "-q", "-b", "main")
			_ = os.MkdirAll(repoDir, 0o755)
			runGitIn(repoDir, "init", "-q", "-b", "main")
			runGitIn(repoDir, "remote", "add", "origin", bareDir)
			_ = os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("init\n"), 0o644)
			runGitIn(repoDir, "add", ".")
			runGitIn(repoDir, "commit", "-q", "-m", "init")
			runGitIn(repoDir, "push", "-q", "-u", "origin", "main")
			runGitIn(repoDir, "checkout", "-q", "-b", "feat/review-deck")

			// V1 commits >2MiB binary file locally (optionally pushed)
			_ = os.MkdirAll(filepath.Join(repoDir, "zextra"), 0o755)
			rawV1 := makeBigBuf(2*1024*1024 + 512*1024)
			_ = os.WriteFile(filepath.Join(repoDir, "zextra/z-large.dat"), rawV1, 0o644)
			runGitIn(repoDir, "add", ".")
			runGitIn(repoDir, "commit", "-q", "-m", "v1 large")
			v1Head := runGitIn(repoDir, "rev-parse", "HEAD")
			if tc.pushBase {
				runGitIn(repoDir, "push", "-q", "-u", "origin", "feat/review-deck")
			}

			// V2 appends 1 byte to zextra/z-large.dat (producing a tiny delta changes.patch!)
			// AND adds a brand-new compressible >2MiB file zextra/z-new.txt (self-contained in changes.patch!)
			_ = os.WriteFile(filepath.Join(repoDir, "zextra/z-large.dat"), append(rawV1, '1'), 0o644)
			_ = os.WriteFile(filepath.Join(repoDir, "zextra/z-new.txt"), []byte(strings.Repeat("A", 2*1024*1024+16)), 0o644)
			runGitIn(repoDir, "add", ".")
			runGitIn(repoDir, "commit", "-q", "-m", "v2 delta+new")
			v2Head := runGitIn(repoDir, "rev-parse", "HEAD")

			var upCount int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				upCount++
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id":          fmt.Sprintf("src_%d", upCount),
					"downloadUrl": fmt.Sprintf("/api/collab/topics/ct_delta/sources/src_%d/raw", upCount),
				})
			}))
			defer srv.Close()

			svc, err := NewService(Config{ServerURL: srv.URL, APIToken: "tok-delta"})
			if err != nil {
				t.Fatal(err)
			}
			defer svc.PTYs.CloseAll()

			st := CollabLoopState{
				ID:                 "loop_delta_" + tc.name,
				TopicID:            "ct_delta",
				Round:              2,
				LeaseID:            "lease2",
				Tool:               "codex",
				WorkspacePath:      repoDir,
				ExpectedRepoOrigin: bareDir,
				baseline:           &RunBaseline{Head: v1Head},
			}
			files := []OutcomeFile{
				{Path: "zextra/z-large.dat", Change: "modified"},
				{Path: "zextra/z-new.txt", Change: "added"},
			}
			rep := svc.Loops.buildUploadedArtifactsReport(context.Background(), st, files, st.LeaseID, v1Head, v2Head, "feat/review-deck")
			if len(rep.PatchDeltaPaths) != 1 || rep.PatchDeltaPaths[0] != "zextra/z-large.dat" {
				t.Fatalf("[%s] expected PatchDeltaPaths=[zextra/z-large.dat], got %v", tc.name, rep.PatchDeltaPaths)
			}
			if len(rep.PatchSelfContainedPaths) != 1 || rep.PatchSelfContainedPaths[0] != "zextra/z-new.txt" {
				t.Fatalf("[%s] expected PatchSelfContainedPaths=[zextra/z-new.txt], got %v", tc.name, rep.PatchSelfContainedPaths)
			}
			if rep.PatchBaseCommit != v1Head {
				t.Fatalf("[%s] expected PatchBaseCommit=%s, got %s", tc.name, v1Head, rep.PatchBaseCommit)
			}
			if rep.PatchBasePublishedOnRemote != tc.wantBasePublished {
				t.Fatalf("[%s] expected PatchBasePublishedOnRemote=%v, got %v (ref=%q)", tc.name, tc.wantBasePublished, rep.PatchBasePublishedOnRemote, rep.PatchBasePublishedRef)
			}
		})
	}
}
