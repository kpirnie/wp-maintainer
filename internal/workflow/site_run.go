// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"database/sql"
	"errors"

	"github.com/kpirnie/wp-maintainer/internal/inventory"
)

// SiteRunSummary is the public status of a site's active or most recent run.
type SiteRunSummary struct {
	State string `json:"state"`
	Stage string `json:"stage,omitempty"`
}

// SiteRunStatus reads public run status within the actor's current site scope.
func (q *Queue) SiteRunStatus(ctx context.Context, actorID, siteID int64) (*SiteRunSummary, error) {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := inventory.RequireSiteAccess(ctx, tx, actorID, siteID); err != nil {
		return nil, err
	}
	var summary SiteRunSummary
	var stage string
	err = tx.QueryRowContext(ctx, `
		SELECT r.status, COALESCE(step.name, '')
		FROM runs r LEFT JOIN run_steps step ON step.run_id = r.id AND step.position = r.current_step
		WHERE r.site_id = ?
		ORDER BY r.status IN `+active+` DESC, r.id DESC LIMIT 1`, siteID).Scan(&summary.State, &stage)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, tx.Commit()
	}
	if err != nil {
		return nil, err
	}
	summary.Stage = inspectionStageLabels[stage]
	return &summary, tx.Commit()
}
