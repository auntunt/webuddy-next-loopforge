package companion

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"

	"agentflow/internal/domain"
	"github.com/gin-gonic/gin"
)

type loopRequest struct {
	RequestID              string `json:"requestId"`
	WorkspacePath          string `json:"workspacePath"`
	WorktreeID             string `json:"worktreeId"`
	Tool                   string `json:"tool"`
	ThreadID               string `json:"threadId"`
	GoalPrompt             string `json:"goalPrompt"`
	PromptMarkdown         string `json:"promptMarkdown"`
	VerifyCmd              string `json:"verifyCmd"`
	RequireHumanAcceptance bool   `json:"requireHumanAcceptance"`
	MaxAttempts            int    `json:"maxAttempts"`
	MaxDurationSec         int    `json:"maxDurationSec"`
}

func (svc *Service) resolveLoop(ctx context.Context, id string, r loopRequest) (CollabLoopState, error) {
	s := CollabLoopState{TopicID: id, RequestID: r.RequestID, WorkspacePath: strings.TrimSpace(r.WorkspacePath), WorktreeID: r.WorktreeID, Tool: r.Tool, ThreadID: r.ThreadID, GoalPrompt: r.GoalPrompt, VerifyCmd: r.VerifyCmd, RequireHumanAcceptance: r.RequireHumanAcceptance, MaxAttempts: r.MaxAttempts, MaxDurationSec: r.MaxDurationSec}
	if s.GoalPrompt == "" {
		s.GoalPrompt = r.PromptMarkdown
	}
	if s.WorkspacePath == "" && r.WorktreeID != "" {
		if wt, ok := svc.Worktrees.Get(r.WorktreeID); ok {
			if _, err := collabWorkspace(wt.Path); err == nil {
				s.WorkspacePath = wt.Path
				s.WorktreeID = wt.ID
			}
		}
	}
	if s.WorkspacePath == "" {
		d, err := svc.API().GetCollabTopic(ctx, id)
		if err != nil {
			return s, err
		}
		s.WorktreeID = ""
		if d.Topic.ProjectID != "" {
			for _, wt := range svc.Worktrees.List(ctx, nil) {
				if wt.Exists && wt.ProjectID == d.Topic.ProjectID {
					s.WorkspacePath = wt.Path
					s.WorktreeID = wt.ID
					break
				}
			}
		}
		if s.WorkspacePath == "" {
			s.WorkspacePath = svc.Config().ResolveRepoPath("", d.Topic.RepositoryID, d.Topic.ProjectID, "")
		}
		if s.WorkspacePath == "" && strings.TrimSpace(d.Topic.ProjectID) != "" {
			full, cloneURL := extractRepoHintFromTopic(d.Topic)
			probe := CollabAssignedProject{
				ID:           d.Topic.ProjectID,
				Name:         d.Topic.ProjectID,
				RepoFullName: full,
				CloneURL:     cloneURL,
			}
			s.WorkspacePath = matchLocalGitRepo(probe, discoverLocalGitRepos(defaultWorkspaceScanRoots()))
		}
		if s.WorkspacePath == "" {
			return s, errors.New("缺少本机工作区路径，请指定 workspacePath、有效 worktreeId 或配置项目仓库路径")
		}
	}
	dir, err := collabWorkspace(s.WorkspacePath)
	s.WorkspacePath = dir
	return s, err
}

type loopFeedback struct {
	RequestID     string `json:"requestId"`
	Feedback      string `json:"feedback"`
	CandidateID   string `json:"candidateId"`
	ParentEntryID string `json:"parentEntryId"`
}

