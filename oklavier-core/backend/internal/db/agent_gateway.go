package db

import (
	"encoding/base64"
	"fmt"

	"oklavier-api/internal/crypto"
)

// AgentGatewayInfo carries the per-agent RD-Gateway routing data the
// session-create flow needs to mint a region-scoped PAA token. Empty
// `Hostname` (or empty `SigningKey` after decrypt) means the agent is
// on the legacy single-gateway model — the caller falls back to the
// process-wide `OKLAVIER_RDPGW_HOST` / `OKLAVIER_RDPGW_SECRET` env.
type AgentGatewayInfo struct {
	AgentID    string
	Region     string
	Hostname   string
	SigningKey []byte // raw 32-byte HMAC key, ready for auth.GenerateRDPGatewayTokenWithSecret
	State      string
}

// gatewayRow mirrors the columns SELECTed by GetAgentGatewayInfo. Kept
// private — callers see the decoded AgentGatewayInfo, not the on-disk
// encrypted shape.
type gatewayRow struct {
	AgentID  string `db:"id"`
	Region   string `db:"region"`
	Hostname string `db:"gateway_hostname"`
	KeyEnc   string `db:"gateway_signing_key_enc"`
	State    string `db:"gateway_state"`
}

// GetAgentGatewayInfo fetches the gateway routing for one agent and
// decrypts the signing key in-process. Returns a zero-value struct
// (with empty `Hostname`) when the agent has not enrolled a regional
// gateway yet — callers should treat that as "use the legacy single
// gateway".
func (db *DB) GetAgentGatewayInfo(agentID string) (AgentGatewayInfo, error) {
	var row gatewayRow
	err := db.Get(&row, `SELECT id, region,
	    COALESCE(gateway_hostname,'') as gateway_hostname,
	    COALESCE(gateway_signing_key_enc,'') as gateway_signing_key_enc,
	    COALESCE(gateway_state,'pending') as gateway_state
	    FROM agent WHERE id = $1`, agentID)
	if err != nil {
		return AgentGatewayInfo{}, fmt.Errorf("load agent %s: %w", agentID, err)
	}
	info := AgentGatewayInfo{
		AgentID:  row.AgentID,
		Region:   row.Region,
		Hostname: row.Hostname,
		State:    row.State,
	}
	if row.KeyEnc == "" || db.EncryptionKey == "" {
		// Legacy / unenrolled agent — caller falls back to env vars.
		return info, nil
	}
	keyB64, err := crypto.Decrypt(row.KeyEnc, db.EncryptionKey)
	if err != nil {
		return info, fmt.Errorf("decrypt gateway key for agent %s: %w", agentID, err)
	}
	raw, err := base64.StdEncoding.DecodeString(keyB64)
	if err != nil {
		return info, fmt.Errorf("decode gateway key for agent %s: %w", agentID, err)
	}
	info.SigningKey = raw
	return info, nil
}

// SetAgentGatewayConfig persists hostname + signing key (encrypted)
// for an enrolled agent. Used by the upcoming `POST /api/agent/enroll`
// endpoint (Phase 2). The signing key is base64-encoded before
// encryption so the existing string-oriented crypto helper keeps
// working unchanged.
func (db *DB) SetAgentGatewayConfig(
	agentID, hostname, lbIP string,
	signingKey []byte,
) error {
	if db.EncryptionKey == "" {
		return fmt.Errorf("encryption key not configured; refusing to store gateway key in plaintext")
	}
	keyB64 := base64.StdEncoding.EncodeToString(signingKey)
	keyEnc, err := crypto.Encrypt(keyB64, db.EncryptionKey)
	if err != nil {
		return fmt.Errorf("encrypt gateway key: %w", err)
	}
	_, err = db.Exec(`UPDATE agent
		SET gateway_hostname = $1,
		    gateway_loadbalancer_ip = $2,
		    gateway_signing_key_enc = $3,
		    gateway_state = 'ready'
		WHERE id = $4`, hostname, lbIP, keyEnc, agentID)
	return err
}
