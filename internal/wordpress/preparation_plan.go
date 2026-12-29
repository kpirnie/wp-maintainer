// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package wordpress

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/broker"
	"github.com/kpirnie/wp-maintainer/internal/workflow"
)

// PreparationOptions describes the approval checks configured by the application.
type PreparationOptions struct {
	LocalURL, PublicStagingURL string
	RequireLocalApproval       bool
	ScheduleDatabaseRefresh    bool
	RequireReviewVisual        bool
	VisualConfigured           bool
}

// PreparationPlan builds the same staged plan for manual and scheduled preparation.
func PreparationPlan(ctx context.Context, execution *broker.Client, siteID int64, workspace, prefix, action string, options PreparationOptions) ([]workflow.Step, error) {
	if action == "prepare-review" && options.RequireReviewVisual && !options.VisualConfigured {
		return nil, workflow.MissingVisualProvider
	}
	steps := []workflow.Step{
		{Name: workflow.MaintenancePreflight},
		{Name: workflow.PrepareProductionSync},
		{Name: workflow.PrepareStagingSync},
	}
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	readiness, err := execution.SyncReadiness(probe, siteID, workspace)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("could not check production sync configuration: %w", err)
	}
	if !readiness.Ready {
		return nil, workflow.MissingSyncSetup
	}
	if readiness.GitImageReady != nil && !*readiness.GitImageReady {
		return nil, workflow.MissingGitImage
	}

	switch action {
	case "prepare-sync":
		return steps, nil
	case "prepare-and-scan":
		if err := requireScannerReady(ctx, execution, siteID, workspace); err != nil {
			return nil, err
		}
		return append(steps, workflow.Step{Name: workflow.PreUpdateScan}), nil
	case "prepare-review":
		if prefix == "" || readiness.ReviewPrefix != prefix {
			return nil, workflow.MissingReviewSetup
		}
		if options.RequireReviewVisual {
			probe, cancel := context.WithTimeout(ctx, 3*time.Second)
			registration, err := execution.HealthRegistration(probe, siteID, workspace, "public", options.PublicStagingURL)
			cancel()
			if err != nil {
				return nil, fmt.Errorf("could not check public staging health registration: %w", err)
			}
			if !registration.Configured || !registration.ReportsRevision {
				return nil, workflow.MissingVisualStagingEndpoint
			}
		}
		if options.ScheduleDatabaseRefresh {
			if readiness.DatabaseCutoverReady == nil {
				return nil, fmt.Errorf("broker does not report database cutover registration")
			}
			if *readiness.DatabaseCutoverReady {
				steps = append(steps, workflow.Step{Name: workflow.RefreshDatabase, ApprovalRequired: true},
					workflow.Step{Name: workflow.CutoverDatabase})
			}
		}
		if options.RequireLocalApproval {
			if err := RequireLocalStagingHealth(ctx, execution, siteID, workspace, options.LocalURL); err != nil {
				return nil, err
			}
			steps = append(steps, workflow.Step{Name: workflow.StagingHealth, ApprovalRequired: true})
		}
		steps = append(steps, workflow.Step{Name: workflow.PreUpdateScan})
	case "prepare-core", "prepare-packages", "prepare-packages-scan":
	default:
		return nil, workflow.ErrTransition
	}

	if action == "prepare-core" {
		probe, cancel = context.WithTimeout(ctx, 3*time.Second)
		core, err := execution.CorePackageInfo(probe, siteID, workspace)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("could not check the WordPress core package: %w", err)
		}
		if core.Version == "" {
			return nil, workflow.MissingCorePackage
		}
		return append(steps, workflow.Step{Name: workflow.UpdateCore}), nil
	}

	beforeUpdates := len(steps)
	probe, cancel = context.WithTimeout(ctx, 3*time.Second)
	packages, err := execution.RegisteredPackages(probe, siteID, workspace)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("could not check registered WordPress packages: %w", err)
	}
	if len(packages.Unavailable) > 0 {
		return nil, fmt.Errorf("could not check WordPress package registrations for %s", strings.Join(packages.Unavailable, ", "))
	}
	if packages.CoreVersion != "" {
		steps = append(steps, workflow.Step{Name: workflow.UpdateCore})
	}
	if len(packages.Themes) > 0 {
		steps = append(steps, workflow.Step{Name: workflow.UpdateThemes})
	}
	if len(packages.Plugins) > 0 {
		steps = append(steps, workflow.Step{Name: workflow.UpdatePlugins})
	}
	if len(steps) == beforeUpdates {
		return nil, workflow.MissingUpdatePackages
	}
	review := action == "prepare-review"
	if review || action == "prepare-packages-scan" {
		if err := requireScannerReady(ctx, execution, siteID, workspace); err != nil {
			return nil, err
		}
		steps = append(steps, workflow.Step{Name: workflow.PostUpdateScan})
	}
	steps = append(steps, workflow.Step{Name: workflow.AssembleUpdates, ApprovalRequired: review})
	if review {
		steps = append(steps, workflow.Step{Name: workflow.PublishReview})
	}
	return steps, nil
}

func requireScannerReady(ctx context.Context, execution *broker.Client, siteID int64, workspace string) error {
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	ready, err := execution.ScannerReady(probe, siteID, workspace)
	if err != nil {
		return fmt.Errorf("could not check the pinned malware scanner image: %w", err)
	}
	if !ready {
		return workflow.MissingScannerImage
	}
	return nil
}

// RequireLocalStagingHealth checks that the broker can probe the configured local URL.
func RequireLocalStagingHealth(ctx context.Context, execution *broker.Client, siteID int64, workspace, localURL string) error {
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	registration, err := execution.HealthRegistration(probe, siteID, workspace, "local", localURL)
	if err != nil {
		return fmt.Errorf("could not check local staging health registration: %w", err)
	}
	if !registration.Configured {
		return workflow.MissingLocalHealth
	}
	return nil
}
