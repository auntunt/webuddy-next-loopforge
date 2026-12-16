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
	collabActiveCmdStatuses  = []string{"queued", "claimed", "awaiting_stop"}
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
		raw := strings.TrimSpace(entries[i].MetaJSON)
		if raw == "" || !strings.Contains(raw, "reopenReason") {
			continue
		}
		var em struct {
			ReopenReason     any    `json:"reopenReason"`
			ReopenReasonText string `json:"reopenReasonText"`
			Round            int    `json:"round"`
		}
		if json.Unmarshal([]byte(raw), &em) != nil || em.Round != round {
			continue
		}
		if txt := strings.TrimSpace(em.ReopenReasonText); txt != "" {
			return txt
		}
		if s, ok := em.ReopenReason.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
		if b, ok := em.ReopenReason.(bool); ok && b {
			if txt := strings.TrimSpace(entries[i].BodyMarkdown); txt != "" {
				return txt
			}
		}
	}
	return ""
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

func canViewTakeoverPrivateNote(actorUID int64, req *collabTakeoverRequest, canWrite bool) bool {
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
	return canWrite && req.Status != "cancelled"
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
