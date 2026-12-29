// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/inventory"
)

// Outcome records the actual result of an attempt.
type Outcome string

const (
	// Succeeded means the operation completed and its result was verified.
	Succeeded Outcome = "succeeded"
	// Failed means the operation reached a known, unsuccessful outcome.
	Failed Outcome = "failed"
	// Unknown means that the operation's outcome needs reconciliation.
	Unknown Outcome = "unknown"
	// NoEffect means reconciliation proved the attempted operation had no effect.
	NoEffect Outcome = "no_effect"
)

// Finish records a worker's result for the currently running attempt.
func (q *Queue) Finish(ctx context.Context, attemptID int64, outcome Outcome) error {
	if outcome != Succeeded && outcome != Failed && outcome != Unknown {
		return ErrTransition
	}
	return q.finish(ctx, attemptID, outcome, false)
}

// Resolve records reconciliation evidence accepted by the responsible adapter.
// NoEffect is the only reconciliation result that makes the same step retryable.
func (q *Queue) Resolve(ctx context.Context, attemptID int64, outcome Outcome) error {
	if outcome != Succeeded && outcome != Failed && outcome != NoEffect {
		return ErrTransition
	}
	return q.finish(ctx, attemptID, outcome, true)
}

func (q *Queue) finish(ctx context.Context, attemptID int64, outcome Outcome, reconcile bool) error {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var runID int64
	var step int
	var approval, emptyReview bool
	var attemptStatus, runStatus, reason, interrupted string
	err = tx.QueryRowContext(ctx, `
		SELECT a.run_id, a.step, a.status, r.status, COALESCE(r.pause_reason, ''),
			COALESCE(r.interrupted_status, ''), p.approval_required,
			p.name = ? AND EXISTS (
				SELECT 1 FROM assembled_updates b
				JOIN run_steps next ON next.run_id = b.run_id AND next.position = a.step + 1 AND next.name = ?
				WHERE b.run_id = r.id AND b.changed_paths = 0)
		FROM run_attempts a
		JOIN runs r ON r.id = a.run_id AND r.current_step = a.step
		JOIN run_steps p ON p.run_id = a.run_id AND p.position = a.step
		WHERE a.id = ?`, AssembleUpdates, PublishReview, attemptID).
		Scan(&runID, &step, &attemptStatus, &runStatus, &reason, &interrupted, &approval, &emptyReview)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrTransition
	}
	if err != nil {
		return err
	}
	if reconcile {
		if attemptStatus != "unknown" || runStatus != "paused" || reason != "reconciliation" {
			return ErrTransition
		}
		runStatus = interrupted
	} else if attemptStatus != "running" || (runStatus != "running" && runStatus != "pausing" && runStatus != "cancelling") {
		return ErrTransition
	}

	now := time.Now().Unix()
	if _, err := tx.ExecContext(ctx, "UPDATE run_attempts SET status = ?, ended_at = ? WHERE id = ?",
		outcome, now, attemptID); err != nil {
		return err
	}
	if outcome == Unknown {
		if err := markInterrupted(ctx, tx, runID, now); err != nil {
			return err
		}
	} else {
		if outcome == Succeeded && emptyReview && runStatus != "cancelling" {
			// With no net changes, there is no review branch to approve or publish.
			step++
			approval = false
			if err := event(ctx, tx, runID, 0, attemptID, "review.no_changes", now); err != nil {
				return err
			}
			if q.automaticNoChangeAudits {
				if _, err := tx.ExecContext(ctx, `
					UPDATE assembled_updates SET audit_pending = 1 WHERE run_id = ?
					AND EXISTS (SELECT 1 FROM runs r WHERE r.id = assembled_updates.run_id AND r.scheduled_date IS NOT NULL)
					AND NOT EXISTS (SELECT 1 FROM audit_reports report WHERE report.run_id = assembled_updates.run_id)`, runID); err != nil {
					return err
				}
			}
		}
		if err := finishKnown(ctx, tx, runID, step, approval, runStatus, outcome, now); err != nil {
			return err
		}
	}
	if err := event(ctx, tx, runID, 0, attemptID, "attempt."+string(outcome), now); err != nil {
		return err
	}
	return tx.Commit()
}

func finishKnown(ctx context.Context, tx *sql.Tx, runID int64, step int, approval bool, prior string, outcome Outcome, now int64) error {
	switch {
	case prior == "cancelling":
		return move(ctx, tx, runID, "cancelled", "", step, now)
	case outcome == Failed:
		return move(ctx, tx, runID, "failed", "", step, now)
	case outcome == Succeeded && approval:
		return move(ctx, tx, runID, "paused", "approval", step, now)
	}
	if outcome == Succeeded {
		step++
	}
	return advance(ctx, tx, runID, step, prior == "pausing", now)
}

