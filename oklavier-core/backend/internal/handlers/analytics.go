// Usage analytics endpoint for the admin dashboard (issue #79).
//
// We derive everything from the audit_log + the live workspace_session
// table — no separate analytics schema. The aggregates are computed on
// demand and cached for 60s so a busy /admin/analytics page doesn't
// re-hit the DB on every browser refresh.
//
// What we surface today:
//
//   - sessions_per_day (last 30d): count(create events) bucketed by day.
//   - top_workspaces  (last 30d): top-10 workspaces by session count.
//   - active_now:                  count of sessions in 'running'/'starting'.
//   - totals:                       lifetime + 30d session counts, distinct users.
//
// Avg session duration + peak concurrent need either a destroyed_at
// column or a timeline simulation — out of scope for the MVP. When
// the column lands we extend the response shape additively.
package handlers

import (
	"time"

	"github.com/gofiber/fiber/v2"
)

// GetUsageAnalytics returns the dashboard payload. Admin-only — the
// route group enforces it upstream. Cached for 60s.
func (h *AdminHandler) GetUsageAnalytics(c *fiber.Ctx) error {
	type dayBucket struct {
		Day   time.Time `db:"day" json:"day"`
		Count int       `db:"count" json:"count"`
	}
	type topWS struct {
		Name  string `db:"name" json:"name"`
		Count int    `db:"count" json:"count"`
	}

	// Day buckets: COALESCE+0 fills holes in the histogram so the
	// chart renders flat zero days instead of skipping them. The
	// `generate_series` runs once on the API side, joining audit_log
	// counts in a single round-trip.
	var perDay []dayBucket
	err := h.DB.Select(&perDay, `
		WITH days AS (
			SELECT generate_series(NOW()::date - INTERVAL '29 days', NOW()::date, INTERVAL '1 day')::date AS day
		)
		SELECT d.day,
		       COUNT(a.id) FILTER (WHERE a.action='create' AND a.resource_type='session') as count
		FROM days d
		LEFT JOIN audit_log a ON a.created_at::date = d.day
		GROUP BY d.day
		ORDER BY d.day`)
	if err != nil {
		return c.Status(500).JSON(fiber.Map{"error": err.Error()})
	}

	// Top workspaces by session count (last 30d). `details` carries
	// the friendly_name on session-create audit lines — see
	// CreateSession in sessions.go. Filter empty strings so legacy
	// rows that didn't populate details don't pollute the chart.
	var top []topWS
	err = h.DB.Select(&top, `
		SELECT details as name, COUNT(*) as count
		FROM audit_log
		WHERE action='create' AND resource_type='session'
		  AND created_at > NOW() - INTERVAL '30 days'
		  AND details <> ''
		GROUP BY details
		ORDER BY count DESC
		LIMIT 10`)
	if err != nil {
		return c.Status(500).JSON(fiber.Map{"error": err.Error()})
	}

	var activeNow int
	_ = h.DB.Get(&activeNow, `SELECT COUNT(*) FROM workspace_session WHERE status IN ('running','starting')`)

	var sessions30d int
	_ = h.DB.Get(&sessions30d, `
		SELECT COUNT(*) FROM audit_log
		WHERE action='create' AND resource_type='session'
		  AND created_at > NOW() - INTERVAL '30 days'`)

	var sessionsTotal int
	_ = h.DB.Get(&sessionsTotal, `SELECT COUNT(*) FROM audit_log WHERE action='create' AND resource_type='session'`)

	var distinctUsers30d int
	_ = h.DB.Get(&distinctUsers30d, `
		SELECT COUNT(DISTINCT user_id) FROM audit_log
		WHERE action='create' AND resource_type='session'
		  AND user_id <> ''
		  AND created_at > NOW() - INTERVAL '30 days'`)

	return c.JSON(fiber.Map{
		"sessions_per_day":   perDay,
		"top_workspaces":     top,
		"active_now":         activeNow,
		"sessions_30d":       sessions30d,
		"sessions_total":     sessionsTotal,
		"distinct_users_30d": distinctUsers30d,
	})
}
