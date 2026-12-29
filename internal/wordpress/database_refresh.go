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
		Demand:          resources.Demand{MemoryMiB: 384},
		DatabaseReceipt: execution.DatabaseCandidateReceipt,
		Execute: func(ctx context.Context, attempt workflow.Attempt) workflow.Outcome {
			if attempt.Step.ApprovalRequired {
				state, err := execution.DatabaseCutoverReadiness(ctx, attempt.SiteID, attempt.Workspace)
				if err != nil {
					log.Printf("check staging database cutover readiness for site %d: %v", attempt.SiteID, err)
					return workflow.Failed
				}
				if state != "cutover_ready" {
					if err := queue.RecordDatabaseCutoverBlocker(ctx, attempt.ID, state); err != nil {
						log.Printf("record database cutover readiness for site %d: %v", attempt.SiteID, err)
						return workflow.Unknown
					}
					return workflow.Failed
				}
			}
			key, err := queue.ReserveDatabaseCandidate(ctx, attempt.ID)
			if err != nil {
				log.Printf("reserve database candidate for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			state, err := execution.PrepareDatabaseCandidate(ctx, attempt.SiteID, attempt.Workspace, key)
			if err != nil && ctx.Err() == nil {
				found, receiptErr := execution.DatabaseCandidateReceipt(ctx, attempt.SiteID, attempt.Workspace, key)
				if receiptErr == nil && found {
					state, err = "candidate_prepared", nil
				}
			}
			if err != nil {
				log.Printf("prepare database candidate for site %d: %v", attempt.SiteID, err)
				if ctx.Err() == nil {
					if saveErr := queue.RecordDatabaseCandidate(ctx, attempt.ID, "candidate_uncertain"); saveErr != nil {
						log.Printf("record uncertain database candidate for site %d: %v", attempt.SiteID, saveErr)
					}
				}
				return workflow.Unknown
			}
			if err := queue.RecordDatabaseCandidate(ctx, attempt.ID, state); err != nil {
				log.Printf("record database candidate for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			if state == "candidate_prepared" {
				return workflow.Succeeded
			}
			if state == "copy_size_limit" || state == "copy_transfer_timeout" {
				return workflow.Unknown
			}
			return workflow.Failed
		},
	}
}

// DatabaseCutoverExecutor activates the candidate bound to the recorded approval.
func DatabaseCutoverExecutor(queue *workflow.Queue, execution *broker.Client) workflow.StageExecutor {
	return workflow.StageExecutor{
		Demand:          resources.Demand{MemoryMiB: 256},
		DatabaseReceipt: execution.DatabaseCutoverReceipt,
		Execute: func(ctx context.Context, attempt workflow.Attempt) workflow.Outcome {
			key, err := queue.ApprovedDatabaseCandidate(ctx, attempt.ID)
			if err != nil {
				log.Printf("read approved database candidate for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			state, err := execution.ApplyDatabaseCutover(ctx, attempt.SiteID, attempt.Workspace, key)
			if err != nil && ctx.Err() == nil {
				found, receiptErr := execution.DatabaseCutoverReceipt(ctx, attempt.SiteID, attempt.Workspace, key)
				if receiptErr == nil && found {
					return workflow.Succeeded
				}
			}
			if err != nil {
				log.Printf("apply staging database cutover for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			if state == "cutover_applied" {
				return workflow.Succeeded
			}
			if err := queue.RecordDatabaseCutoverBlocker(ctx, attempt.ID, state); err != nil {
				log.Printf("record staging database cutover result for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			return workflow.Failed
		},
	}
}

// DatabaseExportCheckExecutor runs an export probe without touching staging.
func DatabaseExportCheckExecutor(queue *workflow.Queue, execution *broker.Client) workflow.StageExecutor {
	return workflow.StageExecutor{
		Demand: resources.Demand{MemoryMiB: 160},
		Execute: func(ctx context.Context, attempt workflow.Attempt) workflow.Outcome {
			state, bytes, err := execution.CheckDatabaseExport(ctx, attempt.SiteID, attempt.Workspace)
			if ctx.Err() != nil {
				return workflow.Unknown
			}
			if err != nil {
				log.Printf("check production export for site %d: %v", attempt.SiteID, err)
				state, bytes = "unavailable", 0
			}
			if err := queue.RecordDatabaseExportCheck(ctx, attempt.ID, state, bytes); err != nil {
				log.Printf("save production export check for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			if state == "exported" {
				return workflow.Succeeded
			}
			return workflow.Failed
		},
	}
}
