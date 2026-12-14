// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"time"
)

// VisualCheck is the durable booking state for a run's Visual Regressor stage.
type VisualCheck struct {
	Key, LiveURL, StagingURL string
	ExpectedRevision         string
	ProjectID, RemoteRunID   uint64
	Outcome                  Outcome
}

// PrepareVisualCheck loads or reserves a request key before any external booking.
func (q *Queue) PrepareVisualCheck(ctx context.Context, attemptID int64, endpoint string) (VisualCheck, error) {
	var random [24]byte
	if _, err := rand.Read(random[:]); err != nil {
		return VisualCheck{}, err
	}
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return VisualCheck{}, err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `
		INSERT INTO visual_checks (run_id, endpoint, request_key)
		SELECT a.run_id, ?, ? FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		WHERE a.id = ? AND a.status = 'running' AND s.name = ?
		ON CONFLICT(run_id) DO NOTHING`, endpoint, hex.EncodeToString(random[:]), attemptID, VerifyUpdates)
	if err != nil {
		return VisualCheck{}, err
	}

	var check VisualCheck
	var savedEndpoint, project, remote string
	err = tx.QueryRowContext(ctx, `
		SELECT v.endpoint, v.request_key, v.project_id, v.remote_run_id, v.outcome, c.live_url, c.public_staging_url,
			COALESCE(review.reviewed_commit, '')
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		JOIN runs r ON r.id = a.run_id
		JOIN site_configurations c ON c.site_id = r.site_id AND c.revision = r.configuration_revision
		JOIN visual_checks v ON v.run_id = r.id
		LEFT JOIN review_visual_checks review ON review.check_run_id = r.id
		WHERE a.id = ? AND a.status = 'running' AND s.name = ?`, attemptID, VerifyUpdates).
		Scan(&savedEndpoint, &check.Key, &project, &remote, &check.Outcome, &check.LiveURL, &check.StagingURL, &check.ExpectedRevision)
	if err != nil {
		return VisualCheck{}, err
	}
	// The same key can be safely retried only at the original service.
	if savedEndpoint != endpoint {
		return VisualCheck{}, errors.New("Visual Regressor endpoint changed after booking preparation")
	}
	if project != "" {
		check.ProjectID, err = strconv.ParseUint(project, 10, 64)
		if err != nil {
			return VisualCheck{}, err
		}
	}
	if remote != "" {
		check.RemoteRunID, err = strconv.ParseUint(remote, 10, 64)
		if err != nil {
			return VisualCheck{}, err
		}
	}
	return check, tx.Commit()
}

// VisualReportReceipt resolves an authorized saved visual run for the original provider endpoint.
func (q *Queue) VisualReportReceipt(ctx context.Context, actorID, siteID, runID int64, endpoint string) (uint64, uint64, error) {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return 0, 0, err
	}
	var project, remote string
	err = tx.QueryRowContext(ctx, `
		SELECT v.project_id, v.remote_run_id FROM visual_checks v JOIN runs r ON r.id = v.run_id
		WHERE r.id = ? AND r.site_id = ? AND v.endpoint = ?
			AND r.status IN ('completed', 'failed') AND v.outcome IN ('succeeded', 'failed')
			AND v.project_id <> '' AND v.remote_run_id <> ''`, runID, siteID, endpoint).Scan(&project, &remote)
	if err != nil {
		return 0, 0, err
	}
	projectID, projectErr := strconv.ParseUint(project, 10, 64)
	remoteID, remoteErr := strconv.ParseUint(remote, 10, 64)
	if projectErr != nil || remoteErr != nil || projectID == 0 || remoteID == 0 {
		return 0, 0, ErrTransition
	}
	return projectID, remoteID, tx.Commit()
}

func bindReviewVisualCheck(ctx context.Context, tx *sql.Tx, checkRunID, reviewRunID int64) error {
	return requireAttemptUpdate(tx.ExecContext(ctx, `
		INSERT INTO review_visual_checks (check_run_id, review_run_id, reviewed_commit)
		SELECT check_run.id, review.id, published.commit_hash
		FROM runs check_run JOIN runs review ON review.site_id = check_run.site_id
			AND review.configuration_revision = check_run.configuration_revision AND review.workspace = check_run.workspace
		JOIN review_publications published ON published.run_id = review.id
		LEFT JOIN review_staging_approvals approved ON approved.run_id = review.id
		WHERE check_run.id = ? AND review.id = ? AND review.status = 'completed'
			AND approved.run_id IS NULL AND published.staging_checked_head = published.commit_hash
			AND published.deployment_revision = published.commit_hash`, checkRunID, reviewRunID))
}

