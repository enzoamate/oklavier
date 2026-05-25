// Package handlers — TSE multi-user pool helpers (issue #46, Phase 0).
//
// Phase 0 ships the read path only: an admin who's already configured a
// `tse_pool` workspace can hit /api/workspaces/:id/tse/capacity to see
// whether the pool has any registered hosts and any free slots. Until
// Phase 1 lands the agent driver, this will always return 0/0 — by
// design — so the front-end can render the "TSE not enabled in this
// region yet" badge without sniffing for a 404.
//
// See docs/design/tse-multi-user.md §5.1 for the API contract.
package handlers

import (
	"crypto/subtle"
	"log"
	"strings"

	"github.com/gofiber/fiber/v2"
)

// GetTSECapacity returns the pool's current capacity snapshot. Admin or
// any user who can access the workspace can call it — the data is
// non-sensitive (total + available counts, no host addresses, no
// credentials).
func (h *SessionHandler) GetTSECapacity(c *fiber.Ctx) error {
	workspaceID := c.Params("id")
	if workspaceID == "" {
		return c.Status(400).JSON(fiber.Map{"error_message": "workspace id required"})
	}

	// Auth: same surface as session-create. Admin always sees, regular
	// users only see capacity for workspaces they have access to.
	authUserID, _ := c.Locals("user_id").(string)
	authRole, _ := c.Locals("user_role").(string)
	if authRole != "admin" && authUserID != "" && !h.DB.UserCanAccessWorkspace(authUserID, workspaceID) {
		// 404 rather than 403 to avoid leaking which workspace IDs exist.
		return c.Status(404).JSON(fiber.Map{"error_message": "Workspace not found"})
	}

	// Aggregate pool counts in one round-trip — exclude hosts that are
	// draining (no new sessions) or have gone stale (no heartbeat in
	// the last 30s). Phase 1 will populate this table; Phase 0 deployments
	// see total=0 / available=0 / queue_length=0.
	var row struct {
		Total     int `db:"total"`
		Available int `db:"available"`
	}
	err := h.DB.Get(&row, `
		SELECT
			COALESCE(SUM(max_sessions), 0) AS total,
			COALESCE(SUM(GREATEST(max_sessions - current_sessions, 0)), 0) AS available
		FROM tse_pool_host
		WHERE workspace_id = $1
		  AND state = 'ready'
		  AND last_heartbeat_at IS NOT NULL
		  AND last_heartbeat_at > NOW() - INTERVAL '30 seconds'`, workspaceID)
	if err != nil {
		// A missing table would surface here on an under-migrated DB;
		// return zeros rather than 500 so a fresh deployment doesn't
		// break the admin UI before the schema migration has run.
		return c.JSON(fiber.Map{
			"total":        0,
			"available":    0,
			"queue_length": 0,
			"phase":        "tse_phase_0",
		})
	}
	return c.JSON(fiber.Map{
		"total":        row.Total,
		"available":    row.Available,
		"queue_length": 0, // Phase 3 wires this to a real queue store.
		"phase":        "tse_phase_0",
	})
}

// --- Admin: TSE host management ---

// RegisterTSEHost adds a Windows TSE host to a workspace's pool. Admin-only.
// Body: { workspace_id, vm_address, max_sessions, agent_id }.
func (h *AdminHandler) RegisterTSEHost(c *fiber.Ctx) error {
	var req struct {
		WorkspaceID string `json:"workspace_id"`
		VMAddress   string `json:"vm_address"`
		AgentID     string `json:"agent_id"`
		MaxSessions int    `json:"max_sessions"`
	}
	if err := c.BodyParser(&req); err != nil {
		return c.Status(400).JSON(fiber.Map{"error": "invalid body"})
	}
	if req.WorkspaceID == "" || strings.TrimSpace(req.VMAddress) == "" {
		return c.Status(400).JSON(fiber.Map{"error": "workspace_id and vm_address required"})
	}
	id, err := h.DB.RegisterTSEHost(req.WorkspaceID, req.VMAddress, req.AgentID, req.MaxSessions)
	if err != nil {
		log.Printf("RegisterTSEHost: %v", err)
		return c.Status(500).JSON(fiber.Map{"error": "failed to register host"})
	}
	h.DB.LogAudit(c.Locals("user_id").(string), "", "create", "tse_pool_host", id, req.VMAddress, c.IP())
	return c.JSON(fiber.Map{"id": id, "workspace_id": req.WorkspaceID, "vm_address": req.VMAddress})
}

