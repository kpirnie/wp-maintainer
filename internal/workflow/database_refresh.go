// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"log"
	"time"
)

// ReserveDatabaseCandidate saves the receipt key before the broker may write data.
func (q *Queue) ReserveDatabaseCandidate(ctx context.Context, attemptID int64) (string, error) {
	var nonce [24]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	var key string
	err := q.db.QueryRowContext(ctx, `
		INSERT INTO database_refresh_requests (attempt_id, request_key)
		SELECT a.id, ?
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		WHERE a.id = ? AND a.status = 'running' AND s.name = ?
		ON CONFLICT(attempt_id) DO UPDATE SET request_key = database_refresh_requests.request_key
		RETURNING request_key`, hex.EncodeToString(nonce[:]), attemptID, RefreshDatabase).Scan(&key)
	return key, err
}

// RecordDatabaseCandidate saves the outcome or uncertainty reported by the worker.
func (q *Queue) RecordDatabaseCandidate(ctx context.Context, attemptID int64, state string) error {
	var label string
	switch state {
	case "candidate_prepared":
		label = "attempt.database_candidate_prepared"
	case "candidate_uncertain":
		label = "attempt.database_candidate_uncertain"
	case "copy_size_limit":
		label = "attempt.database_candidate_size_limit"
	case "copy_transfer_timeout":
		label = "attempt.database_candidate_transfer_timeout"
	case "source_socket_unavailable", "source_access_denied", "source_export_not_started", "source_export_timeout":
		label = "attempt.database_" + state
	case "not_configured", "candidate_not_configured", "receipts_not_configured", "prefix_mismatch", "shared_server",
		"source_identity_mismatch", "source_layout_unsupported", "target_identity_mismatch", "target_layout_unsupported":
		label = "attempt.database_candidate_blocked"
	default:
		return ErrTransition
	}
	return requireAttemptUpdate(q.db.ExecContext(ctx, `
		INSERT INTO run_events (run_id, event, attempt_id, occurred_at)
		SELECT a.run_id, ?, a.id, ?
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		WHERE a.id = ? AND a.status = 'running' AND s.name = ?`,
		label, time.Now().Unix(), attemptID, RefreshDatabase))
}

type databaseReceiptLookup func(context.Context, int64, string, string) (bool, error)

func (q *Queue) recoverDatabaseCandidates(ctx context.Context, lookup databaseReceiptLookup) error {
	rows, err := q.db.QueryContext(ctx, `
		SELECT a.id, r.site_id, r.workspace, COALESCE(d.request_key, ''), COALESCE((
			SELECT e.event FROM run_events e WHERE e.attempt_id = a.id AND e.run_id = a.run_id
				AND e.event IN ('attempt.database_candidate_prepared', 'attempt.database_candidate_blocked', 'attempt.database_source_socket_unavailable', 'attempt.database_source_access_denied', 'attempt.database_source_export_not_started', 'attempt.database_source_export_timeout', 'attempt.database_receipt_confirmed')
			ORDER BY e.id DESC LIMIT 1), '')
		FROM run_attempts a JOIN runs r ON r.id = a.run_id
		JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		LEFT JOIN database_refresh_requests d ON d.attempt_id = a.id
		WHERE a.status = 'unknown' AND s.name = ? AND r.status = 'paused' AND r.pause_reason = 'reconciliation'
		ORDER BY a.id`, RefreshDatabase)
	if err != nil {
		return err
	}
	defer rows.Close()
	type receipt struct {
		attempt, site         int64
		workspace, key, event string
	}
	var receipts []receipt
	for rows.Next() {
		var item receipt
		if err := rows.Scan(&item.attempt, &item.site, &item.workspace, &item.key, &item.event); err != nil {
			return err
		}
		receipts = append(receipts, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range receipts {
		if item.event == "" {
			if item.key == "" || lookup == nil {
				continue
			}
			verified, err := lookup(ctx, item.site, item.workspace, item.key)
			if err != nil {
				if errors.Is(err, context.Canceled) {
					return err
				}
				log.Printf("look up database candidate receipt for run attempt %d: %v", item.attempt, err)
				continue
			}
			if !verified {
				continue
			}
			item.event = "attempt.database_candidate_prepared"
		}
		outcome := Failed
		if item.event == "attempt.database_candidate_prepared" || item.event == "attempt.database_receipt_confirmed" {
			outcome = Succeeded
		}
		if err := q.Resolve(ctx, item.attempt, outcome); err != nil {
			return err
		}
	}
	return nil
}

// DatabaseCutoverApprovalInput returns the exact candidate for a manager's recheck.
func (q *Queue) DatabaseCutoverApprovalInput(ctx context.Context, actorID, siteID, runID int64) (int64, string, string, error) {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, "", "", err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return 0, "", "", err
	}
	var attempt int64
	var workspace, key string
	err = tx.QueryRowContext(ctx, `
		SELECT a.id, r.workspace, d.request_key
		FROM runs r JOIN run_steps s ON s.run_id = r.id AND s.position = r.current_step
		JOIN run_steps next ON next.run_id = r.id AND next.position = s.position + 1 AND next.name = ?
		JOIN run_attempts a ON a.run_id = r.id AND a.step = s.position AND a.status = 'succeeded'
		JOIN database_refresh_requests d ON d.attempt_id = a.id
		WHERE r.id = ? AND r.site_id = ? AND r.status = 'paused' AND r.pause_reason = 'approval'
			AND s.name = ? AND s.approval_required = 1
		ORDER BY a.id DESC LIMIT 1`, CutoverDatabase, runID, siteID, RefreshDatabase).Scan(&attempt, &workspace, &key)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", "", ErrTransition
	}
	if err != nil {
		return 0, "", "", err
	}
	return attempt, workspace, key, tx.Commit()
}

