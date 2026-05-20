package auth

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

var jwtSecret []byte

func SetJWTSecret(secret string) {
	jwtSecret = []byte(secret)
}

// --- Auth JWT types (access + refresh tokens) ---

const (
	AccessTokenTTL  = 30 * time.Minute
	RefreshTokenTTL = 7 * 24 * time.Hour
)

// AuthClaims are the claims embedded in an access token.
type AuthClaims struct {
	UserID string `json:"user_id"`
	Email  string `json:"email"`
	Role   string `json:"role"`
	jwt.RegisteredClaims
}

// RefreshClaims are the claims embedded in a refresh token.
type RefreshClaims struct {
	UserID string `json:"user_id"`
	jwt.RegisteredClaims
}

// GenerateAccessToken creates a short-lived access token (30 min).
func GenerateAccessToken(userID, email, role string) (tokenString string, jti string, err error) {
	jti = uuid.New().String()
	now := time.Now()
	claims := AuthClaims{
		UserID: userID,
		Email:  email,
		Role:   role,
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        jti,
			Audience:  jwt.ClaimStrings{"oklavier"},
			ExpiresAt: jwt.NewNumericDate(now.Add(AccessTokenTTL)),
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
			Subject:   userID,
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	tokenString, err = token.SignedString(jwtSecret)
	return
}

// GenerateRefreshToken creates a long-lived refresh token (7 days).
func GenerateRefreshToken(userID string) (tokenString string, jti string, err error) {
	jti = uuid.New().String()
	now := time.Now()
	claims := RefreshClaims{
		UserID: userID,
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        jti,
			Audience:  jwt.ClaimStrings{"oklavier"},
			ExpiresAt: jwt.NewNumericDate(now.Add(RefreshTokenTTL)),
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
			Subject:   userID,
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	tokenString, err = token.SignedString(jwtSecret)
	return
}

// ValidateAccessToken parses and validates an access token.
func ValidateAccessToken(tokenString string) (*AuthClaims, error) {
	token, err := jwt.ParseWithClaims(tokenString, &AuthClaims{}, func(t *jwt.Token) (interface{}, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return jwtSecret, nil
	})
	if err != nil {
		return nil, err
	}
	claims, ok := token.Claims.(*AuthClaims)
	if !ok || !token.Valid {
		return nil, jwt.ErrSignatureInvalid
	}
	return claims, nil
}

// ValidateRefreshToken parses and validates a refresh token.
func ValidateRefreshToken(tokenString string) (*RefreshClaims, error) {
	token, err := jwt.ParseWithClaims(tokenString, &RefreshClaims{}, func(t *jwt.Token) (interface{}, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return jwtSecret, nil
	})
	if err != nil {
		return nil, err
	}
	claims, ok := token.Claims.(*RefreshClaims)
	if !ok || !token.Valid {
		return nil, jwt.ErrSignatureInvalid
	}
	return claims, nil
}

// --- RD Gateway tokens (for the native Oklavier Desktop client) ---

// rdpgwSecret is a separate signing key, distinct from jwtSecret. Both
// the Oklavier API (the minter) and the rdpgw deployment (the verifier)
// must share it via the OKLAVIER_RDPGW_SECRET env var / Helm secret.
// Keeping it separate from jwtSecret lets us rotate the gateway key
// without invalidating user access tokens, and vice versa.
var rdpgwSecret []byte

// SetRDPGatewaySecret seeds the gateway-token HMAC key. Called by the
// API at startup. If unset, GenerateRDPGatewayToken returns an explicit
// error rather than minting an empty / forge-prone token.
func SetRDPGatewaySecret(secret string) {
	rdpgwSecret = []byte(secret)
}

// RDPGatewayClaims are bound to a single VM redirection. rdpgw matches
// them against its allow-list (HostSelection: signed) before opening
// the TCP tunnel.
type RDPGatewayClaims struct {
	// src is the user identity, surfaced in rdpgw audit logs.
	Src string `json:"src"`
	// host is the VM internal address rdpgw is allowed to relay to.
	// "ip:port" form. Must match the .rdp's `full address`.
	Host string `json:"host"`
	jwt.RegisteredClaims
}

// GenerateRDPGatewayToken mints a short-lived (default 60 s) HS256
// token authorising a single connection from `userID` to `vmHost`.
// The TTL is intentionally tiny — the token only needs to live long
// enough for mstsc to read the .rdp file and complete the gateway
// handshake. Re-mint on every `/sessions/:id/rdp` request.
func GenerateRDPGatewayToken(userID, vmHost string, ttl time.Duration) (string, error) {
	if len(rdpgwSecret) == 0 {
		return "", fmt.Errorf("rdpgw secret not configured")
	}
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	now := time.Now()
	claims := RDPGatewayClaims{
		Src:  userID,
		Host: vmHost,
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        uuid.New().String(),
			Audience:  jwt.ClaimStrings{"rdpgw"},
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
			Subject:   userID,
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(rdpgwSecret)
}

// --- Utility functions ---

// GenerateRandomToken returns 32 cryptographically-random bytes hex-encoded.
// Panics on a crypto/rand failure rather than returning an all-zero token,
// which would be silently guessable.
func GenerateRandomToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("crypto/rand failure: %v", err))
	}
	return hex.EncodeToString(b)
}
