// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"time"
)

// RecordDatabaseCandidate saves a definite broker outcome before the attempt finishes.
func (q *Queue) RecordDatabaseCandidate(ctx context.Context, attemptID int64, state string) error {
	var label string
	switch state {
	case "candidate_prepared":
		label = "attempt.database_candidate_prepared"
	case "not_configured", "candidate_not_configured", "prefix_mismatch", "shared_server",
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

func (q *Queue) recoverDatabaseCandidates(ctx context.Context) error {
	rows, err := q.db.QueryContext(ctx, `
		SELECT a.id, e.event
		FROM run_attempts a JOIN run_events e ON e.attempt_id = a.id AND e.run_id = a.run_id
		JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		WHERE a.status = 'unknown' AND s.name = ?
			AND e.event IN ('attempt.database_candidate_prepared', 'attempt.database_candidate_blocked')
		ORDER BY a.id`, RefreshDatabase)
	if err != nil {
		return err
	}
	defer rows.Close()
	type receipt struct {
		attempt int64
		event   string
	}
	var receipts []receipt
	for rows.Next() {
		var item receipt
		if err := rows.Scan(&item.attempt, &item.event); err != nil {
			return err
		}
		receipts = append(receipts, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range receipts {
		outcome := Failed
		if item.event == "attempt.database_candidate_prepared" {
			outcome = Succeeded
		}
		if err := q.Resolve(ctx, item.attempt, outcome); err != nil {
			return err
		}
	}
	return nil
}
