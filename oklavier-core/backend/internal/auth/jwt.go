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

// RDPGatewayClaims is the PAA-token payload rdpgw validates in
// CheckPAACookie. Field names + audience + issuer are fixed by the
// upstream code — do NOT rename them.
//
// rdpgw also checks `clientIp` against the TCP source when its
// `Security.VerifyClientIp` is true; we leave it empty and disable that
// check on the gateway side since we cannot predict the user's WAN IP
// at token-mint time (they may NAT, switch network, etc.).
type RDPGatewayClaims struct {
	RemoteServer string `json:"remoteServer"`
	ClientIP     string `json:"clientIp"`
	jwt.RegisteredClaims
}

// GenerateRDPGatewayTokenWithSecret mints a short-lived PAA token
// authorising a single connection from `userID` to `vmHost`, signing
// it with the caller-supplied `signingKey`. The format is the exact
// shape `bolkedebruin/rdpgw` expects: HS256, iss=rdpgw, aud=rdpgw-paa.
//
// Multi-region deployments mint with a PER-AGENT signing key so a
// stolen PAA from region A is rejected by region B's rdpgw. The legacy
// `GenerateRDPGatewayToken` calls into this with the process-wide
// `rdpgwSecret` for single-region installs.
//
// `clientIP` is the public IP of the user (typically `c.IP()` on the
// Fiber side, resolved against the API's TrustedProxies list so a
// forwarded address from the edge nginx wins over the pod IP). When
// non-empty, rdpgw's `Security.VerifyClientIp: true` rejects any
// tunnel attempt that doesn't originate from the same IP within the
// TTL — turning a stolen .rdp file into a paperweight unless the
// attacker also shares the user's NAT egress.
//
// Default TTL is 5 minutes — matches upstream's GeneratePAAToken; the
// token only needs to live long enough for the RDP client to read the
// .rdp file and complete the gateway handshake. Re-mint on every
// `/sessions/:id/rdp` request.
func GenerateRDPGatewayTokenWithSecret(
	userID, vmHost, clientIP string,
	ttl time.Duration,
	signingKey []byte,
) (string, error) {
	if len(signingKey) == 0 {
		return "", fmt.Errorf("rdpgw secret not configured")
	}
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	now := time.Now()
	claims := RDPGatewayClaims{
		RemoteServer: vmHost,
		ClientIP:     clientIP,
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        uuid.New().String(),
			Issuer:    "rdpgw",
			Audience:  jwt.ClaimStrings{"rdpgw-paa"},
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
			Subject:   userID,
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(signingKey)
}

// GenerateRDPGatewayToken is the single-region convenience that signs
// with the process-wide `rdpgwSecret` set at boot via SetRDPGatewaySecret.
// Multi-region deployments call GenerateRDPGatewayTokenWithSecret
// directly with the per-agent key.
func GenerateRDPGatewayToken(userID, vmHost, clientIP string, ttl time.Duration) (string, error) {
	return GenerateRDPGatewayTokenWithSecret(userID, vmHost, clientIP, ttl, rdpgwSecret)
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
