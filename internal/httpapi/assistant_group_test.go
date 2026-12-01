package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"github.com/gin-gonic/gin"
)

func TestAssistantGroupCollabSplitShareAndIssueRoom(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(store.Close)
	owner := domain.User{ID: 201, LoginName: "alice"}
	teammate := domain.User{ID: 202, LoginName: "bob"}
	proj := domain.Project{
		ID:      "proj-group-test",
		Name:    "报销系统",
		OwnerID: owner.ID,
		Members: []domain.ProjectMember{
			{UserID: owner.ID, Role: "owner"},
			{UserID: teammate.ID, Role: "member"},
		},
	}
	if err := store.PutProject(proj); err != nil {
		t.Fatalf("put project: %v", err)
	}
	issue := domain.Issue{
		ID:          "issue-grp-1",
		ProjectID:   proj.ID,
		Title:       "报销导出 Excel 增加金额汇总行",
		Description: "需要在月度核算表底部追加汇总行并校验精度",
		Status:      "backlog",
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}
	if err := store.PutIssue(issue); err != nil {
		t.Fatalf("put issue: %v", err)
	}

	h := &assistantHandlers{deps: &deps{repo: store}}
	now := time.Now().UTC()
	baseSess := domain.AssistantSession{
		ID:        "sess-group-1",
		UserID:    owner.ID,
		ProjectID: proj.ID,
		Title:     "导出问题排查",
		Messages: []domain.AssistantMessage{
			{Role: "user", Content: "先看一下导出逻辑在哪里", AuthorID: owner.ID, AuthorName: owner.LoginName, CreatedAt: now},
			{Role: "assistant", Content: "在 server/export.js 第 42 行。", CreatedAt: now},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.PutAssistantSession(owner.ID, baseSess); err != nil {
		t.Fatalf("put session: %v", err)
	}

	// 1. Convert to group mode + enable mentionOnly + invite bob + create read-only share link
	c1, rec1 := workbenchContext(owner, http.MethodPut, "/api/assistant/sessions/"+baseSess.ID+"/group",
		bytes.NewBufferString(`{"groupMode":true,"mentionOnly":true,"invitedUserIds":[`+jsonInt64(teammate.ID)+`],"shareLinkAction":"create"}`))
	c1.Params = append(c1.Params, gin.Param{Key: "id", Value: baseSess.ID})
	h.updateSessionGroup(c1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("updateSessionGroup status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	var updated domain.AssistantSession
	if err := json.Unmarshal(rec1.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode updated: %v", err)
	}
	if !updated.GroupMode || !updated.MentionOnly || updated.ShareToken == "" {
		t.Fatalf("expected groupMode/mentionOnly/shareToken set, got %+v", updated)
	}

	// 2. Teammate (bob) posts a human-only discussion note without triggering AI
	c2, rec2 := workbenchContext(teammate, http.MethodPost, "/api/assistant/sessions/"+baseSess.ID+"/note",
		bytes.NewBufferString(`{"content":"我先核对一下财务口径，稍后 @Webuddy 改代码"}`))
	c2.Params = append(c2.Params, gin.Param{Key: "id", Value: baseSess.ID})
	h.postGroupNote(c2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("postGroupNote status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	var afterNote domain.AssistantSession
	_ = json.Unmarshal(rec2.Body.Bytes(), &afterNote)
	if len(afterNote.Messages) != 3 || afterNote.Messages[2].AuthorName != "bob" {
		t.Fatalf("expected bob's note appended as 3rd message, got %+v", afterNote.Messages)
	}

	// 3. Split sub-topic from message index 1 (assistant message) as a new group
	c3, rec3 := workbenchContext(teammate, http.MethodPost, "/api/assistant/sessions/"+baseSess.ID+"/split",
		bytes.NewBufferString(`{"messageIndex":1,"title":"导出精度专项排查","asGroup":true,"mentionOnly":true}`))
	c3.Params = append(c3.Params, gin.Param{Key: "id", Value: baseSess.ID})
	h.splitSessionTopic(c3)
	if rec3.Code != http.StatusCreated {
		t.Fatalf("splitSessionTopic status=%d body=%s", rec3.Code, rec3.Body.String())
	}
	var splitResp struct {
		Branch domain.AssistantSession `json:"branch"`
		Parent domain.AssistantSession `json:"parent"`
	}
	_ = json.Unmarshal(rec3.Body.Bytes(), &splitResp)
	if splitResp.Branch.Title != "导出精度专项排查" || !splitResp.Branch.GroupMode || len(splitResp.Branch.Messages) != 2 {
		t.Fatalf("unexpected branch: %+v", splitResp.Branch)
	}
	if len(splitResp.Parent.ChildBranches) != 1 || splitResp.Parent.ChildBranches[0].SessionID != splitResp.Branch.ID {
		t.Fatalf("expected parent childBranches to record link, got %+v", splitResp.Parent.ChildBranches)
	}

	// 4. Read-only share token returns session, and revoking invalidates it
	c4, rec4 := workbenchContext(teammate, http.MethodGet, "/api/assistant/shared/"+updated.ShareToken, bytes.NewBuffer(nil))
	c4.Params = append(c4.Params, gin.Param{Key: "token", Value: updated.ShareToken})
	h.sharedSessionByToken(c4)
	if rec4.Code != http.StatusOK {
		t.Fatalf("sharedSessionByToken status=%d body=%s", rec4.Code, rec4.Body.String())
	}
	cRev, recRev := workbenchContext(owner, http.MethodPut, "/api/assistant/sessions/"+baseSess.ID+"/group",
		bytes.NewBufferString(`{"shareLinkAction":"revoke"}`))
	cRev.Params = append(cRev.Params, gin.Param{Key: "id", Value: baseSess.ID})
	h.updateSessionGroup(cRev)
	if recRev.Code != http.StatusOK {
		t.Fatalf("revoke status=%d", recRev.Code)
	}
	c4b, rec4b := workbenchContext(teammate, http.MethodGet, "/api/assistant/shared/"+updated.ShareToken, bytes.NewBuffer(nil))
	c4b.Params = append(c4b.Params, gin.Param{Key: "token", Value: updated.ShareToken})
	h.sharedSessionByToken(c4b)
	if rec4b.Code != http.StatusNotFound {
		t.Fatalf("expected 404 after revoke, got %d", rec4b.Code)
	}

	// 5. Issue auto-creates group session idempotently
	c5, rec5 := workbenchContext(owner, http.MethodPost, "/api/issues/"+issue.ID+"/group-session", bytes.NewBuffer(nil))
	c5.Params = append(c5.Params, gin.Param{Key: "id", Value: issue.ID})
	h.ensureIssueGroupSession(c5)
	if rec5.Code != http.StatusCreated {
		t.Fatalf("ensureIssueGroupSession create status=%d body=%s", rec5.Code, rec5.Body.String())
	}
	var room1 struct {
		Created bool                    `json:"created"`
		Session domain.AssistantSession `json:"session"`
	}
	_ = json.Unmarshal(rec5.Body.Bytes(), &room1)
	if !room1.Created || !room1.Session.GroupMode || room1.Session.IssueID != issue.ID {
		t.Fatalf("unexpected created issue room: %+v", room1)
	}
	// Second call by bob reuses the same room
	c5b, rec5b := workbenchContext(teammate, http.MethodPost, "/api/issues/"+issue.ID+"/group-session", bytes.NewBuffer(nil))
	c5b.Params = append(c5b.Params, gin.Param{Key: "id", Value: issue.ID})
	h.ensureIssueGroupSession(c5b)
	if rec5b.Code != http.StatusOK {
		t.Fatalf("ensureIssueGroupSession reuse status=%d body=%s", rec5b.Code, rec5b.Body.String())
	}
	var room2 struct {
		Created bool                    `json:"created"`
		Session domain.AssistantSession `json:"session"`
	}
	_ = json.Unmarshal(rec5b.Body.Bytes(), &room2)
	if room2.Created || room2.Session.ID != room1.Session.ID {
		t.Fatalf("expected idempotent reuse of %s, got %+v", room1.Session.ID, room2)
	}
}

func jsonInt64(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
