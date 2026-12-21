// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package visualregressor

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/broker"
	"github.com/kpirnie/wp-maintainer/internal/resources"
	"github.com/kpirnie/wp-maintainer/internal/workflow"
)

// Executor books and verifies a Visual Regressor run using durable request state.
func (c *Client) Executor(queue *workflow.Queue, execution *broker.Client) workflow.StageExecutor {
	return workflow.StageExecutor{
		Demand: resources.Demand{MemoryMiB: 128},
		Execute: func(ctx context.Context, attempt workflow.Attempt) workflow.Outcome {
			ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
			defer cancel()
			outcome, err := c.execute(ctx, queue, execution, attempt)
			if err != nil {
				log.Printf("Visual Regressor stage for site %d: %v", attempt.SiteID, err)
			}
			return outcome
		},
	}
}

func (c *Client) execute(ctx context.Context, queue *workflow.Queue, execution *broker.Client, attempt workflow.Attempt) (workflow.Outcome, error) {
	attemptID := attempt.ID
	check, err := queue.PrepareVisualCheck(ctx, attemptID, c.Endpoint())
	if err != nil {
		return workflow.Unknown, err
	}
	if check.Outcome != "" {
		return check.Outcome, nil
	}
	if issue := reviewRevisionIssue(ctx, execution, attempt, check); issue != "" {
		if ctx.Err() != nil {
			return workflow.Unknown, ctx.Err()
		}
		return saveOutcome(ctx, queue, attemptID, workflow.Failed, workflow.VisualSummary{Reason: issue})
	}
	if check.ProjectID == 0 {
		project, err := c.ProjectForSite(ctx, check.LiveURL, check.StagingURL)
		if errors.Is(err, ErrAssociation) {
			return saveOutcome(ctx, queue, attemptID, workflow.Failed, workflow.VisualSummary{Reason: "project_association"})
		}
		if err != nil {
			return workflow.Unknown, err
		}
		if err := queue.PinVisualProject(ctx, attemptID, project.ID); err != nil {
			return workflow.Unknown, err
		}
		check.ProjectID = project.ID
	}
	if check.RemoteRunID == 0 {
		booking, err := c.Start(ctx, check.ProjectID, check.LiveURL, check.StagingURL, check.Key)
		if err != nil {
			return workflow.Unknown, err
		}
		if err := queue.SaveVisualReceipt(ctx, attemptID, check.ProjectID, booking.ID); err != nil {
			return workflow.Unknown, err
		}
		check.RemoteRunID = booking.ID
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		progress, err := c.Status(ctx, check.RemoteRunID)
		if err != nil {
			return workflow.Unknown, err
		}
		if progress.ProjectID != check.ProjectID {
			return workflow.Unknown, errors.New("Visual Regressor run changed project")
		}
		if !progress.Active() {
			switch progress.Status {
			case "failed", "cancelled":
				return saveOutcome(ctx, queue, attemptID, workflow.Failed, summarize(progress.Status, progress))
			case "complete":
				result, err := c.Results(ctx, check.RemoteRunID)
				if err != nil {
					return workflow.Unknown, err
				}
				if result.ProjectID != check.ProjectID || result.Status != "complete" {
					return workflow.Unknown, errors.New("Visual Regressor results changed run identity or state")
				}
				summary := summarize("complete", result.Progress)
				summary.Verdict = result.Verdict
				summary.Incomplete = result.Incomplete
				summary.SpiderIncomplete = result.SpiderIncomplete
				summary.CaptureErrors = result.CaptureErrors
				if result.Passed() {
					if issue := reviewRevisionIssue(ctx, execution, attempt, check); issue != "" {
						if ctx.Err() != nil {
							return workflow.Unknown, ctx.Err()
						}
						summary.Reason = issue
						return saveOutcome(ctx, queue, attemptID, workflow.Failed, summary)
					}
					return saveOutcome(ctx, queue, attemptID, workflow.Succeeded, summary)
				}
				return saveOutcome(ctx, queue, attemptID, workflow.Failed, summary)
			default:
				return workflow.Unknown, errors.New("unrecognized Visual Regressor run status")
			}
		}
		select {
		case <-ctx.Done():
			return workflow.Unknown, ctx.Err()
		case <-ticker.C:
		}
	}
}

func reviewRevisionIssue(ctx context.Context, execution *broker.Client, attempt workflow.Attempt, check workflow.VisualCheck) string {
	if check.ExpectedRevision == "" {
		return ""
	}
	if execution == nil {
		return "staging_registration"
	}
	probe, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	result, err := execution.CheckHealth(probe, attempt.SiteID, attempt.Workspace, "public", check.StagingURL)
	switch {
	case errors.Is(err, broker.ErrHealthURLMismatch):
		return "staging_registration"
	case err != nil:
		return "staging_probe"
	case !result.Configured || !result.ReportsRevision:
		return "staging_registration"
	case !result.Healthy:
		return "staging_health"
	case result.Revision != check.ExpectedRevision:
		return "staging_revision"
	default:
		return ""
	}
}

func summarize(reason string, progress Progress) workflow.VisualSummary {
	return workflow.VisualSummary{
		Reason: reason, Total: progress.Total, Done: progress.Done, Passed: progress.Passed,
		Warned: progress.Warned, Failed: progress.Failed, Errored: progress.Errored,
	}
}

func saveOutcome(ctx context.Context, queue *workflow.Queue, attemptID int64, outcome workflow.Outcome, summary workflow.VisualSummary) (workflow.Outcome, error) {
	if err := queue.SaveVisualOutcome(ctx, attemptID, outcome, summary); err != nil {
		return workflow.Unknown, err
	}
	return outcome, nil
}