// ApproveDatabaseCutover releases the gate for the candidate the manager rechecked.
func (q *Queue) ApproveDatabaseCutover(ctx context.Context, actorID, runID, attemptID int64) error {
	return q.approveVerified(ctx, actorID, runID, attemptID, RefreshDatabase, 0)
}

// ApprovedDatabaseCandidate returns the key bound to the recorded manager approval.
func (q *Queue) ApprovedDatabaseCandidate(ctx context.Context, attemptID int64) (string, error) {
	var key string
	err := q.db.QueryRowContext(ctx, `
		SELECT d.request_key `+approvedDatabaseCandidateJoins+`
		AND a.id = ? AND a.status = 'running'
		ORDER BY previous.id DESC LIMIT 1`, CutoverDatabase, attemptID).Scan(&key)
	return key, err
}

const approvedDatabaseCandidateJoins = `
	FROM run_attempts a JOIN runs r ON r.id = a.run_id
	JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
	JOIN run_attempts previous ON previous.run_id = a.run_id AND previous.step = a.step - 1
		AND previous.status = 'succeeded'
	JOIN database_refresh_requests d ON d.attempt_id = previous.id
	WHERE s.name = ? AND EXISTS (SELECT 1 FROM run_events e WHERE e.run_id = a.run_id AND e.attempt_id = previous.id
		AND e.event = 'run.approve_database_cutover')`

