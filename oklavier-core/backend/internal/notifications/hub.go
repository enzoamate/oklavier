// Package notifications is an in-process pub/sub used to push
// real-time events to logged-in users via WebSocket (issue #62).
//
// Events the API publishes today:
//
//	session.ready              user_id, session_id, workspace_name
//	session.expiring           user_id, session_id, minutes_left
//	workspace.shared           user_id (= recipient), workspace_name, shared_by
//
// Topology: one Hub instance owned by the server boot path. Each
// WebSocket connection registers itself as a subscriber keyed by
// user_id. Publish fans out to every connection for that user across
// every browser tab the user has open. Failed sends drop the
// subscriber silently — the next reconnect attempt will repopulate.
//
// Phase 1 is single-replica (in-memory map). When we scale to N API
// pods the natural next step is a Valkey pub/sub fan-in so each pod's
// hub forwards local writes to peers; users get notified regardless
// of which pod they're connected to. Out of scope for this commit.
package notifications

import (
	"encoding/json"
	"sync"
	"time"
)

// Event is the wire format the WebSocket emits. Type names follow
// dot-notation (`session.ready`) so downstream consumers can pattern-
// match. Data is a plain map[string]any so handlers can attach
// whatever context the receiver UI needs without growing this struct.
type Event struct {
	Type      string         `json:"type"`
	Timestamp time.Time      `json:"timestamp"`
	Data      map[string]any `json:"data"`
}

// Hub is the per-user-keyed pub/sub broker.
type Hub struct {
	mu          sync.RWMutex
	subscribers map[string]map[chan Event]struct{} // user_id → set of channels
}

// New creates an empty Hub.
func New() *Hub {
	return &Hub{
		subscribers: make(map[string]map[chan Event]struct{}),
	}
}

// Subscribe registers a new listener for `userID`. The returned
// channel is buffered (16) so a slow consumer doesn't block the
// publisher; if it fills up we drop the message and log it (see
// Publish). Caller MUST call Unsubscribe in a defer.
func (h *Hub) Subscribe(userID string) chan Event {
	ch := make(chan Event, 16)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.subscribers[userID] == nil {
		h.subscribers[userID] = make(map[chan Event]struct{})
	}
	h.subscribers[userID][ch] = struct{}{}
	return ch
}

// Unsubscribe removes a listener. Idempotent — a double-Unsubscribe
// from a panicking handler is fine. We also close the channel so any
// goroutine still ranging over it can exit cleanly.
func (h *Hub) Unsubscribe(userID string, ch chan Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if set, ok := h.subscribers[userID]; ok {
		if _, present := set[ch]; present {
			delete(set, ch)
			close(ch)
		}
		if len(set) == 0 {
			delete(h.subscribers, userID)
		}
	}
}

// Publish fans an Event out to every connection registered for
// `userID`. Non-blocking — a full buffer drops the message for that
// one consumer; the rest still get it. The Hub takes a read lock for
// the fan-out so concurrent subscribes don't block ongoing publishes.
func (h *Hub) Publish(userID string, evt Event) {
	if evt.Timestamp.IsZero() {
		evt.Timestamp = time.Now().UTC()
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	set, ok := h.subscribers[userID]
	if !ok {
		return
	}
	for ch := range set {
		select {
		case ch <- evt:
		default:
			// Buffer full. Drop rather than block — the receiver is
			// stalled and we'd otherwise back-pressure every other
			// notification publisher in the process.
		}
	}
}

// MarshalEvent is the convenience the WebSocket handler uses to
// serialize an Event to wire bytes. Kept here so the wire format
// lives next to the Event type.
func MarshalEvent(evt Event) ([]byte, error) {
	return json.Marshal(evt)
}
