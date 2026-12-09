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

// RunScheduledPreflight evaluates read-only preflight bookings at startup and once per minute.
func (q *Queue) RunScheduledPreflight(ctx context.Context, calendars *schedule.Service) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		if err := q.BookScheduledPreflights(ctx, calendars, time.Now()); err != nil && ctx.Err() == nil {
			log.Printf("book scheduled preflight: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// BookScheduledPreflights queues at most the latest due preflight for each idle site.
func (q *Queue) BookScheduledPreflights(ctx context.Context, calendars *schedule.Service, now time.Time) error {
	var cursor int64
	for {
		candidates, next, err := calendars.Due(ctx, now, cursor)
		if err != nil {
			return err
		}
		for _, candidate := range candidates {
			_, err := q.Enqueue(ctx, 0, Plan{
				SiteID: candidate.SiteID, Workspace: candidate.Workspace,
				ConfigurationRevision: candidate.Revision, ScheduledDate: candidate.Date, NotBefore: candidate.Due,
				Priority: -1, Steps: []Step{{Name: MaintenancePreflight}},
			})
			if ctx.Err() != nil {
				return ctx.Err()
			}
			switch {
			case err == nil, errors.Is(err, ErrBusy), errors.Is(err, ErrSiteUnavailable),
				errors.Is(err, ErrConfigurationChanged), errors.Is(err, ErrScheduleChanged):
			default:
				log.Printf("book scheduled preflight for site %d: %v", candidate.SiteID, err)
			}
		}
		if next == 0 {
			return nil
		}
		cursor = next
	}
}
