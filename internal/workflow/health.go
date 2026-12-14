// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
)

// HealthURL returns the environment URL pinned to a running health check.
func (q *Queue) HealthURL(ctx context.Context, attemptID int64, stage string) (string, error) {
	var url string
	err := q.db.QueryRowContext(ctx, `
		SELECT CASE s.name WHEN ? THEN c.local_url WHEN ? THEN c.public_staging_url ELSE c.live_url END
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		JOIN runs r ON r.id = a.run_id
		JOIN site_configurations c ON c.site_id = r.site_id AND c.revision = r.configuration_revision
		WHERE a.id = ? AND a.status = 'running' AND s.name = ? AND s.name IN (?, ?, ?)`,
		StagingHealth, PublicStagingHealth, attemptID, stage, StagingHealth, PublicStagingHealth, ProductionHealth).Scan(&url)
	return url, err
}

// LocalStagingApprovalInput reads the successful local health attempt and its pinned URL for rechecking.
func (q *Queue) LocalStagingApprovalInput(ctx context.Context, actorID, siteID, runID int64) (int64, string, string, error) {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, "", "", err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return 0, "", "", err
	}
	var attemptID int64
	var workspace, url string
	err = tx.QueryRowContext(ctx, `
		SELECT a.id, r.workspace, c.local_url FROM runs r
		JOIN site_configurations c ON c.site_id = r.site_id AND c.revision = r.configuration_revision
		JOIN run_steps step ON step.run_id = r.id AND step.position = r.current_step
		JOIN run_attempts a ON a.run_id = r.id AND a.step = step.position AND a.status = 'succeeded'
		JOIN health_checks h ON h.attempt_id = a.id AND h.state = 'response' AND h.http_status BETWEEN 200 AND 299
		WHERE r.id = ? AND r.site_id = ? AND r.status = 'paused' AND r.pause_reason = 'approval'
			AND step.name = ? AND step.approval_required = 1
		ORDER BY a.id DESC LIMIT 1`, runID, siteID, StagingHealth).Scan(&attemptID, &workspace, &url)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", "", ErrTransition
	}
	if err != nil {
		return 0, "", "", err
	}
	return attemptID, workspace, url, tx.Commit()
}

// HealthCheck records the broker's HTTP observation without storing the URL or response body.
type HealthCheck struct {
	State       string
	HTTPStatus  int
	Revision    string
	URLMismatch bool
}

// Passed reports whether the registered endpoint returned HTTP 2xx.
func (c HealthCheck) Passed() bool {
	return c.State == "response" && c.HTTPStatus >= http.StatusOK && c.HTTPStatus < http.StatusMultipleChoices
}

// SaveHealthCheck records the observation for a running health check attempt.
func (q *Queue) SaveHealthCheck(ctx context.Context, attemptID int64, check HealthCheck) error {
	return requireAttemptUpdate(q.db.ExecContext(ctx, `
		INSERT INTO health_checks (attempt_id, state, http_status, deployment_revision, url_mismatch)
		SELECT a.id, ?, ?, ?, ? FROM run_attempts a
		JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		WHERE a.id = ? AND a.status = 'running' AND s.name IN (?, ?, ?)`,
		check.State, check.HTTPStatus, check.Revision, check.URLMismatch, attemptID, StagingHealth, PublicStagingHealth, ProductionHealth))
}

func (q *Queue) recoverHealthChecks(ctx context.Context) error {
	rows, err := q.db.QueryContext(ctx, `
		SELECT a.id, COALESCE(h.state, ''), COALESCE(h.http_status, 0)
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		LEFT JOIN health_checks h ON h.attempt_id = a.id
		WHERE a.status = 'unknown' AND s.name IN (?, ?, ?) ORDER BY a.id`,
		StagingHealth, PublicStagingHealth, ProductionHealth)
	if err != nil {
		return err
	}
	defer rows.Close()
	type resolution struct {
		id    int64
		check HealthCheck
	}
	var pending []resolution
	for rows.Next() {
		var item resolution
		if err := rows.Scan(&item.id, &item.check.State, &item.check.HTTPStatus); err != nil {
			return err
		}
		pending = append(pending, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range pending {
		outcome := Failed
		switch {
		case item.check.State == "":
			outcome = NoEffect
		case item.check.Passed():
			outcome = Succeeded
		}
		if err := q.Resolve(ctx, item.id, outcome); err != nil {
			return err
		}
	}
	return nil
}
