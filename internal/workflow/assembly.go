// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"encoding/hex"
)

// SaveAssembly records an incremental bundle receipt based on the original staging commit.
func (q *Queue) SaveAssembly(ctx context.Context, attemptID int64, base, key, commit, verifiedHead string, paths int) error {
	if _, err := hex.DecodeString(key); err != nil || len(key) != 48 || paths < 0 ||
		(paths == 0 && commit != "") || (paths > 0 && (len(commit) != len(base) || commit == base)) {
		return ErrTransition
	}
	return requireAttemptUpdate(q.db.ExecContext(ctx, `
		INSERT INTO assembled_updates (run_id, staging_base, artifact_key, prepared_commit, changed_paths, verified_head)
		SELECT a.run_id, ?, ?, ?, ?, ?
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		JOIN staging_preparations st ON st.run_id = a.run_id AND st.staging_base = ? AND st.conflict = 0
		WHERE a.id = ? AND a.status = 'running' AND s.name = ?`,
		base, key, commit, paths, verifiedHead, base, attemptID, AssembleUpdates))
}

// AssembledBundleForRun returns a downloadable final bundle from a completed authorized run.
func (q *Queue) AssembledBundleForRun(ctx context.Context, actorID, siteID, runID int64) (StagingBundle, error) {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return StagingBundle{}, err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return StagingBundle{}, err
	}
	var bundle StagingBundle
	err = tx.QueryRowContext(ctx, `
		SELECT r.workspace, p.staging_base, p.prepared_commit, p.artifact_key
		FROM runs r JOIN assembled_updates p ON p.run_id = r.id
		WHERE r.id = ? AND r.site_id = ? AND p.changed_paths > 0 AND (r.status = 'completed' OR
			(r.status = 'paused' AND r.pause_reason = 'approval' AND EXISTS (
				SELECT 1 FROM run_steps s JOIN run_steps next ON next.run_id = s.run_id AND next.position = s.position + 1
				WHERE s.run_id = r.id AND s.position = r.current_step AND s.name = 'assemble_updates' AND next.name = 'publish_review')))`, runID, siteID).
		Scan(&bundle.Workspace, &bundle.Base, &bundle.Commit, &bundle.Key)
	if err != nil {
		return StagingBundle{}, err
	}
	return bundle, tx.Commit()
}

func (q *Queue) recoverAssemblies(ctx context.Context) error {
	rows, err := q.db.QueryContext(ctx, `
		SELECT a.id, CASE WHEN p.run_id IS NULL THEN 'no_effect' ELSE 'succeeded' END
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		LEFT JOIN assembled_updates p ON p.run_id = a.run_id
		WHERE a.status = 'unknown' AND s.name = ? ORDER BY a.id`, AssembleUpdates)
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
