// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package wordpress

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"unicode"

	"github.com/kpirnie/wp-maintainer/internal/broker"
	"github.com/kpirnie/wp-maintainer/internal/resources"
	"github.com/kpirnie/wp-maintainer/internal/workflow"
)

// ComponentPreparationExecutor prepares pinned packages on the preceding bundle chain.
func ComponentPreparationExecutor(queue *workflow.Queue, execution *broker.Client, kind string) workflow.StageExecutor {
	return workflow.StageExecutor{
		Demand: resources.Demand{MemoryMiB: 256, DiskMiB: 6144},
		Execute: func(ctx context.Context, attempt workflow.Attempt) workflow.Outcome {
			input, err := queue.ComponentPreparationInput(ctx, attempt.ID, kind)
			if errors.Is(err, sql.ErrNoRows) || errors.Is(err, workflow.ErrTransition) {
				log.Printf("missing %s preparation input for site %d", kind, attempt.SiteID)
				return workflow.Failed
			}
			if err != nil {
				log.Printf("read %s preparation input for site %d: %v", kind, attempt.SiteID, err)
				return workflow.Unknown
			}
			if input.Prepared {
				return workflow.Succeeded
			}
			var releases []broker.ComponentRelease
			if len(input.Releases) == 0 {
				releases, err = execution.ComponentPackages(ctx, attempt.SiteID, input.Workspace, kind)
				if err != nil {
					log.Printf("read %s packages for site %d: %v", kind, attempt.SiteID, err)
					return workflow.Unknown
				}
				if len(releases) == 0 {
					if err := queue.RecordUpdatePackageIssue(ctx, attempt.ID, workflow.UpdatePackagesMissing); err != nil {
						log.Printf("save missing %s packages for site %d: %v", kind, attempt.SiteID, err)
						return workflow.Unknown
					}
					log.Printf("no %s packages registered for site %d", kind, attempt.SiteID)
					return workflow.Failed
				}
				pinned, err := json.Marshal(releases)
				if err != nil || queue.PinComponentPackages(ctx, attempt.ID, kind, pinned) != nil {
					log.Printf("could not pin %s packages for site %d", kind, attempt.SiteID)
					return workflow.Unknown
				}
			} else if err := json.Unmarshal(input.Releases, &releases); err != nil {
				log.Printf("read saved %s packages for site %d: %v", kind, attempt.SiteID, err)
				return workflow.Unknown
			}

			parent := input.Base
			if input.Commit != "" {
				parent = input.Commit
			}
			layers := make([]broker.UpdateLayer, 0, len(input.Layers))
			for _, layer := range input.Layers {
				layers = append(layers, broker.UpdateLayer{Kind: layer.Kind, Key: layer.Key, Commit: layer.Commit})
				if layer.Commit != "" {
					parent = layer.Commit
				}
			}
			result, err := execution.PrepareComponents(ctx, attempt.SiteID, input.Workspace, input.Base, input.Commit, input.Key, kind, layers, releases)
			if issue := packagePreparationIssue(err); issue != "" {
				if err := queue.RecordUpdatePackageIssue(ctx, attempt.ID, issue); err != nil {
					log.Printf("save package preparation failure for site %d: %v", attempt.SiteID, err)
					return workflow.Unknown
				}
				return workflow.Failed
			}
			if err != nil {
				log.Printf("prepare %s packages for site %d: %v", kind, attempt.SiteID, err)
				return workflow.Unknown
			}
			if result.Base != parent {
				log.Printf("%s preparation returned a different base for site %d", kind, attempt.SiteID)
				return workflow.Unknown
			}
			if !matchesComponentChanges(releases, result.ComponentChanges, result.Changed) ||
				!validPreviousComponentVersions(result.ComponentChanges, result.PreviousComponentVersions) {
				log.Printf("%s preparation returned inconsistent component change counts for site %d", kind, attempt.SiteID)
				return workflow.Unknown
			}
			if err := queue.SaveComponentPreparation(ctx, attempt.ID, kind, result.Key, result.Commit, result.Changed, result.ComponentChanges, result.PreviousComponentVersions); err != nil {
				log.Printf("save %s preparation for site %d: %v", kind, attempt.SiteID, err)
				return workflow.Unknown
			}
			return workflow.Succeeded
		},
	}
}

func matchesComponentChanges(releases []broker.ComponentRelease, counts map[string]int, total int) bool {
	if counts == nil {
		return true
	}
	if len(counts) != len(releases) {
		return false
	}
	for _, release := range releases {
		count, ok := counts[release.Slug]
		if !ok || count < 0 || count > total {
			return false
		}
		total -= count
	}
	return total == 0
}

func packagePreparationIssue(err error) workflow.UpdatePackageIssue {
	switch {
	case errors.Is(err, broker.ErrUpdatePackagesChanged):
		return workflow.UpdatePackagesChanged
	case errors.Is(err, broker.ErrUpdateArchiveMissing):
		return workflow.UpdateArchiveMissing
	case errors.Is(err, broker.ErrUpdateArchiveChecksum):
		return workflow.UpdateArchiveChecksum
	case errors.Is(err, broker.ErrUpdateArchiveRelease):
		return workflow.UpdateArchiveRelease
	case errors.Is(err, broker.ErrUpdateTargetMissing):
		return workflow.UpdateTargetMissing
	default:
		return ""
	}
}

func validPreviousComponentVersions(counts map[string]int, versions map[string]string) bool {
	for slug, version := range versions {
		if _, ok := counts[slug]; !ok || version == "" || len(version) > 256 || strings.ContainsFunc(version, unicode.IsControl) {
			return false
		}
	}
	return true
}

// AssemblyExecutor combines the ordered update artifacts into a single staging-based bundle.
func AssemblyExecutor(queue *workflow.Queue, execution *broker.Client) workflow.StageExecutor {
	return workflow.StageExecutor{
		Demand: resources.Demand{MemoryMiB: 256, DiskMiB: 4096},
		Execute: func(ctx context.Context, attempt workflow.Attempt) workflow.Outcome {
			staging, chain, err := queue.PreparedChainInput(ctx, attempt.ID)
			if errors.Is(err, workflow.ErrTransition) || (err == nil && (staging.Key == "" || len(chain) == 0)) {
				log.Printf("update assembly for site %d requires completed package preparations", attempt.SiteID)
				return workflow.Failed
			}
			if err != nil {
				log.Printf("read update assembly inputs for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			layers := make([]broker.UpdateLayer, 0, len(chain))
			head := staging.Base
			if staging.Commit != "" {
				head = staging.Commit
			}
			for _, layer := range chain {
				layers = append(layers, broker.UpdateLayer{Kind: layer.Kind, Key: layer.Key, Commit: layer.Commit})
				if layer.Commit != "" {
					head = layer.Commit
				}
			}
			artifact, err := execution.AssembleUpdates(ctx, attempt.SiteID, attempt.Workspace, staging.Base, staging.Commit, staging.Key, layers)
			if err != nil {
				log.Printf("assemble updates for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			if artifact.Base != staging.Base || (artifact.Changed > 0 && artifact.Commit != head) ||
				(artifact.VerifiedHead != "" && artifact.VerifiedHead != head) {
				log.Printf("update assembly returned unexpected metadata for site %d", attempt.SiteID)
				return workflow.Unknown
			}
			if err := queue.SaveAssembly(ctx, attempt.ID, artifact.Base, artifact.Key, artifact.Commit, artifact.VerifiedHead, artifact.Changed); err != nil {
				log.Printf("save update assembly for site %d: %v", attempt.SiteID, err)
				return workflow.Unknown
			}
			return workflow.Succeeded
		},
	}
}
