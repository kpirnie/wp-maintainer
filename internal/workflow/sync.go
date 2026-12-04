// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"crypto/rand"
	"encoding/hex"
)

// SyncPreparation identifies the durable request for a verified production bundle.
type SyncPreparation struct {
	Key      string
	Base     string
	Prepared bool
}

// ReserveSyncPreparation pins the verified production head before asking the broker to build a bundle.
func (q *Queue) ReserveSyncPreparation(ctx context.Context, attemptID int64) (SyncPreparation, error) {
	var random [24]byte
	if _, err := rand.Read(random[:]); err != nil {
		return SyncPreparation{}, err
	}
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return SyncPreparation{}, err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `
		INSERT INTO sync_preparations (run_id, request_key, base_commit)
		SELECT a.run_id, ?, i.production_head
		FROM run_attempts a
		JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		JOIN run_steps first ON first.run_id = a.run_id AND first.position = 0 AND first.name = ?
		JOIN run_attempts pre ON pre.run_id = first.run_id AND pre.step = first.position AND pre.status = 'succeeded'
		JOIN staging_inspections i ON i.attempt_id = pre.id
		WHERE a.id = ? AND a.status = 'running' AND s.name = ?
		AND i.preflight_blocked = 0 AND i.remote_state = 'verified' AND i.production_head <> ''
		ORDER BY pre.id DESC LIMIT 1
		ON CONFLICT(run_id) DO NOTHING`, hex.EncodeToString(random[:]), MaintenancePreflight, attemptID, PrepareProductionSync)
	if err != nil {
		return SyncPreparation{}, err
	}
	var request SyncPreparation
	err = tx.QueryRowContext(ctx, `
		SELECT p.request_key, p.base_commit, p.changed_paths IS NOT NULL
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		JOIN sync_preparations p ON p.run_id = a.run_id
		WHERE a.id = ? AND a.status = 'running' AND s.name = ?`, attemptID, PrepareProductionSync).
		Scan(&request.Key, &request.Base, &request.Prepared)
	if err != nil {
		return SyncPreparation{}, err
	}
	return request, tx.Commit()
}

// SaveSyncPreparation records the broker receipt for the already pinned base.
func (q *Queue) SaveSyncPreparation(ctx context.Context, attemptID int64, base, commit string, paths int) error {
	if paths < 0 || (paths == 0 && commit != "") || (paths > 0 && (len(commit) != len(base) || commit == base)) {
		return ErrTransition
	}
	return requireAttemptUpdate(q.db.ExecContext(ctx, `
		UPDATE sync_preparations SET prepared_commit = ?, changed_paths = ?
		WHERE base_commit = ? AND (changed_paths IS NULL OR (prepared_commit = ? AND changed_paths = ?))
		AND run_id = (
			SELECT a.run_id FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
			WHERE a.id = ? AND a.status = 'running' AND s.name = ?)`,
		commit, paths, base, commit, paths, attemptID, PrepareProductionSync))
}

func (q *Queue) recoverSyncPreparations(ctx context.Context) error {
	rows, err := q.db.QueryContext(ctx, `
		SELECT a.id, CASE WHEN p.changed_paths IS NULL THEN 'no_effect' ELSE 'succeeded' END
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		LEFT JOIN sync_preparations p ON p.run_id = a.run_id
		WHERE a.status = 'unknown' AND s.name = ? ORDER BY a.id`, PrepareProductionSync)
	if err != nil {
		return err
	}
	defer rows.Close()
	type resolution struct {
		id      int64
		outcome Outcome
	}
	var pending []resolution
	for rows.Next() {
		var item resolution
		if err := rows.Scan(&item.id, &item.outcome); err != nil {
			return err
		}
		pending = append(pending, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range pending {
		if err := q.Resolve(ctx, item.id, item.outcome); err != nil {
			return err
		}
	}
	return nil
}
