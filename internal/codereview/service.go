package codereview

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"agentflow/internal/apperr"
	"agentflow/internal/domain"
)

// PartSize balances token efficiency (avoiding repeated CLI cold starts)
// with model attention recall (avoiding lost-in-the-middle on giant diffs).
const PartSize = 30000

const gitEmptyTreeHash = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

var (
	binaryFileLineRE   = regexp.MustCompile(`(?m)^Binary files .* differ$`)
	hardcodedSecretRE  = regexp.MustCompile(`(sk_live_[A-Za-z0-9]{8,}|sk-[A-Za-z0-9]{20,}|AKIA[0-9A-Z]{16}|ghp_[A-Za-z0-9]{20,}|-----BEGIN (?:RSA |EC |OPENSSH )?PRIVATE KEY-----)`)
	tmhDiffExcludeArgs = []string{"--", ".", ":!.tmh", ":!.tmh/**", ":!**/.tmh/**"}
	// Shared noisy-file exclusions used both during AI review batching and freshness checks.
	excludeNoisyDiffFiles = []string{
		"--", ".",
		":!package-lock.json", ":!**/package-lock.json",
		":!pnpm-lock.yaml", ":!**/pnpm-lock.yaml",
		":!yarn.lock", ":!**/yarn.lock",
		":!go.sum", ":!**/go.sum",
		":!Cargo.lock", ":!**/Cargo.lock",
		":!poetry.lock", ":!**/poetry.lock",
		":!.DS_Store", ":!**/.DS_Store",
		":!*.png", ":!**/*.png",
		":!*.jpg", ":!**/*.jpg",
		":!*.jpeg", ":!**/*.jpeg",
		":!*.gif", ":!**/*.gif",
		":!*.ico", ":!**/*.ico",
		":!*.webp", ":!**/*.webp",
		":!*.svg", ":!**/*.svg",
		":!*.min.js", ":!**/*.min.js",
		":!*.map", ":!**/*.map",
		":!*.pb.go", ":!**/*.pb.go",
		":!*_gen.go", ":!**/*_gen.go",
		":!dist/**", ":!**/dist/**",
		":!vendor/**", ":!**/vendor/**",
		":!web/native-chat/assets/**",
		":!*.woff", ":!**/*.woff",
		":!*.woff2", ":!**/*.woff2",
		":!*.ttf", ":!**/*.ttf",
		":!.tmh", ":!.tmh/**", ":!**/.tmh/**",
	}
)

// Store is the persistence contract for the CodeReview domain.
type Store interface {
	CodeReviews(projectID string, limit int) []domain.CodeReviewRecord
	CodeReview(id string) (domain.CodeReviewRecord, bool)
	PutCodeReview(domain.CodeReviewRecord) error
	CodeReviewFeedbacks(reviewID string) []domain.CodeReviewFeedback
	CodeReviewFeedbacksByProject(projectID string) []domain.CodeReviewFeedback
	CodeReviewFeedbackByRequest(reviewID, actor, requestID string) (domain.CodeReviewFeedback, bool)
	PutCodeReviewFeedback(domain.CodeReviewFeedback) error
}

// DiffPart is one sliced chunk of a unified diff.
type DiffPart struct {
	Header string `json:"header"`
	Text   string `json:"text"`
	SHA256 string `json:"sha256"`
}

// SplitDiffParts splits a unified diff by "diff --git " file boundaries and
// subdivides any file larger than partSize without dropping a single character.
func SplitDiffParts(diff string, partSize int) []DiffPart {
	if partSize <= 0 {
		partSize = PartSize
	}
	if diff == "" {
		return nil
	}
	blocks := splitByDiffGit(diff)
	var out []DiffPart
	for _, block := range blocks {
		if block == "" {
			continue
		}
		header := block
		if idx := strings.IndexByte(block, '\n'); idx >= 0 {
			header = block[:idx]
		}
		runes := []rune(block)
		for start := 0; start < len(runes); start += partSize {
			end := start + partSize
			if end > len(runes) {
				end = len(runes)
			}
			chunk := string(runes[start:end])
			out = append(out, DiffPart{
				Header: header,
				Text:   chunk,
				SHA256: sha256Hex(chunk),
			})
		}
	}
	return out
}

// PackDiffParts splits a unified diff by file boundaries and packs consecutive
// small files into batches up to partSize runes, preserving every character
// while dramatically reducing per-file CLI round-trips.
func PackDiffParts(diff string, partSize int) []DiffPart {
	if partSize <= 0 {
		partSize = PartSize
	}
	if diff == "" {
		return nil
	}
	blocks := splitByDiffGit(diff)
	var out []DiffPart

	var buf strings.Builder
	bufRunes := 0
	var headers []string

	flush := func() {
		if buf.Len() == 0 {
			return
		}
		chunk := buf.String()
		hdr := ""
		if len(headers) == 1 {
			hdr = headers[0]
		} else if len(headers) > 1 {
			hdr = fmt.Sprintf("%s 等 %d 个文件", shortDiffHeader(headers[0]), len(headers))
		}
		out = append(out, DiffPart{
			Header: hdr,
			Text:   chunk,
			SHA256: sha256Hex(chunk),
		})
		buf.Reset()
		bufRunes = 0
		headers = nil
	}

	for _, block := range blocks {
		if block == "" {
			continue
		}
		header := block
		if idx := strings.IndexByte(block, '\n'); idx >= 0 {
			header = block[:idx]
		}
		runes := []rune(block)
		if len(runes) <= partSize {
			if bufRunes > 0 && bufRunes+len(runes) > partSize {
				flush()
			}
			buf.WriteString(block)
			bufRunes += len(runes)
			headers = append(headers, header)
			continue
		}
		// Large single file: flush pending small files first, then split by partSize.
		flush()
		for start := 0; start < len(runes); start += partSize {
			end := start + partSize
			if end > len(runes) {
				end = len(runes)
			}
			chunk := string(runes[start:end])
			out = append(out, DiffPart{
				Header: header,
				Text:   chunk,
				SHA256: sha256Hex(chunk),
			})
		}
	}
	flush()
	return out
}

func shortDiffHeader(header string) string {
	h := strings.TrimPrefix(strings.TrimSpace(header), "diff --git ")
	if idx := strings.Index(h, " b/"); idx >= 0 {
		return h[idx+3:]
	}
	return h
}

