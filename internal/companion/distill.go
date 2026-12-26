package companion

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"agentflow/internal/domain"
)

// TasteDimensionSpec describes one of the 6 engineering taste dimensions tracked by the distillation graph.
type TasteDimensionSpec struct {
	ID          string
	Label       string
	Description string
	Keywords    []string
}

// TasteDimensions defines the canonical 6 dimensions for self-distillation completeness checks.
var TasteDimensions = []TasteDimensionSpec{
	{
		ID:          "architecture",
		Label:       "架构边界与分层",
		Description: "模块拆分、包边界、接口解耦、数据流向与演进方向",
		Keywords:    []string{"架构", "分层", "解耦", "模块", "拆分", "边界", "单二进制", "平行分支", "并行", "独立", "architecture", "decouple", "module", "boundary", "layer", "isolated", "monolith"},
	},
	{
		ID:          "coding_taste",
		Label:       "编码品味与风格",
		Description: "命名约定、函数粒度、UI/UX 克制感与代码可读性偏好",
		Keywords:    []string{"风格", "品味", "优雅", "简洁", "可读", "注释", "命名", "复刻", "轻量", "复用", "ui", "ux", "tui", "style", "clean", "concise", "readable", "refactor", "helper", "lint"},
	},
	{
		ID:          "anti_pattern",
		Label:       "避坑红线与纠偏",
		Description: "明确禁止的做法、踩过的坑、不准碰的安全/环境底线",
		Keywords:    []string{"不要", "禁止", "别", "不能", "切忌", "千万", "不要再", "避免", "绕过", "踩坑", "别碰", "绝不", "never", "avoid", "do not", "don't", "forbidden", "stop ", "no longer"},
	},
	{
		ID:          "workflow",
		Label:       "研发协作与流程",
		Description: "分支策略、提交流程、测试验收、审査打回与交付节奏",
		Keywords:    []string{"流程", "分支", "worktree", "提交", "审核", "审查", "测试", "验收", "同步", "协作", "回滚", "发布", "workflow", "branch", "commit", "review", "test", "verify", "deploy", "sop"},
	},
	{
		ID:          "domain_rule",
		Label:       "业务规则与约束",
		Description: "核心业务概念、权限模型、租户/项目归属与领域知识",
		Keywords:    []string{"业务", "需求", "规则", "权限", "租户", "客户", "知识库", "知识图谱", "蒸馏", "知识", "看板", "domain", "business", "tenant", "permission", "requirement", "knowledge", "kb"},
	},
	{
		ID:          "tooling",
		Label:       "工具链与环境约定",
		Description: "本机/Mac mini 工具、端口、CLI、IDE 唤醒与上下文注入方式",
		Keywords:    []string{"工具", "终端", "桌面", "mcp", "cli", "cursor", "claude", "codex", "gemini", "mac", "mini", "docker", "ssh", "端口", "环境", "脚本", "sqlite", "pty", "xterm", "tool", "env"},
	},
}

// TasteAtom represents a distilled personal engineering preference / lesson.
type TasteAtom struct {
	ID              string  `json:"id"`
	Dimension       string  `json:"dimension"`
	Title           string  `json:"title"`
	Rule            string  `json:"rule"`
	Rationale       string  `json:"rationale,omitempty"`
	EvidenceQuote   string  `json:"evidenceQuote,omitempty"`
	SourceTool       string  `json:"sourceTool"` // work_item | claude | codex | cursor | workbuddy | companion | manual
	SourceSessionID  string  `json:"sourceSessionId,omitempty"`
	SourceWorkItemID string  `json:"sourceWorkItemId,omitempty"`
	Project          string  `json:"project,omitempty"`
	Frequency        int     `json:"frequency"`
	Confidence       float64 `json:"confidence"`
	Status           string  `json:"status"` // candidate | approved | published | dismissed
	SharedKBID       string  `json:"sharedKbId,omitempty"`
	RuleID           string  `json:"ruleId,omitempty"`
	UpdatedAt        string  `json:"updatedAt"`
}

