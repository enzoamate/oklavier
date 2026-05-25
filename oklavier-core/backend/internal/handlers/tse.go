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
