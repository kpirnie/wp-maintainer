// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/kpirnie/wp-maintainer/internal/schedule"
)

// ErrOverrideReason indicates an invalid emergency blackout override reason.
var ErrOverrideReason = errors.New("provide a reason of 1 to 500 characters for the emergency override")

// OverrideBlackout records a one-run exception for an administrator. It does not release approval or operator pauses.
func (q *Queue) OverrideBlackout(ctx context.Context, actorID, runID int64, reason string) error {
	reason = strings.TrimSpace(reason)
	if reason == "" || !utf8.ValidString(reason) || utf8.RuneCountInString(reason) > 500 ||
		strings.ContainsFunc(reason, unicode.IsControl) {
		return ErrOverrideReason
	}
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var admin bool
	err = tx.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM accounts WHERE id = ? AND role = 'admin' AND disabled_at IS NULL)`,
		actorID).Scan(&admin)
	if err != nil {
		return err
	}
	if !admin {
		return ErrForbidden
	}
	now := time.Now().Unix()
	var id int64
	err = tx.QueryRowContext(ctx, `
		INSERT INTO run_blackout_overrides (run_id, actor_id, reason, created_at)
		SELECT id, ?, ?, ? FROM runs WHERE id = ? AND status IN `+active+`
		ON CONFLICT DO NOTHING RETURNING run_id`, actorID, reason, now, runID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrTransition
	}
	if err != nil {
		return err
	}
	if err := event(ctx, tx, runID, actorID, 0, "run.blackout_override", now); err != nil {
		return err
	}
	if err := setBlackoutHold(ctx, tx, runID, false, now); err != nil {
		return err
	}
	return tx.Commit()
}

func refreshBlackoutHold(ctx context.Context, tx *sql.Tx, runID, siteID, now int64) (bool, error) {
	var override bool
	err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM run_blackout_overrides WHERE run_id = ?)`, runID).Scan(&override)
	if err != nil {
		return false, err
	}
	blocked := false
	if !override {
		blocked, err = schedule.Blocked(ctx, tx, siteID, time.Unix(now, 0))
		if err != nil {
			return false, err
		}
	}
	return blocked, setBlackoutHold(ctx, tx, runID, blocked, now)
}

func setBlackoutHold(ctx context.Context, tx *sql.Tx, runID int64, blocked bool, now int64) error {
	query, kind := "UPDATE runs SET blackout_held_at = NULL WHERE id = ? AND blackout_held_at IS NOT NULL", "run.blackout_released"
	args := []any{runID}
	if blocked {
		query, kind = "UPDATE runs SET blackout_held_at = ? WHERE id = ? AND blackout_held_at IS NULL", "run.blackout_held"
		args = []any{now, runID}
	}
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil || count == 0 {
		return err
	}
	return event(ctx, tx, runID, 0, 0, kind, now)
}
