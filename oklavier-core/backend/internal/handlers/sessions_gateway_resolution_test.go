package handlers

import (
	"crypto/rand"
	"os"
	"testing"

	"github.com/golang-jwt/jwt/v5"

	"oklavier-api/internal/auth"
	"oklavier-api/internal/db"
)

// TestResolveGateway_CrossRegionReplayRejected is the multi-region
// security spec, codified. A PAA minted for "session belongs to agent
// A" must be unverifiable with agent B's signing key — that's the
// whole reason we keep one key per agent on the `agent` row.
//
// We exercise resolveGateway with agent A's gwInfo, take the resulting
// PAA, and prove jwt.Parse fails when given agent B's key.
func TestResolveGateway_CrossRegionReplayRejected(t *testing.T) {
	// Two regional secrets, brand new. 32 bytes is the HS256 size
	// auth.GenerateRDPGatewayTokenWithSecret expects.
	keyA := make([]byte, 32)
	keyB := make([]byte, 32)
	if _, err := rand.Read(keyA); err != nil {
		t.Fatalf("rand A: %v", err)
	}
	if _, err := rand.Read(keyB); err != nil {
		t.Fatalf("rand B: %v", err)
	}

	host, tok, ok := resolveGateway(
		db.AgentGatewayInfo{Hostname: "gw-a.example.com", SigningKey: keyA},
		"unused-env-host", "user-1", "10.0.0.5:3389", "203.0.113.7",
	)
	if !ok {
		t.Fatalf("expected resolveGateway to succeed for enrolled agent")
	}
	if host != "gw-a.example.com" {
		t.Fatalf("host=%q, want region A's hostname", host)
	}

	// Verify the token DOES parse with key A.
	if _, err := jwt.Parse(tok, func(t *jwt.Token) (any, error) { return keyA, nil }); err != nil {
		t.Fatalf("verify with key A should succeed: %v", err)
	}
	// And FAILS with key B — the replay protection contract.
	if _, err := jwt.Parse(tok, func(t *jwt.Token) (any, error) { return keyB, nil }); err == nil {
		t.Fatalf("verify with key B must fail — cross-region replay protection broken")
	}
}

// TestResolveGateway_LegacyEnvFallback covers the single-gateway path:
// agent has not enrolled (no Hostname / no SigningKey), the
// process-wide rdpgwSecret is set, and the env supplies a hostname.
// The PAA should be signed with the process-wide secret and the host
// taken from the env.
func TestResolveGateway_LegacyEnvFallback(t *testing.T) {
	secret := "this-is-a-32-char-long-secret!!!"
	auth.SetRDPGatewaySecret(secret)
	defer auth.SetRDPGatewaySecret("") // restore zero state for other tests

	host, tok, ok := resolveGateway(
		db.AgentGatewayInfo{}, // empty — agent not enrolled
		"legacy-gw.example.com",
		"user-1", "10.0.0.5:3389", "203.0.113.7",
	)
	if !ok {
		t.Fatalf("expected resolveGateway to succeed via env fallback")
	}
	if host != "legacy-gw.example.com" {
		t.Fatalf("host=%q, want env hostname", host)
	}
	if _, err := jwt.Parse(tok, func(t *jwt.Token) (any, error) { return []byte(secret), nil }); err != nil {
		t.Fatalf("verify with process-wide secret should succeed: %v", err)
	}
}

// TestResolveGateway_DirectModeWhenNothingConfigured verifies that
// without per-agent enrollment AND without OKLAVIER_RDPGW_SECRET set,
// the function returns ok=false so the caller emits a gateway-less
// .rdp (direct connect — used in MVP/dev when the user has VPN
// reachability to the VM).
func TestResolveGateway_DirectModeWhenNothingConfigured(t *testing.T) {
	auth.SetRDPGatewaySecret("") // explicit: no process-wide secret
	os.Unsetenv("OKLAVIER_RDPGW_HOST")

	_, _, ok := resolveGateway(
		db.AgentGatewayInfo{},
		"", "user-1", "10.0.0.5:3389", "203.0.113.7",
	)
	if ok {
		t.Fatalf("expected resolveGateway to return ok=false in direct mode")
	}
}