// DimensionCoverage reports distillation completeness for one engineering dimension.
type DimensionCoverage struct {
	ID             string `json:"id"`
	Label          string `json:"label"`
	Description    string `json:"description"`
	DistilledCount int    `json:"distilledCount"` // approved + published
	CandidateCount int    `json:"candidateCount"`
	RemoteKBCount  int    `json:"remoteKbCount"`
	Saturation     int    `json:"saturation"` // 0..100
	Status         string `json:"status"`     // distilled | partial | blindspot
}

// GraphNode is rendered in the interactive SVG Distillation Coverage Graph.
type GraphNode struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"` // root | dimension | atom | remote_kb
	Label     string `json:"label"`
	Dimension string `json:"dimension,omitempty"`
	Status    string `json:"status,omitempty"`
	Score     int    `json:"score,omitempty"`
	Meta      string `json:"meta,omitempty"`
}

// GraphEdge connects nodes in the Distillation Coverage Graph.
type GraphEdge struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Label string `json:"label,omitempty"`
}

// DistillationReport bundles extracted Taste atoms, per-dimension completeness, and graph topology.
type DistillationReport struct {
	GeneratedAt     string              `json:"generatedAt"`
	OverallScore    int                 `json:"overallScore"`
	SessionCounts   map[string]int      `json:"sessionCounts"`
	TotalMessages   int                 `json:"totalMessages"`
	Dimensions      []DimensionCoverage `json:"dimensions"`
	Atoms           []TasteAtom         `json:"atoms"`
	Nodes           []GraphNode         `json:"nodes"`
	Edges           []GraphEdge         `json:"edges"`
	BlindSpotAdvice []string            `json:"blindSpotAdvice"`
}

var directivePattern = regexp.MustCompile(`(?i)(不要再|不要搞|不要|千万别|绝对不能|切忌|禁止|避免|必须|一定要|应该|尽量|优先|统一|记住|原则|规范|习惯|风格|品味|核心思路|设计上|架构|解耦|拆分|不要用|别用|别去|must|never|avoid|prefer|always|do not|don't|should not|make sure)`)

// TasteStorePath returns the persisted taste.json path.
func TasteStorePath() string {
	return filepath.Join(HomeDir(), "taste.json")
}

// LoadTasteStore loads user-curated Taste atoms from taste.json.
func LoadTasteStore() ([]TasteAtom, error) {
	raw, err := os.ReadFile(TasteStorePath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []TasteAtom{}, nil
		}
		return nil, err
	}
	var atoms []TasteAtom
	if err := json.Unmarshal(raw, &atoms); err != nil {
		return nil, err
	}
	return atoms, nil
}

