package companion

import (
	"context"
	"sync"
	"time"
)

// CollabSyncState mirrors GET /api/collab/sync-state from the WeBuddy server.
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
	KBHeadSHA       string `json:"kbHeadSha,omitempty"`
	KBSnippetCount  int    `json:"kbSnippetCount"`
	KBLastSyncedAt  string `json:"kbLastSyncedAt,omitempty"`
	KBUnchanged     bool   `json:"kbUnchanged"`
	LastPolledAt    string `json:"lastPolledAt,omitempty"`
	CollabError     string `json:"collabError,omitempty"`
	KBError         string `json:"kbError,omitempty"`
}

type syncCoordinator struct {
	mu       sync.RWMutex
	lastPoll time.Time
	snapshot SyncStatusSnapshot
}

func (s *Service) SyncStatus(ctx context.Context, force bool) SyncStatusSnapshot {
	if s.syncer == nil {
		s.syncer = &syncCoordinator{}
	}
	s.syncer.mu.RLock()
	fresh := !force && time.Since(s.syncer.lastPoll) < 10*time.Second && !s.syncer.lastPoll.IsZero()
	snap := s.syncer.snapshot
	s.syncer.mu.RUnlock()
	if fresh {
		return snap
	}
	return s.pollSyncOnce(ctx)
}

func (s *Service) pollSyncOnce(ctx context.Context) SyncStatusSnapshot {
	if s.syncer == nil {
		s.syncer = &syncCoordinator{}
	}
	next := SyncStatusSnapshot{
		LastPolledAt: time.Now().UTC().Format(time.RFC3339),
	}
	if s.Client != nil {
		st, err := s.Client.CollabSyncState(ctx, "")
		if err != nil {
			next.CollabError = err.Error()
		} else {
			next.CollabRevision = st.Revision
			next.TopicCount = st.TopicCount
			next.SourceCount = st.SourceCount
			next.EntryCount = st.EntryCount
			next.LatestUpdatedAt = st.LatestUpdatedAt
		}
	}
	cfg := s.Config()
	if cfg.GitKBRepoURL != "" || cfg.GitKBLocalPath != "" {
		res, err := (GitKBStore{cfg: cfg}).Sync(ctx)
		if err != nil {
			next.KBError = err.Error()
		} else if res != nil {
			next.KBHeadSHA = res.HeadSHA
			next.KBSnippetCount = res.SnippetCount
			next.KBLastSyncedAt = res.SyncedAt
			next.KBUnchanged = res.Unchanged
		}
	}
	s.syncer.mu.Lock()
	s.syncer.snapshot = next
	s.syncer.lastPoll = time.Now()
	s.syncer.mu.Unlock()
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
			s.pollSyncOnce(probeCtx)
			cancel()
		}
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
				s.pollSyncOnce(probeCtx)
				cancel()
			}
		}
	}()
}
