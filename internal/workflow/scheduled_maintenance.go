// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/schedule"
)

// ErrScheduleChanged indicates that the occurrence changed while it was being booked.
var ErrScheduleChanged = errors.New("scheduled occurrence changed before booking")

// ScheduledPlanner selects stages for one due site. An empty plan leaves its occurrence unbooked.
type ScheduledPlanner func(context.Context, schedule.Candidate) ([]Step, error)

// RunScheduledMaintenance evaluates saved schedules at startup and once per minute.
func (q *Queue) RunScheduledMaintenance(ctx context.Context, calendars *schedule.Service, planner ScheduledPlanner, requireReviewVisual bool) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		if err := q.BookScheduledMaintenance(ctx, calendars, time.Now(), planner, requireReviewVisual); err != nil && ctx.Err() == nil {
			log.Printf("book scheduled maintenance: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// BookScheduledMaintenance queues at most the latest due occurrence for each idle site.
func (q *Queue) BookScheduledMaintenance(ctx context.Context, calendars *schedule.Service, now time.Time, planner ScheduledPlanner, requireReviewVisual bool) error {
	var cursor int64
	for {
		candidates, next, err := calendars.Due(ctx, now, cursor)
		if err != nil {
			return err
		}
		for _, candidate := range candidates {
			steps := []Step{{Name: MaintenancePreflight}}
			if planner != nil {
				steps, err = planner(ctx, candidate)
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err != nil {
					log.Printf("plan scheduled maintenance for site %d: %v", candidate.SiteID, err)
					continue
				}
				if len(steps) == 0 {
					continue
				}
			}
			_, err := q.Enqueue(ctx, 0, Plan{
				SiteID: candidate.SiteID, Workspace: candidate.Workspace,
				ConfigurationRevision: candidate.Revision, ScheduledDate: candidate.Date, NotBefore: candidate.Due,
				Priority: -1, Steps: steps, RequireReviewVisual: requireReviewVisual,
			})
			if ctx.Err() != nil {
				return ctx.Err()
			}
			switch {
			case err == nil, errors.Is(err, ErrBusy), errors.Is(err, ErrSiteUnavailable),
				errors.Is(err, ErrConfigurationChanged), errors.Is(err, ErrScheduleChanged):
			default:
				log.Printf("book scheduled maintenance for site %d: %v", candidate.SiteID, err)
			}
		}
		if next == 0 {
			return nil
		}
		cursor = next
	}
}
