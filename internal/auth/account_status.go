// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package auth

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"
)

// ErrSelfDisable indicates an administrator tried to disable their own account.
var ErrSelfDisable = errors.New("you cannot disable the account you are signed in with")

// SetAccountDisabled changes sign-in availability and revokes existing sessions when disabling.
func (s *Service) SetAccountDisabled(ctx context.Context, actorID, targetID int64, disabled bool) (string, error) {
	if disabled && actorID == targetID {
		return "", ErrSelfDisable
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := requireAdmin(ctx, tx, actorID); err != nil {
		return "", err
	}

	var username string
	var current bool
	err = tx.QueryRowContext(ctx, "SELECT username, disabled_at IS NOT NULL FROM accounts WHERE id = ?", targetID).Scan(&username, &current)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrAccountMissing
	}
	if err != nil {
		return "", err
	}
	if disabled == current {
		return username, nil
	}

	action := "account.restore"
	var at sql.NullInt64
	now := time.Now().Unix()
	if disabled {
		action = "account.disable"
		at = sql.NullInt64{Int64: now, Valid: true}
		if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE account_id = ?", targetID); err != nil {
			return "", err
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE accounts SET disabled_at = ? WHERE id = ?", at, targetID); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO audit_events (actor_id, action, subject, occurred_at) VALUES (?, ?, ?, ?)`,
		actorID, action, "account:"+strconv.FormatInt(targetID, 10), now); err != nil {
		return "", err
	}
	return username, tx.Commit()
}
