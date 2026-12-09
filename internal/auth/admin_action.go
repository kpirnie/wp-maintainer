// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package auth

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/secrets"
)

// AuthorizeAdminAction verifies fresh credentials and performs one action in the same transaction as factor consumption.
func (s *Service) AuthorizeAdminAction(ctx context.Context, source string, actor Principal, password []byte, factor string, apply func(*sql.Tx) error) error {
	now := time.Now().UTC()
	if actor.Role != "admin" || len(source) == 0 || len(source) > 128 || len(password) > 1024 || len(factor) != 6 {
		return ErrCredentials
	}
	if err := s.reserveAttempt(ctx, source, actor.Username, now.Unix()); err != nil {
		return err
	}
	select {
	case s.hashSlots <- struct{}{}:
		defer func() { <-s.hashSlots }()
	default:
		return ErrRateLimit
	}
	var hash string
	var ref secrets.Ref
	err := s.db.QueryRowContext(ctx, `
		SELECT a.password_hash, f.secret_scope, f.secret_name, f.secret_version
		FROM accounts a JOIN account_factors f ON f.account_id = a.id
		WHERE a.id = ? AND a.role = 'admin' AND a.disabled_at IS NULL AND f.enrollment_verified_at IS NOT NULL`, actor.ID).
		Scan(&hash, &ref.Scope, &ref.Name, &ref.Version)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if !checkPassword(hash, password) || err != nil {
		return ErrCredentials
	}
	secret, err := s.vault.Resolve(ctx, ref)
	if err != nil {
		return err
	}
	defer clear(secret)
	counter, valid := totpCounter(secret, factor, now)
	if !valid {
		return ErrCredentials
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Reject a credential change between verification and the protected action.
	var current bool
	err = tx.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM accounts a JOIN account_factors f ON f.account_id = a.id
			WHERE a.id = ? AND a.role = 'admin' AND a.disabled_at IS NULL AND a.password_hash = ?
				AND f.secret_scope = ? AND f.secret_name = ? AND f.secret_version = ? AND f.enrollment_verified_at IS NOT NULL)`,
		actor.ID, hash, ref.Scope, ref.Name, ref.Version).Scan(&current)
	if err != nil {
		return err
	}
	if !current {
		return ErrCredentials
	}
	if err := consumeFactor(ctx, tx, actor.ID, factor, counter, now.Unix()); err != nil {
		return err
	}
	if err := apply(tx); err != nil {
		return err
	}
	return tx.Commit()
}
