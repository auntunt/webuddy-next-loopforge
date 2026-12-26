package httpapi

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
)

// tasteKnowledgeCoordinatorMu serializes linked SharedKB + RuleDefinition + TasteAtom
// publish/revoke transactions so compensation rollbacks can never overwrite a newer commit.
var tasteKnowledgeCoordinatorMu sync.Mutex

type tasteHandlers struct {
	*deps
	workItems *workItemsHandlers
}

func classifyTasteDimension(text string) string {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return "workflow"
	}
	bestDim := "workflow"
	bestHits := 0
	for _, spec := range domain.TasteDimensionSpecs {
		hits := 0
		for _, kw := range spec.Keywords {
			if strings.Contains(lower, strings.ToLower(kw)) {
				hits++
			}
		}
		if hits > bestHits {
			bestHits = hits
			bestDim = spec.ID
		}
	}
	return bestDim
}

func isValidTasteDimension(dim string) bool {
	for _, spec := range domain.TasteDimensionSpecs {
		if spec.ID == dim {
			return true
		}
	}
	return false
}

func (h *workItemsHandlers) autoDistillTasteFromText(wi domain.WorkItem, candidateID, text, sourceKind string) *domain.TasteAtom {
	clean := strings.TrimSpace(text)
	if clean == "" || h.repo == nil {
		return nil
	}
	tid := defaultTenantStore.projectTenant(wi.ProjectID)
	dim := classifyTasteDimension(clean)
	titlePrefix := "交付经验"
	switch sourceKind {
	case "review_return":
		titlePrefix = "复核打回纠偏"
	case "signoff_return":
		titlePrefix = "业务签收打回"
	case "decision":
		titlePrefix = "团队决议约束"
	case "run_failed":
		titlePrefix = "SOP 失败教训"
	case "signoff_note":
		titlePrefix = "验收确认要点"
	}
	shortTitle := clean
	if r := []rune(shortTitle); len(r) > 36 {
		shortTitle = string(r[:36]) + "…"
	}
	atom, err := h.repo.UpsertTasteAtom(domain.TasteAtom{
		TenantID:          tid,
		UserID:            wi.AssigneeUserID,
		ProjectID:         wi.ProjectID,
		Dimension:         dim,
		Title:             titlePrefix + "：" + shortTitle,
		Rule:              clean,
		Rationale:         fmt.Sprintf("自动蒸馏自工作项 %s (%s)", nonEmptyStr(wi.Key, wi.ID), sourceKind),
		EvidenceQuote:     clean,
		SourceTool:        "work_item",
		SourceWorkItemID:  wi.ID,
		SourceCandidateID: candidateID,
		Frequency:         1,
		Confidence:        0.82,
		Status:            "candidate",
	})
	if err != nil {
		return nil
	}
	if wi.ProjectID != "" {
		defaultEventHub.publish("taste_changed", wi.ProjectID, atom.ID)
	} else {
		defaultADEUserEventHub.publish("taste_changed", "", atom.ID, atom.UserID)
	}
	return &atom
}

func (h *tasteHandlers) resolveTenantAndProject(c *gin.Context, explicitProjectID string) (tenantID, projectID string, userID int64, ok bool) {
	projectID = strings.TrimSpace(explicitProjectID)
	if projectID == "" {
		projectID = strings.TrimSpace(c.Query("projectId"))
	}
	if authRequired() {
		u, uok := h.requestUser(c.Request, true)
		if !uok || u == nil || u.ID <= 0 {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
			return "", "", 0, false
		}
		userID = u.ID
		if projectID != "" && !h.requireProjectReader(c, projectID) {
			return "", "", 0, false
		}
		tenantID = defaultTenantStore.activeTenantForUser(u.ID, h.isPlatformAdmin(c.Request))
	} else {
		if u, uok := h.requestUser(c.Request, true); uok && u != nil {
			userID = u.ID
		}
	}
	if projectID != "" {
		tenantID = defaultTenantStore.projectTenant(projectID)
	}
	if tenantID == "" {
		tenantID = DefaultTenantID
	}
	return tenantID, projectID, userID, true
}

