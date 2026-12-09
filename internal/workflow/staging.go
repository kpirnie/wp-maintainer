// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"database/sql"
	"encoding/hex"
)

// StagingInput binds preparation to the verified staging base and saved production artifact.
type StagingInput struct {
	Base, ProductionBase, ProductionKey string
	Outcome                             Outcome
}

// StagingPreparationInput reads prerequisites from the same run.
func (q *Queue) StagingPreparationInput(ctx context.Context, attemptID int64) (StagingInput, error) {
	var input StagingInput
	err := q.db.QueryRowContext(ctx, `
		SELECT i.staging_head, p.base_commit, p.request_key,
			CASE WHEN st.conflict = 1 THEN 'failed' WHEN st.conflict = 0 THEN 'succeeded' ELSE '' END
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		JOIN run_attempts pre ON pre.run_id = a.run_id AND pre.step = 0 AND pre.status = 'succeeded'
		JOIN staging_inspections i ON i.attempt_id = pre.id
		JOIN sync_preparations p ON p.run_id = a.run_id AND p.changed_paths IS NOT NULL
		LEFT JOIN staging_preparations st ON st.run_id = a.run_id
		WHERE a.id = ? AND a.status = 'running' AND s.name = ?
			AND i.preflight_blocked = 0 AND i.remote_state = 'verified' AND i.staging_head <> ''
		ORDER BY pre.id DESC LIMIT 1`, attemptID, PrepareStagingSync).
		Scan(&input.Base, &input.ProductionBase, &input.ProductionKey, &input.Outcome)
	return input, err
}

// SaveStagingPreparation stores the staging artifact receipt or a verified conflict.
func (q *Queue) SaveStagingPreparation(ctx context.Context, attemptID int64, base, key, commit string, changed int, conflict bool) error {
	var artifact, head sql.NullString
	var paths sql.NullInt64
	if !conflict {
		if _, err := hex.DecodeString(key); err != nil || len(key) != 48 || changed < 0 ||
			(changed == 0 && commit != "") || (changed > 0 && (len(commit) != len(base) || commit == base)) {
			return ErrTransition
		}
		artifact = sql.NullString{String: key, Valid: true}
		head = sql.NullString{String: commit, Valid: true}
		paths = sql.NullInt64{Int64: int64(changed), Valid: true}
	}
	return requireAttemptUpdate(q.db.ExecContext(ctx, `
		INSERT INTO staging_preparations (run_id, staging_base, artifact_key, prepared_commit, changed_paths, conflict)
		SELECT a.run_id, ?, ?, ?, ?, ?
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		WHERE a.id = ? AND a.status = 'running' AND s.name = ?
			AND EXISTS (
				SELECT 1 FROM staging_inspections i JOIN run_attempts pre ON pre.id = i.attempt_id
				WHERE pre.run_id = a.run_id AND pre.step = 0 AND pre.status = 'succeeded'
					AND i.preflight_blocked = 0 AND i.remote_state = 'verified' AND i.staging_head = ?)`,
		base, artifact, head, paths, conflict, attemptID, PrepareStagingSync, base))
}

