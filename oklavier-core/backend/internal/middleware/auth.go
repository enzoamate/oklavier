package middleware

import (
	"encoding/base64"
	"log"
	"strings"

	"github.com/gofiber/fiber/v2"
	"github.com/jmoiron/sqlx"
	"golang.org/x/crypto/bcrypt"
	"oklavier-api/internal/auth"
	"oklavier-api/internal/db"
)

// accessCookieName must match the value in handlers/auth_handlers.go.
const accessCookieName = "oklavier_access"

// AuthRequired validates requests via:
//  1. The httpOnly access cookie (oklavier_access) — primary, browser-driven.
//  2. Authorization: Bearer <jwt> — fallback for automation / API clients.
//  3. Authorization: Bearer oksa_<key> — service-account API key (issue #75).
//     The key resolves to a non-human identity that impersonates its
//     creator: c.Locals("user_id") = SA.CreatedBy. The route handler
//     can detect SA-authenticated requests via service_account_id and
//     enforce scopes via RequireScope.
//
// Basic Auth was removed from this path; use AutomationAuthRequired on a
// dedicated /api/automation/* group if needed.
func AuthRequired(database *sqlx.DB, blacklist *auth.TokenBlacklist) fiber.Handler {
	// Wrap the raw *sqlx.DB in our DB type so we get the service-account
	// helpers without re-implementing them in middleware.
	wrapped := &db.DB{DB: database}

	return func(c *fiber.Ctx) error {
		// Service-account path: bearer with the oksa_ prefix bypasses
		// JWT validation entirely. Cookie + JWT users never present a
		// token shaped like this so there's no risk of collision.
		if authHeader := c.Get("Authorization"); strings.HasPrefix(authHeader, "Bearer ") {
			candidate := strings.TrimPrefix(authHeader, "Bearer ")
			if strings.HasPrefix(candidate, db.KeyPrefix) {
				sa, err := wrapped.LookupServiceAccount(candidate)
				if err != nil {
					log.Printf("AuthRequired SA lookup error: %v", err)
					return c.Status(500).JSON(fiber.Map{"error": "auth backend error"})
				}
				if sa == nil {
					return c.Status(401).JSON(fiber.Map{"error": "Invalid service account token"})
				}
				// Resolve the creator's email + role so handlers that
				// check the role (e.g. admin-only audit logging) still
				// work. We do NOT inherit admin role from the creator
				// — SA tokens should never have admin power.
				var email, role string
				_ = database.QueryRow(
					`SELECT COALESCE(email,''), COALESCE(role,'user') FROM "user" WHERE id = $1`,
					sa.CreatedBy,
				).Scan(&email, &role)
				if role == "admin" {
					role = "user" // never elevate SA tokens.
				}
				c.Locals("user_id", sa.CreatedBy)
				c.Locals("user_email", email)
				c.Locals("user_role", role)
				c.Locals("service_account_id", sa.ID)
				c.Locals("service_account_scopes", sa.Scopes())
				c.Locals("service_account_workspaces", sa.WorkspaceIDs())
				// Fire-and-forget last_used bump. A failed write is
				// fine — the worst case is a stale "last used" timestamp.
				go func(id string) {
					if err := wrapped.TouchServiceAccount(id); err != nil {
						log.Printf("TouchServiceAccount(%s): %v", id, err)
					}
				}(sa.ID)
				return c.Next()
			}
		}

		tokenStr := c.Cookies(accessCookieName)
		if tokenStr == "" {
			if authHeader := c.Get("Authorization"); strings.HasPrefix(authHeader, "Bearer ") {
				tokenStr = strings.TrimPrefix(authHeader, "Bearer ")
			}
		}
		if tokenStr == "" {
			return c.Status(401).JSON(fiber.Map{"error": "Not authenticated"})
		}
		claims, err := auth.ValidateAccessToken(tokenStr)
		if err != nil {
			return c.Status(401).JSON(fiber.Map{"error": "Not authenticated"})
		}
		if blacklist != nil && claims.ID != "" && blacklist.IsBlacklisted(claims.ID) {
			return c.Status(401).JSON(fiber.Map{"error": "Token revoked"})
		}
		c.Locals("user_id", claims.UserID)
		c.Locals("user_email", claims.Email)
		c.Locals("user_role", claims.Role)
		return c.Next()
	}
}

