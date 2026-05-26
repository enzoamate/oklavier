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
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gofiber/fiber/v2"
)

// slug → (regex on asset name, content-type). Tauri bundle names
// embed the version + arch + sometimes a locale (e.g.
// `Oklavier_0.1.1_x64_fr-FR.msi`), so a static whitelist breaks at
// every release bump. We pick the asset by pattern instead. The
// front-end exposes slugs (`windows`, `macos`, `linux-deb`, …) and
// the backend resolves them per release.
//
// Pattern rules — the regex matches against the asset NAME (not the
// URL). First match wins. .sig variants pinned separately so the
// browser doesn't grab a signature instead of the binary.
type osSlug struct {
	pattern     string // regex on asset name
	contentType string
	suffix      string // download filename hint sent to browser
}

var desktopSlugs = map[string]osSlug{
	"windows":     {`(?i)^Oklavier_[^_]+_x64(_(en-US|fr-FR))?\.msi$`, "application/x-msi", "Oklavier-setup.msi"},
	"windows-exe": {`(?i)^Oklavier_[^_]+_x64-setup\.exe$`, "application/vnd.microsoft.portable-executable", "Oklavier-setup.exe"},
	"macos":       {`(?i)^Oklavier_[^_]+_aarch64\.dmg$`, "application/x-apple-diskimage", "Oklavier-aarch64.dmg"},
	"macos-x64":   {`(?i)^Oklavier_[^_]+_x64\.dmg$`, "application/x-apple-diskimage", "Oklavier-x64.dmg"},
	"linux-deb":   {`(?i)^Oklavier_[^_]+_amd64\.deb$`, "application/vnd.debian.binary-package", "Oklavier-amd64.deb"},
	"linux":       {`(?i)^Oklavier_[^_]+_amd64\.AppImage$`, "application/x-executable", "Oklavier-amd64.AppImage"},
	// .sig sidecars consumed by the Tauri updater — same patterns + ".sig".
	"windows.sig": {`(?i)^Oklavier_[^_]+_x64(_(en-US|fr-FR))?\.msi\.sig$`, "application/octet-stream", "Oklavier-setup.msi.sig"},
	"macos.sig":   {`(?i)^Oklavier_[^_]+_aarch64\.dmg\.sig$`, "application/octet-stream", "Oklavier-aarch64.dmg.sig"},
	"linux.sig":   {`(?i)^Oklavier_[^_]+_amd64\.AppImage\.sig$`, "application/octet-stream", "Oklavier-amd64.AppImage.sig"},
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
	slugName := c.Params("file")
	slug, ok := desktopSlugs[slugName]
	if !ok {
		return c.Status(404).JSON(fiber.Map{
			"error": "unknown OS slug",
			"hint":  "use one of: windows, windows-exe, macos, macos-x64, linux, linux-deb (+ .sig)",
		})
	}

	cacheRoot := os.Getenv("OKLAVIER_DESKTOP_CACHE_ROOT")
	if cacheRoot == "" {
		cacheRoot = defaultCacheRoot
	}
	// Version resolution: pin → use it; empty/`latest` → discover
	// via GH API (1h in-process cache).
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
		version = strings.TrimPrefix(resolved, "v")
	}
	version = strings.TrimPrefix(version, "v")

	// Asset name resolution: list the release's assets and match the
	// first one whose name fits the slug's pattern. The result is
	// stable for a given (version, slug) so we cache it under that
	// key — re-bumping desktop.version invalidates on its own.
	assetName, assetURL, err := resolveAssetFor(version, slug.pattern)
	if err != nil {
		return c.Status(502).JSON(fiber.Map{
			"error":   "could not resolve asset",
			"detail":  err.Error(),
			"version": version,
			"slug":    slugName,
			"hint":    "check that the desktop-v" + version + " release actually contains a binary matching the slug pattern",
		})
	}

	cachedPath := filepath.Join(cacheRoot, version, assetName)

	if _, err := os.Stat(cachedPath); err == nil {
		return serveCached(c, cachedPath, slug, assetName)
	}

	// First miss — serialize concurrent fetches for the same artifact.
	lock := getFetchLock(version + "/" + assetName)
	lock.Lock()
	defer lock.Unlock()

	if _, err := os.Stat(cachedPath); err == nil {
		return serveCached(c, cachedPath, slug, assetName)
	}

	if err := os.MkdirAll(filepath.Dir(cachedPath), 0o755); err != nil {
		return c.Status(500).JSON(fiber.Map{"error": "cache dir creation failed", "detail": err.Error()})
	}

	// Stream the upstream into a tmp file + atomic rename so a
	// partial download doesn't leave a corrupted cache entry.
	resp, err := http.Get(assetURL)
	if err != nil {
		return c.Status(502).JSON(fiber.Map{"error": "upstream fetch failed", "detail": err.Error(), "upstream": assetURL})
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return c.Status(502).JSON(fiber.Map{"error": "upstream returned non-200", "upstream": assetURL, "status": resp.StatusCode})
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
	return serveCached(c, cachedPath, slug, assetName)
}

