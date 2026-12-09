// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package wordpress

import (
	"context"
	"database/sql"
	"errors"
	"log"

	"github.com/kpirnie/wp-maintainer/internal/broker"
	"github.com/kpirnie/wp-maintainer/internal/resources"
	"github.com/kpirnie/wp-maintainer/internal/workflow"
)

// ReviewPublicationExecutor creates a review branch only after scan and assembly approval.
func ReviewPublicationExecutor(queue *workflow.Queue, execution *broker.Client) workflow.StageExecutor {
	return workflow.StageExecutor{
		Demand: resources.Demand{MemoryMiB: 256, DiskMiB: 4096},
		Execute: func(ctx context.Context, attempt workflow.Attempt) workflow.Outcome {
			input, err := queue.ReviewPublicationInput(ctx, attempt.ID)
			if errors.Is(err, sql.ErrNoRows) {
				log.Printf("review publishing for site %d requires a successful scan and approval", attempt.SiteID)
				return workflow.Failed
			}
			if err != nil {
				log.Printf("read review publication inputs for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			if input.Published || input.Changed == 0 {
				return workflow.Succeeded
			}
			result, err := execution.PublishReview(ctx, attempt.SiteID, input.Workspace, input.Base, input.Commit, input.Key,
				input.Branch, input.Production, input.Staging, input.Remote)
			if err != nil || result.Branch != input.Branch || result.Commit != input.Commit {
				log.Printf("review publication for site %d could not be confirmed: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			if err := queue.SaveReviewPublication(ctx, attempt.ID, result.Branch, result.Commit); err != nil {
				log.Printf("save review publication for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			return workflow.Succeeded
		},
	}
}
