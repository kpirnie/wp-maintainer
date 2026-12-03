// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// StagingInspection is the isolated, read-only staging verification stage.
const StagingInspection = "inspect_staging"

// Inspection contains a site's collected WordPress and Git observations.
type Inspection struct {
	CoreVersion             string
	Plugins, Themes         int
	Head, Branch, Upstream  string
	Dirty, Detached, Unborn bool
	Ahead, Behind           int
	HasCounts               bool
	Failure                 string
}

// InspectionRun is the last queued staging inspection visible to a site manager.
type InspectionRun struct {
	ID       int64
	State    string
	Blackout bool
	Result   *Inspection
}

// SaveInspection records the observations produced by a running staging inspection.
func (q *Queue) SaveInspection(ctx context.Context, attemptID int64, value Inspection) error {
	res, err := q.db.ExecContext(ctx, `
		INSERT INTO staging_inspections (
			attempt_id, core_version, plugin_count, theme_count, git_head, git_branch,
			git_dirty, git_detached, git_unborn, git_upstream, git_ahead, git_behind, git_has_counts, failure
		)
		SELECT a.id, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		WHERE a.id = ? AND a.status = 'running' AND s.name = ?`,
		value.CoreVersion, value.Plugins, value.Themes, value.Head, value.Branch, value.Dirty, value.Detached,
		value.Unborn, value.Upstream, value.Ahead, value.Behind, value.HasCounts, value.Failure, attemptID, StagingInspection)
	if err != nil {
		return err
	}
	count, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrTransition
	}
	return nil
}

// LatestInspection returns the latest staging inspection and any durable observations.
func (q *Queue) LatestInspection(ctx context.Context, actorID, siteID int64) (*InspectionRun, error) {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return nil, err
	}
	var run InspectionRun
	var attempt sql.NullInt64
	err = tx.QueryRowContext(ctx, `
		SELECT r.id, r.status, r.blackout_held_at IS NOT NULL,
			(SELECT max(a.id) FROM run_attempts a
			 JOIN staging_inspections i ON i.attempt_id = a.id WHERE a.run_id = r.id)
		FROM runs r JOIN run_steps s ON s.run_id = r.id AND s.position = 0
		WHERE r.site_id = ? AND s.name = ? ORDER BY r.id DESC LIMIT 1`, siteID, StagingInspection).
		Scan(&run.ID, &run.State, &run.Blackout, &attempt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if attempt.Valid {
		var i Inspection
		err = tx.QueryRowContext(ctx, `
			SELECT core_version,plugin_count,theme_count,git_head,git_branch,git_dirty,git_detached,
				git_unborn,git_upstream,git_ahead,git_behind,git_has_counts,failure
			FROM staging_inspections WHERE attempt_id = ?`, attempt.Int64).
			Scan(&i.CoreVersion, &i.Plugins, &i.Themes, &i.Head, &i.Branch, &i.Dirty, &i.Detached,
				&i.Unborn, &i.Upstream, &i.Ahead, &i.Behind, &i.HasCounts, &i.Failure)
		if err != nil {
			return nil, err
		}
		run.Result = &i
	}
	return &run, tx.Commit()
}

func (q *Queue) recoverInspections(ctx context.Context) error {
	rows, err := q.db.QueryContext(ctx, `
		SELECT a.id, i.failure FROM run_attempts a
		JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		LEFT JOIN staging_inspections i ON i.attempt_id = a.id
		WHERE a.status = 'unknown' AND s.name = ? ORDER BY a.id`, StagingInspection)
	if err != nil {
		return err
	}
	defer rows.Close()
	type recovery struct {
		id      int64
		outcome Outcome
	}
	var pending []recovery
	for rows.Next() {
		var id int64
		var failure sql.NullString
		if err := rows.Scan(&id, &failure); err != nil {
			return err
		}
		// Read-only inspections can be retried when no complete observations were stored.
		outcome := NoEffect
		if failure.Valid {
			outcome = Succeeded
			if failure.String != "" {
				outcome = Failed
			}
		}
		pending = append(pending, recovery{id: id, outcome: outcome})
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, item := range pending {
		if err := q.Resolve(ctx, item.id, item.outcome); err != nil {
			return fmt.Errorf("reconcile read-only staging inspection: %w", err)
		}
	}
	return nil
}
