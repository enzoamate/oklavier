// Package db — service-account credentials for automation (issue #75).
//
// A service account is a non-human identity that an admin issues to a
// third-party tool (CRM, automation script, CI). The key is a long
// random string returned ONCE at creation and stored on disk only as
// SHA-256(key) — same shape as a GitHub PAT or AWS access key.
//
// Auth flow:
//  1. Caller presents `Authorization: Bearer oksa_<key>`.
//  2. Middleware computes SHA-256 of the key, looks up the row by
//     hash, refuses if revoked.
//  3. Scopes + workspace_ids are pinned to the route handler's
//     requirements (e.g. POST /sessions requires `sessions:create`
//     and the workspace id in `workspace_ids` when that array is
//     non-empty).
//
// Bumping last_used_at is fire-and-forget: a flaky write is
// preferable to slowing every authenticated request.
package db

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// KeyPrefix marks service-account keys in logs and rotation tooling.
// Picked to be visually distinct from refresh tokens / agent tokens
// and grep-able if a key ever leaks into a log file.
const KeyPrefix = "oksa_"

// ServiceAccount is the decoded persisted form. `Key` is populated
// only at creation (and never again) so callers can return it to the
// admin one time.
type ServiceAccount struct {
	ID           string     `db:"id"`
	Name         string     `db:"name"`
	KeyHash      string     `db:"key_hash"`
	ScopesJSON   string     `db:"scopes"`
	WorkspacesJS string     `db:"workspace_ids"`
	CreatedBy    string     `db:"created_by"`
	CreatedAt    time.Time  `db:"created_at"`
	LastUsedAt   *time.Time `db:"last_used_at"`
	RevokedAt    *time.Time `db:"revoked_at"`

	// In-memory only — set at creation time, NEVER stored.
	Key string `db:"-"`
}

// Scopes returns the parsed scope list. Empty slice on parse error
// (defense in depth: don't grant any scope on corrupted JSON).
func (s *ServiceAccount) Scopes() []string {
	var out []string
	if err := json.Unmarshal([]byte(s.ScopesJSON), &out); err != nil {
		return nil
	}
	return out
}

// WorkspaceIDs returns the parsed workspace allow-list. Empty slice
// = "any workspace the caller could access via standard ACLs".
func (s *ServiceAccount) WorkspaceIDs() []string {
	var out []string
	if err := json.Unmarshal([]byte(s.WorkspacesJS), &out); err != nil {
		return nil
	}
	return out
}

// HasScope returns true if `scope` is in the account's allowed list.
// Standard string equality; we don't implement wildcards yet (Phase 2
// would add e.g. `sessions:*` matching `sessions:create`).
func (s *ServiceAccount) HasScope(scope string) bool {
	for _, sc := range s.Scopes() {
		if sc == scope {
			return true
		}
	}
	return false
}

// AllowsWorkspace returns true when the account either has no
// workspace restriction OR the workspace id is in its allow-list.
func (s *ServiceAccount) AllowsWorkspace(workspaceID string) bool {
	ids := s.WorkspaceIDs()
	if len(ids) == 0 {
		return true
	}
	for _, id := range ids {
		if id == workspaceID {
			return true
		}
	}
	return false
}

// CreateServiceAccount mints a new key and persists its hash. The
// plaintext key is returned in the result struct and MUST be shown
// to the admin exactly once. SHA-256 (not bcrypt) is intentional: a
// 256-bit random has 256 bits of entropy, brute-forcing the hash
// space is infeasible regardless of hash speed.
func (db *DB) CreateServiceAccount(name, createdBy string, scopes, workspaceIDs []string) (*ServiceAccount, error) {
	if strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("name is required")
	}
	if scopes == nil {
		scopes = []string{}
	}
	if workspaceIDs == nil {
		workspaceIDs = []string{}
	}

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("rand: %w", err)
	}
	key := KeyPrefix + base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(key))
	hash := hex.EncodeToString(sum[:])

	scopesJSON, _ := json.Marshal(scopes)
	workspaceJSON, _ := json.Marshal(workspaceIDs)

	var id string
	err := db.QueryRow(`
		INSERT INTO service_account (name, key_hash, scopes, workspace_ids, created_by)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id`,
		name, hash, string(scopesJSON), string(workspaceJSON), createdBy,
	).Scan(&id)
	if err != nil {
		return nil, fmt.Errorf("insert service_account: %w", err)
	}
	return &ServiceAccount{
		ID:           id,
		Name:         name,
		KeyHash:      hash,
		ScopesJSON:   string(scopesJSON),
		WorkspacesJS: string(workspaceJSON),
		CreatedBy:    createdBy,
		CreatedAt:    time.Now(),
		Key:          key,
	}, nil
}

// LookupServiceAccount hashes the presented key and resolves to the
// matching unrevoked row. Returns nil + nil error when the key is
// unrecognized (callers map that to 401, NOT 500).
func (db *DB) LookupServiceAccount(presentedKey string) (*ServiceAccount, error) {
	if !strings.HasPrefix(presentedKey, KeyPrefix) {
		return nil, nil
	}
	sum := sha256.Sum256([]byte(presentedKey))
	hash := hex.EncodeToString(sum[:])

	var sa ServiceAccount
	err := db.Get(&sa, `
		SELECT id, name, key_hash,
		       COALESCE(scopes, '[]') as scopes,
		       COALESCE(workspace_ids, '[]') as workspace_ids,
		       created_by, created_at, last_used_at, revoked_at
		FROM service_account
		WHERE key_hash = $1 AND revoked_at IS NULL`, hash)
	if err != nil {
		if err.Error() == "sql: no rows in result set" {
			return nil, nil
		}
		return nil, fmt.Errorf("lookup service_account: %w", err)
	}
	return &sa, nil
}

// TouchServiceAccount bumps last_used_at. Fire-and-forget — caller
// runs this in a goroutine so an authenticated request doesn't pay
// the write latency. Errors are logged by the caller; we just return
// the error so the goroutine can decide.
func (db *DB) TouchServiceAccount(id string) error {
	_, err := db.Exec(`UPDATE service_account SET last_used_at = NOW() WHERE id = $1`, id)
	return err
}

// ListServiceAccounts returns admin view rows. Plaintext key is
// never accessible — only its hash prefix is shown for visual
// identification ("ends in …abcdef").
func (db *DB) ListServiceAccounts(includeRevoked bool) ([]ServiceAccount, error) {
	var rows []ServiceAccount
	q := `SELECT id, name, key_hash,
	             COALESCE(scopes,'[]') as scopes,
	             COALESCE(workspace_ids,'[]') as workspace_ids,
	             created_by, created_at, last_used_at, revoked_at
	      FROM service_account`
	if !includeRevoked {
		q += ` WHERE revoked_at IS NULL`
	}
	q += ` ORDER BY created_at DESC`
	err := db.Select(&rows, q)
	return rows, err
}

// RevokeServiceAccount soft-deletes a key. Idempotent (re-revoking a
// revoked key is a no-op).
func (db *DB) RevokeServiceAccount(id string) error {
	_, err := db.Exec(`UPDATE service_account SET revoked_at = NOW() WHERE id = $1 AND revoked_at IS NULL`, id)
	return err
}