// GET /api/v1/taste/report?projectId=...
func (h *tasteHandlers) report(c *gin.Context) {
	tid, projectID, userID, ok := h.resolveTenantAndProject(c, "")
	if !ok {
		return
	}
	atoms, err := h.repo.ListTasteAtoms(repo.TasteAtomFilter{
		TenantID:  tid,
		UserID:    userID,
		ProjectID: projectID,
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	kbItems := defaultSharedKBStore.list(tid, "", "")
	if projectID != "" {
		filtered := make([]SharedKnowledgeItem, 0, len(kbItems))
		for _, it := range kbItems {
			if it.SourceProjectID == "" || it.SourceProjectID == projectID || effectiveSharedKBScope(it) == "org" {
				filtered = append(filtered, it)
			}
		}
		kbItems = filtered
	}

	nodes := []domain.TasteGraphNode{
		{ID: "root", Kind: "root", Label: "工程品味图谱 (Taste Graph)", Score: 0},
	}
	var edges []domain.TasteGraphEdge
	var dims []domain.TasteDimensionCoverage
	var advice []string

	totalScore := 0
	for _, spec := range domain.TasteDimensionSpecs {
		var distilled, candidates, published int
		for _, a := range atoms {
			if a.Dimension != spec.ID {
				continue
			}
			switch a.Status {
			case "published":
				published++
				distilled++
			case "approved":
				distilled++
			case "candidate":
				candidates++
			}
		}
		kbCount := 0
		for _, it := range kbItems {
			if classifyTasteDimension(it.Title+" "+it.Content) == spec.ID {
				kbCount++
			}
		}
		sat := min(100, distilled*30+candidates*10+kbCount*15)
		status := "blindspot"
		if sat >= 60 {
			status = "distilled"
		} else if sat > 0 {
			status = "partial"
		} else {
			advice = append(advice, fmt.Sprintf("「%s」维度尚无沉淀规则，建议从近期打回/决议记录中蒸馏", spec.Label))
		}
		totalScore += sat
		dims = append(dims, domain.TasteDimensionCoverage{
			ID:             spec.ID,
			Label:          spec.Label,
			Description:    spec.Description,
			DistilledCount: distilled,
			CandidateCount: candidates,
			PublishedCount: published + kbCount,
			Saturation:     sat,
			Status:         status,
		})
		dimNodeID := "dim:" + spec.ID
		nodes = append(nodes, domain.TasteGraphNode{
			ID:        dimNodeID,
			Kind:      "dimension",
			Label:     spec.Label,
			Dimension: spec.ID,
			Status:    status,
			Score:     sat,
		})
		edges = append(edges, domain.TasteGraphEdge{From: "root", To: dimNodeID})
	}

	for _, a := range atoms {
		if a.Status == "dismissed" {
			continue
		}
		atomNodeID := "atom:" + a.ID
		nodes = append(nodes, domain.TasteGraphNode{
			ID:        atomNodeID,
			Kind:      "atom",
			Label:     a.Title,
			Dimension: a.Dimension,
			Status:    a.Status,
			Meta:      a.SourceTool,
		})
		edges = append(edges, domain.TasteGraphEdge{From: "dim:" + a.Dimension, To: atomNodeID, Label: a.Status})
		if a.SharedKBID != "" {
			kbNodeID := "kb:" + a.SharedKBID
			nodes = append(nodes, domain.TasteGraphNode{
				ID:        kbNodeID,
				Kind:      "shared_kb",
				Label:     "KB: " + a.Title,
				Dimension: a.Dimension,
				Status:    "published",
			})
			edges = append(edges, domain.TasteGraphEdge{From: atomNodeID, To: kbNodeID, Label: "published"})
		}
	}

	overall := 0
	if len(dims) > 0 {
		overall = totalScore / len(dims)
	}
	nodes[0].Score = overall

	c.JSON(http.StatusOK, domain.TasteReport{
		GeneratedAt:     time.Now().UTC(),
		TenantID:        tid,
		ProjectID:       projectID,
		OverallScore:    overall,
		Dimensions:      dims,
		Atoms:           atoms,
		Nodes:           nodes,
		Edges:           edges,
		BlindSpotAdvice: advice,
	})
}

type tasteAtomInput struct {
	ID                string  `json:"id"`
	ProjectID         string  `json:"projectId"`
	Dimension         string  `json:"dimension"`
	Title             string  `json:"title"`
	Rule              string  `json:"rule"`
	Rationale         string  `json:"rationale"`
	EvidenceQuote     string  `json:"evidenceQuote"`
	SourceTool        string  `json:"sourceTool"`
	SourceWorkItemID  string  `json:"sourceWorkItemId"`
	SourceCandidateID string  `json:"sourceCandidateId"`
	Frequency         int     `json:"frequency"`
	Confidence        float64 `json:"confidence"`
	Status            string  `json:"status"`
}

// POST /api/v1/taste/atoms
func (h *tasteHandlers) upsertAtoms(c *gin.Context) {
	var body struct {
		ProjectID string           `json:"projectId"`
		Atoms     []tasteAtomInput `json:"atoms"`
		tasteAtomInput
	}
	if !decodeLimit(c, &body, 1<<20) {
		return
	}
	inputs := body.Atoms
	if len(inputs) == 0 && (strings.TrimSpace(body.Rule) != "" || strings.TrimSpace(body.Title) != "") {
		inputs = []tasteAtomInput{body.tasteAtomInput}
	}
	if len(inputs) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "atom rule/title or atoms[] is required"})
		return
	}

	tid, projID, userID, ok := h.resolveTenantAndProject(c, body.ProjectID)
	if !ok {
		return
	}
	if authRequired() && projID != "" && !h.requireProjectWriter(c, projID) {
		return
	}
	// Pre-validate every atom's status and per-item project write access before any DB write.
	type preparedAtom struct {
		atom domain.TasteAtom
	}
	prepared := make([]preparedAtom, 0, len(inputs))
	for _, in := range inputs {
		rule := nonEmptyStr(in.Rule, in.Title)
		if rule == "" {
			continue
		}
		rawStatus := strings.ToLower(strings.TrimSpace(in.Status))
		switch rawStatus {
		case "", "candidate", "approved", "dismissed", "archived":
		case "published":
			c.JSON(http.StatusBadRequest, gin.H{"error": "不能通过 /atoms 直接写入 published 状态，请调用 /api/v1/taste/publish"})
			return
		default:
			c.JSON(http.StatusBadRequest, gin.H{"error": "不支持的经验规则状态：" + rawStatus})
			return
		}
		status := nonEmptyStr(rawStatus, "candidate")
		dim := strings.TrimSpace(in.Dimension)
		if !isValidTasteDimension(dim) {
			dim = classifyTasteDimension(in.Title + " " + rule)
		}
		pid := nonEmptyStr(in.ProjectID, projID)
		itemTID := tid
		if pid != "" {
			if authRequired() && !h.requireProjectWriter(c, pid) {
				return
			}
			itemTID = defaultTenantStore.projectTenant(pid)
			if itemTID == "" {
				itemTID = DefaultTenantID
			}
		}
		prepared = append(prepared, preparedAtom{
			atom: domain.TasteAtom{
				ID:                strings.TrimSpace(in.ID),
				TenantID:          itemTID,
				UserID:            userID,
				ProjectID:         pid,
				Dimension:         dim,
				Title:             nonEmptyStr(in.Title, rule),
				Rule:              rule,
				Rationale:         strings.TrimSpace(in.Rationale),
				EvidenceQuote:     strings.TrimSpace(in.EvidenceQuote),
				SourceTool:        nonEmptyStr(in.SourceTool, "manual"),
				SourceWorkItemID:  strings.TrimSpace(in.SourceWorkItemID),
				SourceCandidateID: strings.TrimSpace(in.SourceCandidateID),
				Frequency:         in.Frequency,
				Confidence:        in.Confidence,
				Status:            status,
			},
		})
	}
	author := "Webuddy"
	if u, ok := h.requestUser(c.Request, true); ok && u != nil {
		author = nonEmptyStr(u.ChineseName, u.LoginName)
	}
	var saved []domain.TasteAtom
	for _, item := range prepared {
		lookupID := nonEmptyStr(item.atom.ID, repo.TasteAtomDeterministicID(item.atom.TenantID, item.atom.ProjectID, item.atom.Dimension, item.atom.Rule))
		existing, found, gerr := h.repo.GetTasteAtom(lookupID)
		if gerr != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": gerr.Error()})
			return
		}
		if found {
			if strings.TrimSpace(existing.TenantID) != "" && strings.TrimSpace(item.atom.TenantID) != "" && strings.TrimSpace(existing.TenantID) != strings.TrimSpace(item.atom.TenantID) {
				c.JSON(http.StatusForbidden, gin.H{"error": "无权操作其他团队的经验规则"})
				return
			}
			if strings.TrimSpace(existing.ProjectID) != "" && strings.TrimSpace(item.atom.ProjectID) != "" && strings.TrimSpace(existing.ProjectID) != strings.TrimSpace(item.atom.ProjectID) {
				c.JSON(http.StatusBadRequest, gin.H{"error": "taste_scope_conflict: 禁止将已有经验规则跨项目改绑"})
				return
			}
			if authRequired() {
				if existing.ProjectID != "" && !h.requireProjectWriter(c, existing.ProjectID) {
					return
				}
				if existing.UserID > 0 && existing.UserID != userID && !h.isPlatformAdmin(c.Request) &&
					(existing.ProjectID == "" || !h.projectMemberWrites(existing.ProjectID, userID)) {
					c.JSON(http.StatusForbidden, gin.H{"error": "无权修改他人经验规则"})
					return
				}
			}
		}
		if item.atom.Status == "archived" {
			target := item.atom
			if found {
				target = existing
			}
			atom, err := h.revokeTasteKnowledgeAtom(target, author, "archived_via_atoms_api")
			if err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
				return
			}
			saved = append(saved, atom)
			continue
		}
		if found && existing.Status == "published" {
			if item.atom.Status != "candidate" ||
				strings.TrimSpace(item.atom.Title) != strings.TrimSpace(existing.Title) ||
				strings.TrimSpace(item.atom.Rule) != strings.TrimSpace(existing.Rule) ||
				strings.TrimSpace(item.atom.Dimension) != strings.TrimSpace(existing.Dimension) {
				c.JSON(http.StatusBadRequest, gin.H{"error": "已发布的项目经验不能通过通用接口修改内容或状态，请重新发布或先归档停用"})
				return
			}
		}
		atom, err := h.repo.UpsertTasteAtom(item.atom)
		if err != nil {
			status := http.StatusInternalServerError
			if strings.Contains(err.Error(), "taste_scope_conflict:") {
				status = http.StatusBadRequest
			}
			c.JSON(status, gin.H{"error": err.Error()})
			return
		}
		saved = append(saved, atom)
		if atom.ProjectID != "" {
			defaultEventHub.publish("taste_changed", atom.ProjectID, atom.ID)
		} else {
			defaultADEUserEventHub.publish("taste_changed", "", atom.ID, atom.UserID)
		}
	}
	var first *domain.TasteAtom
	if len(saved) > 0 {
		cp := saved[0]
		first = &cp
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "atom": first, "atoms": saved})
}

