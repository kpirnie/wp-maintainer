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

// StagingHealthExecutor probes the saved staging URL through the execution broker.
func StagingHealthExecutor(queue *workflow.Queue, execution *broker.Client, scope string) workflow.StageExecutor {
	return workflow.StageExecutor{
		Demand: resources.Demand{MemoryMiB: 16},
		Execute: func(ctx context.Context, attempt workflow.Attempt) workflow.Outcome {
			url, err := queue.StagingHealthURL(ctx, attempt.ID, attempt.Step.Name)
			if err != nil {
				log.Printf("read staging health configuration for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			result, err := execution.CheckHealth(ctx, attempt.SiteID, attempt.Workspace, scope, url)
			if ctx.Err() != nil {
				return workflow.Unknown
			}
			if err != nil {
				log.Printf("staging health check for site %d: %v", attempt.SiteID, err)
				return workflow.Failed
			}
			if !result.Healthy {
				log.Printf("staging health check for site %d failed (configured=%t, HTTP status=%d)", attempt.SiteID, result.Configured, result.Status)
				return workflow.Failed
			}
			return workflow.Succeeded
		},
	}
}
