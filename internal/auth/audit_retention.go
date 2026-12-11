// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package auth

import (
	"context"
	"fmt"
	"log"
	"time"
)

// RunAuditRetention checks administrative audit expiry on startup and after each hourly tick.
func (s *Service) RunAuditRetention(ctx context.Context, days int) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		if err := s.expireAuditHistory(ctx, time.Now().UTC(), days); err != nil && ctx.Err() == nil {
			log.Printf("expire administrator audit history: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) expireAuditHistory(ctx context.Context, now time.Time, days int) error {
	if days < 1 || days > 3650 {
		return fmt.Errorf("audit retention must be between 1 and 3650 days")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `
		INSERT INTO audit_retention_cursor (singleton, finished_date) VALUES (1, ?)
		ON CONFLICT(singleton) DO UPDATE SET finished_date = excluded.finished_date
		WHERE audit_retention_cursor.finished_date < excluded.finished_date`, now.Format(time.DateOnly))
	if err != nil {
		return err
	}
	daysUpdated, err := result.RowsAffected()
	if err != nil || daysUpdated == 0 {
		return err
	}
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	cutoff := midnight.AddDate(0, 0, -days)
	// The bootstrap marker is part of the loopback enrollment guard.
	deleted, err := tx.ExecContext(ctx, "DELETE FROM audit_events WHERE occurred_at < ? AND action <> 'account.bootstrap'", cutoff.Unix())
	if err != nil {
		return err
	}
	count, err := deleted.RowsAffected()
	if err != nil {
		return err
	}
	if count != 0 {
		subject := fmt.Sprintf("before=%s events=%d", cutoff.Format(time.DateOnly), count)
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO audit_events (action, subject, occurred_at) VALUES ('audit.expired', ?, ?)`,
			subject, now.Unix()); err != nil {
			return err
		}
	}
	return tx.Commit()
}