// POST /api/v1/taste/distill-from-work-item
func (h *tasteHandlers) distillFromWorkItem(c *gin.Context) {
	var in struct {
		WorkItemID string `json:"workItemId"`
		Note       string `json:"note"`
	}
	if !decodeLimit(c, &in, 256<<10) {
		return
	}
	wiID := strings.TrimSpace(in.WorkItemID)
	if wiID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "workItemId is required"})
		return
	}
	wi, found, err := h.repo.GetWorkItem(wiID)
	if err != nil || !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "work item not found"})
		return
	}
	if authRequired() && wi.ProjectID != "" && !h.requireProjectWriter(c, wi.ProjectID) {
		return
	}

	var distilled []domain.TasteAtom
	if strings.TrimSpace(in.Note) != "" {
		if a := h.workItems.autoDistillTasteFromText(wi, wi.CurrentCandidateID, in.Note, "manual"); a != nil {
			distilled = append(distilled, *a)
		}
	}
	reviews, _ := h.repo.ListWorkItemReviews(wi.ID)
	for _, rev := range reviews {
		if rev.Decision == "returned" && strings.TrimSpace(rev.Note) != "" {
			if a := h.workItems.autoDistillTasteFromText(wi, rev.CandidateID, rev.Note, "review_return"); a != nil {
				distilled = append(distilled, *a)
			}
		}
	}
	signoffs, _ := h.repo.ListWorkItemSignoffs(wi.ID)
	for _, so := range signoffs {
		if strings.TrimSpace(so.Note) != "" {
			src := "signoff_note"
			if so.Stage == domain.AcceptanceStageReturned {
				src = "signoff_return"
			}
			if a := h.workItems.autoDistillTasteFromText(wi, so.CandidateID, so.Note, src); a != nil {
				distilled = append(distilled, *a)
			}
		}
	}
	entries, _ := h.repo.ListWorkItemEntries(wi.ID)
	for _, ent := range entries {
		if (ent.Kind == domain.WorkItemEntryKindDecision || strings.EqualFold(ent.Stance, "disagree")) && strings.TrimSpace(ent.BodyMarkdown) != "" {
			if a := h.workItems.autoDistillTasteFromText(wi, ent.CandidateID, ent.BodyMarkdown, "decision"); a != nil {
				distilled = append(distilled, *a)
			}
		}
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "distilled": distilled, "count": len(distilled)})
}