func (q *Queue) recoverDatabaseCutovers(ctx context.Context, lookup databaseReceiptLookup) error {
	if lookup == nil {
		return nil
	}
	rows, err := q.db.QueryContext(ctx, `
		SELECT a.id, r.site_id, r.workspace, d.request_key, EXISTS (
			SELECT 1 FROM run_events e WHERE e.run_id = a.run_id AND e.attempt_id = a.id
				AND e.event = 'attempt.database_receipt_confirmed') `+approvedDatabaseCandidateJoins+`
		AND a.status = 'unknown' AND r.status = 'paused' AND r.pause_reason = 'reconciliation'
		ORDER BY a.id`, CutoverDatabase)
	if err != nil {
		return err
	}
	defer rows.Close()
	type cutover struct {
		attempt, site  int64
		workspace, key string
		confirmed      bool
	}
	var interrupted []cutover
	for rows.Next() {
		var item cutover
		if err := rows.Scan(&item.attempt, &item.site, &item.workspace, &item.key, &item.confirmed); err != nil {
			return err
		}
		interrupted = append(interrupted, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range interrupted {
		complete := item.confirmed
		if !complete {
			var err error
			complete, err = lookup(ctx, item.site, item.workspace, item.key)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				log.Printf("look up database cutover receipt for attempt %d: %v", item.attempt, err)
				continue
			}
		}
		if complete {
			if err := q.Resolve(ctx, item.attempt, Succeeded); err != nil {
				return err
			}
		}
	}
	return nil
}

// DatabaseReconciliationInput identifies an interrupted database operation and its receipt key.
func (q *Queue) DatabaseReconciliationInput(ctx context.Context, actorID, siteID, runID int64) (int64, string, string, string, error) {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, "", "", "", err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return 0, "", "", "", err
	}
	var attempt int64
	var stage, workspace, key string
	err = tx.QueryRowContext(ctx, `
		SELECT a.id, s.name, r.workspace, d.request_key
		FROM runs r JOIN run_attempts a ON a.run_id = r.id AND a.step = r.current_step AND a.status = 'unknown'
		JOIN run_steps s ON s.run_id = r.id AND s.position = a.step
		JOIN database_refresh_requests d ON d.attempt_id = CASE WHEN s.name = ? THEN a.id ELSE (
			SELECT p.id FROM run_attempts p JOIN run_events e ON e.attempt_id = p.id AND e.run_id = r.id
			WHERE p.run_id = r.id AND p.step = a.step - 1 AND p.status = 'succeeded'
				AND e.event = 'run.approve_database_cutover'
			ORDER BY p.id DESC LIMIT 1) END
		WHERE r.id = ? AND r.site_id = ? AND r.status = 'paused' AND r.pause_reason = 'reconciliation'
			AND s.name IN (?, ?)`, RefreshDatabase, runID, siteID, RefreshDatabase, CutoverDatabase).
		Scan(&attempt, &stage, &workspace, &key)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", "", "", ErrTransition
	}
	if err != nil {
		return 0, "", "", "", err
	}
	return attempt, stage, workspace, key, tx.Commit()
}

// RecordReconciledDatabase records a manager's receipt verification before resolving the attempt.
func (q *Queue) RecordReconciledDatabase(ctx context.Context, actorID, siteID, attemptID int64, stage string) error {
	if stage != RefreshDatabase && stage != CutoverDatabase {
		return ErrTransition
	}
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return err
	}
	if err := requireAttemptUpdate(tx.ExecContext(ctx, `
		INSERT INTO run_events (run_id, actor_id, event, attempt_id, occurred_at)
		SELECT r.id, ?, 'attempt.database_receipt_confirmed', a.id, ?
		FROM run_attempts a JOIN runs r ON r.id = a.run_id AND r.current_step = a.step
		JOIN run_steps s ON s.run_id = r.id AND s.position = a.step
		WHERE a.id = ? AND r.site_id = ? AND s.name = ? AND a.status = 'unknown'
			AND r.status = 'paused' AND r.pause_reason = 'reconciliation'
			AND NOT EXISTS (SELECT 1 FROM run_events e WHERE e.run_id = r.id AND e.attempt_id = a.id
				AND e.event = 'attempt.database_receipt_confirmed')`,
		actorID, time.Now().Unix(), attemptID, siteID, stage)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return q.Resolve(ctx, attemptID, Succeeded)
}

// DatabaseCutoverBlocker describes a definite pre-swap refusal reported by the broker.
func DatabaseCutoverBlocker(state string) string {
	return runEventLabels["attempt.database_cutover_"+state]
}

// RecordDatabaseCutoverBlocker saves a definite cutover refusal in run history.
func (q *Queue) RecordDatabaseCutoverBlocker(ctx context.Context, attemptID int64, state string) error {
	if DatabaseCutoverBlocker(state) == "" {
		return ErrTransition
	}
	return requireAttemptUpdate(q.db.ExecContext(ctx, `
		INSERT INTO run_events (run_id, event, attempt_id, occurred_at)
		SELECT a.run_id, ?, a.id, ?
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		WHERE a.id = ? AND a.status = 'running' AND s.name IN (?, ?)`,
		"attempt.database_cutover_"+state, time.Now().Unix(), attemptID, RefreshDatabase, CutoverDatabase))
}

// DatabaseRefreshReportState is the observed staging database outcome at report creation.
type DatabaseRefreshReportState string

