package handlers

// Desktop client OAuth broker — a tiny PKCE-only Authorization Code flow
// where Oklavier itself acts as the OAuth provider. We don't register a
// separate Keycloak client for the desktop app; instead the browser-side
// cookie session (already established via Keycloak SSO) authorises a
// short-lived code that the desktop binary exchanges for our own JWTs.
//
// Why this exists:
//   - Operators don't have to create / maintain a Keycloak client
//     just for the desktop app.
//   - User logs into the dashboard once; clicking the desktop client
//     install link bounces straight back to the running Tauri app with
//     no second login screen.
//   - Tokens issued to the desktop are identical (and rotated identically)
//     to the ones the web frontend already uses — same audit logs, same
//     middleware, same expiry policy.
//
// Flow:
//   1. Desktop -> browser at /auth/desktop?state=...&code_challenge=...
//      &code_challenge_method=S256&redirect_uri=oklavier://auth-callback
//   2. /auth/desktop frontend page calls GET /api/auth/desktop/authorize
//      with the cookie. If 401 the user is sent through normal login first.
//   3. authorize endpoint validates the redirect URI, mints a 60-s code,
//      stores it in Valkey keyed by code with {user_id, challenge,
//      redirect_uri}, returns it. Frontend shows a consent screen and
//      on Allow does window.location.href = redirect_uri?code=...&state=...
//   4. The oklavier:// URL is routed to the desktop binary by the OS,
//      which calls POST /api/auth/desktop/token with the code + verifier.
//   5. Token endpoint validates: code exists, not consumed, redirect_uri
//      matches, sha256(verifier) base64url == stored challenge. On success
//      it deletes the code and returns a fresh access + refresh JWT pair.

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"
	"oklavier-api/internal/auth"
)

// desktopCodeTTL controls how long an authorization code is valid before
// the token endpoint will reject it. Standards-aligned (RFC 6749 §4.1.2)
// and short enough that the user is expected to consent + bounce back
// within seconds.
const desktopCodeTTL = 60 * time.Second

// desktopCodeRecord is the server-side state we keep keyed by the code.
type desktopCodeRecord struct {
	UserID        string `json:"u"`
	CodeChallenge string `json:"c"`
	RedirectURI   string `json:"r"`
}

// authorizeRequest is the JSON the frontend POSTs (or query string for GET).
type authorizeRequest struct {
	State               string `json:"state"`
	CodeChallenge       string `json:"code_challenge"`
	CodeChallengeMethod string `json:"code_challenge_method"`
	RedirectURI         string `json:"redirect_uri"`
}

// AuthorizeDesktopClient is GET /api/auth/desktop/authorize.
// The frontend at /auth/desktop calls this after the user clicks "Allow".
// Returns the redirect URL the browser should jump to so the OS routes
// the deep link back to the Tauri app.
func (h *SessionHandler) AuthorizeDesktopClient(c *fiber.Ctx) error {
	userID, _ := c.Locals("user_id").(string)
	if userID == "" {
		return c.Status(401).JSON(fiber.Map{"error_message": "Not logged in"})
	}

	state := c.Query("state")
	challenge := c.Query("code_challenge")
	method := c.Query("code_challenge_method")
	redirect := c.Query("redirect_uri")

	if state == "" || challenge == "" || redirect == "" {
		return c.Status(400).JSON(fiber.Map{
			"error_message": "Missing state / code_challenge / redirect_uri",
		})
	}
	// PKCE: we only accept S256, not plain. plain is in RFC 7636 but it
	// gives an attacker who sniffs the challenge equal capability to the
	// real client. S256 forces them to break SHA-256.
	if method != "S256" {
		return c.Status(400).JSON(fiber.Map{
			"error_message": "code_challenge_method must be S256",
		})
	}
	// Redirect URI MUST be the desktop's custom scheme. We don't accept
	// http(s) to avoid being used as an open redirect.
	if !strings.HasPrefix(redirect, "oklavier://") {
		return c.Status(400).JSON(fiber.Map{
			"error_message": "redirect_uri must be oklavier:// scheme",
		})
	}

	// Mint a 32-byte URL-safe code, hex-encoded for transport.
	rawCode := make([]byte, 32)
	if _, err := rand.Read(rawCode); err != nil {
		return c.Status(500).JSON(fiber.Map{"error_message": "Internal error"})
	}
	code := hex.EncodeToString(rawCode)

	// Store the record in Valkey for desktopCodeTTL only. No DB row —
	// these are intentionally ephemeral and never need to survive a
	// pod restart.
	if h.Cache == nil {
		return c.Status(503).JSON(fiber.Map{"error_message": "Cache unavailable"})
	}
	h.Cache.Set("desktop_code:"+code, desktopCodeRecord{
		UserID:        userID,
		CodeChallenge: challenge,
		RedirectURI:   redirect,
	}, desktopCodeTTL)

	h.DB.LogAudit(userID, "", "desktop_authorize", "auth", code[:8]+"...", "", c.IP())

	// Build the URL the browser should jump to. We keep state + code in
	// the QUERY string (not fragment) because custom-scheme handlers on
	// some platforms strip fragments before passing the URL to the app.
	return c.JSON(fiber.Map{
		"redirect_to": redirect + "?code=" + code + "&state=" + state,
	})
}

// tokenRequest is what the desktop binary POSTs to exchange a code for tokens.
type tokenRequest struct {
	Code         string `json:"code" validate:"required"`
	CodeVerifier string `json:"code_verifier" validate:"required"`
	RedirectURI  string `json:"redirect_uri" validate:"required"`
}

