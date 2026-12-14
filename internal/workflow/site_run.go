// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"

	"github.com/kpirnie/wp-maintainer/internal/inventory"
)

// SiteRunSummary is the public status of a site's active or most recent run.
type SiteRunSummary struct {
	State string `json:"state"`
	Stage string `json:"stage,omitempty"`
}

// SiteRunStatus reads public run status within the actor's current site scope.
func (q *Queue) SiteRunStatus(ctx context.Context, actorID, siteID int64) (*SiteRunSummary, error) {
	state, stage, err := inventory.ReadSiteRunState(ctx, q.db, actorID, siteID)
	if err != nil || state == "" {
		return nil, err
	}
	return &SiteRunSummary{State: state, Stage: inspectionStageLabels[stage]}, nil
}
