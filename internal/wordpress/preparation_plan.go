// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package wordpress

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/broker"
	"github.com/kpirnie/wp-maintainer/internal/workflow"
)

// ErrPreparationUnconfigured indicates that a site lacks a required broker registration.
var ErrPreparationUnconfigured = errors.New("maintenance preparation is unconfigured")

// PreparationPlan builds the same staged plan for manual and scheduled preparation.
func PreparationPlan(ctx context.Context, execution *broker.Client, siteID int64, workspace, prefix, action string, requireLocalApproval bool) ([]workflow.Step, error) {
	steps := []workflow.Step{
		{Name: workflow.MaintenancePreflight},
		{Name: workflow.PrepareProductionSync},
		{Name: workflow.PrepareStagingSync},
	}
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	ready, err := execution.SyncReady(probe, siteID, workspace)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("could not check production sync configuration: %w", err)
	}
	if !ready {
		return nil, fmt.Errorf("register the production snapshot, Git remote, and artifact directory: %w", ErrPreparationUnconfigured)
	}

	switch action {
	case "prepare-sync":
		return steps, nil
	case "prepare-and-scan":
		return append(steps, workflow.Step{Name: workflow.PreUpdateScan}), nil
	case "prepare-review":
		probe, cancel := context.WithTimeout(ctx, 3*time.Second)
		allowed, err := execution.ReviewReady(probe, siteID, workspace, prefix)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("could not check review publishing configuration: %w", err)
		}
		if !allowed {
			return nil, fmt.Errorf("enable review publishing for the site's updates prefix: %w", ErrPreparationUnconfigured)
		}
		if requireLocalApproval {
			steps = append(steps, workflow.Step{Name: workflow.StagingHealth, ApprovalRequired: true})
		}
		steps = append(steps, workflow.Step{Name: workflow.PreUpdateScan})
	case "prepare-core", "prepare-packages", "prepare-packages-scan":
	default:
		return nil, workflow.ErrTransition
	}

	beforeUpdates := len(steps)
	probe, cancel = context.WithTimeout(ctx, 3*time.Second)
	core, err := execution.CorePackageInfo(probe, siteID, workspace)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("could not check the WordPress core package: %w", err)
	}
	if core.Version != "" {
		steps = append(steps, workflow.Step{Name: workflow.UpdateCore})
	}
	if action == "prepare-core" {
		if len(steps) == beforeUpdates {
			return nil, fmt.Errorf("register a WordPress core package: %w", ErrPreparationUnconfigured)
		}
		return steps, nil
	}

	for _, target := range []struct{ kind, stage string }{{"theme", workflow.UpdateThemes}, {"plugin", workflow.UpdatePlugins}} {
		probe, cancel := context.WithTimeout(ctx, 3*time.Second)
		packages, err := execution.ComponentPackages(probe, siteID, workspace, target.kind)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("could not check WordPress %s packages: %w", target.kind, err)
		}
		if len(packages) > 0 {
			steps = append(steps, workflow.Step{Name: target.stage})
		}
	}
	if len(steps) == beforeUpdates {
		return nil, fmt.Errorf("register at least one WordPress update package: %w", ErrPreparationUnconfigured)
	}
	review := action == "prepare-review"
	if review || action == "prepare-packages-scan" {
		steps = append(steps, workflow.Step{Name: workflow.PostUpdateScan})
	}
	steps = append(steps, workflow.Step{Name: workflow.AssembleUpdates, ApprovalRequired: review})
	if review {
		steps = append(steps, workflow.Step{Name: workflow.PublishReview})
	}
	return steps, nil
}
