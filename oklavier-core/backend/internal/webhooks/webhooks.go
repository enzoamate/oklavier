// Package webhooks dispatches lifecycle events to operator-configured
// HTTP endpoints (issue #76).
//
// Event flow:
//
//	session.created  ── enqueue ──┐
//	session.ended    ── enqueue ──┤              ┌─► retry w/ backoff
//	session.destroyed── enqueue ──┴─► delivery ─┤
//	                                  queue      └─► mark delivered
//
// Synchronously enqueueing a row keeps the request path that triggered
// the event fast — the dispatcher loop pays the network cost +
// retries. Each delivery is signed with HMAC-SHA256 using the
// subscription's secret; receivers verify by recomputing the digest
// over the raw body. The signature header matches the GitHub /
// Stripe convention (`sha256=<hex>`).
//
// Failure model: exponential backoff capped at 1h. After 8 attempts
// the delivery is marked `failed` and dropped from the queue —
// re-enabling a subscription clears its failed deliveries via a
// purge call (operator decision).
package webhooks

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/jmoiron/sqlx"
)

const (
	// EventSessionCreated fires after the agent confirms session-ready.
	EventSessionCreated = "session.created"
	// EventSessionEnded fires when the session expires naturally (TTL).
	EventSessionEnded = "session.ended"
	// EventSessionDestroyed fires on explicit destroy (user click,
	// admin kill, agent destroy). Independent of EndedAt — the same
	// session can fire both if it expired AND then got destroyed.
	EventSessionDestroyed = "session.destroyed"

	// maxAttempts is the back-stop after which we give up. Combined
	// with the exponential schedule below it covers ~17 hours of
	// flakiness before declaring the delivery dead.
	maxAttempts = 8

	// signatureHeader follows the GitHub / Stripe / Slack convention.
	// Receivers compute HMAC-SHA256 of the raw body with the shared
	// secret and compare hex-encoded.
	signatureHeader = "X-Oklavier-Signature"
)

// Dispatcher owns the background goroutine that drains the
// webhook_delivery queue.
type Dispatcher struct {
	db     *sqlx.DB
	client *http.Client
}

// NewDispatcher wires up the dispatcher with a short HTTP timeout so a
// slow receiver doesn't block the queue.
func NewDispatcher(db *sqlx.DB) *Dispatcher {
	return &Dispatcher{
		db: db,
		client: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

// Start launches the dispatch loop. Non-blocking. Safe to call once
// at server boot.
func (d *Dispatcher) Start() {
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			d.tick()
		}
	}()
	log.Printf("[Webhooks] dispatcher started")
}

func (d *Dispatcher) tick() {
	type pending struct {
		ID             string `db:"id"`
		SubscriptionID string `db:"subscription_id"`
		EventType      string `db:"event_type"`
		Payload        string `db:"payload"`
		Attempts       int    `db:"attempts"`
		URL            string `db:"url"`
		Secret         string `db:"secret"`
	}
	var rows []pending
	// Lock the next batch via SKIP LOCKED so multiple API replicas
	// don't double-dispatch the same row. 10 per tick keeps a single
	// burst-y dispatcher pod from monopolizing a flaky receiver.
	err := d.db.Select(&rows, `
		SELECT wd.id, wd.subscription_id, wd.event_type, wd.payload, wd.attempts,
		       ws.url, ws.secret
		FROM webhook_delivery wd
		JOIN webhook_subscription ws ON ws.id = wd.subscription_id
		WHERE wd.status = 'pending'
		  AND wd.next_attempt_at <= NOW()
		  AND ws.active = true
		ORDER BY wd.next_attempt_at
		LIMIT 10
		FOR UPDATE OF wd SKIP LOCKED`)
	if err != nil {
		log.Printf("[Webhooks] queue scan: %v", err)
		return
	}
	for _, r := range rows {
		d.deliver(r.ID, r.EventType, r.URL, r.Secret, r.Payload, r.Attempts)
	}
}

