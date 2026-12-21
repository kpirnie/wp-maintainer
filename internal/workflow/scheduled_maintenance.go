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

// MissingPreparation identifies a broker setup requirement without exposing its configuration.
type MissingPreparation string

const (
	MissingSyncSetup             MissingPreparation = "sync_setup"
	MissingGitImage              MissingPreparation = "git_image"
	MissingReviewSetup           MissingPreparation = "review_setup"
	MissingLocalHealth           MissingPreparation = "local_health"
	MissingScannerImage          MissingPreparation = "scanner_image"
	MissingVisualProvider        MissingPreparation = "visual_provider"
	MissingVisualStagingEndpoint MissingPreparation = "visual_staging_endpoint"
	MissingCorePackage           MissingPreparation = "core_package"
	MissingUpdatePackages        MissingPreparation = "update_packages"
)

func (reason MissingPreparation) Error() string {
	switch reason {
	case MissingSyncSetup:
		return "Register the production snapshot, Git remote, and artifact directory in the execution broker."
	case MissingGitImage:
		return "Install the pinned Git image in the execution broker's local Podman storage."
	case MissingReviewSetup:
		return "Enable review publishing for the site's updates prefix in the execution broker."
	case MissingLocalHealth:
		return "Register a health endpoint matching the saved local staging URL in the execution broker."
	case MissingVisualStagingEndpoint:
		return "Register the saved public staging HTTPS endpoint with revision reporting before booking a review that requires a visual check."
	case MissingVisualProvider:
		return "Configure Visual Regressor before booking a review that requires a visual check."
	case MissingScannerImage:
		return "Install the pinned malware scanner image in the execution broker's local Podman storage."
	case MissingCorePackage:
		return "Register a WordPress core package in the execution broker."
	case MissingUpdatePackages:
		return "Register at least one WordPress update package in the execution broker."
	default:
		return "Review setup is incomplete in the execution broker."
	}
}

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
					var reason MissingPreparation
					if err != nil && !errors.As(err, &reason) {
						state = "unavailable"
						log.Printf("plan scheduled maintenance for site %d: %v", candidate.SiteID, err)
					}
					if err := q.saveScheduledPlanningIssue(ctx, candidate, now, state, reason); err != nil {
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
				if planner != nil {
					if err := q.saveScheduledPlanningIssue(ctx, candidate, now, "unavailable", ""); err != nil {
						log.Printf("record scheduled booking issue for site %d: %v", candidate.SiteID, err)
					}
				}
			}
		}
		if next == 0 {
			return nil
		}
		cursor = next
	}
}

func (q *Queue) saveScheduledPlanningIssue(ctx context.Context, candidate schedule.Candidate, now time.Time, state string, reason MissingPreparation) error {
	_, err := q.db.ExecContext(ctx, `
		INSERT INTO scheduled_planning_issues
			(site_id, configuration_revision, scheduled_date, due_at, observed_at, state, reason)
		SELECT ?1, ?2, ?3, ?4, ?5, ?6, ?7
		WHERE ?2 = (SELECT max(revision) FROM site_configurations WHERE site_id = ?1)
			AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.site_id = ?1 AND r.scheduled_date >= ?3)
		ON CONFLICT(site_id) DO UPDATE SET configuration_revision = excluded.configuration_revision,
			scheduled_date = excluded.scheduled_date, due_at = excluded.due_at,
			observed_at = excluded.observed_at, state = excluded.state, reason = excluded.reason
		WHERE excluded.observed_at >= scheduled_planning_issues.observed_at`,
		candidate.SiteID, candidate.Revision, candidate.Date, candidate.Due.Unix(), now.Unix(), state, reason)
	return err
}

// ScheduledPlanningIssue is the last planning issue for a site’s currently due occurrence.
type ScheduledPlanningIssue struct {
	Date, State string
	Reason      MissingPreparation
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
		SELECT configuration_revision, scheduled_date, due_at, state, reason
		FROM scheduled_planning_issues WHERE site_id = ?`, siteID).
		Scan(&revision, &issue.Date, &dueAt, &issue.State, &issue.Reason)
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