func splitByDiffGit(diff string) []string {
	const marker = "diff --git "
	var blocks []string
	start := 0
	for i := 0; i < len(diff); i++ {
		if (i == 0 || diff[i-1] == '\n') && strings.HasPrefix(diff[i:], marker) {
			if i > start {
				blocks = append(blocks, diff[start:i])
			}
			start = i
		}
	}
	if start < len(diff) {
		blocks = append(blocks, diff[start:])
	}
	return blocks
}

// DetectBinary mirrors Webuddy's binary diff detection.
func DetectBinary(diff string) bool {
	return strings.Contains(diff, "GIT binary patch") || binaryFileLineRE.MatchString(diff)
}

// BuildBatchPrompt builds the exact Webuddy per-batch independent review prompt.
func BuildBatchPrompt(index, total int, header, text string) string {
	return fmt.Sprintf(
		"审查分批 %d/%d：%s\n未看到其他批次不是本批输出 unknown 的理由。仅对本批及其调用关系形成结论；可只读查看工作树核对上下文。"+
			"不要修改代码或把代码阅读当作实测。不相关验收项不填入 ac，不能以未阅读部分推断通过。\n"+
			"阻断问题须写明文件、行号、触发条件和实际影响，区分本次引入与既有问题；安全边界、权限、硬编码密钥/凭证（必须定级为阻断 blocking）和数据写入优先检查。"+
			"复审仅追踪尚未解决的问题及新差异，不重复已解决项，不以风格建议阻断交付。\n"+
			"重新核对本批影响到的新需求、旧功能和不变约束，在 scope 中分别用 new、regression、invariants 数组记录验收项编号和依据；缺少检查写入 gaps，不得推断已覆盖。"+
			"若未提供验收项清单（全量或独立代码审查），请基于代码安全、权限、硬编码密钥、数据一致性与逻辑边界直接判定：发现阻断缺陷输出 fail，未发现阻断缺陷输出 pass（不要仅因缺少验收项编号而输出 unknown）。\n%s",
		index, total, header, text,
	)
}

// Snapshot builds the immutable human-feedback binding snapshot from a review.
func Snapshot(rec domain.CodeReviewRecord) *domain.CodeReviewSnapshot {
	if rec.ID == "" || rec.Binding == "" {
		return nil
	}
	findings := make([]domain.CodeReviewFinding, 0, len(rec.Blocking)+len(rec.Advisory))
	for i, item := range rec.Blocking {
		findings = append(findings, domain.CodeReviewFinding{
			ID:     fmt.Sprintf("blocking:%d", i),
			Kind:   "blocking",
			Detail: item,
		})
	}
	for i, item := range rec.Advisory {
		findings = append(findings, domain.CodeReviewFinding{
			ID:     fmt.Sprintf("advisory:%d", i),
			Kind:   "advisory",
			Detail: item,
		})
	}
	return &domain.CodeReviewSnapshot{
		Binding:    rec.Binding,
		Base:       rec.BaseCommit,
		DiffSHA256: rec.DiffSHA256,
		CreatedAt:  rec.CreatedAt,
		Findings:   findings,
	}
}

