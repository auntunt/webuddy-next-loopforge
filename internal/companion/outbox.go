package companion

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// OutboxEvent is a durable outbound event persisted until acknowledged by the platform.
type OutboxEvent struct {
	ID            string          `json:"id"`
	TopicID       string          `json:"topicId"`
	Endpoint      string          `json:"endpoint"`
	Payload       json.RawMessage `json:"payload"`
	FallbackPath  string          `json:"fallbackPath,omitempty"`
	FallbackBody  json.RawMessage `json:"fallbackBody,omitempty"`
	Attempts      int             `json:"attempts"`
	LastError     string          `json:"lastError,omitempty"`
	CreatedAt     time.Time       `json:"createdAt"`
	LastAttemptAt *time.Time      `json:"lastAttemptAt,omitempty"`
}

// CollabOutbox keeps loop receipts, blocking questions, status updates, and command acks
// safe across offline windows and Companion restarts.
type CollabOutbox struct {
	mu      sync.Mutex
	flushMu sync.Mutex
	svc     *Service
	path    string
	loaded  bool
	items   []OutboxEvent
}

func newCollabOutbox(svc *Service) *CollabOutbox {
	return &CollabOutbox{svc: svc, path: filepath.Join(HomeDir(), "collab-outbox.json")}
}

func (o *CollabOutbox) ensureLoadedLocked() {
	if o.loaded {
		return
	}
	o.loaded = true
	raw, err := os.ReadFile(o.path)
	if err != nil {
		return
	}
	var items []OutboxEvent
	if json.Unmarshal(raw, &items) == nil {
		o.items = items
	}
}

func (o *CollabOutbox) saveLocked() error {
	dir := filepath.Dir(o.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".collab-outbox-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(o.items)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), o.path)
}

func (o *CollabOutbox) Enqueue(ev OutboxEvent) error {
	if strings.TrimSpace(ev.ID) == "" || strings.TrimSpace(ev.Endpoint) == "" {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.ensureLoadedLocked()
	if slices.ContainsFunc(o.items, func(old OutboxEvent) bool { return old.ID == ev.ID }) {
		return nil
	}
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	}
	o.items = append(o.items, ev)
	return o.saveLocked()
}

func (o *CollabOutbox) PendingCount(topicID string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.ensureLoadedLocked()
	if topicID == "" {
		return len(o.items)
	}
	n := 0
	for _, it := range o.items {
		if it.TopicID == topicID {
			n++
		}
	}
	return n
}

func (o *CollabOutbox) Flush(ctx context.Context) (delivered, remaining int) {
	o.flushMu.Lock()
	defer o.flushMu.Unlock()
	o.mu.Lock()
	o.ensureLoadedLocked()
	pending := slices.Clone(o.items)
	o.mu.Unlock()
	if len(pending) == 0 {
		return 0, 0
	}
	api := o.svc.API()
	if api == nil {
		return 0, len(pending)
	}
	dropIDs := map[string]bool{}
	failures := map[string]string{}
	for _, ev := range pending {
		if ctx.Err() != nil {
			break
		}
		reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		var body any
		_ = json.Unmarshal(ev.Payload, &body)
		err := api.postJSON(reqCtx, ev.Endpoint, body, nil)
		var httpErr *HTTPStatusError
		if errors.As(err, &httpErr) && httpErr.StatusCode == 404 && ev.FallbackPath != "" && len(ev.FallbackBody) > 0 {
			var fb any
			_ = json.Unmarshal(ev.FallbackBody, &fb)
			err = api.postJSON(reqCtx, ev.FallbackPath, fb, nil)
		}
		cancel()
		if err == nil {
			dropIDs[ev.ID] = true
			delivered++
			continue
		}
		if errors.As(err, &httpErr) && httpErr.StatusCode >= 400 && httpErr.StatusCode < 500 && httpErr.StatusCode != 408 && httpErr.StatusCode != 429 {
			// Permanent client/stale rejection: drop after logging so later events are not blocked.
			log.Printf("collab outbox drop %s (%d): %s", ev.ID, httpErr.StatusCode, redactSecrets(err.Error()))
			dropIDs[ev.ID] = true
			continue
		}
		failures[ev.ID] = redactSecrets(err.Error())
		log.Printf("collab outbox retry later %s: %s", ev.ID, failures[ev.ID])
		break // preserve FIFO ordering across network outage
	}
	if len(dropIDs) == 0 && len(failures) == 0 {
		return delivered, len(pending)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	now := time.Now().UTC()
	kept := o.items[:0]
	for _, it := range o.items {
		if dropIDs[it.ID] {
			continue
		}
		if msg, failed := failures[it.ID]; failed {
			it.Attempts++
			it.LastError = msg
			it.LastAttemptAt = &now
		}
		kept = append(kept, it)
	}
	o.items = kept
	_ = o.saveLocked()
	return delivered, len(o.items)
}
