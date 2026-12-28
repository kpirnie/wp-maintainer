// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"time"
)

// ReserveDatabaseCandidate saves the receipt key before the broker may write data.
func (q *Queue) ReserveDatabaseCandidate(ctx context.Context, attemptID int64) (string, error) {
	var nonce [24]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	var key string
	err := q.db.QueryRowContext(ctx, `
		INSERT INTO database_refresh_requests (attempt_id, request_key)
		SELECT a.id, ?
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		WHERE a.id = ? AND a.status = 'running' AND s.name = ?
		ON CONFLICT(attempt_id) DO UPDATE SET request_key = database_refresh_requests.request_key
		RETURNING request_key`, hex.EncodeToString(nonce[:]), attemptID, RefreshDatabase).Scan(&key)
	return key, err
}

// RecordDatabaseCandidate saves a definite broker outcome before the attempt finishes.
func (q *Queue) RecordDatabaseCandidate(ctx context.Context, attemptID int64, state string) error {
	var label string
	switch state {
	case "candidate_prepared":
		label = "attempt.database_candidate_prepared"
	case "not_configured", "candidate_not_configured", "receipts_not_configured", "prefix_mismatch", "shared_server",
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

type databaseReceiptLookup func(context.Context, int64, string, string) (bool, error)

func (q *Queue) recoverDatabaseCandidates(ctx context.Context, lookup databaseReceiptLookup) error {
	rows, err := q.db.QueryContext(ctx, `
		SELECT a.id, r.site_id, r.workspace, COALESCE(d.request_key, ''), COALESCE((
			SELECT e.event FROM run_events e WHERE e.attempt_id = a.id AND e.run_id = a.run_id
				AND e.event IN ('attempt.database_candidate_prepared', 'attempt.database_candidate_blocked')
			ORDER BY e.id DESC LIMIT 1), '')
		FROM run_attempts a JOIN runs r ON r.id = a.run_id
		JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		LEFT JOIN database_refresh_requests d ON d.attempt_id = a.id
		WHERE a.status = 'unknown' AND s.name = ?
		ORDER BY a.id`, RefreshDatabase)
	if err != nil {
		return err
	}
	defer rows.Close()
	type receipt struct {
		attempt, site         int64
		workspace, key, event string
	}
	var receipts []receipt
	for rows.Next() {
		var item receipt
		if err := rows.Scan(&item.attempt, &item.site, &item.workspace, &item.key, &item.event); err != nil {
			return err
		}
		receipts = append(receipts, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range receipts {
		if item.event == "" {
			if item.key == "" || lookup == nil {
				continue
			}
			verified, err := lookup(ctx, item.site, item.workspace, item.key)
			if err != nil {
				if errors.Is(err, context.Canceled) {
					return err
				}
				log.Printf("look up database candidate receipt for run attempt %d: %v", item.attempt, err)
				continue
			}
			if !verified {
				continue
			}
			item.event = "attempt.database_candidate_prepared"
		}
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