func (q *Queue) recoverStagingPreparations(ctx context.Context) error {
	rows, err := q.db.QueryContext(ctx, `
		SELECT a.id, CASE WHEN p.conflict = 1 THEN 'failed' WHEN p.conflict = 0 THEN 'succeeded' ELSE 'no_effect' END
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		LEFT JOIN staging_preparations p ON p.run_id = a.run_id
		WHERE a.status = 'unknown' AND s.name = ? ORDER BY a.id`, PrepareStagingSync)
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

// StagingBundle identifies a completed preparation's private broker artifact.
type StagingBundle struct {
	Workspace, Base, Commit, Key string
}

// StagingBundleForRun returns a downloadable staging bundle after checking site access.
func (q *Queue) StagingBundleForRun(ctx context.Context, actorID, siteID, runID int64) (StagingBundle, error) {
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
		FROM runs r JOIN staging_preparations p ON p.run_id = r.id
		WHERE r.id = ? AND r.site_id = ? AND r.status = 'completed'
			AND p.conflict = 0 AND p.changed_paths > 0`, runID, siteID).
		Scan(&bundle.Workspace, &bundle.Base, &bundle.Commit, &bundle.Key)
	if err != nil {
		return StagingBundle{}, err
	}
	return bundle, tx.Commit()
}

// PreparedChainInput resolves the staging receipt and earlier update layers for scanning or assembly.
func (q *Queue) PreparedChainInput(ctx context.Context, attemptID int64) (StagingBundle, []PreparedLayer, error) {
	var bundle StagingBundle
	var stage string
	var expected, coreExpected, themeExpected, pluginExpected bool
	var base, commit, key, coreKey, coreCommit, themeKey, themeCommit, pluginKey, pluginCommit sql.NullString
	err := q.db.QueryRowContext(ctx, `
		SELECT s.name, prep.position IS NOT NULL, st.staging_base, st.prepared_commit, st.artifact_key,
			core.position IS NOT NULL, cp.artifact_key, cp.prepared_commit,
			theme.position IS NOT NULL, th.artifact_key, th.prepared_commit,
			plugin.position IS NOT NULL, pl.artifact_key, pl.prepared_commit
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		LEFT JOIN run_steps prep ON prep.run_id = a.run_id AND prep.position < a.step AND prep.name = ?
		LEFT JOIN run_steps core ON core.run_id = a.run_id AND core.position < a.step AND core.name = ?
		LEFT JOIN run_steps theme ON theme.run_id = a.run_id AND theme.position < a.step AND theme.name = ?
		LEFT JOIN run_steps plugin ON plugin.run_id = a.run_id AND plugin.position < a.step AND plugin.name = ?
		LEFT JOIN staging_preparations st ON st.run_id = a.run_id AND st.conflict = 0
		LEFT JOIN core_preparations cp ON cp.run_id = a.run_id
		LEFT JOIN component_preparations th ON th.run_id = a.run_id AND th.kind = 'theme'
		LEFT JOIN component_preparations pl ON pl.run_id = a.run_id AND pl.kind = 'plugin'
		WHERE a.id = ? AND a.status = 'running' AND s.name IN (?, ?, ?)`,
		PrepareStagingSync, UpdateCore, UpdateThemes, UpdatePlugins, attemptID, PreUpdateScan, PostUpdateScan, AssembleUpdates).
		Scan(&stage, &expected, &base, &commit, &key, &coreExpected, &coreKey, &coreCommit,
			&themeExpected, &themeKey, &themeCommit, &pluginExpected, &pluginKey, &pluginCommit)
	if err != nil {
		return bundle, nil, err
	}
	if !expected {
		if coreExpected || themeExpected || pluginExpected {
			return bundle, nil, ErrTransition
		}
		return bundle, nil, nil
	}
	if !base.Valid || !commit.Valid || !key.Valid {
		return bundle, nil, ErrTransition
	}
	bundle.Base, bundle.Commit, bundle.Key = base.String, commit.String, key.String
	var layers []PreparedLayer
	if stage == PostUpdateScan || stage == AssembleUpdates {
		for _, candidate := range []struct {
			expected    bool
			kind        string
			key, commit sql.NullString
		}{
			{coreExpected, "core", coreKey, coreCommit},
			{themeExpected, "theme", themeKey, themeCommit},
			{pluginExpected, "plugin", pluginKey, pluginCommit},
		} {
			if candidate.expected {
				if !candidate.key.Valid || !candidate.commit.Valid {
					return bundle, nil, ErrTransition
				}
				layers = append(layers, PreparedLayer{candidate.kind, candidate.key.String, candidate.commit.String})
			}
		}
	}
	return bundle, layers, nil
}