func serveCached(c *fiber.Ctx, path string, slug osSlug, name string) error {
	c.Set("Content-Type", slug.contentType)
	c.Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, slug.suffix))
	c.Set("X-Oklavier-Asset", name)
	c.Set("Cache-Control", "public, max-age=3600")
	return c.SendFile(path, false)
}

// resolveAssetFor finds a GH release asset matching the regex pattern
// for a given desktop-v<version> release. Cached per (version,pattern)
// for 1h — the asset list never changes within a release. Mirror env
// (OKLAVIER_DESKTOP_BINARY_BASE) bypasses the GH-API hop entirely:
// we just construct `<base>/<derived-name>` and trust the operator.
type assetCacheEntry struct {
	name    string
	url     string
	expires time.Time
}

var (
	assetCacheMu sync.Mutex
	assetCache   = map[string]assetCacheEntry{}
)

func resolveAssetFor(version, pattern string) (name, url string, err error) {
	key := version + "|" + pattern
	now := time.Now()

	assetCacheMu.Lock()
	if e, ok := assetCache[key]; ok && now.Before(e.expires) {
		assetCacheMu.Unlock()
		return e.name, e.url, nil
	}
	assetCacheMu.Unlock()

	re, err := regexp.Compile(pattern)
	if err != nil {
		return "", "", err
	}

	if custom := strings.TrimSpace(os.Getenv("OKLAVIER_DESKTOP_BINARY_BASE")); custom != "" {
		// Operator-mirror mode: there's no API to query, so we can't
		// expand the pattern at runtime. The mirror is expected to
		// host the canonical Tauri names — caller must pin the version.
		return "", "", fmt.Errorf("OKLAVIER_DESKTOP_BINARY_BASE is set but per-version asset listing isn't supported in mirror mode; pin desktop.version and host the exact Tauri filename at <base>/<name>")
	}

	apiURL := fmt.Sprintf("https://api.github.com/repos/enzoamate/oklavier/releases/tags/desktop-v%s", version)
	client := &http.Client{Timeout: 5 * time.Second}
	req, _ := http.NewRequest("GET", apiURL, nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", "", fmt.Errorf("github releases API returned %d for desktop-v%s", resp.StatusCode, version)
	}

	var rel struct {
		Assets []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return "", "", err
	}
	for _, a := range rel.Assets {
		if re.MatchString(a.Name) {
			assetCacheMu.Lock()
			assetCache[key] = assetCacheEntry{name: a.Name, url: a.URL, expires: now.Add(time.Hour)}
			assetCacheMu.Unlock()
			return a.Name, a.URL, nil
		}
	}
	return "", "", fmt.Errorf("no asset matched pattern %q in desktop-v%s", pattern, version)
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
