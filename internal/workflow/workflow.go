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

	"github.com/kpirnie/wp-maintainer/internal/resources"
	"github.com/kpirnie/wp-maintainer/internal/schedule"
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
type Queue struct {
	db                      *sql.DB
	automaticNoChangeAudits bool
}

// New builds a queue using the application store's immediate write transactions.
func New(db *sql.DB, automaticNoChangeAudits bool) *Queue {
	return &Queue{db: db, automaticNoChangeAudits: automaticNoChangeAudits}
}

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
	ReviewVisualSource    int64
	RequireReviewVisual   bool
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

// MaintenancePreflight is the required first stage of a maintenance run.
const MaintenancePreflight = "preflight"

// VerifyUpdates is the post-update Visual Regressor stage.
const VerifyUpdates = "verify_updates"

// MalwareInspection is a standalone, read-only staging filesystem scan.
const MalwareInspection = "inspect_malware"

// RefreshDatabase prepares an isolated staging database candidate.
const RefreshDatabase = "refresh_database"

// CheckDatabaseExport runs a read-only production export probe.
const CheckDatabaseExport = "check_database_export"

// CutoverDatabase activates the approved staging database candidate.
const CutoverDatabase = "cutover_database"

// StagingHealth checks HTTP availability at the saved local staging URL.
const StagingHealth = "staging_health"

// PublicStagingHealth checks HTTP availability at the saved public staging URL.
const PublicStagingHealth = "public_staging_health"

// ProductionHealth checks HTTP availability at the saved production URL.
const ProductionHealth = "production_health"

// PreUpdateScan and PostUpdateScan gate the update and promotion phases.
const (
	PreUpdateScan  = "pre_update_scan"
	PostUpdateScan = "post_update_scan"
)

// PrepareProductionSync builds the commit artifact used by production sync.
const PrepareProductionSync = "prepare_production_sync"

// PrepareStagingSync applies the production bundle to an isolated staging checkout.
const PrepareStagingSync = "prepare_staging_sync"

// UpdateCore prepares the pinned WordPress core package for the staged code.
const UpdateCore = "update_core"

// UpdateThemes and UpdatePlugins prepare pinned component packages.
const (
	UpdateThemes  = "update_themes"
	UpdatePlugins = "update_plugins"
)

// AssembleUpdates produces the final bundle for the verified update chain.
const AssembleUpdates = "assemble_updates"

// PublishReview publishes only an approved, scanned update bundle to a review branch.
const PublishReview = "publish_review"

