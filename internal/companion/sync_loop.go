package companion

import (
	"context"
	"sync"
	"time"
)

// CollabSyncState mirrors lightweight WorkItem sync state computed from GET /api/v1/work-items.
type CollabSyncState struct {
	Revision        string `json:"revision"`
	TopicCount      int    `json:"topicCount"`
	SourceCount     int    `json:"sourceCount"`
	EntryCount      int    `json:"entryCount"`
	LatestUpdatedAt string `json:"latestUpdatedAt,omitempty"`
}

// SyncStatusSnapshot aggregates lightweight multi-device sync state without forcing git pulls.
type SyncStatusSnapshot struct {
	CollabRevision  string `json:"collabRevision"`
	TopicCount      int    `json:"topicCount"`
	SourceCount     int    `json:"sourceCount"`
	EntryCount      int    `json:"entryCount"`
	LatestUpdatedAt string `json:"latestUpdatedAt,omitempty"`
	KBDirty         bool   `json:"kbDirty,omitempty"`
	KBHeadSHA       string `json:"kbHeadSha,omitempty"`
	KBSnippetCount  int    `json:"kbSnippetCount"`
	KBLastSyncedAt  string `json:"kbLastSyncedAt,omitempty"`
	KBUnchanged     bool   `json:"kbUnchanged"`
	LastPolledAt    string `json:"lastPolledAt,omitempty"`
	CollabError     string `json:"collabError,omitempty"`
	KBError         string `json:"kbError,omitempty"`
}

type syncCoordinator struct {
	mu                   sync.Mutex
	inflight             *sync.WaitGroup
	lastPoll, lastCollab time.Time
	refreshing           bool
	snapshot             SyncStatusSnapshot
}

var pollHook func()

func (s *Service) SyncStatus(ctx context.Context, force bool) SyncStatusSnapshot {
	if force {
		return s.pollSyncOnce(ctx)
	}
	sc := s.syncer
	sc.mu.Lock()
	snap := sc.snapshot
	if sc.inflight != nil || sc.refreshing || time.Since(sc.lastCollab) < 10*time.Second {
		sc.mu.Unlock()
		return snap
	}
	started := time.Now()
	sc.refreshing = true
	sc.mu.Unlock()
	s.refreshCollab(ctx, &snap)
	sc.mu.Lock()
	sc.refreshing = false
	if sc.inflight == nil && !sc.lastPoll.After(started) {
		sc.snapshot = snap
		sc.lastCollab = time.Now()
	}
	snap = sc.snapshot
	sc.mu.Unlock()
	return snap
}

func (s *Service) refreshCollab(ctx context.Context, next *SyncStatusSnapshot) {
	next.LastPolledAt = time.Now().UTC().Format(time.RFC3339)
	if client := s.API(); client != nil {
		st, err := client.GetWorkItemSyncState(ctx, "")
		if err != nil {
			next.CollabError = err.Error()
			return
		}
		next.CollabError = ""
		next.CollabRevision = st.Revision
		next.TopicCount = st.TopicCount
		next.SourceCount = st.SourceCount
		next.EntryCount = st.EntryCount
		next.LatestUpdatedAt = st.LatestUpdatedAt
	}
}

func (s *Service) pollSyncOnce(ctx context.Context) SyncStatusSnapshot {
	sc := s.syncer
	sc.mu.Lock()
	if wg := sc.inflight; wg != nil {
		sc.mu.Unlock()
		wg.Wait()
		sc.mu.Lock()
		defer sc.mu.Unlock()
		return sc.snapshot
	}
	prev := sc.snapshot
	if time.Since(sc.lastPoll) < 5*time.Second {
		sc.mu.Unlock()
		return prev
	}
	wg := new(sync.WaitGroup)
	wg.Add(1)
	sc.inflight = wg
	sc.mu.Unlock()
	if pollHook != nil {
		pollHook()
	}
	next := SyncStatusSnapshot{}
	s.refreshCollab(ctx, &next)
	cfg := s.Config()
	if cfg.GitKBRepoURL != "" || cfg.GitKBLocalPath != "" {
		store := GitKBStore{cfg: cfg}
		gitKBMu.Lock()
		res, err := store.syncLocked(ctx, false)
		if err == nil {
			next.KBHeadSHA = res.HeadSHA
			next.KBDirty = res.Dirty
			next.KBLastSyncedAt = res.SyncedAt
			next.KBUnchanged = res.Unchanged
			if res.HeadSHA != "" && res.HeadSHA == prev.KBHeadSHA && !prev.KBDirty && !res.Dirty && prev.KBError == "" {
				next.KBSnippetCount = prev.KBSnippetCount
			} else {
				var items []ContextSnippet
				items, _, err = store.listLocked("")
				next.KBSnippetCount = len(items)
			}
		}
		gitKBMu.Unlock()
		if err != nil {
			next.KBError = err.Error()
		}
	}
	sc.mu.Lock()
	sc.snapshot = next
	sc.lastPoll = time.Now()
	sc.lastCollab = sc.lastPoll
	sc.inflight = nil
	wg.Done()
	sc.mu.Unlock()
	return next
}

// StartBackgroundSync runs a throttled 30s probe (ls-remote fast path for Git-KB + revision check for Collab).
func (s *Service) StartBackgroundSync(ctx context.Context) {
	go func() {
		// Initial lightweight probe shortly after boot.
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
			probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			_ = s.SendDeviceHeartbeat(probeCtx)
			s.pollSyncOnce(probeCtx)
			cancel()
			cmdCtx, cmdCancel := context.WithTimeout(ctx, 45*time.Second)
			s.PollCollabCommands(cmdCtx)
			cmdCancel()
		}
		ticker := time.NewTicker(30 * time.Second)
		cmdTicker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		defer cmdTicker.Stop()
		lastCmdPoll := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case <-cmdTicker.C:
				active := s.Loops != nil && s.Loops.ActiveCount() > 0
				if !active && time.Since(lastCmdPoll) < 5*time.Second {
					continue
				}
				if s.canContactCollabServer() || (s.Loops != nil && s.Loops.NeedsSyncPoll()) || (s.Outbox != nil && s.Outbox.PendingCount("") > 0) {
					lastCmdPoll = time.Now()
					cmdCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
					s.PollCollabCommands(cmdCtx)
					cancel()
				}
			case <-ticker.C:
				probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
				_ = s.SendDeviceHeartbeat(probeCtx)
				s.pollSyncOnce(probeCtx)
				s.PushWorkspaceSessionsIfChanged(probeCtx)
				cancel()
				cmdCtx, cmdCancel := context.WithTimeout(ctx, 45*time.Second)
				s.PollCollabCommands(cmdCtx)
				cmdCancel()
			}
		}
	}()
}
