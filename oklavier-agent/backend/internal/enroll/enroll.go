// Package enroll handles the agent's boot-time registration with the core
// for the multi-region gateway model (issue #55).
//
// On startup, the agent:
//  1. Loads (or generates + persists, mode 0600) a 32-byte HMAC key under
//     OKLAVIER_GATEWAY_KEY_PATH (default /var/lib/oklavier-agent/gateway-signing.key).
//     The same key is consumed by the in-cluster rdpgw deployment (Phase 3)
//     so PAAs minted by the core can be verified locally.
//  2. POSTs {gateway_hostname, gateway_loadbalancer_ip, gateway_signing_key}
//     to ${CORE_URL}/api/agent/enroll with X-Agent-Token. The core encrypts
//     the key with its DB_ENCRYPTION_KEY and stores it on the `agent` row.
//
// Re-enrolling is idempotent: the API overwrites hostname + key under the
// authenticated agent_id. So a pod restart simply re-uploads the same key
// it loaded from disk, and a brand-new agent uploads a freshly generated
// one. The agent ID is implicit in X-Agent-Token (server-side mapping).
//
// If the gateway_hostname env var is empty, enrollment is skipped — the
// agent runs in legacy single-gateway mode and the core falls back to the
// process-wide OKLAVIER_RDPGW_HOST / OKLAVIER_RDPGW_SECRET env.
package enroll

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultKeyPath = "/var/lib/oklavier-agent/gateway-signing.key"
	keyLen         = 32 // HS256 secret size — must match auth.GenerateRDPGatewayTokenWithSecret
)

// Config is the runtime knobs read from env at boot.
type Config struct {
	ControlPlane    string // OKLAVIER_CONTROL_PLANE
	AgentToken      string // OKLAVIER_AGENT_TOKEN
	GatewayHostname string // OKLAVIER_GATEWAY_HOSTNAME — public host[:port] of the regional rdpgw
	GatewayLBIP     string // OKLAVIER_GATEWAY_LOADBALANCER_IP — informational (drift detection)
	KeyPath         string // OKLAVIER_GATEWAY_KEY_PATH — defaults to /var/lib/oklavier-agent/gateway-signing.key
	HTTPClient      *http.Client
}

// Enrollment is what we successfully registered with the core. Returned so
// callers can pass the signing key to the embedded rdpgw process (Phase 3).
type Enrollment struct {
	Hostname   string
	LBIP       string
	SigningKey []byte
}

// FromEnv builds a Config from process env. Empty GatewayHostname means
// "single-gateway / legacy mode — skip enrollment".
func FromEnv(client *http.Client) Config {
	cfg := Config{
		ControlPlane:    os.Getenv("OKLAVIER_CONTROL_PLANE"),
		AgentToken:      os.Getenv("OKLAVIER_AGENT_TOKEN"),
		GatewayHostname: strings.TrimSpace(os.Getenv("OKLAVIER_GATEWAY_HOSTNAME")),
		GatewayLBIP:     strings.TrimSpace(os.Getenv("OKLAVIER_GATEWAY_LOADBALANCER_IP")),
		KeyPath:         os.Getenv("OKLAVIER_GATEWAY_KEY_PATH"),
		HTTPClient:      client,
	}
	if cfg.KeyPath == "" {
		cfg.KeyPath = defaultKeyPath
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 10 * time.Second}
	}
	return cfg
}

// LoadOrCreateKey returns the persisted 32-byte key, generating a new one
// on first run. The file is created mode 0600 in a directory created mode
// 0700 — anyone else with read access could mint PAAs.
func LoadOrCreateKey(path string) ([]byte, error) {
	if b, err := os.ReadFile(path); err == nil {
		if len(b) != keyLen {
			return nil, fmt.Errorf("gateway key at %s has wrong size %d (want %d) — refusing to use; delete it to regenerate", path, len(b), keyLen)
		}
		return b, nil
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("read gateway key %s: %w", path, err)
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("mkdir for gateway key: %w", err)
	}
	key := make([]byte, keyLen)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("rand for gateway key: %w", err)
	}
	if err := os.WriteFile(path, key, 0o600); err != nil {
		return nil, fmt.Errorf("write gateway key: %w", err)
	}
	return key, nil
}

// Run performs a single enrollment attempt and returns the registered data
// on success. Callers wrap it in a retry loop — failure on boot must not
// crash the agent, since the session-create path falls back to legacy env.
func Run(cfg Config) (*Enrollment, error) {
	if cfg.GatewayHostname == "" {
		return nil, nil // legacy mode — skip
	}
	if cfg.ControlPlane == "" || cfg.AgentToken == "" {
		return nil, fmt.Errorf("control plane URL and agent token required for enrollment")
	}

	key, err := LoadOrCreateKey(cfg.KeyPath)
	if err != nil {
		return nil, err
	}

	body, _ := json.Marshal(map[string]string{
		"gateway_hostname":        cfg.GatewayHostname,
		"gateway_loadbalancer_ip": cfg.GatewayLBIP,
		"gateway_signing_key":     base64.StdEncoding.EncodeToString(key),
	})
	req, err := http.NewRequest("POST", cfg.ControlPlane+"/api/agent/enroll", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build enroll request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Agent-Token", cfg.AgentToken)

	resp, err := cfg.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("enroll request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Drain a small slice of body for the log — helps diagnose 4xx without
		// risking unbounded reads from a broken core.
		buf, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("enroll rejected: status=%d body=%q", resp.StatusCode, strings.TrimSpace(string(buf)))
	}
	return &Enrollment{
		Hostname:   cfg.GatewayHostname,
		LBIP:       cfg.GatewayLBIP,
		SigningKey: key,
	}, nil
}