// IssueDesktopTokens is POST /api/auth/desktop/token.
// Called by the Tauri app with the code received via deep link + the
// PKCE verifier it generated locally. Returns access + refresh JWTs.
func (h *SessionHandler) IssueDesktopTokens(c *fiber.Ctx) error {
	var req tokenRequest
	if err := c.BodyParser(&req); err != nil {
		return c.Status(400).JSON(fiber.Map{"error_message": "Invalid body"})
	}
	if req.Code == "" || req.CodeVerifier == "" || req.RedirectURI == "" {
		return c.Status(400).JSON(fiber.Map{
			"error_message": "code / code_verifier / redirect_uri required",
		})
	}

	if h.Cache == nil {
		return c.Status(503).JSON(fiber.Map{"error_message": "Cache unavailable"})
	}

	var rec desktopCodeRecord
	if !h.Cache.Get("desktop_code:"+req.Code, &rec) {
		return c.Status(400).JSON(fiber.Map{
			"error_message": "Code expired or unknown",
		})
	}

	// Consume the code first thing so a concurrent attacker can't replay
	// it while we're still validating. Even if validation below fails,
	// the legitimate code is gone — the user must restart the flow.
	h.Cache.Delete("desktop_code:" + req.Code)

	// PKCE check: sha256(verifier) base64url-unpadded must equal challenge.
	sum := sha256.Sum256([]byte(req.CodeVerifier))
	got := base64.RawURLEncoding.EncodeToString(sum[:])
	if got != rec.CodeChallenge {
		return c.Status(400).JSON(fiber.Map{"error_message": "PKCE mismatch"})
	}
	if req.RedirectURI != rec.RedirectURI {
		return c.Status(400).JSON(fiber.Map{"error_message": "redirect_uri mismatch"})
	}

	// Look up the user's email + role to populate the JWT exactly like
	// the OIDC callback does.
	var email, role string
	if err := h.DB.QueryRow(
		"SELECT email, role FROM \"user\" WHERE id = $1", rec.UserID,
	).Scan(&email, &role); err != nil {
		return c.Status(401).JSON(fiber.Map{"error_message": "User not found"})
	}

	accessToken, _, err := auth.GenerateAccessToken(rec.UserID, email, role)
	if err != nil {
		return c.Status(500).JSON(fiber.Map{"error_message": "Token mint failed"})
	}
	refreshToken, refreshJTI, err := auth.GenerateRefreshToken(rec.UserID)
	if err != nil {
		return c.Status(500).JSON(fiber.Map{"error_message": "Token mint failed"})
	}

	h.DB.Exec(
		`INSERT INTO refresh_token (jti, user_id, expires_at, ip_address, user_agent) VALUES ($1, $2, $3, $4, $5)`,
		refreshJTI, rec.UserID, time.Now().Add(auth.RefreshTokenTTL), c.IP(), c.Get("User-Agent"),
	)
	h.DB.LogAudit(rec.UserID, email, "desktop_token", "auth", req.Code[:8]+"...", "", c.IP())

	return c.JSON(fiber.Map{
		"access_token":  accessToken,
		"refresh_token": refreshToken,
		"token_type":    "Bearer",
		"expires_in":    int(auth.AccessTokenTTL.Seconds()),
	})
}

// RefreshDesktopTokens is POST /api/auth/desktop/refresh.
// The web frontend stores tokens in httpOnly cookies, so the existing
// /api/auth/refresh sets cookies instead of returning JSON. The desktop
// client doesn't have a cookie jar — it holds tokens in the OS keychain
// — so it needs a refresh that returns the new pair in the response
// body. Same rotation semantics: the old refresh token is one-time-use
// and revoked atomically.
func (h *SessionHandler) RefreshDesktopTokens(c *fiber.Ctx) error {
	var req struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := c.BodyParser(&req); err != nil || req.RefreshToken == "" {
		return c.Status(400).JSON(fiber.Map{"error_message": "refresh_token required"})
	}

	claims, err := auth.ValidateRefreshToken(req.RefreshToken)
	if err != nil {
		return c.Status(401).JSON(fiber.Map{"error_message": "Invalid refresh token"})
	}

	// Atomic rotation — same query the web /api/auth/refresh uses.
	var userID string
	err = h.DB.QueryRow(
		`DELETE FROM refresh_token WHERE jti = $1 AND expires_at > NOW() RETURNING user_id`,
		claims.ID,
	).Scan(&userID)
	if err != nil {
		return c.Status(401).JSON(fiber.Map{"error_message": "Refresh token revoked or expired"})
	}

	var email, role string
	if err := h.DB.QueryRow(
		`SELECT email, COALESCE(role, 'user') FROM "user" WHERE id = $1 AND COALESCE(banned, false) = false`,
		userID,
	).Scan(&email, &role); err != nil {
		return c.Status(401).JSON(fiber.Map{"error_message": "User not found"})
	}

	accessToken, _, err := auth.GenerateAccessToken(userID, email, role)
	if err != nil {
		return c.Status(500).JSON(fiber.Map{"error_message": "Token mint failed"})
	}
	newRefreshToken, newRefreshJTI, err := auth.GenerateRefreshToken(userID)
	if err != nil {
		return c.Status(500).JSON(fiber.Map{"error_message": "Token mint failed"})
	}
	h.DB.Exec(
		`INSERT INTO refresh_token (jti, user_id, expires_at, ip_address, user_agent) VALUES ($1, $2, $3, $4, $5)`,
		newRefreshJTI, userID, time.Now().Add(auth.RefreshTokenTTL), c.IP(), c.Get("User-Agent"),
	)

	return c.JSON(fiber.Map{
		"access_token":  accessToken,
		"refresh_token": newRefreshToken,
		"token_type":    "Bearer",
		"expires_in":    int(auth.AccessTokenTTL.Seconds()),
	})
}
