// Package db — TSE multi-user pool helpers (issue #46 Phase 1).
//
// The TSE feature builds on three new tables:
//   - tse_pool_host: one row per Windows Server TSE host registered to
//     a workspace, with current/max sessions + heartbeat freshness.
//   - windows_account: one row per (oklavier_user, tse_workspace) tuple,
//     carrying the AES-GCM-encrypted Windows password.
//   - workspace_session: extended with tse_host_id + windows_logon_status
//     (Phase 0 migration).
//
// Phase 1 lands the allocator (`AllocateTSEHost`), the heartbeat upsert,
// and helpers the session-create path needs to bind a session to a host
// + a Windows account. The agent driver that actually performs WinRM
// calls is wired in oklavier-agent/internal/tse (Phase 1 agent side).
package db

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"oklavier-api/internal/crypto"
)

// TSEPoolHost is one registered Windows TSE host. `LastHeartbeatAt`
// nil means the host has never reported in — the allocator treats it
// as stale until the first heartbeat lands.
type TSEPoolHost struct {
	ID              string     `db:"id"`
	WorkspaceID     string     `db:"workspace_id"`
	VMAddress       string     `db:"vm_address"`
	CurrentSessions int        `db:"current_sessions"`
	MaxSessions     int        `db:"max_sessions"`
	State           string     `db:"state"`
	LastHeartbeatAt *time.Time `db:"last_heartbeat_at"`
	AgentID         string     `db:"agent_id"`
}

// RegisterTSEHost adds a new host to a workspace's pool. Returns the
// generated id. Admin-only path — the route is gated upstream.
func (db *DB) RegisterTSEHost(workspaceID, vmAddress, agentID string, maxSessions int) (string, error) {
	if maxSessions <= 0 {
		maxSessions = 15
	}
	var id string
	err := db.QueryRow(`
		INSERT INTO tse_pool_host (workspace_id, vm_address, max_sessions, agent_id)
		VALUES ($1, $2, $3, $4)
		RETURNING id`, workspaceID, vmAddress, maxSessions, agentID).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("insert tse_pool_host: %w", err)
	}
	return id, nil
}

// UpdateTSEHeartbeat records an agent's report for one host. `sessions`
// is the count of ACTIVE Windows sessions on the host as observed via
// qwinsta — the source of truth for the allocator's free-slot count.
// Bumps last_heartbeat_at so the allocator's freshness window resets.
//
// A heartbeat is also a no-op state heal: if the host had been marked
// 'down' due to a missed window and now reports again, it returns to
// 'ready' (but draining hosts STAY draining — admins control that).
func (db *DB) UpdateTSEHeartbeat(hostID string, sessions int) error {
	_, err := db.Exec(`
		UPDATE tse_pool_host
		SET current_sessions = $1,
		    last_heartbeat_at = NOW(),
		    state = CASE WHEN state = 'down' THEN 'ready' ELSE state END
		WHERE id = $2`, sessions, hostID)
	return err
}

// AllocateTSEHost picks the least-loaded ready host for a workspace
// whose heartbeat is fresh. Returns (host, true) on success or
// (zero, false) when the pool is at capacity / no fresh hosts exist.
//
// The 30-second freshness threshold matches the design-doc choice
// (§10) — agents heartbeat every 5s, so three missed reports trip the
// staleness gate and the host falls out of the rotation.
func (db *DB) AllocateTSEHost(workspaceID string) (TSEPoolHost, bool, error) {
	var h TSEPoolHost
	err := db.Get(&h, `
		SELECT id, workspace_id, vm_address, current_sessions, max_sessions,
		       state, last_heartbeat_at, COALESCE(agent_id,'') as agent_id
		FROM tse_pool_host
		WHERE workspace_id = $1
		  AND state = 'ready'
		  AND current_sessions < max_sessions
		  AND last_heartbeat_at IS NOT NULL
		  AND last_heartbeat_at > NOW() - INTERVAL '30 seconds'
		ORDER BY (current_sessions::float / NULLIF(max_sessions, 0)) ASC
		LIMIT 1`, workspaceID)
	if err != nil {
		// sql.ErrNoRows is the no-capacity case; everything else is a
		// real DB problem the caller surfaces as 500.
		if err.Error() == "sql: no rows in result set" {
			return TSEPoolHost{}, false, nil
		}
		return TSEPoolHost{}, false, err
	}
	return h, true, nil
}

// SetTSEHostState toggles 'ready' / 'draining'. 'draining' means no
// new sessions but in-flight ones keep running — used during patch
// windows. Going from 'draining' back to 'ready' is allowed.
func (db *DB) SetTSEHostState(hostID, state string) error {
	if state != "ready" && state != "draining" && state != "down" {
		return fmt.Errorf("invalid state %q (want ready|draining|down)", state)
	}
	_, err := db.Exec(`UPDATE tse_pool_host SET state = $1 WHERE id = $2`, state, hostID)
	return err
}

// ListTSEHosts returns all registered hosts for a workspace (admin
// view). Stale hosts are included so admins can spot a host that's
// gone silent.
func (db *DB) ListTSEHosts(workspaceID string) ([]TSEPoolHost, error) {
	var hosts []TSEPoolHost
	err := db.Select(&hosts, `
		SELECT id, workspace_id, vm_address, current_sessions, max_sessions,
		       state, last_heartbeat_at, COALESCE(agent_id,'') as agent_id
		FROM tse_pool_host
		WHERE workspace_id = $1
		ORDER BY created_at`, workspaceID)
	return hosts, err
}

// --- windows_account ---

