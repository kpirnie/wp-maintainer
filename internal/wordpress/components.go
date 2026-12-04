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
			if err != nil {
				log.Printf("prepare %s packages for site %d: %v", kind, attempt.SiteID, err)
				return workflow.Unknown
			}
			if result.Base != parent {
				log.Printf("%s preparation returned a different base for site %d", kind, attempt.SiteID)
				return workflow.Unknown
			}
			if err := queue.SaveComponentPreparation(ctx, attempt.ID, kind, result.Key, result.Commit, result.Changed); err != nil {
				log.Printf("save %s preparation for site %d: %v", kind, attempt.SiteID, err)
				return workflow.Unknown
			}
			return workflow.Succeeded
		},
	}
}
