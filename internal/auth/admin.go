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

var (
	// ErrAdminRequired indicates that an operation requires an active administrator.
	ErrAdminRequired = errors.New("administrator access required")
	// ErrAccountInput indicates invalid account metadata or password.
	ErrAccountInput = errors.New("invalid username, role, or password")
	// ErrUsernameTaken indicates that the requested username already exists.
	ErrUsernameTaken = errors.New("username already exists")
	// ErrAccountMissing indicates that the specified account does not exist.
	ErrAccountMissing = errors.New("account not found")
)

type accountQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func requireAdmin(ctx context.Context, q accountQuerier, id int64) error {
	var ok bool
	err := q.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM accounts WHERE id = ? AND role = 'admin' AND disabled_at IS NULL)`,
		id).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return ErrAdminRequired
	}
	return nil
}

// Accounts returns an administrators-only page of local accounts.
func (s *Service) Accounts(ctx context.Context, actorID, afterID int64) ([]Principal, error) {
	if err := requireAdmin(ctx, s.db, actorID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT target.id, target.username, target.role FROM accounts target
		JOIN accounts actor ON actor.id = ? AND actor.role = 'admin' AND actor.disabled_at IS NULL
		WHERE target.id > ? ORDER BY target.id LIMIT 100`, actorID, afterID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var accounts []Principal
	for rows.Next() {
		var account Principal
		if err := rows.Scan(&account.ID, &account.Username, &account.Role); err != nil {
			return nil, err
		}
		accounts = append(accounts, account)
	}
	return accounts, rows.Err()
}

// CreateAccount creates an account that must complete TOTP enrollment before signing in.
func (s *Service) CreateAccount(ctx context.Context, actorID int64, username, role string, password []byte) (Enrollment, error) {
	username = normalizeUsername(username)
	if username == "" || (role != "admin" && role != "manager" && role != "user") {
		return Enrollment{}, ErrAccountInput
	}
	return s.issueEnrollment(ctx, actorID, password, "account.create", func(tx *sql.Tx, hash string, now int64) (int64, error) {
		var id int64
		err := tx.QueryRowContext(ctx, `
			INSERT INTO accounts (username, password_hash, role, created_at) VALUES (?, ?, ?, ?)
			ON CONFLICT(username) DO NOTHING RETURNING id`, username, hash, role, now).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrUsernameTaken
		}
		return id, err
	})
}

// ResetAccount replaces the password and factor and revokes all prior sessions and recovery codes.
func (s *Service) ResetAccount(ctx context.Context, actorID, accountID int64, password []byte) (Enrollment, error) {
	if accountID <= 0 {
		return Enrollment{}, ErrAccountMissing
	}
	return s.issueEnrollment(ctx, actorID, password, "account.reset", func(tx *sql.Tx, hash string, _ int64) (int64, error) {
		var id int64
		err := tx.QueryRowContext(ctx, "UPDATE accounts SET password_hash = ? WHERE id = ? RETURNING id",
			hash, accountID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrAccountMissing
		}
		return id, err
	})
}

func (s *Service) issueEnrollment(ctx context.Context, actorID int64, password []byte, action string, change func(*sql.Tx, string, int64) (int64, error)) (Enrollment, error) {
	if len(password) < 12 || len(password) > 1024 {
		return Enrollment{}, ErrAccountInput
	}
	if err := requireAdmin(ctx, s.db, actorID); err != nil {
		return Enrollment{}, err
	}

	select {
	case s.hashSlots <- struct{}{}:
	default:
		return Enrollment{}, ErrRateLimit
	}
	hash, err := hashPassword(password)
	<-s.hashSlots
	if err != nil {
		return Enrollment{}, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Enrollment{}, err
	}
	defer tx.Rollback()
	if err := requireAdmin(ctx, tx, actorID); err != nil {
		return Enrollment{}, err
	}
	now := time.Now().Unix()
	accountID, err := change(tx, hash, now)
	if err != nil {
		return Enrollment{}, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE account_id = ?", accountID); err != nil {
		return Enrollment{}, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM recovery_codes WHERE account_id = ?", accountID); err != nil {
		return Enrollment{}, err
	}
	enrollment, err := s.provisionFactor(ctx, tx, accountID)
	if err != nil {
		return Enrollment{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO audit_events (actor_id, action, subject, occurred_at) VALUES (?, ?, ?, ?)`,
		actorID, action, "account:"+strconv.FormatInt(accountID, 10), now); err != nil {
		return Enrollment{}, err
	}
	if err := tx.Commit(); err != nil {
		return Enrollment{}, err
	}
	return enrollment, nil
}