// publishTasteKnowledgeAtom atomically publishes a TasteAtom into SharedKnowledgeItem
// (and optionally RuleDefinition). SharedKB upsert failure aborts publication so an atom
// is never marked "published" without actually being written to shared knowledge.
func (h *deps) publishTasteKnowledgeAtom(
	atom domain.TasteAtom,
	pid, tid, scope, author string,
	mandatory, promoteAsRule bool,
) (domain.TasteAtom, SharedKnowledgeItem, string, error) {
	tasteKnowledgeCoordinatorMu.Lock()
	defer tasteKnowledgeCoordinatorMu.Unlock()

	if strings.TrimSpace(atom.ProjectID) != "" {
		if strings.TrimSpace(pid) != "" && strings.TrimSpace(pid) != strings.TrimSpace(atom.ProjectID) {
			return atom, SharedKnowledgeItem{}, "", fmt.Errorf("taste_scope_conflict: 禁止将已绑定项目的经验规则改绑到其他项目")
		}
		pid = strings.TrimSpace(atom.ProjectID)
	}
	effectiveTID := strings.TrimSpace(tid)
	if pid != "" {
		if ptid := strings.TrimSpace(defaultTenantStore.projectTenant(pid)); ptid != "" {
			effectiveTID = ptid
		}
	}
	if effectiveTID == "" {
		effectiveTID = DefaultTenantID
	}
	if strings.TrimSpace(atom.TenantID) != "" && strings.TrimSpace(atom.TenantID) != effectiveTID {
		return atom, SharedKnowledgeItem{}, "", fmt.Errorf("taste_scope_conflict: 禁止跨团队转移或重发已有项目经验")
	}
	tid = effectiveTID
	if pid == "" {
		scope = "org"
	} else if scope == "" {
		scope = "project"
	}
	var evidenceRefs []string
	if atom.SourceWorkItemID != "" {
		evidenceRefs = append(evidenceRefs, "work_item:"+atom.SourceWorkItemID)
	}
	if atom.SourceCandidateID != "" {
		evidenceRefs = append(evidenceRefs, "candidate:"+atom.SourceCandidateID)
	}
	kbItem, rollbackKB, err := defaultSharedKBStore.upsertTasteManagedWithRollback(SharedKnowledgeItem{
		TenantID:        tid,
		Title:           atom.Title,
		Summary:         atom.Rule,
		Content:         fmt.Sprintf("%s\n\n> 来源维度：`%s` · 置信度：%.2f\n> 依据：%s", atom.Rule, atom.Dimension, atom.Confidence, nonEmptyStr(atom.EvidenceQuote, atom.Rationale)),
		SourceType:      "experience",
		SourceProjectID: pid,
		SourceRelPath:   "taste/" + atom.ID,
		EvidenceRefs:    evidenceRefs,
		Tags:            []string{"taste-graph", atom.Dimension},
		Author:          author,
		Scope:           scope,
		ApprovalStatus:  "approved",
		ApprovedBy:      author,
		ApprovedAt:      time.Now().UTC().Format(time.RFC3339),
		VerifiedByHuman: true,
		VerifiedBy:      author,
		Mandatory:       mandatory,
	})
	if err != nil {
		return atom, SharedKnowledgeItem{}, "", err
	}

	var ruleID string
	var rulePtr *domain.RuleDefinition
	if promoteAsRule && h.repo != nil {
		ruleID = repo.TasteRuleID(atom.ID)
		rd := domain.RuleDefinition{
			ID:          ruleID,
			Name:        atom.Title,
			ProjectID:   pid,
			Shared:      scope == "org",
			Description: fmt.Sprintf("由项目经验 (%s) 晋升的执行规范", atom.Dimension),
			Priority:    85,
			Content:     atom.Rule,
			UpdatedAt:   time.Now().UTC(),
		}
		rulePtr = &rd
	}

	atom.Status = "published"
	atom.SharedKBID = kbItem.ID
	atom.RuleID = ruleID
	if pid != "" {
		atom.ProjectID = pid
	}
	atom.TenantID = tid
	updatedAtom, err := h.repo.PublishTasteAtomAndRuleTx(atom, rulePtr)
	if err != nil {
		if rerr := rollbackKB(); rerr != nil {
			return atom, SharedKnowledgeItem{}, "", fmt.Errorf("保存失败且回滚共享知识失败: %w (rollback: %v)", err, rerr)
		}
		return atom, SharedKnowledgeItem{}, "", err
	}

	if pid != "" {
		defaultEventHub.publish("taste_changed", pid, updatedAtom.ID)
		defaultEventHub.publish("kb_changed", pid, kbItem.ID)
	} else {
		defaultADEUserEventHub.publish("taste_changed", "", updatedAtom.ID, updatedAtom.UserID)
	}
	return updatedAtom, kbItem, ruleID, nil
}

