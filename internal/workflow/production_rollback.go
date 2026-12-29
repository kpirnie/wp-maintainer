// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// RecordProductionRollback records approval or verification against the saved production release.
func (q *Queue) RecordProductionRollback(ctx context.Context, actorID, siteID, runID int64, released, previous, verified string) error {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return err
	}
	var savedRelease, savedPrevious string
	err = tx.QueryRowContext(ctx, `
		SELECT v.production_commit, h.target_head
		FROM review_production_verifications v JOIN review_production_handoffs h ON h.run_id = v.run_id
		JOIN runs r ON r.id = v.run_id
		WHERE r.id = ? AND r.site_id = ? AND r.status = 'completed'`, runID, siteID).
		Scan(&savedRelease, &savedPrevious)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrTransition
	}
	if err != nil {
		return err
	}
	if savedRelease != released || savedPrevious != previous || released == previous || verified == released {
		return ErrTransition
	}
	now := time.Now().Unix()
	label := "review.production_rollback_approved"
	if verified == "" {
		err = requireAttemptUpdate(tx.ExecContext(ctx, `
			INSERT INTO production_code_rollbacks (run_id, approved_by, approved_at)
			VALUES (?, ?, ?) ON CONFLICT(run_id) DO NOTHING`, runID, actorID, now))
	} else {
		label = "review.production_rollback_verified"
		err = requireAttemptUpdate(tx.ExecContext(ctx, `
			UPDATE production_code_rollbacks SET verified_commit = ?, verified_by = ?, verified_at = ?
			WHERE run_id = ? AND verified_commit IS NULL`, verified, actorID, now, runID))
	}
	if err != nil {
		return err
	}
	if err := event(ctx, tx, runID, actorID, 0, label, now); err != nil {
		return err
	}
	return tx.Commit()
}
