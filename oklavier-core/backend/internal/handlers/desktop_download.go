// Lazy-cache desktop client binary download (request from operator
// running in an offline / restricted-egress cluster).
//
// Flow:
//
//	user clicks "Télécharger"
//	    │
//	    ▼
//	GET /api/desktop/download/<file>
//	    │
//	    ├─ file exists on PVC at /var/lib/oklavier/desktop-binaries/
//	    │     └─► SendFile() and done
//	    │
//	    └─ first hit / cache miss
//	          ├─► fetch from OKLAVIER_DESKTOP_BINARY_BASE (default GH releases)
//	          ├─► write to PVC atomically (tmp file + rename)
//	          └─► SendFile() and done
//
// After the first fetch the binary lives on the PVC; subsequent users
// don't hit github.com. A cluster with no egress at all can pre-warm
// the cache manually (kubectl cp the .msi/.dmg/.deb into the volume).
//
// Cache invalidation lives at OKLAVIER_DESKTOP_VERSION — bumping it
// in helm values gives every cached file a new on-disk name, so the
// next request misses the cache and re-fetches. No background sweeper
// needed (operators don't keep dozens of versions around).
package handlers

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gofiber/fiber/v2"
)

// allowedDesktopFiles whitelists the exact filename suffixes the
// Tauri bundle produces. Anything else returns 404 without ever
// touching the filesystem — defense in depth against path-traversal
// + against operators accidentally serving random uploads.
var allowedDesktopFiles = map[string]string{
	"Oklavier_x64-setup.msi":    "application/x-msi",
	"Oklavier_x64-setup.exe":    "application/vnd.microsoft.portable-executable",
	"Oklavier_aarch64.dmg":      "application/x-apple-diskimage",
	"Oklavier_x64.dmg":          "application/x-apple-diskimage",
	"Oklavier_amd64.deb":        "application/vnd.debian.binary-package",
	"Oklavier_amd64.AppImage":   "application/x-executable",
	"Oklavier_aarch64.AppImage": "application/x-executable",
	// Tauri also emits .sig sidecars (minisign signature) consumed
	// by the auto-updater. Serve them so an offline client can
	// verify the binary signature without leaving the cluster.
	"Oklavier_x64-setup.msi.sig":  "application/octet-stream",
	"Oklavier_aarch64.dmg.sig":    "application/octet-stream",
	"Oklavier_amd64.AppImage.sig": "application/octet-stream",
}

// cacheRoot is the directory on the PVC where downloaded binaries
// land. Overridable for tests; defaults to a path mounted by the
// chart's desktop-cache PVC.
const defaultCacheRoot = "/var/lib/oklavier/desktop-binaries"

// fetchLock serializes concurrent first-time fetches for the same
// file: two users clicking "Télécharger" simultaneously must hit GH
// only once, not race to write the same file. Granular per filename.
var (
	fetchLockMu sync.Mutex
	fetchLocks  = map[string]*sync.Mutex{}
)

func getFetchLock(name string) *sync.Mutex {
	fetchLockMu.Lock()
	defer fetchLockMu.Unlock()
	if m, ok := fetchLocks[name]; ok {
		return m
	}
	m := &sync.Mutex{}
	fetchLocks[name] = m
	return m
}

// GetDesktopBinary serves <file> from the local cache, fetching from
// upstream on first miss. Mounted at GET /api/desktop/download/:file.
// No auth — the binaries are public assets (anyone with the GH
// releases URL can grab them today). If you wanted to gate this to
// authenticated users, wrap with middleware.AuthRequired at the
// route registration.
func GetDesktopBinary(c *fiber.Ctx) error {
	file := c.Params("file")
	contentType, ok := allowedDesktopFiles[file]
	if !ok {
		return c.Status(404).JSON(fiber.Map{"error": "unknown binary name"})
	}

	cacheRoot := os.Getenv("OKLAVIER_DESKTOP_CACHE_ROOT")
	if cacheRoot == "" {
		cacheRoot = defaultCacheRoot
	}
	// Version resolution:
	//   - operator pins explicit "0.1.1" → use it directly
	//   - "latest" / "" (default) → ask the GH API for the highest
	//     `desktop-v*` release, cached 1h in-process so we don't
	//     hammer api.github.com on every download click
	version := strings.TrimSpace(os.Getenv("OKLAVIER_DESKTOP_VERSION"))
	if version == "" || strings.EqualFold(version, "latest") {
		resolved, err := resolveLatestDesktopVersion()
		if err != nil {
			return c.Status(502).JSON(fiber.Map{
				"error":  "could not resolve latest desktop version from upstream",
				"detail": err.Error(),
				"hint":   "pin a specific version via helm `desktop.version=0.1.1` if the cluster has no egress to api.github.com",
			})
		}
		version = resolved
	}
	cachedPath := filepath.Join(cacheRoot, version, file)

	if _, err := os.Stat(cachedPath); err == nil {
		c.Set("Content-Type", contentType)
		c.Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, file))
		c.Set("Cache-Control", "public, max-age=3600")
		return c.SendFile(cachedPath, false)
	}

	// First miss for this file — serialize concurrent fetches.
	lock := getFetchLock(version + "/" + file)
	lock.Lock()
	defer lock.Unlock()

	// Re-check after taking the lock (someone else may have written
	// the file while we waited).
	if _, err := os.Stat(cachedPath); err == nil {
		c.Set("Content-Type", contentType)
		c.Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, file))
		c.Set("Cache-Control", "public, max-age=3600")
		return c.SendFile(cachedPath, false)
	}

	upstream := buildUpstreamURL(file, version)
	if err := os.MkdirAll(filepath.Dir(cachedPath), 0o755); err != nil {
		return c.Status(500).JSON(fiber.Map{"error": "cache dir creation failed", "detail": err.Error()})
	}

	// Stream the upstream straight to a tmp file + atomic rename so a
	// partial download doesn't leave a corrupted cache entry that
	// haunts every subsequent request.
	resp, err := http.Get(upstream)
	if err != nil {
		return c.Status(502).JSON(fiber.Map{
			"error":    "upstream fetch failed",
			"detail":   err.Error(),
			"upstream": upstream,
			"hint":     "pre-populate the cache via `kubectl cp <file> <api-pod>:" + cachedPath + "` if the cluster has no egress",
		})
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return c.Status(502).JSON(fiber.Map{
			"error":    "upstream returned non-200",
			"upstream": upstream,
			"status":   resp.StatusCode,
		})
	}

	tmpPath := cachedPath + ".tmp-" + fmt.Sprint(time.Now().UnixNano())
	tmp, err := os.Create(tmpPath)
	if err != nil {
		return c.Status(500).JSON(fiber.Map{"error": "cache tmp create failed", "detail": err.Error()})
	}
	if _, err := io.Copy(tmp, resp.Body); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return c.Status(500).JSON(fiber.Map{"error": "cache write failed", "detail": err.Error()})
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return c.Status(500).JSON(fiber.Map{"error": "cache close failed", "detail": err.Error()})
	}
	if err := os.Rename(tmpPath, cachedPath); err != nil {
		os.Remove(tmpPath)
		return c.Status(500).JSON(fiber.Map{"error": "cache commit failed", "detail": err.Error()})
	}

	c.Set("Content-Type", contentType)
	c.Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, file))
	c.Set("Cache-Control", "public, max-age=3600")
	return c.SendFile(cachedPath, false)
}

