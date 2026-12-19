package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

var (
	collabActiveCmdStatuses  = []string{"queued", "claimed", "awaiting_stop", "waiting_rule_fix", "waiting_catalog"}
	collabLegacyPrivNoteRe   = regexp.MustCompile(`(?m)\n{0,2}仅给接手人的留言(?:（[^）]*）)?：[^\n]*`)
	collabTestRequestRe      = regexp.MustCompile(`(?i)(新增|增加|补充|补写|加上|添加|编写)[^\n，。；]{0,16}(测试|单测|用例)|空表测试|(add|write|include)\s+(a\s+)?(unit\s+)?tests?`)
	collabTestFilePathRe     = regexp.MustCompile(`(?i)(^|/)(test_[^/]+|[^/]+_test\.[^/]+|[^/]+\.(test|spec)\.[^/]+|tests?/)`)
)

func mergeCollabCommands(groups ...[]domain.CollabCommand) []domain.CollabCommand {
	byID := make(map[string]domain.CollabCommand)
	for _, g := range groups {
		for _, cm := range g {
			if cm.ID == "" {
				continue
			}
			if prev, exists := byID[cm.ID]; !exists || cm.UpdatedAt.After(prev.UpdatedAt) {
				byID[cm.ID] = cm
			}
		}
	}
	out := make([]domain.CollabCommand, 0, len(byID))
	for _, cm := range byID {
		out = append(out, cm)
	}
	slices.SortFunc(out, func(a, b domain.CollabCommand) int {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			if a.CreatedAt.Before(b.CreatedAt) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

func listActiveCollabCommands(store *repo.Store, topicID string) ([]domain.CollabCommand, error) {
	if store == nil || strings.TrimSpace(topicID) == "" {
		return nil, nil
	}
	return store.ListCollabCommandsByFilter(topicID, collabActiveCmdStatuses, "", 0, 0)
}

func listHandoffStateCommands(store *repo.Store, topicID string) []domain.CollabCommand {
	active, _ := listActiveCollabCommands(store, topicID)
	cancels, _ := store.ListCollabCommandsByFilter(topicID, nil, "cancel", 0, 20)
	return mergeCollabCommands(active, cancels)
}

func parseReopenEntry(e domain.CollabEntry) (string, int, bool) {
	raw := strings.TrimSpace(e.MetaJSON)
	if raw == "" || !strings.Contains(raw, "reopenReason") {
		return "", 0, false
	}
	var em struct {
		ReopenReason     any    `json:"reopenReason"`
		ReopenReasonText string `json:"reopenReasonText"`
		Round            int    `json:"round"`
	}
	if json.Unmarshal([]byte(raw), &em) != nil {
		return "", 0, false
	}
	if txt := strings.TrimSpace(em.ReopenReasonText); txt != "" {
		return txt, em.Round, true
	}
	if s, ok := em.ReopenReason.(string); ok && strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s), em.Round, true
	}
	if b, ok := em.ReopenReason.(bool); ok && b {
		if txt := strings.TrimSpace(e.BodyMarkdown); txt != "" {
			return txt, em.Round, true
		}
	}
	return "", 0, false
}

func isAcceptedReceiptEntry(e domain.CollabEntry) bool {
	if e.Kind != domain.CollabEntryKindAcceptanceReceipt {
		return false
	}
	raw := strings.TrimSpace(e.MetaJSON)
	if raw == "" {
		return false
	}
	var rc struct {
		Stage string `json:"stage"`
	}
	if json.Unmarshal([]byte(raw), &rc) != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(rc.Stage), string(domain.AcceptanceStageBusinessAccepted))
}

func currentCycleBoundaryIndex(entries []domain.CollabEntry) int {
	for i := len(entries) - 1; i >= 0; i-- {
		if isAcceptedReceiptEntry(entries[i]) {
			return i
		}
		if _, _, ok := parseReopenEntry(entries[i]); ok {
			return i
		}
	}
	return -1
}

// reopenInstructionForRound extracts the reopen modification reason scoped strictly
// to the given round so claim-time rule refreshes preserve it without leaking across rounds.
func reopenInstructionForRound(entries []domain.CollabEntry, round int, cmdMetaJSON string) string {
	if strings.TrimSpace(cmdMetaJSON) != "" {
		var cm struct {
			ReopenReason string `json:"reopenReason"`
			Round        int    `json:"round"`
		}
		if json.Unmarshal([]byte(cmdMetaJSON), &cm) == nil {
			if txt := strings.TrimSpace(cm.ReopenReason); txt != "" {
				if round <= 0 || cm.Round <= 0 || cm.Round == round {
					return txt
				}
			}
		}
	}
	if round <= 0 {
		return ""
	}
	for i := len(entries) - 1; i >= 0; i-- {
		if txt, r, ok := parseReopenEntry(entries[i]); ok && r == round {
			return txt
		}
	}
	return ""
}

