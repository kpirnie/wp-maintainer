// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ErrBusy indicates a conflicting active run or an already booked scheduled date.
var ErrBusy = errors.New("site, workspace, or scheduled date already booked")

// ErrConfigurationChanged indicates an unconfigured site or a superseded revision.
var ErrConfigurationChanged = errors.New("site configuration changed or is missing")

// ErrSiteUnavailable indicates a disabled or archived site or client.
var ErrSiteUnavailable = errors.New("site or client is disabled or archived")

// ErrTransition indicates a missing run, stale attempt, or invalid state transition.
var ErrTransition = errors.New("workflow state does not allow this operation")

// ErrForbidden indicates the account cannot control the run's site.
var ErrForbidden = errors.New("operation is outside your access scope")

// Queue holds durable run and attempt state in the application store.
type Queue struct{ db *sql.DB }

// New builds a queue using the application store's immediate write transactions.
func New(db *sql.DB) *Queue { return &Queue{db: db} }

// Step records a stage and whether success requires explicit approval before advancement.
type Step struct {
	Name             string
	ApprovalRequired bool
}

// Plan describes the immutable scheduling and stage choices for one run.
type Plan struct {
	SiteID                int64
	Workspace             string
	ScheduledDate         string
	NotBefore             time.Time
	Priority              int
	Exclusive             bool
	ConfigurationRevision int64
	Steps                 []Step
}

// Attempt is a durable claim for exactly one step execution.
type Attempt struct {
	ID                    int64
	RunID                 int64
	SiteID                int64
	Workspace             string
	ConfigurationRevision int64
	Step                  Step
}

const active = "('queued', 'running', 'pausing', 'paused', 'cancelling')"

var stageOrder = [...]string{
	"preflight", "production_sync", "stage_files", "refresh_database", "staging_health",
	"pre_update_scan", "update_core", "update_themes", "update_plugins", "migrate_database",
	"flush_caches", "post_update_scan", "verify_updates", "promote_staging", "public_staging_health",
	"production_pr", "production_deploy", "production_health", "report",
}

// Enqueue reserves the site and canonical workspace until the run reaches a terminal state.
// A zero actorID represents the scheduler. Manual callers must supply a current account ID.
func (q *Queue) Enqueue(ctx context.Context, actorID int64, plan Plan) (int64, error) {
	if err := validatePlan(plan); err != nil {
		return 0, err
	}
	workspace, err := filepath.EvalSymlinks(plan.Workspace)
	if err != nil {
		return 0, fmt.Errorf("resolve workspace: %w", err)
	}
	if workspace != plan.Workspace {
		return 0, fmt.Errorf("workspace must not traverse symlinks")
	}
	info, err := os.Stat(workspace)
	if err != nil {
		return 0, fmt.Errorf("inspect workspace: %w", err)
	}
	if !info.IsDir() {
		return 0, fmt.Errorf("workspace must be a directory")
	}

	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if actorID != 0 {
		if err := authorize(ctx, tx, actorID, plan.SiteID); err != nil {
			return 0, err
		}
	}
	var enabled bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM sites s JOIN clients c ON c.id = s.client_id
			WHERE s.id = ? AND s.status = 'active' AND c.status = 'active')`, plan.SiteID).Scan(&enabled); err != nil {
		return 0, err
	}
	if !enabled {
		return 0, ErrSiteUnavailable
	}

	var configMatches bool
	if err := tx.QueryRowContext(ctx, `
		SELECT COALESCE((SELECT revision = ? AND workspace = ?
			FROM site_configurations WHERE site_id = ? ORDER BY revision DESC LIMIT 1), 0)`,
		plan.ConfigurationRevision, workspace, plan.SiteID).Scan(&configMatches); err != nil {
		return 0, err
	}
	if !configMatches {
		return 0, ErrConfigurationChanged
	}

	var busy bool
	err = tx.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM runs WHERE (status IN `+active+` AND (
				site_id = ?1 OR workspace = ?2
				OR substr(workspace, 1, length(?2) + 1) = ?2 || '/'
				OR substr(?2, 1, length(workspace) + 1) = workspace || '/'
			)) OR (site_id = ?1 AND scheduled_date = NULLIF(?3, ''))
		)`, plan.SiteID, workspace, plan.ScheduledDate).Scan(&busy)
	if err != nil {
		return 0, err
	}
	if busy {
		return 0, ErrBusy
	}

	now := time.Now().Unix()
	due := now
	if !plan.NotBefore.IsZero() {
		due = plan.NotBefore.Unix()
	}
	var id int64
	err = tx.QueryRowContext(ctx, `
		INSERT INTO runs (site_id, workspace, scheduled_date, not_before, priority, exclusive,
			configuration_revision, status, created_at, updated_at)
		VALUES (?, ?, NULLIF(?, ''), ?, ?, ?, ?, 'queued', ?, ?) RETURNING id`,
		plan.SiteID, workspace, plan.ScheduledDate, due, plan.Priority, plan.Exclusive,
		plan.ConfigurationRevision, now, now).Scan(&id)
	if err != nil {
		return 0, err
	}
	for position, step := range plan.Steps {
		if _, err := tx.ExecContext(ctx, "INSERT INTO run_steps VALUES (?, ?, ?, ?)",
			id, position, step.Name, step.ApprovalRequired); err != nil {
			return 0, err
		}
	}
	if err := event(ctx, tx, id, actorID, 0, "run.queued", now); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

