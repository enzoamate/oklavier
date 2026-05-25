package handlers

import (
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gofiber/fiber/v2"
)

// GET /api/desktop/update.json — Tauri-format release manifest.
//
// Each Oklavier deployment serves its own manifest so the operator
// controls the rollout cadence: pinning a specific desktop version in
// Helm (`desktop.version`) ties every connected client to it, and a
// `helm upgrade --set desktop.version=…` propagates an update to the
// fleet at the next client launch.
//
// Implementation: we just stream-proxy whatever URL the env var
// `OKLAVIER_DESKTOP_MANIFEST_URL` points at. Typically this is a
// GitHub Releases asset (`releases/download/desktop-vX.Y.Z/latest.json`)
// signed by the Tauri build's ed25519 private key in CI. Cached
// 5 minutes so we don't hammer GitHub on every client poll.
//
// SECURITY: the manifest's authenticity is guaranteed by the Tauri
// updater's local public-key check, NOT by HTTPS alone. A compromised
// operator API can serve any manifest URL, but the desktop client
// will refuse to install an installer whose minisign signature
// doesn't verify against the public key baked into the binary.

var (
	manifestCacheMu       sync.RWMutex
	manifestCachedBody    []byte
	manifestCachedExpires time.Time
	manifestCachedSource  string
)

func GetDesktopUpdateManifest(c *fiber.Ctx) error {
	src := strings.TrimSpace(os.Getenv("OKLAVIER_DESKTOP_MANIFEST_URL"))
	if src == "" {
		// Operator hasn't opted into auto-updates. The Tauri client
		// treats this as "no update available" and stays on its
		// current version.
		return c.Status(404).JSON(fiber.Map{
			"error": "auto-update not configured by this operator",
		})
	}

	// Cache the upstream body for 5 min — Tauri clients poll on
	// every app start, and a busy notarial firm might launch the
	// desktop hundreds of times a day across staff.
	manifestCacheMu.RLock()
	if manifestCachedSource == src && time.Now().Before(manifestCachedExpires) {
		body := manifestCachedBody
		manifestCacheMu.RUnlock()
		c.Set("Content-Type", "application/json")
		c.Set("Cache-Control", "public, max-age=60")
		return c.Send(body)
	}
	manifestCacheMu.RUnlock()

	req, err := http.NewRequestWithContext(c.UserContext(), http.MethodGet, src, nil)
	if err != nil {
		return c.Status(500).JSON(fiber.Map{"error": "manifest request build failed"})
	}
	req.Header.Set("User-Agent", "oklavier-api/desktop-update-proxy")
	client := http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return c.Status(502).JSON(fiber.Map{"error": "manifest fetch failed", "detail": err.Error()})
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20)) // 1 MiB cap
	if err != nil {
		return c.Status(502).JSON(fiber.Map{"error": "manifest read failed"})
	}
	if resp.StatusCode >= 400 {
		return c.Status(resp.StatusCode).Send(body)
	}

	manifestCacheMu.Lock()
	manifestCachedBody = body
	manifestCachedExpires = time.Now().Add(5 * time.Minute)
	manifestCachedSource = src
	manifestCacheMu.Unlock()

	c.Set("Content-Type", "application/json")
	c.Set("Cache-Control", "public, max-age=60")
	return c.Send(body)
}