func (l *CollabLoops) ContinueLoop(ctx context.Context, id string, f loopFeedback) (CollabLoopState, error) {
	// Serialize retries across the acceptance, comment and durable enqueue.
	// Workers and cancellation never wait on the upstream HTTP calls.
	l.feedbackMu.Lock()
	defer l.feedbackMu.Unlock()
	if f.RequestID == "" {
		f.RequestID = rand.Text()
	}
	l.mu.Lock()
	old := l.find(id, f.RequestID)
	current := l.find(id, "")
	l.mu.Unlock()
	if old.ID != "" {
		return old, nil
	}
	if strings.TrimSpace(f.Feedback) == "" {
		return current, errors.New("请填写修改意见")
	}
	if current.Status == "cancelled" {
		return current, errors.New("Loop 已取消，请重新开始处理")
	}
	api := l.svc.API()
	d, err := api.GetCollabTopic(ctx, id)
	if err != nil {
		return current, err
	}
	var seed CollabLoopState
	if current.ID == "" {
		seed, err = l.svc.resolveLoop(ctx, id, loopRequest{RequestID: f.RequestID, GoalPrompt: domain.BuildCollabDropBundle(d.Topic, nil, d.Sources).PromptMarkdown})
		if err != nil {
			return current, err
		}
		seed.defaults()
		seed.ID = "loop_" + rand.Text()
	}
	if f.CandidateID != "" {
		_, err = api.RecordCollabAcceptance(ctx, id, map[string]any{"candidateId": f.CandidateID, "stage": "returned", "note": f.Feedback, "requestId": f.RequestID})
		if err != nil {
			return current, err
		}
		if f.ParentEntryID == "" {
			f.ParentEntryID = f.CandidateID
		}
	}
	if d.Topic.Status != "active" {
		if _, err = api.UpdateCollabTopic(ctx, id, map[string]any{"status": "active"}); err != nil {
			return current, err
		}
	}
	meta, _ := json.Marshal(map[string]string{"loopFeedback": f.RequestID})
	recorded := false
	for _, e := range d.Entries {
		if e.Kind == "comment" && e.MetaJSON == string(meta) {
			recorded = true
			break
		}
	}
	if !recorded {
		_, err = api.CreateCollabEntry(ctx, id, domain.CollabEntry{ParentEntryID: f.ParentEntryID, Kind: "comment", Stance: "disagree", Summary: "继续修改", BodyMarkdown: f.Feedback, MetaJSON: string(meta)})
		if err != nil {
			return current, err
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.find(id, "")
	if s.Status == "cancelled" || s.ID != current.ID {
		return s, errors.New("Loop 已变更，请重新确认修改意见")
	}
	if s.ID == "" {
		s = seed
	}
	s.Requests = append(s.Requests, f.RequestID)
	s.PendingFeedback = append(s.PendingFeedback, f.Feedback)
	if !s.active() {
		return l.enqueue(s)
	}
	err = l.save(&s)
	return s, err
}

func (svc *Service) registerLoopRoutes(r *gin.Engine) {
	const path = "/api/collab/topics/:id/loop"
	reply := func(c *gin.Context, s CollabLoopState, err error) {
		if err != nil {
			var upstream *HTTPStatusError
			if errors.As(err, &upstream) {
				writeProxyError(c, err)
			} else {
				c.JSON(400, gin.H{"error": err.Error()})
			}
			return
		}
		c.JSON(200, gin.H{"ok": true, "loop": s})
	}
	r.GET(path, func(c *gin.Context) { c.JSON(200, gin.H{"ok": true, "loop": svc.Loops.Get(c.Param("id"))}) })
	r.POST(path+"/start", func(c *gin.Context) {
		var req loopRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		id := c.Param("id")
		svc.Loops.mu.Lock()
		existing := svc.Loops.find(id, req.RequestID)
		svc.Loops.mu.Unlock()
		if req.RequestID != "" && existing.ID != "" {
			reply(c, existing, nil)
			return
		}
		s, err := svc.resolveLoop(c.Request.Context(), id, req)
		if err == nil {
			s, err = svc.Loops.StartLoop(s)
		}
		reply(c, s, err)
	})
	r.POST(path+"/continue", func(c *gin.Context) {
		var f loopFeedback
		if err := c.ShouldBindJSON(&f); err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		s, err := svc.Loops.ContinueLoop(c.Request.Context(), c.Param("id"), f)
		reply(c, s, err)
	})
	r.POST(path+"/cancel", func(c *gin.Context) {
		s, err := svc.Loops.CancelLoop(c.Param("id"))
		reply(c, s, err)
	})
}