// buildUpstreamURL composes the GH releases URL for a given asset +
// version. When OKLAVIER_DESKTOP_BINARY_BASE is set, it overrides the
// default — used by operators who mirror GH releases on their own
// artifact registry.
//
// version="" → /releases/latest/download/<file>
// version="v0.1.1" → /releases/download/desktop-v0.1.1/<file>
func buildUpstreamURL(file, version string) string {
	if custom := strings.TrimSpace(os.Getenv("OKLAVIER_DESKTOP_BINARY_BASE")); custom != "" {
		return strings.TrimRight(custom, "/") + "/" + file
	}
	const repo = "https://github.com/enzoamate/oklavier/releases"
	if version == "" {
		return repo + "/latest/download/" + file
	}
	// Strip a leading "v" so callers can pass "0.1.1" or "v0.1.1"
	// interchangeably.
	version = strings.TrimPrefix(version, "v")
	return fmt.Sprintf("%s/download/desktop-v%s/%s", repo, version, file)
}

// resolveLatestDesktopVersion asks the GitHub Releases API for every
// release whose tag starts with "desktop-v", picks the highest semver,
// and returns the bare version string (e.g. "0.1.3"). Cached
// in-process for 1h so a busy /api/desktop/download/* path doesn't
// burn through GH's 60-req/h unauthenticated rate limit.
//
// Failure modes:
//   - cluster has no egress to api.github.com → returns the cached
//     value if any, otherwise error. Operator pins via helm
//     `desktop.version=0.1.1` to remove the dependency.
//   - no desktop-v* release found → error (no desktop ever published).
var (
	latestVersionMu      sync.RWMutex
	latestVersionValue   string
	latestVersionExpires time.Time
)

func resolveLatestDesktopVersion() (string, error) {
	latestVersionMu.RLock()
	if time.Now().Before(latestVersionExpires) && latestVersionValue != "" {
		v := latestVersionValue
		latestVersionMu.RUnlock()
		return v, nil
	}
	latestVersionMu.RUnlock()

	client := &http.Client{Timeout: 5 * time.Second}
	req, _ := http.NewRequest("GET", "https://api.github.com/repos/enzoamate/oklavier/releases?per_page=30", nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("github releases API returned %d", resp.StatusCode)
	}

	var releases []struct {
		TagName    string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&releases); err != nil {
		return "", fmt.Errorf("decode releases: %w", err)
	}

	type semver struct {
		raw   string
		major int
		minor int
		patch int
	}
	var candidates []semver
	for _, r := range releases {
		if r.Draft || r.Prerelease {
			continue
		}
		if !strings.HasPrefix(r.TagName, "desktop-v") {
			continue
		}
		ver := strings.TrimPrefix(r.TagName, "desktop-v")
		parts := strings.SplitN(ver, ".", 3)
		if len(parts) != 3 {
			continue
		}
		maj, e1 := strconv.Atoi(parts[0])
		min, e2 := strconv.Atoi(parts[1])
		// Patch may carry a pre-release suffix (`1-rc1`); strip it.
		patchStr := parts[2]
		if dash := strings.IndexAny(patchStr, "-+"); dash >= 0 {
			patchStr = patchStr[:dash]
		}
		pat, e3 := strconv.Atoi(patchStr)
		if e1 != nil || e2 != nil || e3 != nil {
			continue
		}
		candidates = append(candidates, semver{raw: ver, major: maj, minor: min, patch: pat})
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("no desktop-v* release found on GitHub")
	}
	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.major != b.major {
			return a.major > b.major
		}
		if a.minor != b.minor {
			return a.minor > b.minor
		}
		return a.patch > b.patch
	})
	latest := candidates[0].raw

	latestVersionMu.Lock()
	latestVersionValue = latest
	latestVersionExpires = time.Now().Add(time.Hour)
	latestVersionMu.Unlock()
	return latest, nil
}