// revokeTasteKnowledgeAtom archives a TasteAtom and revokes its linked SharedKB item
// (plus any entry matching taste/<atom.ID>) and optional RuleDefinition so it stops being
// auto-applied immediately. Returns error if any linked active store fails to revoke.
func (h *deps) revokeTasteKnowledgeAtom(atom domain.TasteAtom, actor, reason string) (domain.TasteAtom, error) {
	tasteKnowledgeCoordinatorMu.Lock()
	defer tasteKnowledgeCoordinatorMu.Unlock()

	tid := atom.TenantID
	if tid == "" && atom.ProjectID != "" {
		tid = defaultTenantStore.projectTenant(atom.ProjectID)
	}
	if tid == "" {
		tid = DefaultTenantID
	}
	if strings.TrimSpace(reason) == "" {
		reason = "archived_by_user"
	}
	docs, err := defaultSharedKBStore.listWithError(tid, "", "")
	if err != nil {
		return atom, fmt.Errorf("读取共享知识库失败: %w", err)
	}
	relPath := "taste/" + strings.TrimSpace(atom.ID)
	var toRevoke []SharedKnowledgeItem
	seenIDs := map[string]bool{}
	for _, doc := range docs {
		if (strings.TrimSpace(atom.SharedKBID) != "" && doc.ID == strings.TrimSpace(atom.SharedKBID)) || doc.SourceRelPath == relPath {
			if !doc.Revoked && !seenIDs[doc.ID] {
				seenIDs[doc.ID] = true
				toRevoke = append(toRevoke, cloneSharedKnowledgeItem(doc))
			}
		}
	}
	var revokedPrev []SharedKnowledgeItem
	for _, prevDoc := range toRevoke {
		if err := defaultSharedKBStore.revokeByHumanStrict(tid, prevDoc.ID, actor, reason); err != nil {
			if rerr := defaultSharedKBStore.restoreItemsStrict(tid, revokedPrev); rerr != nil {
				return atom, fmt.Errorf("撤销共享知识失败且回滚失败: %w (rollback: %v)", err, rerr)
			}
			return atom, fmt.Errorf("撤销关联共享知识失败: %w", err)
		}
		revokedPrev = append(revokedPrev, prevDoc)
	}

	var ruleIDs []string
	if strings.TrimSpace(atom.RuleID) != "" {
		ruleIDs = append(ruleIDs, strings.TrimSpace(atom.RuleID))
	}
	derivedRuleID := repo.TasteRuleID(atom.ID)
	if derivedRuleID != "" && derivedRuleID != strings.TrimSpace(atom.RuleID) {
		ruleIDs = append(ruleIDs, derivedRuleID)
	}

	saved, err := h.repo.ArchiveTasteAtomAndDeleteRulesTx(atom, ruleIDs...)
	if err != nil {
		if rerr := defaultSharedKBStore.restoreItemsStrict(tid, revokedPrev); rerr != nil {
			return atom, fmt.Errorf("归档经验规则失败且回滚共享知识失败: %w (rollback: %v)", err, rerr)
		}
		return atom, fmt.Errorf("归档经验规则失败: %w", err)
	}
	if saved.ProjectID != "" {
		defaultEventHub.publish("taste_changed", saved.ProjectID, saved.ID)
		defaultEventHub.publish("kb_changed", saved.ProjectID, saved.SharedKBID)
	} else {
		defaultADEUserEventHub.publish("taste_changed", "", saved.ID, saved.UserID)
	}
	return saved, nil
}