// WindowsAccount carries the per-(user, tse-workspace) Windows credential
// pushed to the TSE host by the agent's New-LocalUser flow. Password is
// returned DECRYPTED — callers must not log it; pass it straight to the
// RDP file builder or to the agent's account-provisioning endpoint.
type WindowsAccount struct {
	ID             string `db:"id"`
	OklavierUserID string `db:"oklavier_user_id"`
	WorkspaceID    string `db:"tse_workspace_id"`
	ADUsername     string `db:"ad_username"`
	Password       string `db:"-"` // decrypted in EnsureWindowsAccount
}

// EnsureWindowsAccount returns an existing (oklavier_user, tse_workspace)
// account or creates one with a fresh random 20-char password. The
// password is encrypted with DB_ENCRYPTION_KEY before storage. Caller
// gets back the plaintext password ONLY at creation time — subsequent
// lookups return the existing row and re-decrypt the stored ciphertext.
//
// Phase 1 names the account `ok_<short-user-id>` to stay within the
// sAMAccountName 20-char ceiling and keep usernames diff-friendly when
// admins audit the host with `net user`.
func (db *DB) EnsureWindowsAccount(userID, workspaceID, oklavierUsername string) (WindowsAccount, error) {
	if db.EncryptionKey == "" {
		return WindowsAccount{}, fmt.Errorf("encryption key not configured; refusing to store windows credentials in plaintext")
	}

	var acc WindowsAccount
	row := struct {
		ID         string `db:"id"`
		User       string `db:"oklavier_user_id"`
		Workspace  string `db:"tse_workspace_id"`
		Username   string `db:"ad_username"`
		PasswordEn string `db:"password_encrypted"`
	}{}
	err := db.Get(&row, `SELECT id, oklavier_user_id, tse_workspace_id, ad_username, password_encrypted
		FROM windows_account WHERE oklavier_user_id = $1 AND tse_workspace_id = $2 AND disabled_at IS NULL`,
		userID, workspaceID)
	if err == nil {
		pw, decErr := crypto.Decrypt(row.PasswordEn, db.EncryptionKey)
		if decErr != nil {
			return acc, fmt.Errorf("decrypt windows password for user %s: %w", userID, decErr)
		}
		return WindowsAccount{
			ID: row.ID, OklavierUserID: row.User, WorkspaceID: row.Workspace,
			ADUsername: row.Username, Password: pw,
		}, nil
	}
	if err.Error() != "sql: no rows in result set" {
		return acc, fmt.Errorf("lookup windows_account: %w", err)
	}

	// First contact — mint a new credential. sAMAccountName max 20 chars;
	// take a short slug of the user id for uniqueness + readability.
	adUser := windowsUsernameFor(oklavierUsername, userID)
	pw, err := generateWindowsPassword()
	if err != nil {
		return acc, err
	}
	enc, err := crypto.Encrypt(pw, db.EncryptionKey)
	if err != nil {
		return acc, fmt.Errorf("encrypt windows password: %w", err)
	}
	var id string
	err = db.QueryRow(`
		INSERT INTO windows_account (oklavier_user_id, tse_workspace_id, ad_username, password_encrypted)
		VALUES ($1, $2, $3, $4)
		RETURNING id`, userID, workspaceID, adUser, enc).Scan(&id)
	if err != nil {
		return acc, fmt.Errorf("insert windows_account: %w", err)
	}
	return WindowsAccount{
		ID: id, OklavierUserID: userID, WorkspaceID: workspaceID,
		ADUsername: adUser, Password: pw,
	}, nil
}

// windowsUsernameFor builds a sAMAccountName-safe Windows username
// from the Oklavier identity. Strategy:
//   - prefer the lowercased local-part of the Oklavier username
//     (e.g. "Alice.Dupont" → "alice.dupont"),
//   - prefix with "ok_" + first 4 hex chars of the user id to keep two
//     "alice.dupont" Oklavier users from colliding on the same TSE host,
//   - cap at 20 chars (sAMAccountName ceiling).
//
// Result fits `^[a-z0-9_.]{1,20}$` — what Windows accepts without
// quoting in `net user` or `New-LocalUser`.
func windowsUsernameFor(oklavierUsername, userID string) string {
	local := strings.ToLower(strings.SplitN(oklavierUsername, "@", 2)[0])
	clean := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '.':
			return r
		default:
			return '_'
		}
	}, local)
	if clean == "" {
		clean = "user"
	}
	prefix := "ok_"
	if len(userID) >= 4 {
		prefix = "ok_" + userID[:4] + "_"
	}
	name := prefix + clean
	if len(name) > 20 {
		name = name[:20]
	}
	return name
}

// generateWindowsPassword returns a 20-char password mix that satisfies
// the default Windows Server local password policy (≥ 14 chars from
// 3 of 4 classes). 16 random base64 bytes → 22 chars; trim to 20 and
// guarantee one uppercase + one digit at fixed positions so we never
// roll a base64-output that's all lowercase.
func generateWindowsPassword() (string, error) {
	raw := make([]byte, 18)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("rand windows password: %w", err)
	}
	s := base64.RawURLEncoding.EncodeToString(raw)
	if len(s) < 20 {
		return "", fmt.Errorf("password material too short — base64 produced %d chars", len(s))
	}
	s = s[:20]
	// Stamp guaranteed classes into known-safe positions. We KEEP the
	// rest random so an attacker can't reduce the search space below
	// 18 random base64 chars (~107 bits of entropy).
	stamp := []byte(s)
	stamp[0] = 'A'
	stamp[1] = '1'
	stamp[19] = '!'
	return string(stamp), nil
}