// activeCycleReopenInstruction resolves the reopen modification requirement active for
// the current unaccepted cycle (surviving reply, follow-up, reverify, retry, and handoff)
// while stopping strictly at any business_accepted receipt or newer reopen entry.
func activeCycleReopenInstruction(store *repo.Store, topic domain.CollabTopic, entries []domain.CollabEntry, round int, cmdMetaJSON string) string {
	if strings.EqualFold(strings.TrimSpace(topic.Status), "resolved") {
		return ""
	}
	if txt := reopenInstructionForRound(entries, round, cmdMetaJSON); txt != "" {
		return txt
	}
	if store != nil && round > 0 && strings.TrimSpace(topic.ID) != "" {
		if starts, err := store.ListCollabCommandsByFilter(topic.ID, nil, "start", round, 3); err == nil {
			for i := len(starts) - 1; i >= 0; i-- {
				if txt := reopenInstructionForRound(nil, round, starts[i].MetaJSON); txt != "" {
					return txt
				}
			}
		}
	}
	for i := len(entries) - 1; i >= 0; i-- {
		if isAcceptedReceiptEntry(entries[i]) {
			return ""
		}
		if txt, r, ok := parseReopenEntry(entries[i]); ok {
			if round <= 0 || r <= 0 || round >= r {
				return txt
			}
			return ""
		}
	}
	return ""
}

func openBlockingQuestionsForRound(entries []domain.CollabEntry, activeRound int) []domain.CollabBlockingQuestion {
	all := extractBlockingQuestionsForRound(entries, activeRound)
	var out []domain.CollabBlockingQuestion
	for _, q := range all {
		if q.Status == "" || q.Status == "open" {
			out = append(out, q)
		}
	}
	return out
}

func currentDeliveryCandidateState(entries []domain.CollabEntry) (domain.DeliveryCandidate, bool, string, string) {
	var cur domain.DeliveryCandidate
	found := false
	for _, e := range entries {
		if e.Kind != domain.CollabEntryKindDeliveryCandidate || strings.TrimSpace(e.MetaJSON) == "" {
			continue
		}
		var cand domain.DeliveryCandidate
		if json.Unmarshal([]byte(e.MetaJSON), &cand) == nil && cand.ID != "" && cand.InvalidatedByCandidateID == "" {
			cur = cand
			found = true
		}
	}
	if !found {
		return domain.DeliveryCandidate{}, false, "", ""
	}
	latestStage := ""
	latestAcceptedEnv := ""
	for _, e := range entries {
		if e.Kind != domain.CollabEntryKindAcceptanceReceipt || strings.TrimSpace(e.MetaJSON) == "" {
			continue
		}
		var rec domain.AcceptanceReceipt
		if json.Unmarshal([]byte(e.MetaJSON), &rec) == nil && rec.CandidateID == cur.ID {
			latestStage = rec.Stage
			if rec.Stage == domain.AcceptanceStageBusinessAccepted {
				latestAcceptedEnv = rec.Env
			}
		}
	}
	return cur, true, latestStage, latestAcceptedEnv
}

func isCandidateFullyAccepted(cand domain.DeliveryCandidate, latestStage, acceptedEnv string) bool {
	if cand.ID == "" || latestStage != domain.AcceptanceStageBusinessAccepted {
		return false
	}
	return cand.RequiredTargetEnv == "" || acceptedEnv == cand.RequiredTargetEnv
}

func latestBusinessAcceptedActor(entries []domain.CollabEntry, candID string) string {
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		if e.Kind != domain.CollabEntryKindAcceptanceReceipt || strings.TrimSpace(e.MetaJSON) == "" {
			continue
		}
		var rec domain.AcceptanceReceipt
		if json.Unmarshal([]byte(e.MetaJSON), &rec) != nil || rec.Stage != domain.AcceptanceStageBusinessAccepted {
			continue
		}
		if candID != "" && rec.CandidateID != candID {
			continue
		}
		if name := strings.TrimSpace(rec.ActorName); name != "" {
			return name
		}
		if name := strings.TrimSpace(rec.RecordedBy); name != "" {
			return name
		}
		if name := strings.TrimSpace(e.AuthorName); name != "" {
			return name
		}
	}
	return ""
}

func isCandidatePendingAcceptance(cand domain.DeliveryCandidate, latestStage string) bool {
	if cand.ID == "" {
		return false
	}
	if latestStage == domain.AcceptanceStageReturned || latestStage == domain.AcceptanceStageBusinessAccepted {
		return false
	}
	if cand.VerificationStatus == domain.VerificationFailed {
		return false
	}
	if cand.SourceKind == "loop_verified" && !cand.EvidenceComplete {
		return false
	}
	return true
}