// PinVisualProject records the associated project before sending an external request.
func (q *Queue) PinVisualProject(ctx context.Context, attemptID int64, projectID uint64) error {
	if projectID == 0 {
		return ErrTransition
	}
	project := strconv.FormatUint(projectID, 10)
	return requireAttemptUpdate(q.db.ExecContext(ctx, `
		UPDATE visual_checks SET project_id = ?
		WHERE (project_id = '' OR project_id = ?) AND outcome = '' AND run_id = (
			SELECT a.run_id FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
			WHERE a.id = ? AND a.status = 'running' AND s.name = ?)`, project, project, attemptID, VerifyUpdates))
}

// SaveVisualReceipt records a remote run ID without permitting a conflicting receipt.
func (q *Queue) SaveVisualReceipt(ctx context.Context, attemptID int64, projectID, remoteID uint64) error {
	if projectID == 0 || remoteID == 0 {
		return ErrTransition
	}
	remote := strconv.FormatUint(remoteID, 10)
	return requireAttemptUpdate(q.db.ExecContext(ctx, `
		UPDATE visual_checks SET remote_run_id = ?
		WHERE project_id = ? AND (remote_run_id = '' OR remote_run_id = ?) AND outcome = '' AND run_id = (
			SELECT a.run_id FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
			WHERE a.id = ? AND a.status = 'running' AND s.name = ?)`,
		remote, strconv.FormatUint(projectID, 10), remote, attemptID, VerifyUpdates))
}

// VisualSummary records the evidence used to decide the outcome of the visual check.
type VisualSummary struct {
	Reason           string `json:"reason"`
	Verdict          string `json:"verdict,omitempty"`
	Total            int    `json:"total"`
	Done             int    `json:"done"`
	Passed           int    `json:"passed"`
	Warned           int    `json:"warned"`
	Failed           int    `json:"failed"`
	Errored          int    `json:"errored"`
	CaptureErrors    int    `json:"capture_errors"`
	Incomplete       bool   `json:"incomplete"`
	SpiderIncomplete bool   `json:"spider_incomplete"`
}

// SaveVisualOutcome records the terminal result and the evidence used before resolving the attempt.
func (q *Queue) SaveVisualOutcome(ctx context.Context, attemptID int64, outcome Outcome, summary VisualSummary) error {
	if outcome != Succeeded && outcome != Failed {
		return ErrTransition
	}
	payload, err := json.Marshal(summary)
	if err != nil {
		return err
	}
	return requireAttemptUpdate(q.db.ExecContext(ctx, `
		UPDATE visual_checks SET outcome = ?, summary = ?
		WHERE (outcome = '' OR (outcome = ? AND summary = ?)) AND (? = 'failed' OR remote_run_id <> '') AND run_id = (
			SELECT a.run_id FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
			WHERE a.id = ? AND a.status = 'running' AND s.name = ?)`, outcome, string(payload), outcome, string(payload), outcome, attemptID, VerifyUpdates))
}

func requireAttemptUpdate(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrTransition
	}
	return nil
}

