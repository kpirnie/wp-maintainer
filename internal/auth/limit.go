// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package auth

import "context"

func (s *Service) reserveAttempt(ctx context.Context, source, username string, now int64) error {
	const window = 300
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, "DELETE FROM login_attempts WHERE starts_at <= ?", now-window); err != nil {
		return err
	}
	limits := [...]struct {
		bucket string
		max    int
	}{{"source:" + source, 30}, {"account:" + username, 8}}
	limited := false
	for _, limit := range limits {
		var attempts int
		err := tx.QueryRowContext(ctx, `
			INSERT INTO login_attempts (bucket, starts_at, attempts) VALUES (?, ?, 1)
			ON CONFLICT (bucket) DO UPDATE SET attempts = MIN(attempts + 1, ?)
			RETURNING attempts`, limit.bucket, now, limit.max+1).Scan(&attempts)
		if err != nil {
			return err
		}
		if attempts > limit.max {
			limited = true
			break
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if limited {
		return ErrRateLimit
	}
	return nil
}