// ListTSEHosts returns every pool host for a workspace. Admin-only.
// Query: ?workspace_id=<uuid>
func (h *AdminHandler) ListTSEHosts(c *fiber.Ctx) error {
	workspaceID := c.Query("workspace_id")
	if workspaceID == "" {
		return c.Status(400).JSON(fiber.Map{"error": "workspace_id query param required"})
	}
	hosts, err := h.DB.ListTSEHosts(workspaceID)
	if err != nil {
		log.Printf("ListTSEHosts: %v", err)
		return c.Status(500).JSON(fiber.Map{"error": "failed to list hosts"})
	}
	out := make([]fiber.Map, 0, len(hosts))
	for _, h := range hosts {
		var lastBeat any
		if h.LastHeartbeatAt != nil {
			lastBeat = h.LastHeartbeatAt
		}
		out = append(out, fiber.Map{
			"id":                h.ID,
			"workspace_id":      h.WorkspaceID,
			"vm_address":        h.VMAddress,
			"current_sessions":  h.CurrentSessions,
			"max_sessions":      h.MaxSessions,
			"state":             h.State,
			"last_heartbeat_at": lastBeat,
			"agent_id":          h.AgentID,
		})
	}
	return c.JSON(fiber.Map{"hosts": out})
}

// SetTSEHostState toggles ready/draining/down on a host. Used by an
// admin draining a host for patches. Body: { id, state }.
func (h *AdminHandler) SetTSEHostState(c *fiber.Ctx) error {
	var req struct {
		ID    string `json:"id"`
		State string `json:"state"`
	}
	if err := c.BodyParser(&req); err != nil {
		return c.Status(400).JSON(fiber.Map{"error": "invalid body"})
	}
	if err := h.DB.SetTSEHostState(req.ID, req.State); err != nil {
		return c.Status(400).JSON(fiber.Map{"error": err.Error()})
	}
	h.DB.LogAudit(c.Locals("user_id").(string), "", "update", "tse_pool_host", req.ID, "state="+req.State, c.IP())
	return c.JSON(fiber.Map{"ok": true})
}

// --- Agent: TSE heartbeat ---

// TSEHeartbeat is called by the agent every ~5s for each TSE host it
// monitors. Body: { host_id, sessions } (sessions is the count returned
// by qwinsta; per-session detail comes in Phase 3 when we surface the
// idle-time metric in the admin UI).
//
// Auth: X-Agent-Token matches any registered agent — agent boundary is
// enforced by the agentToken; the host_id is the assertion of *which*
// host the agent claims to monitor. A future hardening could bind
// host.agent_id to the calling agent's id, but Phase 1 trusts the
// agent.
func (h *AgentHandler) TSEHeartbeat(c *fiber.Ctx) error {
	token := c.Get("X-Agent-Token")
	var agentID string
	err := h.DB.Get(&agentID, `SELECT id FROM agent WHERE token = $1`, token)
	if err != nil || subtle.ConstantTimeCompare([]byte(token), []byte("")) == 1 {
		return c.Status(401).JSON(fiber.Map{"error": "invalid agent token"})
	}
	var req struct {
		HostID   string `json:"host_id"`
		Sessions int    `json:"sessions"`
	}
	if err := c.BodyParser(&req); err != nil || req.HostID == "" {
		return c.Status(400).JSON(fiber.Map{"error": "host_id required"})
	}
	if err := h.DB.UpdateTSEHeartbeat(req.HostID, req.Sessions); err != nil {
		log.Printf("TSEHeartbeat: %v", err)
		return c.Status(500).JSON(fiber.Map{"error": "heartbeat failed"})
	}
	return c.JSON(fiber.Map{"ok": true})
}
