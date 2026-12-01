package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

type webuddySSEEvent struct {
	Type      string `json:"type"`
	ProjectID string `json:"projectId,omitempty"`
	EntityID  string `json:"entityId,omitempty"`
	Timestamp int64  `json:"ts"`
}

type webuddySSESubscriber struct {
	ch    chan webuddySSEEvent
	allow func(webuddySSEEvent) bool
}

type webuddyEventHub struct {
	mu   sync.RWMutex
	subs map[*webuddySSESubscriber]struct{}
}

var defaultEventHub = &webuddyEventHub{
	subs: make(map[*webuddySSESubscriber]struct{}),
}

func (h *webuddyEventHub) subscribe(allow func(webuddySSEEvent) bool) (chan webuddySSEEvent, func()) {
	sub := &webuddySSESubscriber{
		ch:    make(chan webuddySSEEvent, 16),
		allow: allow,
	}
	h.mu.Lock()
	h.subs[sub] = struct{}{}
	h.mu.Unlock()
	return sub.ch, func() {
		h.mu.Lock()
		if _, ok := h.subs[sub]; ok {
			delete(h.subs, sub)
			close(sub.ch)
		}
		h.mu.Unlock()
	}
}

func (h *webuddyEventHub) publish(kind, projectID, entityID string) {
	if kind == "" {
		return
	}
	ev := webuddySSEEvent{
		Type:      kind,
		ProjectID: projectID,
		EntityID:  entityID,
		Timestamp: time.Now().UnixMilli(),
	}
	h.mu.RLock()
	for sub := range h.subs {
		if sub.allow != nil && !sub.allow(ev) {
			continue
		}
		select {
		case sub.ch <- ev:
		default:
			// Slow subscriber: drop hint safely; client fallback poll will reconcile.
		}
	}
	h.mu.RUnlock()
}

// GET /api/webuddy/events — lightweight Server-Sent Events stream for real-time
// run status, approval, and group collaboration invalidation hints, strictly
// scoped to projects visible to the authenticated user/tenant.
func (s *Server) webuddyEvents(c *gin.Context) {
	var userID int64
	isAdmin := !authRequired()
	if authRequired() {
		u, ok := s.deps.requestUser(c.Request, true)
		if !ok || u.ID <= 0 {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
			return
		}
		userID = u.ID
		isAdmin = s.deps.isPlatformAdmin(c.Request)
	}
	allow := func(ev webuddySSEEvent) bool {
		if isAdmin || ev.ProjectID == "" {
			return true
		}
		tid := defaultTenantStore.projectTenant(ev.ProjectID)
		return s.deps.userCanAccessTenant(userID, false, tid)
	}
	w := c.Writer
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, canFlush := w.(http.Flusher)
	_, _ = fmt.Fprintf(w, "event: connected\ndata: {\"ok\":true}\n\n")
	if canFlush {
		flusher.Flush()
	}

	ch, unsub := defaultEventHub.subscribe(allow)
	defer unsub()

	ctx := c.Request.Context()
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = fmt.Fprintf(w, ": ping\n\n")
			if canFlush {
				flusher.Flush()
			}
		case ev, ok := <-ch:
			if !ok {
				return
			}
			raw, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, raw)
			if canFlush {
				flusher.Flush()
			}
		}
	}
}
