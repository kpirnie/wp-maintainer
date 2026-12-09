// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import "context"

// HealthURL returns the environment URL pinned to a running health check.
func (q *Queue) HealthURL(ctx context.Context, attemptID int64, stage string) (string, error) {
	var url string
	err := q.db.QueryRowContext(ctx, `
		SELECT CASE s.name WHEN ? THEN c.local_url WHEN ? THEN c.public_staging_url ELSE c.live_url END
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		JOIN runs r ON r.id = a.run_id
		JOIN site_configurations c ON c.site_id = r.site_id AND c.revision = r.configuration_revision
		WHERE a.id = ? AND a.status = 'running' AND s.name = ? AND s.name IN (?, ?, ?)`,
		StagingHealth, PublicStagingHealth, attemptID, stage, StagingHealth, PublicStagingHealth, ProductionHealth).Scan(&url)
	return url, err
}
