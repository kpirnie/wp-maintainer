// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"encoding/hex"
)

// CoreInput contains the saved staging receipt and pinned package metadata.
type CoreInput struct {
	StagingBundle
	Version, SHA256 string
	Prepared        bool
}

// CorePreparationInput loads the staging artifact and any package pin for the running step.
func (q *Queue) CorePreparationInput(ctx context.Context, attemptID int64) (CoreInput, error) {
	var input CoreInput
	err := q.db.QueryRowContext(ctx, `
		SELECT r.workspace, st.staging_base, st.prepared_commit, st.artifact_key,
			COALESCE(p.package_version, ''), COALESCE(p.package_sha256, ''), p.changed_paths IS NOT NULL
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		JOIN runs r ON r.id = a.run_id
		JOIN staging_preparations st ON st.run_id = a.run_id AND st.conflict = 0
		LEFT JOIN core_preparations p ON p.run_id = a.run_id
		WHERE a.id = ? AND a.status = 'running' AND s.name = ?`, attemptID, UpdateCore).
		Scan(&input.Workspace, &input.Base, &input.Commit, &input.Key, &input.Version, &input.SHA256, &input.Prepared)
	return input, err
}

// PinCorePackage saves the exact release before it is applied.
func (q *Queue) PinCorePackage(ctx context.Context, attemptID int64, version, sha string) error {
	if _, err := hex.DecodeString(sha); err != nil || len(sha) != 64 || version == "" || len(version) > 64 {
		return ErrTransition
	}
	return requireAttemptUpdate(q.db.ExecContext(ctx, `
		INSERT INTO core_preparations (run_id, package_version, package_sha256)
		SELECT a.run_id, ?, ? FROM run_attempts a
		JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		JOIN staging_preparations st ON st.run_id = a.run_id AND st.conflict = 0
		WHERE a.id = ? AND a.status = 'running' AND s.name = ?
		ON CONFLICT(run_id) DO UPDATE SET package_version = excluded.package_version
		WHERE package_version = excluded.package_version AND package_sha256 = excluded.package_sha256`,
		version, sha, attemptID, UpdateCore))
}

// SaveCorePreparation records the artifact after checking it against the pinned release.
func (q *Queue) SaveCorePreparation(ctx context.Context, attemptID int64, version, previousVersion, key, commit string, changed int) error {
	if _, err := hex.DecodeString(key); err != nil || len(key) != 48 || changed < 0 ||
		(changed == 0 && commit != "") || (changed > 0 && len(commit) != 40 && len(commit) != 64) {
		return ErrTransition
	}
	return requireAttemptUpdate(q.db.ExecContext(ctx, `
		UPDATE core_preparations SET artifact_key = ?, prepared_commit = ?, changed_paths = ?, previous_core_version = ?
		WHERE package_version = ? AND (changed_paths IS NULL OR (artifact_key = ? AND prepared_commit = ? AND changed_paths = ? AND previous_core_version = ?))
		AND run_id = (
			SELECT a.run_id FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
			WHERE a.id = ? AND a.status = 'running' AND s.name = ?)`,
		key, commit, changed, previousVersion, version, key, commit, changed, previousVersion, attemptID, UpdateCore))
}

func (q *Queue) recoverCorePreparations(ctx context.Context) error {
	rows, err := q.db.QueryContext(ctx, `
		SELECT a.id, CASE WHEN p.changed_paths IS NULL THEN 'no_effect' ELSE 'succeeded' END
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		LEFT JOIN core_preparations p ON p.run_id = a.run_id
		WHERE a.status = 'unknown' AND s.name = ? ORDER BY a.id`, UpdateCore)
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
