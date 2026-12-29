// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package wordpress

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/broker"
	"github.com/kpirnie/wp-maintainer/internal/resources"
	"github.com/kpirnie/wp-maintainer/internal/workflow"
)

// InspectionExecutor checks staging metadata, the local checkout, and approved remote branch heads.
func InspectionExecutor(queue *workflow.Queue, execution *broker.Client, siteRoot string, publicCoreOffers, publicComponentOffers bool) workflow.StageExecutor {
	return workflow.StageExecutor{
		Demand: resources.Demand{MemoryMiB: 160},
		Execute: func(ctx context.Context, attempt workflow.Attempt) workflow.Outcome {
			stageCtx, cancel := context.WithTimeout(ctx, 205*time.Second)
			defer cancel()
			var result workflow.Inspection
			installed, err := Inspect(stageCtx, siteRoot, attempt.Workspace)
			if err != nil {
				result.Failure = "wordpress"
				log.Printf("staging inspection for site %d could not read the WordPress inventory", attempt.SiteID)
			} else {
				result.CoreVersion, result.Plugins, result.Themes = installed.CoreVersion, len(installed.Plugins), len(installed.Themes)
				result.PluginVersions, result.ThemeVersions = installedVersions(installed.Plugins), installedThemeVersions(installed.Themes)
				state, err := execution.Preflight(stageCtx, attempt.SiteID, attempt.Workspace)
				if err != nil {
					result.Failure = "git"
					result.GitImageMissing = errors.Is(err, broker.ErrGitImageMissing)
					log.Printf("staging inspection for site %d could not read the broker checkout", attempt.SiteID)
				} else {
					result.Head, result.Branch, result.Upstream = state.Head, state.Branch, state.Upstream
					result.Dirty, result.Detached, result.Unborn = state.Dirty, state.Detached, state.Unborn
					result.OperationPending = state.OperationPending
					result.Ahead, result.Behind, result.HasCounts = state.Ahead, state.Behind, state.HasCounts
					checkRemoteRefs(stageCtx, queue, execution, attempt, &result)
				}
			}
			files, err := execution.CompareFiles(stageCtx, attempt.SiteID, attempt.Workspace)
			switch {
			case err != nil:
				result.ComparisonState = "failed"
				log.Printf("staging inspection for site %d could not compare the production snapshot", attempt.SiteID)
			case !files.Configured:
				result.ComparisonState = "not_configured"
			default:
				result.ComparisonState = "compared"
				result.ComparedStagingCore, result.ComparedProductionCore = files.CoreVersions.Staging, files.CoreVersions.Production
				result.FilePaths, result.FileReport = files.Paths, files.Report
				result.FilesAdded, result.FilesModified = files.Added, files.Modified
				result.FilesRemoved, result.FilesReplaced = files.Removed, files.Replaced
			}
			if result.CoreVersion != "" {
				observeRegisteredPackages(stageCtx, execution, attempt, &result)
				if publicComponentOffers {
					result.PublicPluginOfferState = observePublicComponentOffers(stageCtx, "plugins", installed.Plugins, result.PluginVersions)
					result.PublicThemeOfferState = observePublicComponentOffers(stageCtx, "themes", installed.Themes, result.ThemeVersions)
				}
				if publicCoreOffers {
					result.PublicCoreOfferState, result.PublicCoreOfferVersion = observePublicCoreOffer(stageCtx, result.CoreVersion)
				}
				cli, err := execution.WordPressCLI(stageCtx, attempt.SiteID, attempt.Workspace)
				if err != nil {
					result.WPCLIState = "unavailable"
				} else {
					result.WPCLIState, result.WPCLIVersion = cli.State, cli.Version
				}
				result.StagingDatabaseState, err = execution.StagingDatabaseState(stageCtx, attempt.SiteID, attempt.Workspace)
				if err != nil {
					result.StagingDatabaseState = "unavailable"
				}
				result.ProductionDatabaseState, err = execution.ProductionDatabaseState(stageCtx, attempt.SiteID, attempt.Workspace)
				if err != nil {
					result.ProductionDatabaseState = "unavailable"
					result.ProductionDatabaseSocketUnavailable = errors.Is(err, broker.ErrDatabaseSocketUnavailable)
					result.ProductionDatabaseAccessDenied = errors.Is(err, broker.ErrDatabaseAccessDenied)
				}
				if result.StagingDatabaseState == "verified" && result.ProductionDatabaseState == "verified" {
					plan, planErr := execution.DatabaseRefreshCompatibility(stageCtx, attempt.SiteID, attempt.Workspace)
					if planErr != nil || plan.State == "source_socket_unavailable" || plan.State == "source_access_denied" {
						result.DatabaseRefreshPlanState = "unavailable"
						result.ProductionDatabaseSocketUnavailable = plan.State == "source_socket_unavailable"
						result.ProductionDatabaseAccessDenied = plan.State == "source_access_denied"
					} else {
						result.DatabaseRefreshPlanState, result.DatabaseRefreshPlanDetail = plan.State, plan.Detail
					}
				}
			}
			if ctx.Err() != nil {
				return workflow.Unknown
			}
			if err := queue.SaveInspection(ctx, attempt.ID, result); err != nil {
				log.Printf("save staging inspection outcome for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			if result.Failure != "" || result.ComparisonState == "failed" || result.RemoteState == "failed" || result.RemoteState == "missing" ||
				(attempt.Step.Name == workflow.MaintenancePreflight && result.BlocksMaintenance()) {
				return workflow.Failed
			}
			return workflow.Succeeded
		},
	}
}

func installedVersions(components []Component) []workflow.InstalledVersion {
	versions := make([]workflow.InstalledVersion, 0, len(components))
	for _, component := range components {
		versions = append(versions, workflow.InstalledVersion{Name: component.Name, Version: component.Version, Entry: component.Entry, ParentTheme: component.Parent})
	}
	return versions
}

func installedThemeVersions(themes []Component) []workflow.InstalledVersion {
	versions := installedVersions(themes)
	byEntry := make(map[string]string, len(versions))
	for _, theme := range versions {
		byEntry[theme.Entry] = theme.Version
	}
	for i := range versions {
		versions[i].ParentVersion = byEntry[versions[i].ParentTheme]
	}
	return versions
}

func observeRegisteredPackages(ctx context.Context, execution *broker.Client, attempt workflow.Attempt, result *workflow.Inspection) {
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	packages, err := execution.RegisteredPackages(probe, attempt.SiteID, attempt.Workspace)
	if err != nil {
		result.UnavailablePackageChecks = []string{"WordPress core", "plugins", "themes"}
		return
	}
	result.RegisteredCoreVersion = packages.CoreVersion
	result.UnavailablePackageChecks = packages.Unavailable
	for _, group := range []struct {
		kind, label string
		installed   []workflow.InstalledVersion
		packages    []broker.ComponentRelease
	}{{"plugin", "Plugin", result.PluginVersions, packages.Plugins}, {"theme", "Theme", result.ThemeVersions, packages.Themes}} {
		installed := make(map[string]*workflow.InstalledVersion, len(group.installed))
		for i := range group.installed {
			installed[group.installed[i].Entry] = &group.installed[i]
		}
		for _, pkg := range group.packages {
			entry := pkg.Slug
			if group.kind == "plugin" {
				entry += "/" + pkg.Entry
			}
			if item := installed[entry]; item != nil {
				item.RegisteredVersion = pkg.Version
			} else {
				result.UnmatchedPackages = append(result.UnmatchedPackages,
					workflow.AuditPackage{Kind: group.label, Name: pkg.Slug, Version: pkg.Version})
			}
		}
	}
}

func checkRemoteRefs(ctx context.Context, queue *workflow.Queue, execution *broker.Client, attempt workflow.Attempt, result *workflow.Inspection) {
	remote, production, staging, updates, err := queue.InspectionGitSettings(ctx, attempt.ID)
	if err != nil {
		result.RemoteState = "failed"
		return
	}
	result.ProductionRef, result.StagingRef, result.UpdatesBranch = production, staging, updates
	refs, err := execution.RemoteRefs(ctx, attempt.SiteID, attempt.Workspace, remote, production, staging, result.Head, updates)
	switch {
	case err != nil || refs.Failed:
		result.RemoteState = "failed"
		log.Printf("staging inspection for site %d could not verify remote Git refs", attempt.SiteID)
	case !refs.Configured:
		result.RemoteState = "not_configured"
	case refs.Production == "" || refs.Staging == "":
		result.RemoteState = "missing"
	default:
		result.RemoteState = "verified"
	}
	result.LocalUpdates, result.RemoteUpdates = refs.LocalUpdates, refs.RemoteUpdates
	result.StagingRelation = refs.Relation
	result.ProductionHead, result.StagingHead = refs.Production, refs.Staging
}
