package auth

import (
	"crypto/rand"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// TestPerKeySigning_RejectsOtherKey reproduces the multi-region threat
// model: a PAA token minted with region-A's key must NOT verify against
// region-B's key. Without that property a compromised regional gateway
// would let an attacker forge tokens acceptable everywhere.
func TestPerKeySigning_RejectsOtherKey(t *testing.T) {
	keyA := make([]byte, 32)
	keyB := make([]byte, 32)
	if _, err := rand.Read(keyA); err != nil {
		t.Fatalf("rand: %v", err)
	}
	if _, err := rand.Read(keyB); err != nil {
		t.Fatalf("rand: %v", err)
	}

	tok, err := GenerateRDPGatewayTokenWithSecret(
		"user-1", "10.0.0.5:3389", "203.0.113.7", 5*time.Minute, keyA,
	)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}

	// Verify with the SAME key -> success.
	_, err = jwt.Parse(tok, func(t *jwt.Token) (any, error) { return keyA, nil })
	if err != nil {
		t.Fatalf("verify with own key should pass: %v", err)
	}

	// Verify with a DIFFERENT key -> rejected.
	_, err = jwt.Parse(tok, func(t *jwt.Token) (any, error) { return keyB, nil })
	if err == nil {
		t.Fatalf("verify with other key should fail")
	}
}

// TestEmptyKeyRefused — refuse to mint with a zero-byte key, otherwise
// an unconfigured regional agent would silently produce a token signed
// with an empty HMAC that anyone could trivially re-sign.
func TestEmptyKeyRefused(t *testing.T) {
	_, err := GenerateRDPGatewayTokenWithSecret(
		"user-1", "10.0.0.5:3389", "203.0.113.7", 5*time.Minute, nil,
	)
	if err == nil {
		t.Fatalf("expected error for empty key")
	}
}

// TestPAAClaims_Shape asserts the exact JWT fields rdpgw checks
// (CheckPAACookie in our patched cmd/rdpgw/security/jwt.go). Drift
// here would break the gateway handshake for everyone.
func TestPAAClaims_Shape(t *testing.T) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	tok, err := GenerateRDPGatewayTokenWithSecret(
		"u1", "10.1.2.3:3389", "203.0.113.7", 5*time.Minute, key,
	)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	parsed, err := jwt.ParseWithClaims(tok, &RDPGatewayClaims{},
		func(t *jwt.Token) (any, error) { return key, nil })
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	c := parsed.Claims.(*RDPGatewayClaims)
	if c.Issuer != "rdpgw" {
		t.Errorf("iss=%q, want rdpgw", c.Issuer)
	}
	if len(c.Audience) != 1 || c.Audience[0] != "rdpgw-paa" {
		t.Errorf("aud=%v, want [rdpgw-paa]", c.Audience)
	}
	if c.RemoteServer != "10.1.2.3:3389" {
		t.Errorf("remoteServer=%q", c.RemoteServer)
	}
	if c.ClientIP != "203.0.113.7" {
		t.Errorf("clientIp=%q", c.ClientIP)
	}
	if c.Subject != "u1" {
		t.Errorf("sub=%q", c.Subject)
	}
}
