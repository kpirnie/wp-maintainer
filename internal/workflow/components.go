// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"time"
)

// PreparedLayer identifies a verified update bundle in recipe order.
type PreparedLayer struct {
	Kind, Key, Commit string
}

// ComponentInput is the saved staging receipt and pinned chain for a component preparation.
type ComponentInput struct {
	StagingBundle
	Layers   []PreparedLayer
	Releases json.RawMessage
	Prepared bool
}

func componentStep(kind string) string {
	switch kind {
	case "theme":
		return UpdateThemes
	case "plugin":
		return UpdatePlugins
	default:
		return ""
	}
}

// ComponentPreparationInput returns the current step's saved inputs.
func (q *Queue) ComponentPreparationInput(ctx context.Context, attemptID int64, kind string) (ComponentInput, error) {
	step := componentStep(kind)
	if step == "" {
		return ComponentInput{}, ErrTransition
	}
	var input ComponentInput
	var releases string
	var coreExpected, themeExpected bool
	var coreKey, coreCommit, themeKey, themeCommit sql.NullString
	err := q.db.QueryRowContext(ctx, `
		SELECT r.workspace, st.staging_base, st.prepared_commit, st.artifact_key,
			COALESCE(p.releases, ''), p.artifact_key IS NOT NULL,
			EXISTS (SELECT 1 FROM run_steps prior WHERE prior.run_id = a.run_id AND prior.position < a.step AND prior.name = ?),
			cp.artifact_key, cp.prepared_commit,
			EXISTS (SELECT 1 FROM run_steps prior WHERE prior.run_id = a.run_id AND prior.position < a.step AND prior.name = ?),
			th.artifact_key, th.prepared_commit
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		JOIN runs r ON r.id = a.run_id
		JOIN staging_preparations st ON st.run_id = a.run_id AND st.conflict = 0
		LEFT JOIN component_preparations p ON p.run_id = a.run_id AND p.kind = ?
		LEFT JOIN core_preparations cp ON cp.run_id = a.run_id
		LEFT JOIN component_preparations th ON th.run_id = a.run_id AND th.kind = 'theme'
		WHERE a.id = ? AND a.status = 'running' AND s.name = ?`, UpdateCore, UpdateThemes, kind, attemptID, step).
		Scan(&input.Workspace, &input.Base, &input.Commit, &input.Key, &releases, &input.Prepared,
			&coreExpected, &coreKey, &coreCommit, &themeExpected, &themeKey, &themeCommit)
	if err != nil {
		return ComponentInput{}, err
	}
	input.Releases = json.RawMessage(releases)
	for _, layer := range []struct {
		expected    bool
		kind        string
		key, commit sql.NullString
	}{{coreExpected, "core", coreKey, coreCommit}, {themeExpected, "theme", themeKey, themeCommit}} {
		if layer.expected {
			if !layer.key.Valid || !layer.commit.Valid {
				return ComponentInput{}, ErrTransition
			}
			input.Layers = append(input.Layers, PreparedLayer{layer.kind, layer.key.String, layer.commit.String})
		}
	}
	return input, nil
}

// RecordMissingComponentPackages records an empty broker package list for an active attempt.
func (q *Queue) RecordMissingComponentPackages(ctx context.Context, attemptID int64, kind string) error {
	step := componentStep(kind)
	if step == "" {
		return ErrTransition
	}
	return requireAttemptUpdate(q.db.ExecContext(ctx, `
		INSERT INTO run_events (run_id, event, attempt_id, occurred_at)
		SELECT a.run_id, 'attempt.component_packages_missing', a.id, ?
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		WHERE a.id = ? AND a.status = 'running' AND s.name = ?`, time.Now().Unix(), attemptID, step))
}

// PinComponentPackages saves the package list before the broker prepares the update.
func (q *Queue) PinComponentPackages(ctx context.Context, attemptID int64, kind string, releases json.RawMessage) error {
	step := componentStep(kind)
	if step == "" || !json.Valid(releases) {
		return ErrTransition
	}
	return requireAttemptUpdate(q.db.ExecContext(ctx, `
		INSERT INTO component_preparations (run_id, kind, releases)
		SELECT a.run_id, ?, ? FROM run_attempts a
		JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		JOIN staging_preparations st ON st.run_id = a.run_id AND st.conflict = 0
		WHERE a.id = ? AND a.status = 'running' AND s.name = ?
		ON CONFLICT(run_id, kind) DO UPDATE SET releases = excluded.releases
		WHERE releases = excluded.releases`, kind, string(releases), attemptID, step))
}

// SaveComponentPreparation records the prepared bundle or verified no-change result.
func (q *Queue) SaveComponentPreparation(ctx context.Context, attemptID int64, kind, key, head string, changed int) error {
	step := componentStep(kind)
	if _, err := hex.DecodeString(key); err != nil || len(key) != 48 || step == "" || changed < 0 ||
		(changed == 0 && head != "") || (changed > 0 && len(head) != 40 && len(head) != 64) {
		return ErrTransition
	}
	return requireAttemptUpdate(q.db.ExecContext(ctx, `
		UPDATE component_preparations SET artifact_key = ?, prepared_commit = ?, changed_paths = ?
		WHERE kind = ? AND (changed_paths IS NULL OR (artifact_key = ? AND prepared_commit = ? AND changed_paths = ?))
		AND run_id = (
			SELECT a.run_id FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
			WHERE a.id = ? AND a.status = 'running' AND s.name = ?)`,
		key, head, changed, kind, key, head, changed, attemptID, step))
}

func (q *Queue) recoverComponentPreparations(ctx context.Context) error {
	rows, err := q.db.QueryContext(ctx, `
		SELECT a.id, CASE WHEN p.artifact_key IS NULL THEN 'no_effect' ELSE 'succeeded' END
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		LEFT JOIN component_preparations p ON p.run_id = a.run_id
			AND p.kind = CASE WHEN s.name = ? THEN 'theme' ELSE 'plugin' END
		WHERE a.status = 'unknown' AND s.name IN (?, ?) ORDER BY a.id`, UpdateThemes, UpdateThemes, UpdatePlugins)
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
