package companion

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"agentflow/internal/domain"
)

type TaskOutcome struct {
	SchemaVersion int            `json:"schemaVersion"`
	TopicID       string         `json:"topicId"`
	RunID         string         `json:"runId"`
	EventID       string         `json:"eventId"`
	Source        string         `json:"source"`
	Status        string         `json:"status"`
	Summary       string         `json:"summary"`
	Files         []OutcomeFile  `json:"files"`
	Checks        []OutcomeCheck `json:"checks"`
	Question      string         `json:"question"`
	Error         string         `json:"error"`
	CreatedAt     time.Time      `json:"createdAt"`
}
type OutcomeFile struct {
	Path     string `json:"path"`
	Change   string `json:"change"`
	Evidence string `json:"evidence"`
}
type OutcomeCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

type fileStamp struct {
	Mtime, Size int64
	Missing     bool
}
type RunBaseline struct {
	Head  string
	Dirty map[string]fileStamp
}

func outcomePath(path string) bool {
	if !filepath.IsLocal(path) || path == "." {
		return false
	}
	for _, part := range strings.Split(strings.ToLower(path), "/") {
		if part == ".git" || part == ".webuddy" || part == ".." {
			return false
		}
	}
	return true
}

func stamp(dir, path string) (fileStamp, bool) {
	info, err := os.Lstat(filepath.Join(dir, path))
	if err != nil {
		return fileStamp{Missing: true}, os.IsNotExist(err)
	}
	return fileStamp{Mtime: info.ModTime().UnixNano(), Size: info.Size()}, true
}

// Porcelain v1 reports repository-relative paths even from a subdirectory.
// Disable rename detection so both sides are filtered independently.
func workspaceStatus(ctx context.Context, dir string) (string, map[string]string) {
	if dir == "" {
		return "", nil
	}
	prefix, err := gitOutput(ctx, dir, "rev-parse", "--show-prefix")
	if err != nil {
		return "", nil
	}
	prefix = strings.TrimSuffix(prefix, "\n")
	raw, err := gitOutput(ctx, dir, "--no-optional-locks", "status", "--porcelain=v1", "-z", "-uall", "--no-renames", "--", ".")
	if err != nil {
		return "", nil
	}
	changes := map[string]string{}
	for rec := range strings.SplitSeq(raw, "\x00") {
		if len(rec) < 4 || !strings.HasPrefix(rec[3:], prefix) {
			continue
		}
		path := strings.TrimPrefix(rec[3:], prefix)
		if outcomePath(path) {
			changes[path] = rec[:2]
		}
	}
	head, err := gitOutput(ctx, dir, "rev-parse", "--verify", "HEAD")
	if err != nil {
		if _, err := gitOutput(ctx, dir, "symbolic-ref", "-q", "HEAD"); err != nil {
			return "", nil
		}
		head = ""
	}
	return strings.TrimSpace(head), changes
}

func CaptureWorkspaceBaseline(workspacePath string) *RunBaseline {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	head, changes := workspaceStatus(ctx, workspacePath)
	if changes == nil {
		return nil
	}
	base := &RunBaseline{Head: head, Dirty: make(map[string]fileStamp, len(changes))}
	for path := range changes {
		fp, ok := stamp(workspacePath, path)
		if !ok {
			return nil
		}
		base.Dirty[path] = fp
	}
	return base
}