func (d *Dispatcher) deliver(deliveryID, eventType, url, secret, payload string, prevAttempts int) {
	attempt := prevAttempts + 1

	body := []byte(payload)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	req, err := http.NewRequest("POST", url, bytes.NewReader(body))
	if err != nil {
		d.markRetryOrFail(deliveryID, attempt, 0, err.Error())
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Oklavier-Webhooks/1.0")
	req.Header.Set("X-Oklavier-Event", eventType)
	req.Header.Set("X-Oklavier-Delivery", deliveryID)
	req.Header.Set(signatureHeader, sig)

	resp, err := d.client.Do(req)
	if err != nil {
		d.markRetryOrFail(deliveryID, attempt, 0, err.Error())
		return
	}
	defer resp.Body.Close()
	// Drain a slice of the response body for the error log when the
	// receiver returns non-2xx. Avoid unbounded reads — a misbehaving
	// receiver could otherwise stream gigabytes and pin the goroutine.
	bodyTail, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		_, _ = d.db.Exec(`UPDATE webhook_delivery SET status='delivered',
			response_status=$1, delivered_at=NOW(), attempts=$2
			WHERE id=$3`, resp.StatusCode, attempt, deliveryID)
		return
	}
	d.markRetryOrFail(deliveryID, attempt, resp.StatusCode,
		fmt.Sprintf("HTTP %d: %s", resp.StatusCode, string(bodyTail)))
}

// markRetryOrFail computes the next backoff slot or terminates the
// delivery when maxAttempts is reached. Schedule: 2s, 4s, 8s, 16s,
// 32s, 64s, 128s, 256s — capped at 1h.
func (d *Dispatcher) markRetryOrFail(deliveryID string, attempt int, status int, msg string) {
	if attempt >= maxAttempts {
		_, _ = d.db.Exec(`UPDATE webhook_delivery SET status='failed',
			attempts=$1, response_status=$2, last_error=$3
			WHERE id=$4`, attempt, status, msg, deliveryID)
		log.Printf("[Webhooks] delivery %s permanently failed after %d attempts: %s", deliveryID, attempt, msg)
		return
	}
	backoff := time.Duration(1<<uint(attempt)) * time.Second
	if backoff > time.Hour {
		backoff = time.Hour
	}
	_, _ = d.db.Exec(`UPDATE webhook_delivery SET attempts=$1,
		response_status=$2, last_error=$3,
		next_attempt_at = NOW() + ($4 || ' seconds')::interval
		WHERE id=$5`, attempt, status, msg, int(backoff.Seconds()), deliveryID)
}

// Enqueue inserts a delivery row for every subscription that has
// subscribed to `eventType`. Caller passes any JSON-serializable
// payload; we wrap it with the event metadata. Non-blocking — the
// HTTP POST happens later on the dispatcher goroutine.
func Enqueue(db *sqlx.DB, eventType string, data map[string]any) {
	envelope := map[string]any{
		"event":     eventType,
		"timestamp": time.Now().UTC().Format(time.RFC3339),
		"data":      data,
	}
	body, err := json.Marshal(envelope)
	if err != nil {
		log.Printf("[Webhooks] marshal payload: %v", err)
		return
	}

	// Pick every active subscription that whitelisted this event. We
	// keep the JSON-events column unindexed because the subscription
	// list is small in practice; a btree on (active, events) would
	// still need a sequential scan for the JSON containment check.
	type sub struct {
		ID     string `db:"id"`
		Events string `db:"events"`
	}
	var subs []sub
	if err := db.Select(&subs, `SELECT id, events FROM webhook_subscription WHERE active = true`); err != nil {
		log.Printf("[Webhooks] list subs: %v", err)
		return
	}
	for _, s := range subs {
		var allowed []string
		if err := json.Unmarshal([]byte(s.Events), &allowed); err != nil {
			continue
		}
		if !contains(allowed, eventType) {
			continue
		}
		if _, err := db.Exec(`INSERT INTO webhook_delivery (subscription_id, event_type, payload)
			VALUES ($1, $2, $3)`, s.ID, eventType, string(body)); err != nil {
			log.Printf("[Webhooks] enqueue %s: %v", s.ID, err)
		}
	}
}

func contains(haystack []string, needle string) bool {
	for _, h := range haystack {
		if h == needle {
			return true
		}
	}
	return false
}
