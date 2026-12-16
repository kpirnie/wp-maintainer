// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package inventory

import (
	"context"
	"database/sql"
	"errors"
)

// ReadSiteRunState resolves the active or latest run and current site access in one read.
func ReadSiteRunState(ctx context.Context, q siteQuerier, actorID, siteID int64) (string, string, string, error) {
	var state, stage, outcome string
	err := q.QueryRowContext(ctx, `
		SELECT COALESCE(r.status, ''), COALESCE(step.name, ''),
			CASE WHEN r.status = 'completed' THEN CASE
				WHEN EXISTS (SELECT 1 FROM review_production_verifications v WHERE v.run_id = r.id) THEN 'verified'
				WHEN EXISTS (SELECT 1 FROM review_publications p WHERE p.run_id = r.id) THEN 'published'
				WHEN EXISTS (SELECT 1 FROM assembled_updates b WHERE b.run_id = r.id AND b.changed_paths = 0) THEN 'no_changes'
				ELSE '' END ELSE '' END
		FROM sites s JOIN clients c ON c.id = s.client_id
		JOIN accounts a ON a.id = ? AND a.disabled_at IS NULL
		LEFT JOIN runs r ON r.id = COALESCE(
			(SELECT active.id FROM runs active WHERE active.site_id = s.id
				AND active.status IN ('queued', 'running', 'pausing', 'paused', 'cancelling')),
			(SELECT max(latest.id) FROM runs latest WHERE latest.site_id = s.id))
		LEFT JOIN run_steps step ON step.run_id = r.id AND step.position = r.current_step
		WHERE s.id = ? AND (`+siteAccess+`)`, actorID, siteID).Scan(&state, &stage, &outcome)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", ErrForbidden
	}
	return state, stage, outcome, err
}