// SaveTasteStore writes Taste atoms to taste.json.
func SaveTasteStore(atoms []TasteAtom) error {
	if err := os.MkdirAll(filepath.Dir(TasteStorePath()), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(atoms, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(TasteStorePath(), raw, 0o600)
}

func ensureAtomIdentity(atom *TasteAtom) {
	if strings.TrimSpace(atom.Dimension) == "" {
		atom.Dimension = classifyTasteDimension(atom.Rule + " " + atom.Title)
	}
	if strings.TrimSpace(atom.ID) == "" {
		atom.ID = hashAtomID(atom.Dimension, atom.Rule)
	}
}

var tasteMu sync.Mutex

// UpsertTasteAtom creates or updates a curated Taste atom in taste.json.
func UpsertTasteAtom(atom TasteAtom) (TasteAtom, error) {
	tasteMu.Lock()
	defer tasteMu.Unlock()
	atoms, err := LoadTasteStore()
	if err != nil {
		return atom, err
	}
	ensureAtomIdentity(&atom)
	if strings.TrimSpace(atom.Status) == "" {
		atom.Status = "approved"
	}
	if atom.Frequency < 1 {
		atom.Frequency = 1
	}
	if atom.Confidence <= 0 {
		atom.Confidence = 0.85
	}
	atom.Title = truncateRunes(strings.TrimSpace(atom.Title), 44)
	if atom.Title == "" {
		atom.Title = truncateRunes(strings.TrimSpace(atom.Rule), 36)
	}
	atom.Rule = redactSecrets(strings.TrimSpace(atom.Rule))
	atom.UpdatedAt = time.Now().UTC().Format(time.RFC3339)

	replaced := false
	for i := range atoms {
		if atoms[i].ID == atom.ID {
			if atom.EvidenceQuote == "" {
				atom.EvidenceQuote = atoms[i].EvidenceQuote
			}
			if atom.SourceTool == "" {
				atom.SourceTool = atoms[i].SourceTool
			}
			if atom.Project == "" {
				atom.Project = atoms[i].Project
			}
			if atom.SharedKBID == "" {
				atom.SharedKBID = atoms[i].SharedKBID
			}
			atoms[i] = atom
			replaced = true
			break
		}
	}
	if !replaced {
		atoms = append(atoms, atom)
	}
	return atom, SaveTasteStore(atoms)
}

// AnalyzeDistillation extracts candidate Taste atoms from harvested desktop/TUI sessions,
// merges them with persisted atoms and remote Webuddy KB items, and builds the coverage graph.
func AnalyzeDistillation(summary HarvestSummary, remoteKB []SharedKBItem, saved []TasteAtom) DistillationReport {
	now := time.Now().UTC().Format(time.RFC3339)
	merged := map[string]*TasteAtom{}
	for _, s := range saved {
		cp := s
		merged[cp.ID] = &cp
	}

	totalMsgs := 0
	for _, sess := range summary.Sessions {
		totalMsgs += len(sess.Messages)
		for _, msg := range sess.Messages {
			for _, cand := range extractDirectivesFromText(msg.Text) {
				dim := classifyTasteDimension(cand)
				id := hashAtomID(dim, cand)
				if existing, ok := merged[id]; ok {
					if existing.Status == "dismissed" {
						continue
					}
					existing.Frequency++
					if existing.Confidence < 0.96 {
						existing.Confidence = minFloat(0.96, existing.Confidence+0.06)
					}
					continue
				}
				merged[id] = &TasteAtom{
					ID:              id,
					Dimension:       dim,
					Title:           buildAtomTitle(cand),
					Rule:            cand,
					EvidenceQuote:   truncateRunes(msg.Text, 180),
					SourceTool:      sess.Source,
					SourceSessionID: sess.ID,
					Project:         sess.Project,
					Frequency:       1,
					Confidence:      scoreDirectiveConfidence(cand, sess.Source),
					Status:          "candidate",
					UpdatedAt:       firstNonEmptyStr(sess.UpdatedAt, now),
				}
			}
		}
	}

	// Count remote KB items mapped per dimension.
	remoteByDim := map[string][]SharedKBItem{}
	for _, kb := range remoteKB {
		dim := classifyTasteDimension(kb.Title + " " + kb.Summary + " " + strings.Join(kb.Tags, " "))
		remoteByDim[dim] = append(remoteByDim[dim], kb)
	}

	atoms := make([]TasteAtom, 0, len(merged))
	for _, a := range merged {
		if a.Status == "dismissed" {
			continue
		}
		atoms = append(atoms, *a)
	}
	sort.Slice(atoms, func(i, j int) bool {
		if statusRank(atoms[i].Status) != statusRank(atoms[j].Status) {
			return statusRank(atoms[i].Status) < statusRank(atoms[j].Status)
		}
		if atoms[i].Frequency != atoms[j].Frequency {
			return atoms[i].Frequency > atoms[j].Frequency
		}
		return atoms[i].Confidence > atoms[j].Confidence
	})
	if len(atoms) > 80 {
		atoms = atoms[:80]
	}

	dimensions := make([]DimensionCoverage, 0, len(TasteDimensions))
	nodes := []GraphNode{{
		ID:    "root",
		Kind:  "root",
		Label: "我的工程品味与知识大脑",
		Meta:  fmt.Sprintf("%d 条候选/已确认规则 · %d 条云端共享知识", len(atoms), len(remoteKB)),
	}}
	edges := []GraphEdge{}
	advice := []string{}

	satSum := 0
	for _, spec := range TasteDimensions {
		distilledCnt := 0
		candCnt := 0
		var topAtoms []TasteAtom
		for _, a := range atoms {
			if a.Dimension != spec.ID {
				continue
			}
			if a.Status == "approved" || a.Status == "published" {
				distilledCnt++
			} else {
				candCnt++
			}
			if len(topAtoms) < 4 {
				topAtoms = append(topAtoms, a)
			}
		}
		remCnt := len(remoteByDim[spec.ID])
		sat := computeDimensionSaturation(distilledCnt, remCnt, candCnt)
		satSum += sat
		status := "blindspot"
		if sat >= 60 {
			status = "distilled"
		} else if sat >= 20 || candCnt > 0 {
			status = "partial"
		}

		dimensions = append(dimensions, DimensionCoverage{
			ID:             spec.ID,
			Label:          spec.Label,
			Description:    spec.Description,
			DistilledCount: distilledCnt,
			CandidateCount: candCnt,
			RemoteKBCount:  remCnt,
			Saturation:     sat,
			Status:         status,
		})

		dimNodeID := "dim:" + spec.ID
		nodes = append(nodes, GraphNode{
			ID:        dimNodeID,
			Kind:      "dimension",
			Label:     spec.Label,
			Dimension: spec.ID,
			Status:    status,
			Score:     sat,
			Meta:      fmt.Sprintf("已蒸馏 %d · 待确认 %d · 云端 %d", distilledCnt, candCnt, remCnt),
		})
		edges = append(edges, GraphEdge{From: "root", To: dimNodeID})

		for _, a := range topAtoms {
			atomNodeID := "atom:" + a.ID
			nodes = append(nodes, GraphNode{
				ID:        atomNodeID,
				Kind:      "atom",
				Label:     truncateRunes(a.Title, 18),
				Dimension: spec.ID,
				Status:    a.Status,
				Score:     int(a.Confidence * 100),
				Meta:      fmt.Sprintf("[%s] %s", a.SourceTool, a.Rule),
			})
			edges = append(edges, GraphEdge{From: dimNodeID, To: atomNodeID, Label: a.SourceTool})
		}

		if status == "blindspot" {
			advice = append(advice, fmt.Sprintf("「%s」目前在个人品味与知识库中几乎为空白，建议补齐 1-2 条核心约束（%s）", spec.Label, spec.Description))
		} else if distilledCnt+remCnt == 0 && candCnt > 0 {
			advice = append(advice, fmt.Sprintf("「%s」已有 %d 条来自本地会话的待确认候选经验，确认即可纳入知识注入", spec.Label, candCnt))
		}
	}

	overall := 0
	if len(dimensions) > 0 {
		overall = satSum / len(dimensions)
	}
	nodes[0].Score = overall

	return DistillationReport{
		GeneratedAt:     now,
		OverallScore:    overall,
		SessionCounts:   summary.Counts,
		TotalMessages:   totalMsgs,
		Dimensions:      dimensions,
		Atoms:           atoms,
		Nodes:           nodes,
		Edges:           edges,
		BlindSpotAdvice: advice,
	}
}

func extractDirectivesFromText(text string) []string {
	lines := strings.FieldsFunc(text, func(r rune) bool {
		return r == '\n' || r == '。' || r == '；' || r == ';'
	})
	var out []string
	seen := map[string]bool{}
	for _, raw := range lines {
		s := strings.TrimSpace(raw)
		s = strings.TrimLeft(s, "0123456789.、-*• ")
		rCount := len([]rune(s))
		if rCount < 10 || rCount > 240 {
			continue
		}
		if looksLikeCodeOrLog(s) {
			continue
		}
		if !directivePattern.MatchString(s) {
			continue
		}
		key := normalizeDirectiveKey(s)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, s)
	}
	return out
}

func classifyTasteDimension(text string) string {
	lower := strings.ToLower(text)
	bestID := "coding_taste"
	bestScore := 0
	for _, spec := range TasteDimensions {
		score := 0
		for _, kw := range spec.Keywords {
			if strings.Contains(lower, strings.ToLower(kw)) {
				score++
			}
		}
		if score > bestScore {
			bestScore = score
			bestID = spec.ID
		}
	}
	if bestScore == 0 && (strings.Contains(lower, "不要") || strings.Contains(lower, "别") || strings.Contains(lower, "don't") || strings.Contains(lower, "never")) {
		return "anti_pattern"
	}
	return bestID
}

func buildAtomTitle(rule string) string {
	cleaned := strings.TrimSpace(strings.TrimLeft(rule, "请记住，你必须"))
	return truncateRunes(cleaned, 34)
}

func scoreDirectiveConfidence(rule, source string) float64 {
	c := 0.62
	lower := strings.ToLower(rule)
	if strings.Contains(lower, "必须") || strings.Contains(lower, "不要") || strings.Contains(lower, "禁止") || strings.Contains(lower, "never") || strings.Contains(lower, "must") {
		c += 0.14
	}
	if source == "workbuddy" || source == "companion" {
		c += 0.1
	}
	return minFloat(0.95, c)
}

func computeDimensionSaturation(distilled, remoteKB, candidates int) int {
	// Unconfirmed candidates from raw chats indicate signal exists, but never count
	// as fully distilled on their own (capped at 35% until confirmed or published to KB).
	candContribution := candidates * 5
	if candContribution > 35 {
		candContribution = 35
	}
	score := distilled*25 + remoteKB*20 + candContribution
	if score > 100 {
		return 100
	}
	return score
}

func looksLikeCodeOrLog(s string) bool {
	if strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[") || strings.HasPrefix(s, "import ") || strings.HasPrefix(s, "func ") || strings.HasPrefix(s, "const ") {
		return true
	}
	if strings.Count(s, "{")+strings.Count(s, "}") >= 4 {
		return true
	}
	if strings.Contains(s, "http://") && strings.Contains(s, "stack") {
		return true
	}
	return false
}

func normalizeDirectiveKey(s string) string {
	lower := strings.ToLower(strings.TrimSpace(s))
	replacer := strings.NewReplacer(" ", "", "\t", "", "，", "", ",", "", "。", "", ".", "", "`", "", `"`, "", "'", "")
	return replacer.Replace(lower)
}

func hashAtomID(dimension, rule string) string {
	sum := sha1.Sum([]byte(dimension + "|" + normalizeDirectiveKey(rule)))
	return "taste-" + hex.EncodeToString(sum[:6])
}

func statusRank(status string) int {
	switch status {
	case "published":
		return 0
	case "approved":
		return 1
	case "candidate":
		return 2
	default:
		return 3
	}
}

func minFloat(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

// ToDomainTasteAtom converts a local companion TasteAtom into the unified ADE domain.TasteAtom.
func ToDomainTasteAtom(a TasteAtom, defaultProjectID string) domain.TasteAtom {
	ensureAtomIdentity(&a)
	return domain.TasteAtom{
		ID:            a.ID,
		ProjectID:     firstNonEmptyStr(a.Project, defaultProjectID),
		Dimension:     a.Dimension,
		Title:         a.Title,
		Rule:          a.Rule,
		Rationale:     a.Rationale,
		EvidenceQuote: a.EvidenceQuote,
		SourceTool:       firstNonEmptyStr(a.SourceTool, "companion"),
		SourceWorkItemID: a.SourceWorkItemID,
		Frequency:        max(1, a.Frequency),
		Confidence:       a.Confidence,
		Status:           firstNonEmptyStr(a.Status, "approved"),
		SharedKBID:       a.SharedKBID,
		RuleID:           a.RuleID,
	}
}

// FromDomainTasteAtom converts a server domain.TasteAtom into the local companion TasteAtom.
func FromDomainTasteAtom(d domain.TasteAtom) TasteAtom {
	updated := ""
	if !d.UpdatedAt.IsZero() {
		updated = d.UpdatedAt.UTC().Format(time.RFC3339)
	}
	return TasteAtom{
		ID:            d.ID,
		Dimension:     d.Dimension,
		Title:         d.Title,
		Rule:          d.Rule,
		Rationale:     d.Rationale,
		EvidenceQuote: d.EvidenceQuote,
		SourceTool:       firstNonEmptyStr(d.SourceTool, "work_item"),
		SourceWorkItemID: d.SourceWorkItemID,
		Project:          d.ProjectID,
		Frequency:        max(1, d.Frequency),
		Confidence:       d.Confidence,
		Status:           firstNonEmptyStr(d.Status, "candidate"),
		SharedKBID:       d.SharedKBID,
		RuleID:           d.RuleID,
		UpdatedAt:     updated,
	}
}

// MergeServerTasteAtoms persists server-derived or updated TasteAtoms into local taste.json.
func MergeServerTasteAtoms(serverAtoms []domain.TasteAtom) ([]TasteAtom, error) {
	tasteMu.Lock()
	defer tasteMu.Unlock()
	local, err := LoadTasteStore()
	if err != nil {
		return nil, err
	}
	byID := make(map[string]TasteAtom, len(local))
	order := make([]string, 0, len(local)+len(serverAtoms))
	for _, a := range local {
		byID[a.ID] = a
		order = append(order, a.ID)
	}
	changed := false
	for _, sd := range serverAtoms {
		converted := FromDomainTasteAtom(sd)
		ensureAtomIdentity(&converted)
		if cur, ok := byID[converted.ID]; ok {
			if statusRank(converted.Status) < statusRank(cur.Status) || (converted.SharedKBID != "" && cur.SharedKBID == "") {
				if converted.EvidenceQuote == "" {
					converted.EvidenceQuote = cur.EvidenceQuote
				}
				if converted.SourceSessionID == "" {
					converted.SourceSessionID = cur.SourceSessionID
				}
				byID[converted.ID] = converted
				changed = true
			}
			continue
		}
		byID[converted.ID] = converted
		order = append(order, converted.ID)
		changed = true
	}
	out := make([]TasteAtom, 0, len(order))
	for _, id := range order {
		out = append(out, byID[id])
	}
	if changed {
		if err := SaveTasteStore(out); err != nil {
			return out, err
		}
	}
	return out, nil
}

// BuildSyncedTasteReport harvests local CLI sessions, syncs local taste atoms with /api/v1/taste/*,
// merges server-side distilled atoms back to taste.json, and produces the unified DistillationReport.
func (s *Service) BuildSyncedTasteReport(ctx context.Context, projectID string) (DistillationReport, *domain.TasteReport, HarvestSummary, error) {
	summary := HarvestLocalSessions(nil)
	saved, _ := LoadTasteStore()

	var serverRep *domain.TasteReport
	api := s.API()
	if api != nil && strings.TrimSpace(s.Config().ServerURL) != "" {
		if len(saved) > 0 {
			toPush := make([]domain.TasteAtom, 0, len(saved))
			for _, a := range saved {
				if a.Status == "dismissed" {
					continue
				}
				toPush = append(toPush, ToDomainTasteAtom(a, projectID))
			}
			if len(toPush) > 0 {
				_, _ = api.UpsertServerTasteAtoms(ctx, projectID, toPush)
			}
		}
		if rep, err := api.GetTasteReport(ctx, projectID); err == nil {
			serverRep = &rep
			if merged, mErr := MergeServerTasteAtoms(rep.Atoms); mErr == nil {
				saved = merged
			}
		}
	}

	var remoteKB []SharedKBItem
	if api != nil && strings.TrimSpace(s.Config().ServerURL) != "" {
		if items, err := api.ListSharedKBForProject(ctx, "", "", projectID); err == nil {
			remoteKB = items
		} else if items, err := api.ListSharedKB(ctx, "", ""); err == nil {
			remoteKB = items
		}
	}

	rep := AnalyzeDistillation(summary, remoteKB, saved)
	return rep, serverRep, summary, nil
}

// SyncAndSaveTasteAtom saves one or more TasteAtoms to local taste.json and pushes them to /api/v1/taste/atoms.
func (s *Service) SyncAndSaveTasteAtom(ctx context.Context, projectID string, atom TasteAtom) (TasteAtom, []domain.TasteAtom, error) {
	saved, err := UpsertTasteAtom(atom)
	if err != nil {
		return saved, nil, err
	}
	if s.API() != nil && strings.TrimSpace(s.Config().ServerURL) != "" {
		serverAtoms, err := s.API().UpsertServerTasteAtoms(ctx, projectID, []domain.TasteAtom{ToDomainTasteAtom(saved, projectID)})
		return saved, serverAtoms, err
	}
	return saved, nil, nil
}

// PublishTasteAtomToServer ensures the atom is synced to /api/v1/taste/atoms, publishes it via
// POST /api/v1/taste/publish (creating SharedKnowledgeItem + optional RuleDefinition), and updates taste.json.
func (s *Service) PublishTasteAtomToServer(ctx context.Context, atomID string, atom *TasteAtom, projectID, scope string, mandatory, promoteAsRule bool) (map[string]any, TasteAtom, error) {
	s.publishMu.Lock()
	defer s.publishMu.Unlock()

	var target TasteAtom
	if atom != nil && strings.TrimSpace(atom.Rule) != "" {
		target = *atom
		ensureAtomIdentity(&target)
	} else if strings.TrimSpace(atomID) != "" {
		saved, err := LoadTasteStore()
		if err != nil {
			return nil, target, err
		}
		for _, a := range saved {
			if a.ID == strings.TrimSpace(atomID) {
				target = a
				break
			}
		}
		if target.ID == "" {
			target.ID = strings.TrimSpace(atomID)
		}
	}

	if target.ID == "" && strings.TrimSpace(target.Rule) == "" {
		return nil, target, errors.New("atomId or atom.rule is required")
	}

	if strings.TrimSpace(target.Rule) != "" {
		stored, err := LoadTasteStore()
		if err == nil {
			for _, a := range stored {
				if a.ID == target.ID && a.Status == "published" && a.SharedKBID != "" {
					return map[string]any{
						"ok":           true,
						"deduplicated": true,
						"atom":         a,
						"remote":       map[string]any{"deduplicated": true, "item": map[string]any{"id": a.SharedKBID}},
					}, a, nil
				}
			}
		}
		savedLocal, err := UpsertTasteAtom(target)
		if err == nil {
			target = savedLocal
		}
		if s.API() != nil && strings.TrimSpace(s.Config().ServerURL) != "" {
			_, _ = s.API().UpsertServerTasteAtoms(ctx, projectID, []domain.TasteAtom{ToDomainTasteAtom(target, projectID)})
		}
	}

	if s.API() == nil || strings.TrimSpace(s.Config().ServerURL) == "" {
		return nil, target, errors.New("serverUrl is not configured")
	}
	resp, err := s.API().PublishServerTasteAtom(ctx, target.ID, projectID, scope, mandatory, promoteAsRule)
	if err != nil {
		return nil, target, err
	}

	if srvAtomMap, ok := resp["atom"].(map[string]any); ok {
		if target.Rule == "" {
			target.Rule = strField(srvAtomMap, "rule")
		}
		if target.Title == "" {
			target.Title = strField(srvAtomMap, "title")
		}
		if target.Dimension == "" {
			target.Dimension = strField(srvAtomMap, "dimension")
		}
	}
	target.Status = "published"
	if kbMap, ok := resp["knowledgeItem"].(map[string]any); ok {
		if id := strField(kbMap, "id"); id != "" {
			target.SharedKBID = id
		}
	}
	if strings.TrimSpace(target.Rule) != "" {
		if updated, uErr := UpsertTasteAtom(target); uErr == nil {
			target = updated
		}
	}
	return resp, target, nil
}
