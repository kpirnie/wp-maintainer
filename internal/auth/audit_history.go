// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package auth

import (
	"context"
	"time"
)

// AuditEvent is an administrative audit record with its operator and time.
type AuditEvent struct {
	ID                     int64
	Action, Subject, Actor string
	At                     time.Time
}

// AuditHistory returns the newest records before a cursor for an active administrator.
func (s *Service) AuditHistory(ctx context.Context, actorID, before int64, action string, limit int) ([]AuditEvent, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := requireAdmin(ctx, tx, actorID); err != nil {
		return nil, err
	}
	query := `
		SELECT e.id, e.action, e.subject, COALESCE(operator.username, ''), e.occurred_at
		FROM audit_events e LEFT JOIN accounts operator ON operator.id = e.actor_id
		WHERE (? = 0 OR e.id < ?)`
	args := []any{before, before}
	if action != "" {
		query += " AND e.action = ?"
		args = append(args, action)
	}
	rows, err := tx.QueryContext(ctx, query+" ORDER BY e.id DESC LIMIT ?", append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var records []AuditEvent
	for rows.Next() {
		var record AuditEvent
		var occurred int64
		if err := rows.Scan(&record.ID, &record.Action, &record.Subject, &record.Actor, &occurred); err != nil {
			return nil, err
		}
		record.At = time.Unix(occurred, 0).UTC()
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return records, tx.Commit()
}