func (q *Queue) recoverVisualChecks(ctx context.Context) error {
	rows, err := q.db.QueryContext(ctx, `
		SELECT a.id, COALESCE(NULLIF(v.outcome, ''), 'no_effect')
		FROM run_attempts a
		JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		LEFT JOIN visual_checks v ON v.run_id = a.run_id
		WHERE a.status = 'unknown' AND s.name = ?
		AND (v.outcome <> '' OR v.remote_run_id <> '' OR COALESCE(v.project_id, '') = '')
		ORDER BY a.id`, VerifyUpdates)
	if err != nil {
		return err
	}
	defer rows.Close()
	type resolution struct {
		attempt int64
		outcome Outcome
	}
	var pending []resolution
	for rows.Next() {
		var item resolution
		if err := rows.Scan(&item.attempt, &item.outcome); err != nil {
			return err
		}
		pending = append(pending, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// A saved receipt makes the next attempt a status poll. A pinned project without
	// a receipt may already have booked a run, so leave it paused for reconciliation.
	for _, item := range pending {
		if err := q.Resolve(ctx, item.attempt, item.outcome); err != nil {
			return err
		}
	}
	return nil
}

func resumeVisualPolling(ctx context.Context, tx *sql.Tx, runID int64, step int, now int64) error {
	var attemptID int64
	// Only a saved receipt permits retrying without making another booking.
	err := tx.QueryRowContext(ctx, `
		UPDATE run_attempts SET status = 'no_effect', ended_at = ?
		WHERE run_id = ? AND step = ? AND status = 'unknown' AND EXISTS (
			SELECT 1 FROM runs r JOIN run_steps s ON s.run_id = r.id AND s.position = r.current_step
			JOIN visual_checks v ON v.run_id = r.id
			WHERE r.id = run_attempts.run_id AND r.interrupted_status <> 'cancelling'
				AND s.name = ? AND v.remote_run_id <> '' AND v.outcome = '')
		RETURNING id`, now, runID, step, VerifyUpdates).Scan(&attemptID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrTransition
	}
	if err != nil {
		return err
	}
	if err := advance(ctx, tx, runID, step, false, now); err != nil {
		return err
	}
	return event(ctx, tx, runID, 0, attemptID, "attempt.no_effect", now)
}

func cancelVisualPolling(ctx context.Context, tx *sql.Tx, runID int64, step int, now int64) (bool, error) {
	var attemptID int64
	err := tx.QueryRowContext(ctx, `
		UPDATE run_attempts SET status = 'failed', ended_at = ?
		WHERE run_id = ? AND step = ? AND status = 'unknown' AND EXISTS (
			SELECT 1 FROM run_steps s JOIN visual_checks v ON v.run_id = s.run_id
			WHERE s.run_id = run_attempts.run_id AND s.position = run_attempts.step AND s.name = ?
				AND v.remote_run_id <> '' AND v.outcome = '')
		RETURNING id`, now, runID, step, VerifyUpdates).Scan(&attemptID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// Record the local decision without changing the saved receipt or claiming a remote cancellation.
	if _, err := tx.ExecContext(ctx, `
		UPDATE visual_checks SET outcome = 'failed', summary = json_object('reason', 'polling_cancelled')
		WHERE run_id = ?`, runID); err != nil {
		return false, err
	}
	if err := move(ctx, tx, runID, "cancelled", "", step, now); err != nil {
		return false, err
	}
	return true, event(ctx, tx, runID, 0, attemptID, "attempt.failed", now)
}

// AbandonVisualBooking records a failed local check when its remote booking cannot be identified.
func (q *Queue) AbandonVisualBooking(ctx context.Context, actorID, siteID, runID int64) error {
	summary, err := json.Marshal(VisualSummary{Reason: "booking_abandoned"})
	if err != nil {
		return err
	}
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return err
	}
	var attemptID int64
	err = tx.QueryRowContext(ctx, `
		SELECT a.id FROM runs r
		JOIN run_steps s ON s.run_id = r.id AND s.position = r.current_step AND s.name = ?
		JOIN run_attempts a ON a.run_id = r.id AND a.step = r.current_step AND a.status = 'unknown'
		JOIN visual_checks v ON v.run_id = r.id AND v.project_id <> '' AND v.remote_run_id = '' AND v.outcome = ''
		WHERE r.id = ? AND r.site_id = ? AND r.status = 'paused' AND r.pause_reason = 'reconciliation'`,
		VerifyUpdates, runID, siteID).Scan(&attemptID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrTransition
	}
	if err != nil {
		return err
	}
	if err := requireAttemptUpdate(tx.ExecContext(ctx, `
		UPDATE visual_checks SET outcome = 'failed', summary = ? WHERE run_id = ?`, string(summary), runID)); err != nil {
		return err
	}
	if err := event(ctx, tx, runID, actorID, attemptID, "visual.booking_abandoned", time.Now().Unix()); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// Recovery can resolve the durable failure if the process stops here.
	return q.Resolve(ctx, attemptID, Failed)
}
