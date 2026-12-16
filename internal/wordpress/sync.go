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

// ProductionPreparationExecutor builds a bundle without modifying production or staging.
func ProductionPreparationExecutor(queue *workflow.Queue, execution *broker.Client) workflow.StageExecutor {
	return workflow.StageExecutor{
		Demand: resources.Demand{MemoryMiB: 256, DiskMiB: 6144},
		Execute: func(ctx context.Context, attempt workflow.Attempt) workflow.Outcome {
			request, err := queue.ReserveSyncPreparation(ctx, attempt.ID)
			if errors.Is(err, sql.ErrNoRows) {
				log.Printf("production preparation for site %d requires a verified production base", attempt.SiteID)
				return workflow.Failed
			}
			if err != nil {
				log.Printf("reserve production preparation for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			if request.Prepared {
				return workflow.Succeeded
			}
			result, err := execution.PrepareSync(ctx, attempt.SiteID, attempt.Workspace, request.Base, request.Key)
			if err != nil {
				log.Printf("prepare production bundle for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			if result.Base != request.Base {
				log.Printf("production preparation returned a different base for site %d", attempt.SiteID)
				return workflow.Unknown
			}
			if err := queue.SaveSyncPreparation(ctx, attempt.ID, result.Base, result.Commit, result.Changed); err != nil {
				log.Printf("save production preparation receipt for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			return workflow.Succeeded
		},
	}
}

// StagingPreparationExecutor saves the prepared staging bundle or reports a conflict.
func StagingPreparationExecutor(queue *workflow.Queue, execution *broker.Client) workflow.StageExecutor {
	return workflow.StageExecutor{
		Demand: resources.Demand{MemoryMiB: 256, DiskMiB: 4096},
		Execute: func(ctx context.Context, attempt workflow.Attempt) workflow.Outcome {
			input, err := queue.StagingPreparationInput(ctx, attempt.ID)
			if errors.Is(err, sql.ErrNoRows) {
				log.Printf("staging preparation for site %d requires a verified staging base and production artifact", attempt.SiteID)
				return workflow.Failed
			}
			if err != nil {
				log.Printf("read staging preparation inputs for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			if input.Outcome != "" {
				return input.Outcome
			}
			result, err := execution.PrepareStaging(ctx, attempt.SiteID, attempt.Workspace, input.Base, input.ProductionBase, input.ProductionKey)
			if err != nil {
				log.Printf("prepare staging bundle for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			if !result.Conflict && result.Base != input.Base {
				log.Printf("staging preparation returned a different base for site %d", attempt.SiteID)
				return workflow.Unknown
			}
			if err := queue.SaveStagingPreparation(ctx, attempt.ID, input.Base, result.Key, result.Commit, result.Changed, result.Conflict); err != nil {
				log.Printf("save staging preparation receipt for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			if result.Conflict {
				return workflow.Failed
			}
			return workflow.Succeeded
		},
	}
}

// CorePreparationExecutor pins the operator package and saves the prepared update receipt.
func CorePreparationExecutor(queue *workflow.Queue, execution *broker.Client) workflow.StageExecutor {
	return workflow.StageExecutor{
		Demand: resources.Demand{MemoryMiB: 256, DiskMiB: 6144},
		Execute: func(ctx context.Context, attempt workflow.Attempt) workflow.Outcome {
			input, err := queue.CorePreparationInput(ctx, attempt.ID)
			if errors.Is(err, sql.ErrNoRows) {
				log.Printf("core preparation for site %d requires a staging artifact", attempt.SiteID)
				return workflow.Failed
			}
			if err != nil {
				log.Printf("read core preparation input for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			if input.Prepared {
				return workflow.Succeeded
			}
			release := broker.CoreRelease{Version: input.Version, SHA256: input.SHA256}
			if release.Version == "" {
				release, err = execution.CorePackageInfo(ctx, attempt.SiteID, input.Workspace)
				if err != nil {
					log.Printf("read core package for site %d: %v", attempt.SiteID, err)
					return workflow.Unknown
				}
				if release.Version == "" {
					if err := queue.RecordUpdatePackageIssue(ctx, attempt.ID, workflow.UpdatePackagesMissing); err != nil {
						log.Printf("save missing core package for site %d: %v", attempt.SiteID, err)
						return workflow.Unknown
					}
					log.Printf("no core package registered for site %d", attempt.SiteID)
					return workflow.Failed
				}
				if err := queue.PinCorePackage(ctx, attempt.ID, release.Version, release.SHA256); err != nil {
					log.Printf("pin core package for site %d: %v", attempt.SiteID, err)
					return workflow.Unknown
				}
			}
			result, err := execution.PrepareCore(ctx, attempt.SiteID, input.Workspace, input.Base, input.Commit, input.Key, release)
			if issue := packagePreparationIssue(err); issue != "" {
				if err := queue.RecordUpdatePackageIssue(ctx, attempt.ID, issue); err != nil {
					log.Printf("save package preparation failure for site %d: %v", attempt.SiteID, err)
					return workflow.Unknown
				}
				return workflow.Failed
			}
			if err != nil {
				log.Printf("prepare core update for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			expected := input.Commit
			if expected == "" {
				expected = input.Base
			}
			if result.Base != expected || result.Version != release.Version {
				log.Printf("core preparation returned an unexpected receipt for site %d", attempt.SiteID)
				return workflow.Unknown
			}
			if err := queue.SaveCorePreparation(ctx, attempt.ID, result.Version, result.PreviousCoreVersion, result.Key, result.Commit, result.Changed); err != nil {
				log.Printf("save core preparation receipt for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			return workflow.Succeeded
		},
	}
}