func validatePlan(plan Plan) error {
	if plan.SiteID <= 0 || !filepath.IsAbs(plan.Workspace) || filepath.Clean(plan.Workspace) != plan.Workspace ||
		plan.Workspace == "/" || strings.ContainsRune(plan.Workspace, '\x00') || plan.ConfigurationRevision <= 0 {
		return fmt.Errorf("invalid run workspace, site, or configuration revision")
	}
	if plan.ScheduledDate != "" {
		_, err := time.Parse(time.DateOnly, plan.ScheduledDate)
		if err != nil {
			return fmt.Errorf("invalid scheduled date: %w", err)
		}
	}
	if len(plan.Steps) == 0 || plan.Steps[0].Name != "preflight" {
		return fmt.Errorf("a maintenance plan must begin with preflight")
	}
	cursor := 0
	for _, step := range plan.Steps {
		for cursor < len(stageOrder) && stageOrder[cursor] != step.Name {
			cursor++
		}
		if cursor == len(stageOrder) {
			return fmt.Errorf("unknown, duplicate, or out-of-order stage %q", step.Name)
		}
		cursor++
	}
	return nil
}

// Claim selects one due step and durably records its attempt before returning it.
// It returns nil when no work may start within the current worker limit.
func (q *Queue) Claim(ctx context.Context, limit int) (*Attempt, error) {
	if limit < 1 {
		return nil, fmt.Errorf("worker limit must be positive")
	}
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var attempt Attempt
	var position int
	now := time.Now().Unix()
	err = tx.QueryRowContext(ctx, `
		WITH workers AS (
			SELECT count(*) AS active, COALESCE(max(exclusive), 0) AS exclusive
			FROM runs WHERE status IN ('running', 'pausing', 'cancelling')
		), candidate AS (
			SELECT id FROM runs WHERE status = 'queued' AND not_before <= ?
			ORDER BY priority DESC, not_before, id LIMIT 1
		)
		SELECT r.id, r.site_id, r.workspace, r.configuration_revision, r.current_step, p.name, p.approval_required
		FROM runs r JOIN run_steps p ON p.run_id = r.id AND p.position = r.current_step
		JOIN candidate ON candidate.id = r.id CROSS JOIN workers
		WHERE workers.active < ? AND workers.exclusive = 0 AND (r.exclusive = 0 OR workers.active = 0)`, now, limit).
		Scan(&attempt.RunID, &attempt.SiteID, &attempt.Workspace, &attempt.ConfigurationRevision,
			&position, &attempt.Step.Name, &attempt.Step.ApprovalRequired)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	err = tx.QueryRowContext(ctx, `
		INSERT INTO run_attempts (run_id, step, status, started_at)
		VALUES (?, ?, 'running', ?) RETURNING id`, attempt.RunID, position, now).Scan(&attempt.ID)
	if err != nil {
		return nil, err
	}
	if err := move(ctx, tx, attempt.RunID, "running", "", position, now); err != nil {
		return nil, err
	}
	if err := event(ctx, tx, attempt.RunID, 0, attempt.ID, "attempt.started", now); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &attempt, nil
}

func move(ctx context.Context, tx *sql.Tx, runID int64, status, reason string, step int, now int64) error {
	_, err := tx.ExecContext(ctx, `
		UPDATE runs SET status = ?, pause_reason = NULLIF(?, ''), interrupted_status = NULL, current_step = ?, updated_at = ? WHERE id = ?`,
		status, reason, step, now, runID)
	return err
}

func event(ctx context.Context, tx *sql.Tx, runID, actorID, attemptID int64, name string, now int64) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO run_events (run_id, actor_id, event, attempt_id, occurred_at)
		VALUES (?, NULLIF(?, 0), ?, NULLIF(?, 0), ?)`, runID, actorID, name, attemptID, now)
	return err
}