func DiffWorkspaceSinceBaseline(workspacePath string, base *RunBaseline) []OutcomeFile {
	files := []OutcomeFile{}
	if base == nil {
		return files
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	head, changes := workspaceStatus(ctx, workspacePath)
	if changes == nil {
		return files
	}
	committed := map[string]string{}
	if head != "" && head != base.Head {
		if base.Head == "" {
			raw, _ := gitOutput(ctx, workspacePath, "ls-tree", "-rz", "--name-only", head, "--", ".")
			for path := range strings.SplitSeq(raw, "\x00") {
				if outcomePath(path) {
					committed[path] = "A"
				}
			}
		} else {
			raw, _ := gitOutput(ctx, workspacePath, "diff", "--relative", "--name-status", "--no-renames", "-z", base.Head, head, "--", ".")
			fields := strings.Split(raw, "\x00")
			for i := 0; i+1 < len(fields); i += 2 {
				if path := fields[i+1]; outcomePath(path) {
					committed[path] = fields[i]
				}
			}
		}
		for path, status := range committed {
			if _, dirty := changes[path]; !dirty {
				changes[path] = status
			}
		}
	}
	for path, status := range changes {
		before, dirty := base.Dirty[path]
		after, ok := stamp(workspacePath, path)
		if !ok || dirty && before == after {
			continue
		}
		change := "modified"
		switch {
		case after.Missing:
			change = "deleted"
		case dirty && before.Missing || !dirty && (strings.ContainsAny(status, "A?") || committed[path] == "A"):
			change = "added"
		}
		evidence := "git status"
		if committed[path] != "" {
			evidence = "git diff"
		}
		files = append(files, OutcomeFile{path, change, evidence})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files
}

var (
	terminalEscapes = regexp.MustCompile(`\x1b(?:\][^\x07\x1b]*(?:\x07|\x1b\\|$)|\[[0-?]*[ -/]*[@-~]|[@-_])`)
	promptLine      = regexp.MustCompile(`(?i)([\[(]\s*(?:y(?:es)?/n(?:o)?|n(?:o)?/y(?:es)?)\s*[\])]|^(?:[>❯? ]*)(?:approve|allow|confirm)\b|\b(?:approve|allow|confirm|proceed)\s*[?:]?\s*$|do you want to\b|请输入|请选择)`)
	noiseLine       = regexp.MustCompile(`(?i)^(?:(?:working|thinking|loading|running|processing|connecting|正在处理|思考中)(?:[ .…]*(?:\(.*\))?)?|\d+%|(?:\d+\s+)?tokens? used|(?:press )?esc to (?:cancel|interrupt)|(?:exit|logout))$`)
)

func terminalPrompt(text string) bool {
	return promptLine.MatchString(text[strings.LastIndexByte(text, '\n')+1:])
}

func CleanTerminalText(raw []byte) string {
	text := terminalEscapes.ReplaceAllString(string(raw), "")
	var lines []string
	var line []rune
	flush := func() {
		s := strings.Trim(strings.TrimSpace(string(line)), "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏✻✽✢✶✳✴• ")
		line = line[:0]
		if s == "" || noiseLine.MatchString(s) || strings.IndexFunc(s, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) < 0 {
			return
		}
		if len(lines) == 0 || lines[len(lines)-1] != s {
			lines = append(lines, s)
		}
	}
	overwrite := false
	for _, r := range text {
		switch r {
		case '\n':
			flush()
			overwrite = false
		case '\r':
			overwrite = true
		case '\b', 127:
			if len(line) > 0 {
				line = line[:len(line)-1]
			}
		default:
			if unicode.IsPrint(r) || r == '\t' {
				if overwrite {
					line = line[:0]
					overwrite = false
				}
				line = append(line, r)
			}
		}
	}
	flush()
	clean := []rune(redactSecrets(strings.Join(lines, "\n")))
	return string(clean[max(0, len(clean)-1800):])
}

func outcomeSummary(detail string, files []OutcomeFile) string {
	if detail == "" {
		return fmt.Sprintf("本轮改动了 %d 个文件", len(files))
	}
	line := detail[strings.LastIndexByte(detail, '\n')+1:]
	for i, r := range line {
		if strings.ContainsRune("。！？!?", r) || r == '.' && strings.HasPrefix(line[i:], ". ") {
			line = line[:i] + string(r)
			break
		}
	}
	r := []rune(line)
	if len(r) > 120 {
		return string(r[:119]) + "…"
	}
	return line
}

func (svc *Service) postOutcome(ctx context.Context, tool string, o TaskOutcome, detail string) {
	o.SchemaVersion = 1
	o.CreatedAt = time.Now().UTC()
	if o.Files == nil {
		o.Files = []OutcomeFile{}
	}
	if o.Checks == nil {
		o.Checks = []OutcomeCheck{}
	}
	kind := domain.WorkItemEntryKindComment
	if o.Status == "review" {
		kind = domain.WorkItemEntryKindHandoff
	}
	var body strings.Builder
	body.WriteString(o.Summary)
	if detail != "" && detail != o.Summary {
		body.WriteString("\n\n" + detail)
	}
	if len(o.Files) > 0 {
		body.WriteString("\n\n改动文件")
		for _, f := range o.Files {
			fmt.Fprintf(&body, "\n- %s %q", f.Change, f.Path)
		}
	}
	meta, err := json.Marshal(o)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err = svc.API().CreateWorkItemEntry(ctx, o.TopicID, map[string]any{
		"kind":         kind,
		"bodyMarkdown": body.String(),
		"metaJson":     string(meta),
		"authorName":   tool,
	})
	if err != nil {
		log.Printf("task outcome %s: %s", o.EventID, redactSecrets(err.Error()))
	}
}

func (s *PTYSession) captureExitFiles() {
	s.exitOnce.Do(func() { s.exitFiles = DiffWorkspaceSinceBaseline(s.worktreePath, s.baseline) })
}

func (svc *Service) HandlePTYExit(ctx context.Context, session *PTYSession, code int) {
	if session == nil || session.topicID == "" {
		return
	}
	eventID := "pty:" + session.id + ":exit"
	if _, seen := svc.outcomeEvents.LoadOrStore(eventID, true); seen {
		return
	}
	session.captureExitFiles()
	session.mu.Lock()
	stopped := session.stoppedByUser
	session.mu.Unlock()
	detail := CleanTerminalText(session.SnapshotOutput())
	o := TaskOutcome{TopicID: session.topicID, RunID: session.id, EventID: eventID, Source: "pty", Files: session.exitFiles}
	switch {
	case stopped:
		o.Status, o.Summary = "stopped", "已手动停止"
	case code != 0:
		o.Status = "failed"
		o.Error = fmt.Sprintf("执行失败（退出码 %d）", code)
		o.Summary = o.Error
	case len(o.Files) == 0 && terminalPrompt(detail):
		o.Status = "waiting_input"
		o.Question = detail[strings.LastIndexByte(detail, '\n')+1:]
		o.Summary = outcomeSummary(detail, o.Files)
	case detail != "" || len(o.Files) > 0:
		o.Status = "review"
		o.Summary = outcomeSummary(detail, o.Files)
	default:
		return
	}
	svc.postOutcome(ctx, session.toolID, o, detail)
}
