package notifications

import (
	"testing"
	"time"
)

// TestHub_FanOutToMultipleTabs simulates the common case: one user
// with two browser tabs open. Both subscriber channels must receive
// every event published to that user_id. This is the contract the
// frontend assumes when it lets the dashboard live on tab A and a
// session on tab B.
func TestHub_FanOutToMultipleTabs(t *testing.T) {
	h := New()
	a := h.Subscribe("user-1")
	b := h.Subscribe("user-1")
	defer h.Unsubscribe("user-1", a)
	defer h.Unsubscribe("user-1", b)

	h.Publish("user-1", Event{Type: "session.ready", Data: map[string]any{"x": 1}})

	for name, ch := range map[string]chan Event{"tab-a": a, "tab-b": b} {
		select {
		case got := <-ch:
			if got.Type != "session.ready" {
				t.Errorf("%s: got type %q, want session.ready", name, got.Type)
			}
		case <-time.After(time.Second):
			t.Errorf("%s: never received the event", name)
		}
	}
}

// TestHub_IsolationBetweenUsers makes sure a publish for user-1 never
// reaches user-2's subscriber. This is the security-relevant invariant
// — without it any user could read another's session.ready events
// just by holding a WebSocket open.
func TestHub_IsolationBetweenUsers(t *testing.T) {
	h := New()
	other := h.Subscribe("user-2")
	defer h.Unsubscribe("user-2", other)

	h.Publish("user-1", Event{Type: "session.ready"})

	select {
	case got := <-other:
		t.Fatalf("user-2 should not have received user-1's event, got %+v", got)
	case <-time.After(100 * time.Millisecond):
		// Good — no cross-user leak.
	}
}

// TestHub_UnsubscribeReleasesChannel asserts the channel is closed
// after Unsubscribe so range-loop consumers can exit cleanly.
func TestHub_UnsubscribeReleasesChannel(t *testing.T) {
	h := New()
	ch := h.Subscribe("u")
	h.Unsubscribe("u", ch)
	if _, ok := <-ch; ok {
		t.Fatalf("channel should be closed after Unsubscribe")
	}
}

// TestHub_FullBufferDropsRatherThanBlocks makes the publisher
// resilient to a stalled consumer. Without this property a single
// slow tab could pin the whole hub.
func TestHub_FullBufferDropsRatherThanBlocks(t *testing.T) {
	h := New()
	ch := h.Subscribe("u")
	defer h.Unsubscribe("u", ch)

	// Buffer is 16. Send 100 — once buffer fills the rest must be
	// dropped silently, not block Publish.
	done := make(chan struct{})
	go func() {
		for i := 0; i < 100; i++ {
			h.Publish("u", Event{Type: "spam"})
		}
		close(done)
	}()

	select {
	case <-done:
		// Publisher returned, that's the invariant.
	case <-time.After(time.Second):
		t.Fatalf("Publish blocked — stalled consumer must drop, never block the hub")
	}
}