// RequireScope enforces that the calling identity (if it's a service
// account) has the given scope. For regular user-JWT-authenticated
// requests it is a no-op — full user identity already implies all
// scopes. Mount it AFTER AuthRequired on routes that automation
// callers can hit, e.g. POST /sessions:
//
//	authenticated.Post("/sessions", middleware.RequireScope("sessions:create"), handler)
//
// Workspace-id scoping (when the SA's workspace_ids array is non-empty)
// is enforced inside the handlers themselves — they know which
// workspace_id the request is for; this middleware doesn't.
func RequireScope(scope string) fiber.Handler {
	return func(c *fiber.Ctx) error {
		// User JWT path → no scope check needed.
		if c.Locals("service_account_id") == nil {
			return c.Next()
		}
		scopes, _ := c.Locals("service_account_scopes").([]string)
		for _, s := range scopes {
			if s == scope {
				return c.Next()
			}
		}
		return c.Status(403).JSON(fiber.Map{
			"error":          "service account missing required scope",
			"required_scope": scope,
			"granted_scopes": scopes,
		})
	}
}

// AutomationAuthRequired allows Basic Auth for API automation. Mount this
// only on a dedicated /api/automation/* group, not on browser-facing routes.
// It enforces banned / locked_until and is suitable for server-to-server clients.
func AutomationAuthRequired(db *sqlx.DB) fiber.Handler {
	return func(c *fiber.Ctx) error {
		authHeader := c.Get("Authorization")
		if !strings.HasPrefix(authHeader, "Basic ") {
			return c.Status(401).JSON(fiber.Map{"error": "Basic auth required"})
		}
		user, err := validateBasicAuth(db, authHeader)
		if err != nil {
			return c.Status(401).JSON(fiber.Map{"error": "Not authenticated"})
		}
		c.Locals("user_id", user.ID)
		c.Locals("user_email", user.Email)
		c.Locals("user_role", user.Role)
		return c.Next()
	}
}

// AdminRequired checks that the authenticated user has admin role
func AdminRequired() fiber.Handler {
	return func(c *fiber.Ctx) error {
		role, _ := c.Locals("user_role").(string)
		if role != "admin" {
			return c.Status(403).JSON(fiber.Map{"error": "Admin access required"})
		}
		return c.Next()
	}
}

// AgentTokenRequired validates agent-to-API communication
func AgentTokenRequired(db *sqlx.DB) fiber.Handler {
	return func(c *fiber.Ctx) error {
		token := c.Get("X-Agent-Token")
		// Never accept tokens from query strings (prevents leaking in logs/referrer)
		if token == "" {
			return c.Status(401).JSON(fiber.Map{"error": "Agent token required"})
		}
		var agentID string
		if err := db.Get(&agentID, `SELECT id FROM agent WHERE token = $1`, token); err != nil {
			return c.Status(401).JSON(fiber.Map{"error": "Invalid agent token"})
		}
		c.Locals("agent_id", agentID)
		return c.Next()
	}
}

type sessionUser struct {
	ID    string `db:"id"`
	Email string `db:"email"`
	Role  string `db:"role"`
}

// validateBasicAuth checks email:password against account tables.
// SECURITY: enforces banned + locked_until on the basic-auth path; without these,
// banned users retained API access via Authorization: Basic ...
func validateBasicAuth(db *sqlx.DB, authHeader string) (*sessionUser, error) {
	encoded := strings.TrimPrefix(authHeader, "Basic ")
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, err
	}
	parts := strings.SplitN(string(decoded), ":", 2)
	if len(parts) != 2 {
		return nil, fiber.ErrUnauthorized
	}
	email, password := parts[0], parts[1]

	var user sessionUser
	var hashedPassword string
	err = db.QueryRow(`
		SELECT u.id, u.email, COALESCE(u.role, 'user') as role, a.password
		FROM "user" u
		JOIN "account" a ON a."userId" = u.id AND a."providerId" = 'credential'
		WHERE u.email = $1
		  AND COALESCE(u.banned, false) = false
		  AND (u."banExpires" IS NULL OR u."banExpires" < NOW())
	`, email).Scan(&user.ID, &user.Email, &user.Role, &hashedPassword)
	if err != nil {
		return nil, err
	}

	if err := bcrypt.CompareHashAndPassword([]byte(hashedPassword), []byte(password)); err != nil {
		return nil, fiber.ErrUnauthorized
	}

	return &user, nil
}
