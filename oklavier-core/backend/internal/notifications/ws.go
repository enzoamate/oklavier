package notifications

import (
	"log"
	"strings"
	"time"

	"github.com/gofiber/contrib/websocket"
	"github.com/gofiber/fiber/v2"

	"oklavier-api/internal/auth"
)

// WSHandler returns the Fiber handler for /api/notifications/ws.
//
// Auth: the WS upgrade request carries either the cookie session OR
// a `?token=<jwt>` query (necessary because EventSource / browser
// WebSocket APIs can't customize Authorization on the upgrade).
// Origin is checked against `allowedOrigin` so a cross-origin attacker
// page can't open `wss://api.example/api/notifications/ws?token=stolen`
// (cross-site WebSocket hijacking).
//
// Lifecycle: the connection blocks on the subscriber channel and writes
// each event as a JSON frame. A 30s ping keeps idle connections alive
// through proxies that drop quiet HTTP/1.1 upgrades.
func WSHandler(hub *Hub, allowedOrigin string) fiber.Handler {
	return websocket.New(func(c *websocket.Conn) {
		userID, _ := c.Locals("user_id").(string)
		if userID == "" {
			return
		}
		ch := hub.Subscribe(userID)
		defer hub.Unsubscribe(userID, ch)

		// Keepalive: ping every 30s so the connection survives an
		// nginx idle-timeout (default 60s on most installs). We do
		// this in a separate goroutine so the main read loop stays
		// dedicated to publish fan-out.
		stop := make(chan struct{})
		go func() {
			t := time.NewTicker(30 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-t.C:
					if err := c.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)); err != nil {
						return
					}
				case <-stop:
					return
				}
			}
		}()
		defer close(stop)

		// Discard any incoming frames — we don't accept client-side
		// publishes. Without a reader the underlying gorilla layer
		// never notices a client-side close, so the goroutine ranging
		// on `ch` would leak.
		go func() {
			for {
				if _, _, err := c.ReadMessage(); err != nil {
					hub.Unsubscribe(userID, ch)
					return
				}
			}
		}()

		for evt := range ch {
			payload, err := MarshalEvent(evt)
			if err != nil {
				continue
			}
			if err := c.WriteMessage(websocket.TextMessage, payload); err != nil {
				return
			}
		}
	}, websocket.Config{
		Origins: func() []string {
			if allowedOrigin == "" {
				return nil
			}
			return []string{strings.TrimRight(allowedOrigin, "/")}
		}(),
	})
}

// UpgradeGuard is the middleware mounted in front of WSHandler. It
// authenticates the upgrade request, sets c.Locals("user_id"), and
// rejects everything else with 401. Mounted as a chain so the
// existing JWT/cookie paths work without re-implementing them here.
func UpgradeGuard(jwtAuth fiber.Handler) fiber.Handler {
	return func(c *fiber.Ctx) error {
		// Bridge `?token=<jwt>` to Authorization for the JWT validator
		// to pick up. Browsers can't set custom headers on the
		// WebSocket constructor; query-string is the standard
		// fallback. We don't trust this for any other route — only
		// the WS upgrade leaves us this option.
		if c.Get("Authorization") == "" {
			if t := c.Query("token"); t != "" {
				c.Request().Header.Set("Authorization", "Bearer "+t)
			}
		}
		// Validate the JWT directly here to avoid a circular import
		// on the middleware package. The cookie path is handled by
		// AuthRequired upstream when present.
		token := c.Cookies("oklavier_access")
		if token == "" {
			if h := c.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
				token = strings.TrimPrefix(h, "Bearer ")
			}
		}
		if token == "" {
			return c.Status(401).JSON(fiber.Map{"error": "Not authenticated"})
		}
		claims, err := auth.ValidateAccessToken(token)
		if err != nil {
			return c.Status(401).JSON(fiber.Map{"error": "Not authenticated"})
		}
		c.Locals("user_id", claims.UserID)
		c.Locals("user_email", claims.Email)
		c.Locals("user_role", claims.Role)

		if !websocket.IsWebSocketUpgrade(c) {
			return c.Status(426).SendString("upgrade required")
		}
		return c.Next()
	}
}

// silence: keep log imported even if I drop the dev printf later.
var _ = log.Print
