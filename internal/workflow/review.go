// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import "context"

// ReviewInput identifies the approved artifact and preflight branch choices.
type ReviewInput struct {
	StagingBundle
	Branch, Production, Staging, Remote string
	Changed                             int
	Published                           bool
}

// ReviewPublicationInput revalidates the exact assembly approval and preceding successful scan.
func (q *Queue) ReviewPublicationInput(ctx context.Context, attemptID int64) (ReviewInput, error) {
	var input ReviewInput
	err := q.db.QueryRowContext(ctx, `
		SELECT r.workspace, b.staging_base, b.prepared_commit, b.artifact_key, b.changed_paths,
			i.updates_branch, i.production_ref, i.staging_ref, c.git_remote, p.run_id IS NOT NULL
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		JOIN runs r ON r.id = a.run_id
		JOIN site_configurations c ON c.site_id = r.site_id AND c.revision = r.configuration_revision
		JOIN assembled_updates b ON b.run_id = r.id
		JOIN run_steps assembly ON assembly.run_id = r.id AND assembly.position = a.step - 1
			AND assembly.name = ? AND assembly.approval_required = 1
		JOIN run_attempts assembled ON assembled.run_id = r.id AND assembled.step = assembly.position AND assembled.status = 'succeeded'
		JOIN run_steps scan ON scan.run_id = r.id AND scan.position = a.step - 2 AND scan.name = ?
		JOIN run_attempts scanned ON scanned.run_id = r.id AND scanned.step = scan.position AND scanned.status = 'succeeded'
		JOIN malware_checks m ON m.attempt_id = scanned.id AND m.passed = 1 AND json_extract(m.summary, '$.PreparedUpdates') = 1
		JOIN run_attempts pre ON pre.run_id = r.id AND pre.step = 0 AND pre.status = 'succeeded'
		JOIN staging_inspections i ON i.attempt_id = pre.id AND i.staging_head = b.staging_base
		LEFT JOIN review_publications p ON p.run_id = r.id
		WHERE a.id = ? AND a.status = 'running' AND s.name = ?
		AND EXISTS (SELECT 1 FROM run_events e
			WHERE e.run_id = r.id AND e.attempt_id = assembled.id AND e.event = 'run.approve')`,
		AssembleUpdates, PostUpdateScan, attemptID, PublishReview).
		Scan(&input.Workspace, &input.Base, &input.Commit, &input.Key, &input.Changed,
			&input.Branch, &input.Production, &input.Staging, &input.Remote, &input.Published)
	return input, err
}

// SaveReviewPublication persists the verified remote receipt.
func (q *Queue) SaveReviewPublication(ctx context.Context, attemptID int64, branch, commit string) error {
	return requireAttemptUpdate(q.db.ExecContext(ctx, `
		INSERT INTO review_publications (run_id, branch, commit_hash)
		SELECT a.run_id, ?, b.prepared_commit
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		JOIN assembled_updates b ON b.run_id = a.run_id AND b.prepared_commit = ?
		WHERE a.id = ? AND a.status = 'running' AND s.name = ?`, branch, commit, attemptID, PublishReview))
}
