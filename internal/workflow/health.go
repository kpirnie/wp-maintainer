// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import "context"

// StagingHealthURL returns the local staging URL pinned to a running health check.
func (q *Queue) StagingHealthURL(ctx context.Context, attemptID int64) (string, error) {
	var url string
	err := q.db.QueryRowContext(ctx, `
		SELECT c.local_url
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		JOIN runs r ON r.id = a.run_id
		JOIN site_configurations c ON c.site_id = r.site_id AND c.revision = r.configuration_revision
		WHERE a.id = ? AND a.status = 'running' AND s.name = ?`, attemptID, StagingHealth).Scan(&url)
	return url, err
}