// ComputeBinding computes a deterministic SHA-256 digest of the diagnosis fields.
func ComputeBinding(rec domain.CodeReviewRecord) string {
	payload := map[string]any{
		"baseCommit":        rec.BaseCommit,
		"diffSha256":        rec.DiffSHA256,
		"writer":            rec.Writer,
		"reviewer":          rec.Reviewer,
		"model":             rec.Model,
		"differentExecutor": rec.DifferentExecutor,
		"verdict":           rec.Verdict,
		"complete":          rec.Complete,
		"binaryDetected":    rec.BinaryDetected,
		"totalParts":        rec.TotalParts,
		"parts":             rec.Parts,
		"uncovered":         rec.Uncovered,
		"blocking":          rec.Blocking,
		"advisory":          rec.Advisory,
		"ac":                rec.AC,
		"scope":             rec.Scope,
		"evidence":          rec.Evidence,
		"cause":             rec.Cause,
		"guide":             rec.Guide,
	}
	raw, _ := json.Marshal(payload)
	return sha256Hex(string(raw))
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func truncateDiffPreview(diff string) string {
	const maxBytes = 256 * 1024
	if len(diff) <= maxBytes {
		return diff
	}
	return diff[:maxBytes] + "\n... (diff preview truncated at 256KB; full diff was hashed and batched) ..."
}

// Service implements Webuddy's Complete Diff Code Review + Human Feedback loop.
type Service struct {
	freshnessMu         sync.Mutex
	freshness           map[freshnessKey]freshnessEntry
	freshnessGeneration uint64
	store               Store
	graph               TMHGraphProvider
	now                 func() time.Time
	newID               func() string
}

func NewService(store Store, newID func() string) *Service {
	return &Service{
		store: store,
		now:   func() time.Time { return time.Now().UTC() },
		newID: newID,
	}
}

// SetGraphProvider attaches a deterministic TMH code-graph provider (e.g. *webuddykb.Service).
func (s *Service) SetGraphProvider(provider TMHGraphProvider) {
	s.graph = provider
}

// CreateReviewInput accepts either a raw unified diff or a local git repo + ref range.
type CreateReviewInput struct {
	ProjectID   string                 `json:"projectId"`
	IssueID     string                 `json:"issueId"`
	RunID       string                 `json:"runId"`
	Title       string                 `json:"title"`
	RepoPath    string                 `json:"repoPath"`
	BaseRef     string                 `json:"baseRef"`
	HeadRef     string                 `json:"headRef"`
	Diff        string                 `json:"diff"`
	WriterKind  string                 `json:"writerKind"` // human | agent
	Writer      string                 `json:"writer"`
	Reviewer    string                 `json:"reviewer"`
	Model       string                 `json:"model"`
	Verdict     string                 `json:"verdict"` // pass | fail | unknown (optional)
	Blocking    []string               `json:"blocking"`
	Advisory    []string               `json:"advisory"`
	AC          []domain.CodeReviewAC  `json:"ac"`
	Scope       domain.CodeReviewScope `json:"scope"`
	Evidence    string                 `json:"evidence"`
	Cause       string                 `json:"cause"`
	Guide       string                 `json:"guide"`
	PartVerdict []string               `json:"partVerdicts"`
	ManualEntry bool                   `json:"-"`
}

// CreateReview splits the complete diff into tamper-evident batches, verifies
// base commit integrity and binary patches, and persists the review record.
func (s *Service) CreateReview(ctx context.Context, input CreateReviewInput, actor string) (domain.CodeReviewRecord, error) {
	s.InvalidateFreshness("", input.RepoPath)
	defer s.InvalidateFreshness("", input.RepoPath)
	diff := input.Diff
	providedDiff := strings.TrimSpace(diff) != ""
	baseCommit := strings.TrimSpace(input.BaseRef)
	headCommit := strings.TrimSpace(input.HeadRef)
	repoPath := strings.TrimSpace(input.RepoPath)

	if providedDiff {
		// Caller-supplied raw diff text is unverified against git history and must never masquerade as commit-bound.
		baseCommit = "manual-diff"
		headCommit = ""
	} else if repoPath != "" {
		if baseCommit == "" {
			baseCommit = "HEAD~1"
		}
		if headCommit == "" {
			headCommit = "HEAD"
		}
		origBase := baseCommit
		var err error
		if origBase == gitEmptyTreeHash {
			baseCommit = gitEmptyTreeHash
		} else {
			baseCommit, err = gitOutput(ctx, repoPath, "rev-parse", "--verify", "--end-of-options", origBase+"^{commit}")
			if err != nil {
				if origBase == "HEAD~1" {
					baseCommit = gitEmptyTreeHash
				} else {
					return domain.CodeReviewRecord{}, apperr.New(apperr.Invalid, "无法解析基准提交: "+err.Error())
				}
			}
		}
		headCommit, err = gitOutput(ctx, repoPath, "rev-parse", "--verify", "--end-of-options", headCommit+"^{commit}")
		if err != nil {
			return domain.CodeReviewRecord{}, apperr.New(apperr.Invalid, "无法解析目标提交: "+err.Error())
		}
		diff, err = gitOutputRaw(ctx, repoPath, gitDiffRangeArgs(baseCommit, headCommit, tmhDiffExcludeArgs...)...)
		if err != nil {
			return domain.CodeReviewRecord{}, apperr.New(apperr.Invalid, "获取 git diff 失败: "+err.Error())
		}
	}

	if strings.TrimSpace(diff) == "" {
		return domain.CodeReviewRecord{}, apperr.New(apperr.Invalid, "请提供 Unified Diff 内容，或指定有效的本地 Git 仓库与提交范围")
	}

	blocking := cleanStrings(input.Blocking)
	for _, secMsg := range DetectHardcodedSecretsInDiff(diff) {
		already := false
		for _, bItem := range blocking {
			if strings.Contains(bItem, strings.SplitN(secMsg, " ", 2)[0]) && (strings.Contains(strings.ToLower(bItem), "secret") || strings.Contains(bItem, "密钥") || strings.Contains(bItem, "凭证")) {
				already = true
				break
			}
		}
		if !already {
			blocking = append(blocking, secMsg)
		}
	}

	batches := SplitDiffParts(diff, PartSize)
	binary := DetectBinary(diff)

	parts := make([]domain.CodeReviewPart, 0, len(batches))
	var uncovered []string
	hasFail := false
	allResolved := len(batches) > 0

	defaultPartVerdict := normalizeVerdict(input.Verdict)
	if defaultPartVerdict == "" {
		if len(blocking) > 0 {
			defaultPartVerdict = "fail"
		} else if input.ManualEntry {
			defaultPartVerdict = "unknown"
		} else {
			defaultPartVerdict = "pass"
		}
	}
	if input.ManualEntry && defaultPartVerdict == "pass" {
		defaultPartVerdict = "unknown"
	}

	for i, b := range batches {
		pv := defaultPartVerdict
		if i < len(input.PartVerdict) {
			if norm := normalizeVerdict(input.PartVerdict[i]); norm != "" {
				pv = norm
			}
		}
		if input.ManualEntry && pv == "pass" {
			pv = "unknown"
		}
		if pv == "fail" {
			hasFail = true
		}
		if pv == "unknown" {
			allResolved = false
			uncovered = append(uncovered, fmt.Sprintf("第 %d 批 %s：未形成有效结论", i+1, b.Header))
		}
		parts = append(parts, domain.CodeReviewPart{
			Part:       i + 1,
			File:       b.Header,
			Characters: len([]rune(b.Text)),
			SHA256:     b.SHA256,
			Verdict:    pv,
		})
	}

	if binary {
		uncovered = append(uncovered, "二进制内容需专门验证")
	}
	if input.ManualEntry && !hasFail && len(blocking) == 0 {
		allResolved = false
		uncovered = append(uncovered, "手动录入审查记录不可直接标记为 pass，须经独立 AI 审查或人工复核签收")
	}

	complete := allResolved && !binary && !input.ManualEntry
	verdict := "unknown"
	if hasFail || len(blocking) > 0 {
		verdict = "fail"
	} else if complete && !input.ManualEntry {
		verdict = "pass"
	}

	vagueFail := verdict == "fail" && len(blocking) == 0 && strings.TrimSpace(input.Cause) == ""

	writer := strings.TrimSpace(input.Writer)
	if writer == "" {
		writer = actor
	}
	reviewer := strings.TrimSpace(input.Reviewer)
	if reviewer == "" {
		reviewer = "webuddy-reviewer"
	}
	writerKind := strings.TrimSpace(input.WriterKind)
	if writerKind != "human" && writerKind != "agent" {
		writerKind = "agent"
	}
	title := strings.TrimSpace(input.Title)
	if title == "" {
		title = fmt.Sprintf("代码审查 (%d 批)", len(batches))
	}
	if baseCommit == "" {
		baseCommit = "manual-diff"
	}
	source := "ai"
	diffExec := reviewer != writer
	if input.ManualEntry {
		source = "manual"
		diffExec = false
	}

	rec := domain.CodeReviewRecord{
		ID:                s.newID(),
		ProjectID:         strings.TrimSpace(input.ProjectID),
		IssueID:           strings.TrimSpace(input.IssueID),
		RunID:             strings.TrimSpace(input.RunID),
		Title:             title,
		Source:            source,
		RepoPath:          repoPath,
		BaseCommit:        baseCommit,
		HeadCommit:        headCommit,
		DiffSHA256:        sha256Hex(diff),
		DiffPreview:       truncateDiffPreview(diff),
		WriterKind:        writerKind,
		Writer:            writer,
		Reviewer:          reviewer,
		Model:             strings.TrimSpace(input.Model),
		DifferentExecutor: diffExec,
		Verdict:           verdict,
		VagueFail:         vagueFail,
		Complete:          complete,
		BinaryDetected:    binary,
		TotalParts:        len(batches),
		Parts:             parts,
		Uncovered:         nonNilSlice(uncovered),
		Blocking:          blocking,
		Advisory:          cleanStrings(input.Advisory),
		AC:                nonNilAC(input.AC),
		Scope:             input.Scope,
		Evidence:          strings.TrimSpace(input.Evidence),
		Cause:             strings.TrimSpace(input.Cause),
		Guide:             strings.TrimSpace(input.Guide),
		CreatedBy:         actor,
		CreatedAt:         s.now(),
	}
	rec.RiskTier = ClassifyRiskTier(rec, diff)
	rec.BlindSpots = DetectBlindSpots(rec, diff)
	rec.Binding = ComputeBinding(rec)

	if err := s.store.PutCodeReview(rec); err != nil {
		return domain.CodeReviewRecord{}, err
	}
	return rec, nil
}

func (s *Service) ListReviews(projectID string, limit int) []domain.CodeReviewRecord {
	if limit <= 0 {
		limit = 50
	}
	return s.store.CodeReviews(strings.TrimSpace(projectID), limit)
}

// ReviewDeliveryContext summarizes authoritative backend delivery gate state,
// workspace review mode (solo vs team peer-review), and bound git target.
type ReviewDeliveryContext struct {
	GatePassed           bool   `json:"gatePassed"`
	GateState            string `json:"gateState"` // superseded | stale | changes_requested | approved | awaiting_signoff
	GateReason           string `json:"gateReason"`
	HasQualifyingSignoff bool   `json:"hasQualifyingSignoff"`
	SoloMode             bool   `json:"soloMode"`
	WritableMembers      int    `json:"writableMembers"`
	DeliveryMode         string `json:"deliveryMode"` // remote_pr | patch_only
	RemoteProject        string `json:"remoteProject,omitempty"`
	RemoteProvider       string `json:"remoteProvider,omitempty"` // github | gongfeng | gitea | git
	SourceBranch         string `json:"sourceBranch,omitempty"`
	TargetBranch         string `json:"targetBranch,omitempty"`
	DeliveredPR          string `json:"deliveredPr,omitempty"`
	CanDeliverPR         bool   `json:"canDeliverPr"`
	CanMergePR           bool   `json:"canMergePr"`
	CanExportPatch       bool   `json:"canExportPatch"`
}

// ReviewDetail returns a review, its immutable feedback snapshot, and all feedback rows.
type ReviewDetail struct {
	LifecycleFields
	FreshnessChecked   bool                        `json:"-"`
	Review             domain.CodeReviewRecord     `json:"review"`
	Snapshot           *domain.CodeReviewSnapshot  `json:"snapshot"`
	Feedback           []domain.CodeReviewFeedback `json:"feedback"`
	Stale              bool                        `json:"stale,omitempty"`
	StaleReason        string                      `json:"staleReason,omitempty"`
	PeerReviewRequired bool                        `json:"peerReviewRequired,omitempty"`
	Delivery           *ReviewDeliveryContext      `json:"delivery,omitempty"`
}

func gitDiffRangeArgs(baseCommit, headCommit string, extra ...string) []string {
	baseArgs := []string{"-c", "core.fsmonitor=", "diff", "--no-ext-diff", "--no-textconv"}
	if baseCommit == gitEmptyTreeHash {
		baseArgs = append(baseArgs, gitEmptyTreeHash, headCommit)
	} else {
		baseArgs = append(baseArgs, baseCommit+".."+headCommit)
	}
	return append(baseArgs, extra...)
}

func isHexCommitSHA(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// VerifyFreshnessList checks freshness for a slice of reviews while deduplicating
// git rev-parse / git status per repoPath and skipping already-merged or superseded
// historical records. This eliminates N*4 git subprocess storms on list endpoints.
func (s *Service) VerifyFreshnessList(ctx context.Context, items []domain.CodeReviewRecord) {
	s.freshnessMu.Lock()
	generation := s.freshnessGeneration
	s.freshnessMu.Unlock()
	type repoSnap struct {
		statusErr  bool
		missing    bool
		headErr    bool
		curHead    string
		dirtyFiles []string
	}
	cache := map[string]*repoSnap{}
	getSnap := func(repoPath string) *repoSnap {
		if snap, ok := cache[repoPath]; ok {
			return snap
		}
		snap := &repoSnap{}
		if _, err := os.Stat(repoPath); err != nil {
			snap.missing = true
			cache[repoPath] = snap
			return snap
		}
		curHead, err := gitOutput(ctx, repoPath, "-c", "core.fsmonitor=", "rev-parse", "--verify", "--end-of-options", "HEAD^{commit}")
		if err != nil {
			snap.headErr = true
			cache[repoPath] = snap
			return snap
		}
		snap.curHead = curHead
		dirty, err := WorktreeDirtyFiles(ctx, repoPath)
		snap.statusErr = err != nil
		snap.dirtyFiles = dirty
		cache[repoPath] = snap
		return snap
	}

	digests := map[freshnessKey]freshnessEntry{}
	for i := range items {
		func(rec *domain.CodeReviewRecord) {
			if entry, ok, _ := s.cachedFreshness(*rec); ok {
				rec.Stale, rec.StaleReason = entry.stale, entry.reason
				return
			}
			rec.Stale, rec.StaleReason = false, ""
			// Historical merged or superseded reviews do not need live git probing.
			if rec.MergedAt != nil || strings.TrimSpace(rec.SupersededBy) != "" {
				return
			}
			exempt409 := false
			exemptReason := ""
			defer func(rec *domain.CodeReviewRecord, generation uint64) {
				s.storeFreshness(*rec, rec.Stale, exempt409, exemptReason, rec.StaleReason, generation)
			}(rec, generation)
			repoPath := strings.TrimSpace(rec.RepoPath)
			headCommit := strings.TrimSpace(rec.HeadCommit)
			baseCommit := strings.TrimSpace(rec.BaseCommit)
			if repoPath == "" || headCommit == "" || baseCommit == "manual-diff" {
				return
			}
			snap := getSnap(repoPath)
			if snap.missing {
				rec.Stale = true
				rec.StaleReason = "审查关联仓库目录已不存在或被移动，签收与交付凭证已失效，请重新发起代码审查"
				return
			}
			if snap.headErr {
				rec.Stale = true
				rec.StaleReason = "无法校验审查关联仓库当前 HEAD，签收凭证已失效，请重新发起代码审查"
				return
			}
			if snap.statusErr {
				rec.Stale, rec.StaleReason = true, "无法校验审查关联仓库工作区状态，请重试"
				return
			}
			if len(snap.dirtyFiles) > 0 {
				rec.Stale = true
				rec.StaleReason = fmt.Sprintf("代码仓库存在未提交的工作区修改（%s），历史签收已失效，请提交并重新发起代码审查", formatDirtyFilesHint(snap.dirtyFiles))
				return
			}
			if snap.curHead != headCommit {
				if commentOnly, reason := checkCommentOrFormatOnlyAdvance(ctx, repoPath, headCommit, snap.curHead); commentOnly {
					exempt409 = true
					exemptReason = reason
					return
				}
				shortCur := snap.curHead
				if len(shortCur) > 10 {
					shortCur = shortCur[:10]
				}
				shortRec := headCommit
				if len(shortRec) > 10 {
					shortRec = shortRec[:10]
				}
				rec.Stale = true
				rec.StaleReason = fmt.Sprintf("代码仓库已变更（审查基于 %s，当前 HEAD 为 %s），历史签收已失效，请重新发起代码审查", shortRec, shortCur)
				return
			}
			key := freshnessKeyFor(*rec)
			key.id = ""
			result, ok := digests[key]
			if !ok {
				result.stale, result.reason = verifyFreshnessDigest(ctx, *rec)
				digests[key] = result
			}
			rec.Stale, rec.StaleReason = result.stale, result.reason
		}(&items[i])
	}
}

func checkCommentOrFormatOnlyAdvance(ctx context.Context, repoPath, reviewedHead, curHead string) (bool, string) {
	if repoPath == "" || reviewedHead == "" || curHead == "" || reviewedHead == curHead {
		return false, ""
	}
	deltaDiff, err := gitOutputRaw(ctx, repoPath, gitDiffRangeArgs(reviewedHead, curHead, tmhDiffExcludeArgs...)...)
	if err != nil {
		return false, ""
	}
	if IsCommentOrFormatOnlyDiff(deltaDiff) {
		return true, "COMMENT_OR_FORMAT_ONLY"
	}
	return false, ""
}

// VerifyFreshness checks whether the repository referenced by rec still matches the
// reviewed snapshot (same HEAD commit, clean working tree outside .tmh/, matching diff digest).
func (s *Service) VerifyFreshness(ctx context.Context, rec domain.CodeReviewRecord) (bool, string) {
	stale, _, _, reason := s.verifyFreshness(ctx, rec, false)
	return stale, reason
}

// VerifyFreshnessWithExemption checks freshness and detects pure comment/format-only
// follow-up commits that qualify for 409 exemption (COMMENT_OR_FORMAT_ONLY).
func (s *Service) VerifyFreshnessWithExemption(ctx context.Context, rec domain.CodeReviewRecord) (stale bool, exempt409 bool, exemptReason string, reason string) {
	return s.verifyFreshness(ctx, rec, true)
}

func (s *Service) verifyFreshness(ctx context.Context, rec domain.CodeReviewRecord, allowCommentExemption bool) (stale bool, exempt409 bool, exemptReason string, reason string) {
	repoPath := strings.TrimSpace(rec.RepoPath)
	headCommit := strings.TrimSpace(rec.HeadCommit)
	baseCommit := strings.TrimSpace(rec.BaseCommit)
	if repoPath == "" || headCommit == "" || baseCommit == "manual-diff" {
		return false, false, "", ""
	}
	if _, err := os.Stat(repoPath); err != nil {
		return true, false, "", "审查关联仓库目录已不存在或被移动，签收与交付凭证已失效，请重新发起代码审查"
	}
	curHead, err := gitOutput(ctx, repoPath, "-c", "core.fsmonitor=", "rev-parse", "--verify", "--end-of-options", "HEAD^{commit}")
	if err != nil {
		return true, false, "", "无法校验审查关联仓库当前 HEAD，签收凭证已失效，请重新发起代码审查"
	}
	dirtyFiles, statusErr := WorktreeDirtyFiles(ctx, repoPath)
	if statusErr != nil {
		return true, false, "", "无法校验审查关联仓库工作区状态，请重试"
	}
	if len(dirtyFiles) > 0 {
		return true, false, "", fmt.Sprintf("代码仓库存在未提交的工作区修改（%s），历史签收已失效，请提交并重新发起代码审查", formatDirtyFilesHint(dirtyFiles))
	}
	if curHead != headCommit {
		if allowCommentExemption {
			if commentOnly, exReason := checkCommentOrFormatOnlyAdvance(ctx, repoPath, headCommit, curHead); commentOnly {
				return false, true, exReason, ""
			}
		}
		shortCur := curHead
		if len(shortCur) > 10 {
			shortCur = shortCur[:10]
		}
		shortRec := headCommit
		if len(shortRec) > 10 {
			shortRec = shortRec[:10]
		}
		return true, false, "", fmt.Sprintf("代码仓库已变更（审查基于 %s，当前 HEAD 为 %s），历史签收已失效，请重新发起代码审查", shortRec, shortCur)
	}
	st, r := verifyFreshnessDigest(ctx, rec)
	return st, false, "", r
}

func verifyFreshnessDigest(ctx context.Context, rec domain.CodeReviewRecord) (bool, string) {
	repoPath, baseCommit, headCommit := strings.TrimSpace(rec.RepoPath), strings.TrimSpace(rec.BaseCommit), strings.TrimSpace(rec.HeadCommit)
	if rec.DiffSHA256 != "" && baseCommit != "" {
		matched := false
		for _, excludes := range [][]string{tmhDiffExcludeArgs, excludeNoisyDiffFiles} {
			if diff, diffErr := gitOutputRaw(ctx, repoPath, gitDiffRangeArgs(baseCommit, headCommit, excludes...)...); diffErr == nil {
				if sha256Hex(diff) == rec.DiffSHA256 {
					matched = true
					break
				}
			}
		}
		if !matched {
			return true, "代码差异摘要与审查快照不一致，历史签收已失效，请重新发起代码审查"
		}
	}
	return false, ""
}

// WorktreeDirtyFiles is the single shared dirty-worktree check used by BOTH pre-review
// validation and post-review VerifyFreshness. It ignores .tmh/ and noisy lock/asset files
// while still catching real uncommitted tracked AND untracked source files.
func WorktreeDirtyFiles(ctx context.Context, repoPath string) ([]string, error) {
	args := append([]string{"-c", "core.fsmonitor=", "status", "--porcelain"}, excludeNoisyDiffFiles...)
	raw, err := gitOutputRaw(ctx, repoPath, args...)
	if err != nil {
		return nil, err
	}
	var dirty []string
	for _, line := range strings.Split(raw, "\n") {
		if len(line) < 4 {
			continue
		}
		path := strings.TrimSpace(line[3:])
		if idx := strings.Index(path, " -> "); idx >= 0 {
			path = strings.TrimSpace(path[idx+4:])
		}
		path = strings.Trim(path, `"`)
		if path == "" || path == ".tmh" || strings.HasPrefix(path, ".tmh/") || strings.Contains(path, "/.tmh/") {
			continue
		}
		dirty = append(dirty, path)
	}
	return dirty, nil
}

func formatDirtyFilesHint(files []string) string {
	if len(files) == 0 {
		return ""
	}
	if len(files) <= 3 {
		return strings.Join(files, "、")
	}
	return fmt.Sprintf("%s 等 %d 个文件", strings.Join(files[:3], "、"), len(files))
}

// ContainsHardcodedSecret checks whether arbitrary text (such as a review lesson or note)
// contains high-confidence leaked credentials or tokens that must never enter shared knowledge.
func ContainsHardcodedSecret(text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	if hardcodedSecretRE.MatchString(text) {
		return true
	}
	if strings.Contains(text, "Bearer ") && len(text) > 24 {
		for _, tok := range strings.Fields(text) {
			if len(tok) >= 24 && (strings.HasPrefix(tok, "lf_") || strings.HasPrefix(tok, "wb_") || strings.HasPrefix(tok, "eyJ")) {
				return true
			}
		}
	}
	return false
}

// DetectHardcodedSecretsInDiff deterministically scans added diff lines for
// high-confidence leaked credentials so automated reviews always flag them as blocking.
func DetectHardcodedSecretsInDiff(diff string) []string {
	var hits []string
	seen := make(map[string]bool)
	curFile := "diff"
	for _, line := range strings.Split(diff, "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			fields := strings.Fields(line)
			if len(fields) >= 4 {
				curFile = strings.TrimPrefix(fields[3], "b/")
			}
			continue
		}
		if !strings.HasPrefix(line, "+") || strings.HasPrefix(line, "+++") {
			continue
		}
		if m := hardcodedSecretRE.FindString(line[1:]); m != "" {
			msg := fmt.Sprintf("%s 发现疑似硬编码密钥/私钥凭证（自动安全阻断）", curFile)
			if !seen[msg] {
				seen[msg] = true
				hits = append(hits, msg)
			}
		}
	}
	return hits
}

// VerifyBranchHead checks that sourceBranch in rec.RepoPath still resolves to rec.HeadCommit.
func (s *Service) VerifyBranchHead(ctx context.Context, rec domain.CodeReviewRecord, branch string) (bool, string) {
	repoPath := strings.TrimSpace(rec.RepoPath)
	headCommit := strings.TrimSpace(rec.HeadCommit)
	baseCommit := strings.TrimSpace(rec.BaseCommit)
	branch = strings.TrimSpace(branch)
	if repoPath == "" || headCommit == "" || branch == "" || baseCommit == "manual-diff" {
		return false, "当前代码审查未绑定真实仓库提交（缺少 headCommit 或为 manual-diff），无法校验交付源分支一致性，已拦截 PR 提交"
	}
	resolved, err := gitOutput(ctx, repoPath, "-c", "core.fsmonitor=", "rev-parse", "--verify", "--end-of-options", branch+"^{commit}")
	if err != nil {
		return false, fmt.Sprintf("无法校验交付源分支 %q 的提交与审查快照一致性: %v", branch, err)
	}
	if resolved != headCommit {
		if commentOnly, _ := checkCommentOrFormatOnlyAdvance(ctx, repoPath, headCommit, resolved); commentOnly {
			return true, ""
		}
		return false, fmt.Sprintf("交付源分支 %q 最新提交 (%s) 与代码审查绑定提交 (%s) 不一致，已拦截 PR 提交", branch, resolved[:min(10, len(resolved))], headCommit[:min(10, len(headCommit))])
	}
	return true, ""
}

// ExportBinaryDiff returns the full git unified diff (including --binary) for rec,
// excluding internal .tmh/ artifacts so `git apply --check` applies cleanly.
func (s *Service) ExportBinaryDiff(ctx context.Context, rec domain.CodeReviewRecord) (string, error) {
	repoPath := strings.TrimSpace(rec.RepoPath)
	baseCommit := strings.TrimSpace(rec.BaseCommit)
	headCommit := strings.TrimSpace(rec.HeadCommit)
	if repoPath == "" || baseCommit == "" || baseCommit == "manual-diff" || headCommit == "" {
		return "", nil
	}
	args := []string{"-c", "core.fsmonitor=", "diff", "--no-ext-diff", "--no-textconv", "--binary"}
	if baseCommit == gitEmptyTreeHash {
		args = append(args, gitEmptyTreeHash, headCommit)
	} else {
		args = append(args, baseCommit+".."+headCommit)
	}
	args = append(args, tmhDiffExcludeArgs...)
	return gitOutputRaw(ctx, repoPath, args...)
}

type strictFeedbackStore interface {
	CodeReviewFeedbacksStrict(reviewID string) ([]domain.CodeReviewFeedback, error)
}

// NormalizeFeedbackDecision returns the effective decision (approve | request_changes | comment)
// for both v2 feedback records with an explicit Decision and legacy records without one.
func NormalizeFeedbackDecision(fb domain.CodeReviewFeedback) string {
	switch strings.ToLower(strings.TrimSpace(fb.Decision)) {
	case "approve", "request_changes", "comment":
		return strings.ToLower(strings.TrimSpace(fb.Decision))
	}
	if len(fb.Missed) > 0 {
		return "request_changes"
	}
	for _, j := range fb.Findings {
		if strings.HasPrefix(j.ID, "blocking:") && strings.EqualFold(j.Verdict, "valid") {
			return "request_changes"
		}
	}
	return "approve"
}

func (s *Service) GetReview(id string) (ReviewDetail, error) {
	rec, ok := s.store.CodeReview(strings.TrimSpace(id))
	if !ok {
		return ReviewDetail{}, apperr.New(apperr.NotFound, "代码审查记录不存在")
	}
	snap := Snapshot(rec)
	var rows []domain.CodeReviewFeedback
	if strict, ok := s.store.(strictFeedbackStore); ok {
		var err error
		rows, err = strict.CodeReviewFeedbacksStrict(rec.ID)
		if err != nil {
			return ReviewDetail{}, fmt.Errorf("读取人工复核记录失败，请稍后重试: %w", err)
		}
	} else {
		rows = s.store.CodeReviewFeedbacks(rec.ID)
	}
	for i := range rows {
		rows[i].Current = snap != nil && rows[i].Binding == snap.Binding
		rows[i].Decision = NormalizeFeedbackDecision(rows[i])
	}
	return ReviewDetail{
		Review:   rec,
		Snapshot: snap,
		Feedback: rows,
	}, nil
}

// FeedbackInput mirrors Webuddy's review_feedback.py strict payload contract,
// extended with an explicit review Decision (approve | request_changes | comment).
type FeedbackInput struct {
	RequestID string                             `json:"requestId"`
	Binding   string                             `json:"binding"`
	Decision  string                             `json:"decision,omitempty"` // approve | request_changes | comment
	Minutes   *int                               `json:"minutes"`
	Findings  []domain.CodeReviewFindingJudgment `json:"findings"`
	Missed    []string                           `json:"missed"`
	Note      string                             `json:"note"`
}

// SaveFeedback enforces all Webuddy human review effectiveness feedback invariants:
//   - human-only (executors/bots cannot forge feedback)
//   - idempotent requestId with payload digest conflict detection (409)
//   - exact binding match against current AI review snapshot (409)
//   - every finding accounted for, valid/false_positive require non-empty reason
//   - minutes in [0, 1440], non-empty note
func (s *Service) SaveFeedback(reviewID, actor string, isHuman bool, input FeedbackInput) (domain.CodeReviewFeedback, error) {
	if !isHuman {
		return domain.CodeReviewFeedback{}, apperr.New(apperr.Forbidden, "Review 效果由人工记录，不能由执行器代填")
	}
	rec, ok := s.store.CodeReview(strings.TrimSpace(reviewID))
	if !ok {
		return domain.CodeReviewFeedback{}, apperr.New(apperr.NotFound, "代码审查记录不存在")
	}
	reqID := strings.TrimSpace(input.RequestID)
	if len(reqID) < 1 || len(reqID) > 100 {
		return domain.CodeReviewFeedback{}, apperr.New(apperr.Invalid, "记录请求标识无效")
	}
	if input.Minutes == nil || *input.Minutes < 0 || *input.Minutes > 1440 {
		return domain.CodeReviewFeedback{}, apperr.New(apperr.Invalid, "实际复核时间须为 0 至 1440 的整数分钟")
	}
	note := strings.TrimSpace(input.Note)
	if note == "" || len([]rune(note)) > 4000 {
		return domain.CodeReviewFeedback{}, apperr.New(apperr.Invalid, "请填写实际复核范围与说明；0 分钟也须说明原因")
	}
	for _, m := range input.Missed {
		if strings.TrimSpace(m) == "" || len([]rune(m)) > 2000 {
			return domain.CodeReviewFeedback{}, apperr.New(apperr.Invalid, "人工另行发现的问题须逐条填写且不能为空")
		}
	}

	rawBody, _ := json.Marshal(input)
	identity := sha256Hex(string(rawBody))

	if old, exists := s.store.CodeReviewFeedbackByRequest(rec.ID, actor, reqID); exists {
		if old.PayloadDigest != identity {
			return domain.CodeReviewFeedback{}, apperr.New(apperr.Conflict, "同一请求不能更换记录内容")
		}
		old.Current = old.Binding == rec.Binding
		return old, nil
	}

	snap := Snapshot(rec)
	if snap == nil || input.Binding != snap.Binding {
		return domain.CodeReviewFeedback{}, apperr.New(apperr.Conflict, "AI Review 已变化，请重新打开后记录")
	}

	expected := make(map[string]domain.CodeReviewFinding, len(snap.Findings))
	for _, f := range snap.Findings {
		expected[f.ID] = f
	}
	seen := make(map[string]struct{}, len(input.Findings))
	normalizedFindings := make([]domain.CodeReviewFindingJudgment, 0, len(expected))
	for _, j := range input.Findings {
		findingMeta, ok := expected[j.ID]
		if !ok {
			return domain.CodeReviewFeedback{}, apperr.New(apperr.Invalid, "逐项判断须对应原问题: "+j.ID)
		}
		if _, dup := seen[j.ID]; dup {
			return domain.CodeReviewFeedback{}, apperr.New(apperr.Invalid, "重复的问题判断: "+j.ID)
		}
		if j.Verdict != "valid" && j.Verdict != "false_positive" && j.Verdict != "unassessed" {
			return domain.CodeReviewFeedback{}, apperr.New(apperr.Invalid, "无效的问题判断状态: "+j.Verdict)
		}
		if len([]rune(j.Reason)) > 2000 {
			return domain.CodeReviewFeedback{}, apperr.New(apperr.Invalid, "判断依据不能超过 2000 字: "+j.ID)
		}
		// Strictly enforce non-empty reason on blocking findings ONLY;
		// advisory items never require a non-empty reason.
		isBlocking := findingMeta.Kind == "blocking" || strings.HasPrefix(j.ID, "blocking:")
		if isBlocking && j.Verdict != "unassessed" && strings.TrimSpace(j.Reason) == "" {
			return domain.CodeReviewFeedback{}, apperr.New(apperr.Invalid, "已判断的阻断项需要填写依据: "+j.ID)
		}
		seen[j.ID] = struct{}{}
		normalizedFindings = append(normalizedFindings, j)
	}
	for _, f := range snap.Findings {
		if _, ok := seen[f.ID]; ok {
			continue
		}
		// Advisory items omitted by the client default to unassessed without blocking signoff;
		// blocking items must always be explicitly accounted for.
		if f.Kind == "advisory" || strings.HasPrefix(f.ID, "advisory:") {
			normalizedFindings = append(normalizedFindings, domain.CodeReviewFindingJudgment{
				ID:      f.ID,
				Verdict: "unassessed",
			})
			seen[f.ID] = struct{}{}
			continue
		}
		return domain.CodeReviewFeedback{}, apperr.New(apperr.Invalid, "每条阻断问题都须保留判断，未判断请选待核实")
	}
	input.Findings = normalizedFindings

	hasValidBlocker := false
	unassessedBlockers := 0
	for _, j := range input.Findings {
		if strings.HasPrefix(j.ID, "blocking:") {
			if strings.EqualFold(j.Verdict, "valid") {
				hasValidBlocker = true
			} else if !strings.EqualFold(j.Verdict, "false_positive") {
				unassessedBlockers++
			}
		}
	}
	decision := strings.ToLower(strings.TrimSpace(input.Decision))
	if decision != "" && decision != "approve" && decision != "request_changes" && decision != "comment" {
		return domain.CodeReviewFeedback{}, apperr.New(apperr.Invalid, "无效的复核结论: "+decision+"（仅支持 approve / request_changes / comment）")
	}
	if decision == "approve" && (len(input.Missed) > 0 || hasValidBlocker) {
		return domain.CodeReviewFeedback{}, apperr.New(apperr.Invalid, "存在已确认阻断项或人工遗漏问题时不可选择「通过签收」，请选择「打回修改」")
	}
	if decision == "approve" && unassessedBlockers > 0 {
		return domain.CodeReviewFeedback{}, apperr.New(apperr.Invalid, fmt.Sprintf("还有 %d 个阻断问题尚未处理，请先逐项确认为误报（或点「全部判为误报」）后再通过，或者选择「打回修改」", unassessedBlockers))
	}
	if decision == "" {
		if len(input.Missed) > 0 || hasValidBlocker {
			decision = "request_changes"
		} else if unassessedBlockers > 0 {
			decision = "comment"
		} else {
			decision = "approve"
		}
	}

	fb := domain.CodeReviewFeedback{
		ID:            s.newID(),
		ReviewID:      rec.ID,
		ProjectID:     rec.ProjectID,
		Actor:         actor,
		Decision:      decision,
		RequestID:     reqID,
		Binding:       snap.Binding,
		PayloadDigest: identity,
		Minutes:       *input.Minutes,
		Findings:      input.Findings,
		Missed:        nonNilSlice(input.Missed),
		Note:          note,
		Current:       true,
		CreatedAt:     s.now(),
	}
	if err := s.store.PutCodeReviewFeedback(fb); err != nil {
		return domain.CodeReviewFeedback{}, err
	}
	return fb, nil
}

// FeedbackSummary computes project-level review effectiveness metrics matching
// Webuddy's review_feedback.summary().
func (s *Service) FeedbackSummary(projectID string) domain.CodeReviewFeedbackSummary {
	return s.FeedbackSummaryWithOptions(projectID, false)
}

// FeedbackSummaryWithOptions computes project-level review effectiveness metrics
// and optionally excludes self-feedback submitted by the review creator/writer.
func (s *Service) FeedbackSummaryWithOptions(projectID string, excludeAuthor bool) domain.CodeReviewFeedbackSummary {
	rows := s.store.CodeReviewFeedbacksByProject(strings.TrimSpace(projectID))
	var selected []domain.CodeReviewFeedback
	seen := make(map[string]struct{})
	type reviewMeta struct {
		binding   string
		createdBy string
		writer    string
	}
	metaByReview := make(map[string]reviewMeta)

	for _, row := range rows {
		key := row.ReviewID + "\x00" + row.Actor
		if _, dup := seen[key]; dup {
			continue
		}
		meta, loaded := metaByReview[row.ReviewID]
		if !loaded {
			if rec, ok := s.store.CodeReview(row.ReviewID); ok {
				if stale, _ := s.VerifyFreshness(context.Background(), rec); !stale {
					meta = reviewMeta{
						binding:   rec.Binding,
						createdBy: strings.TrimSpace(rec.CreatedBy),
						writer:    strings.TrimSpace(rec.Writer),
					}
				}
			}
			metaByReview[row.ReviewID] = meta
		}
		if excludeAuthor && meta.binding != "" {
			if actor := strings.TrimSpace(row.Actor); actor != "" && (strings.EqualFold(actor, meta.createdBy) || strings.EqualFold(actor, meta.writer)) {
				continue
			}
		}
		if meta.binding != "" && row.Binding == meta.binding {
			row.Current = true
			selected = append(selected, row)
			seen[key] = struct{}{}
		}
	}

	valid, fp, unassessed, totalMinutes, missed := 0, 0, 0, 0, 0
	reviewIDs := make(map[string]struct{})
	for _, r := range selected {
		reviewIDs[r.ReviewID] = struct{}{}
		totalMinutes += r.Minutes
		missed += len(r.Missed)
		for _, item := range r.Findings {
			switch item.Verdict {
			case "valid":
				valid++
			case "false_positive":
				fp++
			default:
				unassessed++
			}
		}
	}

	var minutesPtr *int
	if len(selected) > 0 {
		m := totalMinutes
		minutesPtr = &m
	}
	var validRatePtr *float64
	if assessed := valid + fp; assessed > 0 {
		rate := math.Round(float64(valid)/float64(assessed)*1000) / 10
		validRatePtr = &rate
	}
	if selected == nil {
		selected = []domain.CodeReviewFeedback{}
	}
	return domain.CodeReviewFeedbackSummary{
		Valid:         valid,
		FalsePositive: fp,
		Unassessed:    unassessed,
		Observations:  len(selected),
		Reviews:       len(reviewIDs),
		Minutes:       minutesPtr,
		Missed:        missed,
		ValidRate:     validRatePtr,
		Records:       selected,
	}
}

func normalizeVerdict(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "pass", "passed", "ok", "approved", "lgtm", "clean", "no_issues", "通过":
		return "pass"
	case "fail", "failed", "blocked", "reject", "rejected", "不通过", "阻断":
		return "fail"
	case "unknown", "partial", "unverified", "uncertain":
		return "unknown"
	default:
		return ""
	}
}

func cleanStrings(items []string) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		if t := strings.TrimSpace(item); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func nonNilSlice(items []string) []string {
	if items == nil {
		return []string{}
	}
	return items
}

func nonNilAC(items []domain.CodeReviewAC) []domain.CodeReviewAC {
	if items == nil {
		return []domain.CodeReviewAC{}
	}
	return items
}

func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := gitOutputRaw(ctx, dir, args...)
	return strings.TrimSpace(out), err
}

func gitOutputRaw(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("%s", msg)
	}
	return stdout.String(), nil
}