var stageOrder = [...]string{
	MaintenancePreflight, PrepareProductionSync, "production_sync", PrepareStagingSync, "stage_files", RefreshDatabase, CutoverDatabase, StagingHealth,
	PreUpdateScan, UpdateCore, UpdateThemes, UpdatePlugins, "migrate_database",
	"flush_caches", PostUpdateScan, AssembleUpdates, PublishReview, VerifyUpdates, "promote_staging", PublicStagingHealth,
	"production_pr", "production_deploy", ProductionHealth, "report",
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

	registeredAt := time.Now()
	if plan.ScheduledDate != "" {
		candidate, due, err := schedule.DueForSite(ctx, tx, registeredAt, plan.SiteID)
		if err != nil {
			return 0, err
		}
		if !due || candidate.Date != plan.ScheduledDate || !candidate.Due.Equal(plan.NotBefore) {
			return 0, ErrScheduleChanged
		}
	}
	now := registeredAt.Unix()
	due := now
	if !plan.NotBefore.IsZero() {
		due = plan.NotBefore.Unix()
	}
	var id int64
	err = tx.QueryRowContext(ctx, `
		INSERT INTO runs (site_id, workspace, scheduled_date, not_before, priority, exclusive,
			configuration_revision, review_visual_required, status, created_at, updated_at)
		VALUES (?, ?, NULLIF(?, ''), ?, ?, ?, ?, ?, 'queued', ?, ?) RETURNING id`,
		plan.SiteID, workspace, plan.ScheduledDate, due, plan.Priority, plan.Exclusive,
		plan.ConfigurationRevision, plan.RequireReviewVisual, now, now).Scan(&id)
	if err != nil {
		return 0, err
	}
	for position, step := range plan.Steps {
		if _, err := tx.ExecContext(ctx, "INSERT INTO run_steps VALUES (?, ?, ?, ?)",
			id, position, step.Name, step.ApprovalRequired); err != nil {
			return 0, err
		}
	}
	if plan.ReviewVisualSource != 0 {
		if err := bindReviewVisualCheck(ctx, tx, id, plan.ReviewVisualSource); err != nil {
			return 0, err
		}
	}
	if plan.ScheduledDate != "" {
		if _, err := tx.ExecContext(ctx, "DELETE FROM scheduled_planning_issues WHERE site_id = ? AND scheduled_date <= ?",
			plan.SiteID, plan.ScheduledDate); err != nil {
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
	if plan.ReviewVisualSource < 0 || (plan.ReviewVisualSource > 0 &&
		(len(plan.Steps) != 1 || plan.Steps[0].Name != VerifyUpdates)) {
		return ErrTransition
	}
	if plan.ScheduledDate != "" {
		_, err := time.Parse(time.DateOnly, plan.ScheduledDate)
		if err != nil {
			return fmt.Errorf("invalid scheduled date: %w", err)
		}
	}
	if len(plan.Steps) == 1 && (plan.Steps[0].Name == StagingInspection || plan.Steps[0].Name == VerifyUpdates || plan.Steps[0].Name == MalwareInspection || plan.Steps[0].Name == StagingHealth ||
		plan.Steps[0].Name == PublicStagingHealth || plan.Steps[0].Name == ProductionHealth || plan.Steps[0].Name == CheckDatabaseExport) &&
		!plan.Steps[0].ApprovalRequired && plan.ScheduledDate == "" && !plan.RequireReviewVisual {
		return nil
	}
	if len(plan.Steps) == 0 || plan.Steps[0].Name != MaintenancePreflight || plan.Steps[0].ApprovalRequired {
		return fmt.Errorf("a maintenance plan must begin with preflight")
	}
	cursor := 0
	baselineScan := false
	reviewPublication := false
	for position, step := range plan.Steps {
		if step.Name == CutoverDatabase && (position == 0 || step.ApprovalRequired ||
			plan.Steps[position-1].Name != RefreshDatabase || !plan.Steps[position-1].ApprovalRequired) {
			return fmt.Errorf("database cutover requires approved candidate preparation")
		}
		if step.Name == PreUpdateScan {
			baselineScan = true
		}
		if step.Name == PublishReview && (!baselineScan || position < 2 || plan.Steps[position-1].Name != AssembleUpdates ||
			!plan.Steps[position-1].ApprovalRequired || plan.Steps[position-2].Name != PostUpdateScan) {
			return fmt.Errorf("review publication requires pre-update and post-update scans and approved assembly")
		}
		if step.Name == PublishReview {
			reviewPublication = true
		}
		for cursor < len(stageOrder) && stageOrder[cursor] != step.Name {
			cursor++
		}
		if cursor == len(stageOrder) {
			return fmt.Errorf("unknown, duplicate, or out-of-order stage %q", step.Name)
		}
		cursor++
	}
	if plan.RequireReviewVisual && !reviewPublication {
		return ErrTransition
	}
	return nil
}

// Claim selects one due step and durably records its attempt before returning it.
// It returns nil when no work may start within the current worker limit.
func (q *Queue) Claim(ctx context.Context, limit int) (*Attempt, error) {
	return q.claim(ctx, limit, nil)
}

// ClaimAdmitted claims a supported stage only when fresh capacity covers its request and existing reservations.
func (q *Queue) ClaimAdmitted(ctx context.Context, policy resources.Policy, sample resources.Snapshot, demand map[string]resources.Demand) (*Attempt, error) {
	if policy.HoldReason(sample, resources.Demand{}) != "" {
		return nil, nil
	}
	return q.claim(ctx, policy.Workers, &admission{policy: policy, sample: sample, demand: demand})
}

type admission struct {
	policy resources.Policy
	sample resources.Snapshot
	demand map[string]resources.Demand
}

func (q *Queue) claim(ctx context.Context, limit int, capacity *admission) (*Attempt, error) {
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
	var used int
	var exclusiveRunning bool
	err = tx.QueryRowContext(ctx, `
		SELECT count(*), COALESCE(max(exclusive), 0) FROM runs
		WHERE status IN ('running', 'pausing', 'cancelling')`).Scan(&used, &exclusiveRunning)
	if err != nil {
		return nil, err
	}
	if used >= limit || exclusiveRunning {
		return nil, nil
	}

	var reserved, needed resources.Demand
	if capacity != nil {
		err = tx.QueryRowContext(ctx, `
			SELECT COALESCE(sum(reserved_memory_mib),0), COALESCE(sum(reserved_disk_mib),0)
			FROM run_attempts WHERE status IN ('running','unknown')`).Scan(&reserved.MemoryMiB, &reserved.DiskMiB)
		if err != nil {
			return nil, err
		}
	}

	var previousID, previousDue int64
	var previousPriority int
	for {
		var exclusive bool
		err = tx.QueryRowContext(ctx, `
			SELECT r.id, r.site_id, r.workspace, r.configuration_revision, r.current_step,
				p.name, p.approval_required, r.priority, r.not_before, r.exclusive
			FROM runs r JOIN run_steps p ON p.run_id = r.id AND p.position = r.current_step
			WHERE r.status = 'queued' AND r.not_before <= ?1 AND
				(?2 = 0 OR r.priority < ?3 OR
					(r.priority = ?3 AND (r.not_before > ?4 OR (r.not_before = ?4 AND r.id > ?2))))
			ORDER BY r.priority DESC, r.not_before, r.id LIMIT 1`, now, previousID, previousPriority, previousDue).
			Scan(&attempt.RunID, &attempt.SiteID, &attempt.Workspace, &attempt.ConfigurationRevision,
				&position, &attempt.Step.Name, &attempt.Step.ApprovalRequired, &previousPriority, &previousDue, &exclusive)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, tx.Commit()
		}
		if err != nil {
			return nil, err
		}
		held, err := refreshBlackoutHold(ctx, tx, attempt.RunID, attempt.SiteID, now)
		if err != nil {
			return nil, err
		}
		if held {
			previousID = attempt.RunID
			continue
		}
		if capacity != nil {
			var supported bool
			needed, supported = capacity.demand[attempt.Step.Name]
			if !supported || needed.MemoryMiB > 4000000 || needed.DiskMiB > 400000000 ||
				capacity.policy.HoldReason(capacity.sample, resources.Demand{
					MemoryMiB: reserved.MemoryMiB + needed.MemoryMiB, DiskMiB: reserved.DiskMiB + needed.DiskMiB,
				}) != "" {
				previousID = attempt.RunID
				continue
			}
		}
		if exclusive && used > 0 {
			return nil, tx.Commit()
		}
		break
	}
	err = tx.QueryRowContext(ctx, `
		INSERT INTO run_attempts (run_id, step, status, started_at, reserved_memory_mib, reserved_disk_mib)
		VALUES (?, ?, 'running', ?, ?, ?) RETURNING id`, attempt.RunID, position, now, needed.MemoryMiB, needed.DiskMiB).Scan(&attempt.ID)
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
		UPDATE runs SET status = ?, pause_reason = NULLIF(?, ''), interrupted_status = NULL, current_step = ?, updated_at = ?, blackout_held_at = CASE WHEN ? IN ('cancelled','completed','failed') THEN NULL ELSE blackout_held_at END WHERE id = ?`,
		status, reason, step, now, status, runID)
	return err
}

func event(ctx context.Context, tx *sql.Tx, runID, actorID, attemptID int64, name string, now int64) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO run_events (run_id, actor_id, event, attempt_id, occurred_at)
		VALUES (?, NULLIF(?, 0), ?, NULLIF(?, 0), ?)`, runID, actorID, name, attemptID, now)
	return err
}