// POST /api/v1/taste/publish
// Approves and publishes a TasteAtom into SharedKnowledgeItem (and optionally RuleDefinition),
// updating atom.Status = "published" and atom.SharedKBID.
func (h *tasteHandlers) publish(c *gin.Context) {
	var in struct {
		AtomID        string `json:"atomId"`
		ProjectID     string `json:"projectId"`
		Scope         string `json:"scope"` // project | org
		Mandatory     bool   `json:"mandatory"`
		PromoteAsRule bool   `json:"promoteAsRule"`
	}
	if !decodeLimit(c, &in, 128<<10) {
		return
	}
	atomID := strings.TrimSpace(in.AtomID)
	if atomID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "atomId is required"})
		return
	}
	atom, found, err := h.repo.GetTasteAtom(atomID)
	if err != nil || !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "taste atom not found"})
		return
	}
	pid := nonEmptyStr(in.ProjectID, atom.ProjectID)
	if authRequired() {
		u, ok := h.requestUser(c.Request, true)
		if !ok || u == nil || u.ID <= 0 {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
			return
		}
		if atom.ProjectID != "" && !h.requireProjectWriter(c, atom.ProjectID) {
			return
		}
		if pid != "" && pid != atom.ProjectID && !h.requireProjectWriter(c, pid) {
			return
		}
		if atom.UserID > 0 && atom.UserID != u.ID && !h.isPlatformAdmin(c.Request) &&
			((pid == "" || !h.projectMemberWrites(pid, u.ID)) || (atom.ProjectID != "" && !h.projectMemberWrites(atom.ProjectID, u.ID))) {
			c.JSON(http.StatusForbidden, gin.H{"error": "无权发布他人经验规则"})
			return
		}
	}

	tid := atom.TenantID
	if pid != "" {
		tid = defaultTenantStore.projectTenant(pid)
	}
	if tid == "" {
		tid = DefaultTenantID
	}
	scope := nonEmptyStr(in.Scope, "project")
	author := "Webuddy"
	if u, ok := h.requestUser(c.Request, true); ok && u != nil {
		author = nonEmptyStr(u.ChineseName, u.LoginName)
	}

	updatedAtom, kbItem, ruleID, err := h.publishTasteKnowledgeAtom(atom, pid, tid, scope, author, in.Mandatory, in.PromoteAsRule)
	if err != nil {
		status := http.StatusInternalServerError
		if strings.Contains(err.Error(), "taste_scope_conflict:") {
			status = http.StatusBadRequest
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"ok":            true,
		"atom":          updatedAtom,
		"knowledgeItem": kbItem,
		"ruleId":        ruleID,
	})
}
