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
	State   string `json:"state"`
	Stage   string `json:"stage,omitempty"`
	Outcome string `json:"outcome,omitempty"`
}

// SiteRunStatus reads public run status within the actor's current site scope.
func (q *Queue) SiteRunStatus(ctx context.Context, actorID, siteID int64) (*SiteRunSummary, error) {
	state, stage, outcome, err := inventory.ReadSiteRunState(ctx, q.db, actorID, siteID)
	if err != nil || state == "" {
		return nil, err
	}
	summary := &SiteRunSummary{State: state}
	switch outcome {
	case "verified":
		summary.Outcome = "Production release verified"
	case "published":
		summary.Outcome = "Review branch published"
	case "no_changes":
		summary.Outcome = "No net managed file changes"
	default:
		summary.Stage = inspectionStageLabels[stage]
	}
	return summary, nil
}
