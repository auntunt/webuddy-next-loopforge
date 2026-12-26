package companion

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRetest9c40DeliverableGateAndArtifactUpload(t *testing.T) {
	dir := t.TempDir()
	// 1. Missing requested file when output claims No changes made.
	s := CollabLoopState{
		WorkspacePath:    dir,
		BaseGoalPrompt:   "请新建 `result.csv`。",
		ExpectedFiles:    []string{"result.csv"},
		HasExpectedFiles: true,
		ExecutionOutput:  "No changes made.",
	}
	_, missing, _, err := checkLoopDeliverables(s, nil, false, true)
	if err == nil || len(missing) != 1 || missing[0] != "result.csv" {
		t.Fatalf("expected missing result.csv error, got err=%v missing=%v", err, missing)
	}

	// 2. Empty (0-byte) requested file is also rejected.
	if wErr := os.WriteFile(filepath.Join(dir, "result.csv"), nil, 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	_, missing, _, err = checkLoopDeliverables(s, []OutcomeFile{{Path: "result.csv", Change: "added"}}, false, true)
	if err == nil || len(missing) != 1 {
		t.Fatalf("expected empty result.csv rejected, got err=%v missing=%v", err, missing)
	}

	// 3. Consultation goal without files passes as text_answer.
	sc := CollabLoopState{
		WorkspacePath:    dir,
		BaseGoalPrompt:   "咨询：导出权限方案\n请问如何规划项目导出权限方案？",
		HasExpectedFiles: true,
		ExecutionOutput:  "建议按项目写入成员与只读成员拆分权限，下载接口统一鉴权。",
	}
	_, _, kind, err := checkLoopDeliverables(sc, nil, false, true)
	if err != nil || kind != "text_answer" {
		t.Fatalf("expected text_answer, got kind=%q err=%v", kind, err)
	}

	// 4. receipt() omits unchanged baseline HEAD and uploads artifact preview + URL.
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	if err := runGit(context.Background(), dir, "init", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	_ = runGit(context.Background(), dir, "config", "user.email", "t@example.com")
	_ = runGit(context.Background(), dir, "config", "user.name", "t")
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("hi\n"), 0o600)
	_ = runGit(context.Background(), dir, "add", "README.md")
	if err := runGit(context.Background(), dir, "commit", "-m", "init"); err != nil {
		t.Fatal(err)
	}
	baseHead, _ := gitOutput(context.Background(), dir, "rev-parse", "HEAD")
	baseHead = strings.TrimSpace(baseHead)
	_ = os.WriteFile(filepath.Join(dir, "result.csv"), []byte("id,name\nA,记录A\n"), 0o600)

	var postedEntry bool
	var loopEv map[string]any
	svc, _ := NewService(Config{ServerURL: "http://127.0.0.1:9", APIToken: "tok-test"})
	svc.API().http.Transport = rtFunc(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/entries") && r.Body != nil {
			var entry struct {
				MetaJSON string `json:"metaJson"`
			}
			if json.NewDecoder(r.Body).Decode(&entry) == nil && entry.MetaJSON != "" {
				var m map[string]any
				if json.Unmarshal([]byte(entry.MetaJSON), &m) == nil && m["kind"] == "outcome" {
					postedEntry = true
					loopEv = m
				}
			}
			return jsonResp(201, `{"ok":true,"entry":{"id":"e_1"}}`), nil
		}
		return jsonResp(200, `{"ok":true}`), nil
	})
	svc.Loops.receipt(context.Background(), CollabLoopState{
		ID: "loop_1", TopicID: "t", WorkspacePath: dir, Round: 1, Attempt: 1, Tool: "codex",
		ContextVersion: 2, DecisionRevision: 1, HasDecisionRevision: true,
		ExecutionOutput: "已生成 result.csv", DeliveryKind: "artifact",
	}, []OutcomeFile{{Path: "result.csv", Change: "added", Evidence: "git status"}}, "lease123", baseHead, false)

	if !postedEntry || loopEv == nil {
		t.Fatalf("expected outcome entry receipt, posted=%v ev=%v", postedEntry, loopEv)
	}
	if ref, _ := loopEv["commitOrRef"].(string); ref != "" {
		t.Fatalf("unchanged baseline HEAD must not be emitted as commitOrRef, got %q", ref)
	}
	if cc, _ := loopEv["commitChanged"].(bool); cc {
		t.Fatalf("expected commitChanged=false")
	}
	files, _ := loopEv["files"].([]any)
	if len(files) != 1 {
		t.Fatalf("expected 1 uploaded artifact, got %d", len(files))
	}
	art := files[0].(map[string]any)
	if art["url"] != "/api/v1/work-items/t/artifact-preview?path=result.csv" || !strings.Contains(art["preview"].(string), "记录A") {
		t.Fatalf("unexpected artifact metadata: %+v", art)
	}
}

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