func (state DatabaseRefreshReportState) Label() string {
	switch state {
	case "activated":
		return "The refreshed database was activated in staging."
	case "prepared":
		return "A staging database candidate was prepared and verified."
	case "failed":
		return "Staging database refresh failed."
	case "unknown":
		return "The staging database refresh outcome needs verification."
	default:
		return ""
	}
}

// The parent report query supplies the run as r.
const reportDatabaseRefreshState = `COALESCE((
	SELECT CASE a.status
		WHEN 'succeeded' THEN CASE s.name WHEN 'cutover_database' THEN 'activated' ELSE 'prepared' END
		WHEN 'failed' THEN 'failed'
		WHEN 'unknown' THEN 'unknown' END
	FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
	WHERE a.run_id = r.id AND s.name IN ('refresh_database', 'cutover_database')
		AND a.status IN ('succeeded', 'failed', 'unknown')
	ORDER BY a.step DESC, a.id DESC LIMIT 1
), '')`

// RecordDatabaseExportCheck saves the production export observation in run history.
func (q *Queue) RecordDatabaseExportCheck(ctx context.Context, attemptID int64, state string, bytes int64) error {
	label := "attempt.database_export_" + state
	if runEventLabels[label] == "" || (state == "exported" && bytes <= 0) || (state != "exported" && bytes != 0) {
		return ErrTransition
	}
	return requireAttemptUpdate(q.db.ExecContext(ctx, `
		INSERT INTO run_events (run_id, event, attempt_id, occurred_at, database_export_bytes)
		SELECT a.run_id, ?, a.id, ?, NULLIF(?, 0)
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		WHERE a.id = ? AND a.status = 'running' AND s.name = ?`,
		label, time.Now().Unix(), bytes, attemptID, CheckDatabaseExport))
}

func (q *Queue) recoverDatabaseExportChecks(ctx context.Context) error {
	rows, err := q.db.QueryContext(ctx, `
		SELECT a.id, COALESCE((
			SELECT CASE e.event WHEN 'attempt.database_export_exported' THEN 'succeeded' ELSE 'failed' END
			FROM run_events e WHERE e.attempt_id = a.id AND e.run_id = a.run_id
				AND e.event GLOB 'attempt.database_export_*'
			ORDER BY e.id DESC LIMIT 1), 'no_effect')
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		WHERE a.status = 'unknown' AND s.name = ? ORDER BY a.id`, CheckDatabaseExport)
	if err != nil {
		return err
	}
	defer rows.Close()
	type observation struct {
		attempt int64
		outcome Outcome
	}
	var pending []observation
	for rows.Next() {
		var item observation
		if err := rows.Scan(&item.attempt, &item.outcome); err != nil {
			return err
		}
		pending = append(pending, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range pending {
		if err := q.Resolve(ctx, item.attempt, item.outcome); err != nil {
			return err
		}
	}
	return nil
}

// CloseUnconfirmedDatabase releases the run while preserving its unknown database outcome.
func (q *Queue) CloseUnconfirmedDatabase(ctx context.Context, actorID, siteID, attemptID int64) error {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return err
	}
	var runID int64
	var step int
	err = tx.QueryRowContext(ctx, `
		SELECT r.id, a.step FROM run_attempts a JOIN runs r ON r.id = a.run_id AND r.current_step = a.step
		JOIN run_steps s ON s.run_id = r.id AND s.position = a.step
		WHERE a.id = ? AND r.site_id = ? AND s.name IN (?, ?) AND a.status = 'unknown'
			AND r.status = 'paused' AND r.pause_reason = 'reconciliation'
			AND NOT EXISTS (SELECT 1 FROM run_events e WHERE e.run_id = r.id AND e.attempt_id = a.id
				AND e.event IN ('attempt.database_candidate_prepared', 'attempt.database_receipt_confirmed'))`,
		attemptID, siteID, RefreshDatabase, CutoverDatabase).Scan(&runID, &step)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrTransition
	}
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	if err := move(ctx, tx, runID, "cancelled", "", step, now); err != nil {
		return err
	}
	if err := event(ctx, tx, runID, actorID, attemptID, "run.database_operation_closed", now); err != nil {
		return err
	}
	return tx.Commit()
}