func isTestAdditionRequested(instruction string) bool {
	return collabTestRequestRe.MatchString(strings.TrimSpace(instruction))
}

func hasTestChangeOrCheck(files []domain.DeliveryArtifact, checks []domain.DeliveryCheck) bool {
	for _, f := range files {
		if collabTestFilePathRe.MatchString(strings.TrimSpace(f.Path)) {
			return true
		}
	}
	for _, ck := range checks {
		st := strings.ToLower(strings.TrimSpace(ck.Status))
		if st != "passed" && st != "pass" && st != "ok" {
			continue
		}
		name := strings.ToLower(strings.TrimSpace(ck.Name))
		if strings.Contains(name, "test") || strings.Contains(name, "测试") || strings.Contains(name, "单测") || strings.Contains(name, "pytest") || strings.Contains(name, "unittest") || strings.Contains(name, "vitest") {
			return true
		}
	}
	return false
}

func canViewTakeoverPrivateNote(actorUID int64, req *collabTakeoverRequest, _ bool) bool {
	if req == nil {
		return false
	}
	if !authRequired() {
		return true
	}
	if actorUID > 0 && req.RequestedByUserID == actorUID {
		return true
	}
	if req.AssigneeUserID > 0 {
		return actorUID > 0 && req.AssigneeUserID == actorUID
	}
	if req.Status == "accepted" && req.AcceptedByUserID > 0 {
		return actorUID > 0 && req.AcceptedByUserID == actorUID
	}
	return false
}

func redactedTakeoverCopy(req *collabTakeoverRequest) *collabTakeoverRequest {
	if req == nil {
		return nil
	}
	cp := *req
	cp.PrivateNote = ""
	return &cp
}

func stripLegacyPrivateNoteBody(body string) string {
	if !strings.Contains(body, "仅给接手人的留言") {
		return body
	}
	cleaned := collabLegacyPrivNoteRe.ReplaceAllString(body, "")
	return strings.TrimSpace(cleaned)
}

func redactTakeoverEntry(e domain.CollabEntry) domain.CollabEntry {
	if e.Kind != "takeover_request" {
		return e
	}
	e.BodyMarkdown = stripLegacyPrivateNoteBody(e.BodyMarkdown)
	if strings.TrimSpace(e.MetaJSON) != "" && strings.Contains(e.MetaJSON, "privateNote") {
		var m map[string]any
		if json.Unmarshal([]byte(e.MetaJSON), &m) == nil {
			delete(m, "privateNote")
			if raw, err := json.Marshal(m); err == nil {
				e.MetaJSON = string(raw)
			}
		}
	}
	return e
}

func redactTakeoverEntries(entries []domain.CollabEntry) []domain.CollabEntry {
	if len(entries) == 0 {
		return entries
	}
	out := make([]domain.CollabEntry, len(entries))
	for i, e := range entries {
		out[i] = redactTakeoverEntry(e)
	}
	return out
}

func resolveTakeoverPrivateNote(store *repo.Store, req *collabTakeoverRequest) string {
	if req == nil {
		return ""
	}
	if store != nil && req.ID != "" {
		if n, ok, err := store.GetCollabPrivateNoteByRequestID(req.ID); err == nil && ok {
			return strings.TrimSpace(n.Body)
		}
	}
	return strings.TrimSpace(req.PrivateNote)
}

func parseHandoffCancelMeta(metaJSON string) (handoffCancel bool, activateCmdID string, newRound int, initiatedBy string, prevStatus string, prevDevID string, prevDevName string, prevLeaseID string, prevInstanceID string, supersededRound int) {
	if strings.TrimSpace(metaJSON) == "" {
		return
	}
	var cm struct {
		HandoffCancel     bool   `json:"handoffCancel"`
		ActivateCommandID string `json:"activateCommandId"`
		NewRound          int    `json:"newRound"`
		InitiatedBy       string `json:"initiatedBy"`
		PrevStatus        string `json:"prevStatus"`
		PrevDeviceID      string `json:"prevDeviceId"`
		PrevDeviceName    string `json:"prevDeviceName"`
		PrevLeaseID       string `json:"prevLeaseId"`
		PrevInstanceID    string `json:"prevInstanceId"`
		SupersededRound   int    `json:"supersededRound"`
	}
	if json.Unmarshal([]byte(metaJSON), &cm) != nil {
		return
	}
	return cm.HandoffCancel, strings.TrimSpace(cm.ActivateCommandID), cm.NewRound, strings.TrimSpace(cm.InitiatedBy), strings.TrimSpace(cm.PrevStatus), strings.TrimSpace(cm.PrevDeviceID), strings.TrimSpace(cm.PrevDeviceName), strings.TrimSpace(cm.PrevLeaseID), strings.TrimSpace(cm.PrevInstanceID), cm.SupersededRound
}
