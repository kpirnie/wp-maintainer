// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package wordpress

import (
	"context"
	"log"

	"github.com/kpirnie/wp-maintainer/internal/broker"
	"github.com/kpirnie/wp-maintainer/internal/resources"
	"github.com/kpirnie/wp-maintainer/internal/workflow"
)

// DatabaseRefreshExecutor prepares the registered candidate without activating it.
func DatabaseRefreshExecutor(queue *workflow.Queue, execution *broker.Client) workflow.StageExecutor {
	return workflow.StageExecutor{
		Demand: resources.Demand{MemoryMiB: 384},
		Execute: func(ctx context.Context, attempt workflow.Attempt) workflow.Outcome {
			state, err := execution.PrepareDatabaseCandidate(ctx, attempt.SiteID, attempt.Workspace)
			if err != nil {
				log.Printf("prepare database candidate for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			if err := queue.RecordDatabaseCandidate(ctx, attempt.ID, state); err != nil {
				log.Printf("record database candidate for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			if state == "candidate_prepared" {
				return workflow.Succeeded
			}
			return workflow.Failed
		},
	}
}
