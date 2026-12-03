// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package wordpress

import (
	"context"
	"log"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/broker"
	"github.com/kpirnie/wp-maintainer/internal/resources"
	"github.com/kpirnie/wp-maintainer/internal/workflow"
)

// InspectionExecutor verifies staging metadata and its local Git checkout without making changes.
func InspectionExecutor(queue *workflow.Queue, execution *broker.Client, siteRoot string) workflow.StageExecutor {
	return workflow.StageExecutor{
		Demand: resources.Demand{MemoryMiB: 160},
		Execute: func(ctx context.Context, attempt workflow.Attempt) workflow.Outcome {
			stageCtx, cancel := context.WithTimeout(ctx, 65*time.Second)
			defer cancel()
			var result workflow.Inspection
			installed, err := Inspect(stageCtx, siteRoot, attempt.Workspace)
			if err != nil {
				result.Failure = "wordpress"
				log.Printf("staging inspection for site %d could not read the WordPress inventory", attempt.SiteID)
			} else {
				result.CoreVersion, result.Plugins, result.Themes = installed.CoreVersion, len(installed.Plugins), len(installed.Themes)
				state, err := execution.Preflight(stageCtx, attempt.SiteID, attempt.Workspace)
				if err != nil {
					result.Failure = "git"
					log.Printf("staging inspection for site %d could not read the broker checkout", attempt.SiteID)
				} else {
					result.Head, result.Branch, result.Upstream = state.Head, state.Branch, state.Upstream
					result.Dirty, result.Detached, result.Unborn = state.Dirty, state.Detached, state.Unborn
					result.Ahead, result.Behind, result.HasCounts = state.Ahead, state.Behind, state.HasCounts
				}
			}
			if ctx.Err() != nil {
				return workflow.Unknown
			}
			if err := queue.SaveInspection(ctx, attempt.ID, result); err != nil {
				log.Printf("save staging inspection outcome for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			if result.Failure != "" {
				return workflow.Failed
			}
			return workflow.Succeeded
		},
	}
}
