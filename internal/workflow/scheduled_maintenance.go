// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"database/sql"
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
				if err != nil || len(steps) == 0 {
					state := "unconfigured"
					if err != nil {
						state = "unavailable"
						log.Printf("plan scheduled maintenance for site %d: %v", candidate.SiteID, err)
					}
					if err := q.saveScheduledPlanningIssue(ctx, candidate, now, state); err != nil {
						log.Printf("record scheduled planning issue for site %d: %v", candidate.SiteID, err)
					}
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

func (q *Queue) saveScheduledPlanningIssue(ctx context.Context, candidate schedule.Candidate, now time.Time, state string) error {
	_, err := q.db.ExecContext(ctx, `
		INSERT INTO scheduled_planning_issues
			(site_id, configuration_revision, scheduled_date, due_at, observed_at, state)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(site_id) DO UPDATE SET configuration_revision = excluded.configuration_revision,
			scheduled_date = excluded.scheduled_date, due_at = excluded.due_at,
			observed_at = excluded.observed_at, state = excluded.state
		WHERE excluded.observed_at >= scheduled_planning_issues.observed_at`,
		candidate.SiteID, candidate.Revision, candidate.Date, candidate.Due.Unix(), now.Unix(), state)
	return err
}

// ScheduledPlanningIssue is the last planning issue for a site’s currently due occurrence.
type ScheduledPlanningIssue struct {
	Date, State string
}

// ScheduledPlanningIssue reads an issue only while the same occurrence is still due and unbooked.
func (q *Queue) ScheduledPlanningIssue(ctx context.Context, actorID, siteID int64, now time.Time) (ScheduledPlanningIssue, error) {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return ScheduledPlanningIssue{}, err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return ScheduledPlanningIssue{}, err
	}
	var issue ScheduledPlanningIssue
	var revision, dueAt int64
	err = tx.QueryRowContext(ctx, `
		SELECT configuration_revision, scheduled_date, due_at, state
		FROM scheduled_planning_issues WHERE site_id = ?`, siteID).
		Scan(&revision, &issue.Date, &dueAt, &issue.State)
	if errors.Is(err, sql.ErrNoRows) {
		return ScheduledPlanningIssue{}, nil
	}
	if err != nil {
		return ScheduledPlanningIssue{}, err
	}
	candidate, due, err := schedule.DueForSite(ctx, tx, now, siteID)
	if err != nil || !due || candidate.Revision != revision || candidate.Date != issue.Date || candidate.Due.Unix() != dueAt {
		return ScheduledPlanningIssue{}, err
	}
	return issue, tx.Commit()
}