func advance(ctx context.Context, tx *sql.Tx, runID int64, step int, pause bool, now int64) error {
	var more bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM run_steps WHERE run_id = ? AND position = ?)`, runID, step).Scan(&more); err != nil {
		return err
	}
	switch {
	case !more:
		return move(ctx, tx, runID, "completed", "", step, now)
	case pause:
		return move(ctx, tx, runID, "paused", "operator", step, now)
	default:
		if err := move(ctx, tx, runID, "queued", "", step, now); err != nil {
			return err
		}
		var siteID int64
		if err := tx.QueryRowContext(ctx, "SELECT site_id FROM runs WHERE id = ?", runID).Scan(&siteID); err != nil {
			return err
		}
		_, err := refreshBlackoutHold(ctx, tx, runID, siteID, now)
		return err
	}
}

// Control requests a safe operator transition on a run.
type Control string

const (
	// Pause stops a run before the next stage starts.
	Pause Control = "pause"
	// Resume releases an operator pause.
	Resume Control = "resume"
	// Cancel ends a run after a currently executing stage reaches a known boundary.
	Cancel Control = "cancel"
)

// Transition applies an authorized operator action and records it atomically.
func (q *Queue) Transition(ctx context.Context, actorID, runID int64, action Control) error {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var siteID int64
	var step int
	var status, reason string
	err = tx.QueryRowContext(ctx, `
		SELECT site_id, current_step, status, COALESCE(pause_reason, '') FROM runs WHERE id = ?`,
		runID).Scan(&siteID, &step, &status, &reason)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrForbidden
	}
	if err != nil {
		return err
	}
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return err
	}

	now := time.Now().Unix()
	switch {
	case action == Pause && status == "queued":
		err = move(ctx, tx, runID, "paused", "operator", step, now)
	case action == Pause && status == "running":
		err = move(ctx, tx, runID, "pausing", "", step, now)
	case action == Resume && status == "paused" && reason == "operator":
		err = move(ctx, tx, runID, "queued", "", step, now)
	case action == Resume && status == "paused" && reason == "reconciliation":
		err = resumeVisualPolling(ctx, tx, runID, step, now)
	case action == Cancel && (status == "running" || status == "pausing"):
		err = move(ctx, tx, runID, "cancelling", "", step, now)
	case action == Cancel && (status == "queued" || status == "paused" && reason != "reconciliation"):
		err = move(ctx, tx, runID, "cancelled", "", step, now)
	case action == Cancel && status == "paused" && reason == "reconciliation":
		var cancelled bool
		cancelled, err = cancelVisualPolling(ctx, tx, runID, step, now)
		if err == nil && !cancelled {
			_, err = tx.ExecContext(ctx, "UPDATE runs SET interrupted_status = 'cancelling', updated_at = ? WHERE id = ?", now, runID)
		}
	default:
		return ErrTransition
	}
	if err != nil {
		return err
	}
	if err := event(ctx, tx, runID, actorID, 0, "run."+string(action), now); err != nil {
		return err
	}
	return tx.Commit()
}

// ApproveVerified releases the gate for the exact successful attempt revalidated by the stage adapter.
func (q *Queue) ApproveVerified(ctx context.Context, actorID, runID, attemptID int64) error {
	return q.approveVerified(ctx, actorID, runID, attemptID, AssembleUpdates, 0)
}

// ApproveLocalStaging releases the local gate and records the fresh HTTP status.
func (q *Queue) ApproveLocalStaging(ctx context.Context, actorID, runID, attemptID int64, status int) error {
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		return ErrTransition
	}
	return q.approveVerified(ctx, actorID, runID, attemptID, StagingHealth, status)
}

func (q *Queue) approveVerified(ctx context.Context, actorID, runID, attemptID int64, expectedStage string, localStatus int) error {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var siteID int64
	var step int
	var stage string
	err = tx.QueryRowContext(ctx, `
		SELECT r.site_id, r.current_step, s.name FROM runs r JOIN run_attempts a
			ON a.run_id = r.id AND a.step = r.current_step AND a.status = 'succeeded'
		JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step AND s.approval_required = 1
		WHERE r.id = ? AND a.id = ? AND r.status = 'paused' AND r.pause_reason = 'approval'`,
		runID, attemptID).Scan(&siteID, &step, &stage)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrTransition
	}
	if err != nil {
		return err
	}
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return err
	}
	if stage != expectedStage {
		return ErrTransition
	}
	now := time.Now().Unix()
	if err := advance(ctx, tx, runID, step+1, false, now); err != nil {
		return err
	}
	name := "run.approve"
	if stage == RefreshDatabase {
		name = "run.approve_database_cutover"
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO run_events (run_id, actor_id, event, attempt_id, occurred_at, local_staging_http_status)
		VALUES (?, ?, ?, ?, ?, NULLIF(?, 0))`, runID, actorID, name, attemptID, now, localStatus); err != nil {
		return err
	}
	return tx.Commit()
}

// Recover marks unfinished attempts unknown. Call only after exclusive worker ownership is established.
func (q *Queue) Recover(ctx context.Context) error {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, "SELECT id, run_id FROM run_attempts WHERE status = 'running'")
	if err != nil {
		return err
	}
	var pending [][2]int64
	for rows.Next() {
		var pair [2]int64
		if err := rows.Scan(&pair[0], &pair[1]); err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, pair)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	now := time.Now().Unix()
	for _, pair := range pending {
		if _, err := tx.ExecContext(ctx, "UPDATE run_attempts SET status = 'unknown', ended_at = ? WHERE id = ?", now, pair[0]); err != nil {
			return err
		}
		if err := markInterrupted(ctx, tx, pair[1], now); err != nil {
			return err
		}
		if err := event(ctx, tx, pair[1], 0, pair[0], "attempt.interrupted", now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func markInterrupted(ctx context.Context, tx *sql.Tx, runID, now int64) error {
	_, err := tx.ExecContext(ctx, `
		UPDATE runs SET interrupted_status = status, status = 'paused', pause_reason = 'reconciliation',
			updated_at = ? WHERE id = ?`, now, runID)
	return err
}

func authorize(ctx context.Context, tx *sql.Tx, actorID, siteID int64) error {
	err := inventory.RequireSiteManager(ctx, tx, actorID, siteID)
	if errors.Is(err, inventory.ErrForbidden) {
		return ErrForbidden
	}
	return err
}
