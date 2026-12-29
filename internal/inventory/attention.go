// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package inventory

import "context"

// MaintenanceAttention identifies a scoped run with an outstanding result or decision.
type MaintenanceAttention struct {
	RunID, SiteID int64
	Site, Client  string
	Reason        string
	InHistory     bool
}

// HistoryBefore includes the run at the top of its site's history page.
func (a MaintenanceAttention) HistoryBefore() int64 { return a.RunID + 1 }

// MaintenanceAttention returns the oldest outstanding maintenance items within the actor’s scope.
func (s *Service) MaintenanceAttention(ctx context.Context, actorID, afterRun int64) ([]MaintenanceAttention, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.id, s.id, s.name, c.name,
			CASE
				WHEN r.pause_reason = 'approval' AND current_stage.name = 'refresh_database'
					THEN 'Staging database cutover approval required'
				WHEN r.pause_reason = 'reconciliation' AND current_stage.name = 'refresh_database'
					THEN 'Staging database candidate needs reconciliation'
				WHEN r.pause_reason = 'reconciliation' AND current_stage.name = 'cutover_database'
					THEN 'Staging database cutover needs reconciliation'
				WHEN r.pause_reason = 'approval' THEN 'Approval required'
				WHEN r.pause_reason = 'reconciliation' THEN 'Reconciliation required'
				WHEN r.status = 'failed' AND current_stage.name = 'refresh_database' THEN 'Scheduled staging database preparation failed'
				WHEN r.status = 'failed' AND current_stage.name = 'cutover_database' THEN 'Scheduled staging database cutover failed'
				WHEN r.status = 'failed' THEN COALESCE((
					SELECT CASE
						WHEN i.git_image_missing = 1 THEN 'Scheduled preflight failed because the pinned Git image was missing'
						WHEN m.passed = 0 AND json_extract(CASE WHEN json_valid(m.summary) THEN m.summary ELSE '{}' END, '$.UnavailableReason') = 'image_missing'
							THEN 'Scheduled scan failed because the pinned malware scanner image was missing'
						ELSE (SELECT CASE e.event
							WHEN 'attempt.update_target_missing' THEN 'A registered plugin or theme is missing from the prepared checkout'
							WHEN 'attempt.update_archive_release' THEN 'The update archive did not match the pinned release'
							WHEN 'attempt.update_archive_missing' THEN 'A registered update archive was missing from the broker host'
							WHEN 'attempt.update_archive_checksum' THEN 'The update archive did not match the pinned checksum'
							WHEN 'attempt.update_packages_changed' THEN 'The broker registration changed after packages were pinned'
							WHEN 'attempt.core_package_missing' THEN 'The broker has no registered WordPress core package'
							WHEN 'attempt.component_packages_missing' THEN 'The broker has no registered packages for the failed stage' END
							FROM run_events e WHERE e.run_id = r.id AND e.attempt_id = a.id AND e.event IN (
								'attempt.update_target_missing', 'attempt.update_archive_release', 'attempt.update_archive_missing', 'attempt.update_archive_checksum',
								'attempt.update_packages_changed', 'attempt.core_package_missing', 'attempt.component_packages_missing')
							ORDER BY e.id DESC LIMIT 1)
					END
					FROM run_attempts a
					LEFT JOIN staging_inspections i ON i.attempt_id = a.id
					LEFT JOIN malware_checks m ON m.attempt_id = a.id
					WHERE a.run_id = r.id AND a.step = r.current_step AND a.status = 'failed'
					ORDER BY a.id DESC LIMIT 1), 'Scheduled maintenance failed')
				WHEN published.run_id IS NULL AND bundle.audit_pending = 1 THEN 'No-change review audit queued'
				WHEN published.run_id IS NULL THEN 'No-change review audit pending'
				WHEN handoff.run_id IS NULL AND published.deployment_checked_at IS NOT NULL
					AND (COALESCE(published.deployment_http_status, 0) NOT BETWEEN 200 AND 299
						OR COALESCE(published.deployment_revision, '') <> published.commit_hash)
					THEN 'Public staging deployment check did not pass'
				WHEN handoff.run_id IS NULL AND published.staging_checked_at IS NOT NULL
					AND COALESCE(published.staging_checked_head, '') <> published.commit_hash
					THEN CASE WHEN COALESCE(published.staging_checked_head, '') = ''
						THEN 'Public staging branch was missing on the last check'
						ELSE 'Public staging branch did not match the review commit' END
				WHEN staged.run_id IS NULL AND r.review_visual_required = 1 AND visual.id IS NULL
					THEN 'Required visual check has not been queued'
				WHEN staged.run_id IS NULL AND visual.status IN ('queued', 'running', 'pausing', 'cancelling')
					THEN 'Required visual check is in progress'
				WHEN staged.run_id IS NULL AND visual.id IS NOT NULL AND NOT COALESCE(
					visual.status = 'completed' AND visual_result.outcome = 'succeeded'
						AND json_extract(CASE WHEN json_valid(visual_result.summary) THEN visual_result.summary ELSE '{}' END, '$.verdict') = 'pass', 0)
					THEN CASE json_extract(CASE WHEN json_valid(visual_result.summary) THEN visual_result.summary ELSE '{}' END, '$.reason')
						WHEN 'staging_registration' THEN 'Visual check needs a matching public staging health registration'
						WHEN 'staging_probe' THEN 'Visual check could not verify public staging availability'
						WHEN 'staging_health' THEN 'Public staging returned an unsuccessful response during the visual check'
						WHEN 'staging_revision' THEN 'Visual check could not confirm the public staging review revision'
						ELSE 'Passing visual check required for public staging approval' END
				WHEN staged.run_id IS NULL THEN 'Public staging approval pending'
				WHEN handoff.run_id IS NULL THEN CASE (
					SELECT e.event FROM run_events e WHERE e.run_id = r.id AND e.event IN (
						'review.handoff_review_ref', 'review.handoff_production_absent', 'review.handoff_production_moved')
					ORDER BY e.id DESC LIMIT 1)
					WHEN 'review.handoff_review_ref' THEN 'Review branch did not match the approved commit'
					WHEN 'review.handoff_production_absent' THEN 'Production branch was missing at handoff'
					WHEN 'review.handoff_production_moved' THEN 'Production branch moved since preflight'
					ELSE 'Production pull request handoff pending' END
				WHEN verified.run_id IS NULL THEN CASE (
					SELECT e.event FROM run_events e WHERE e.run_id = r.id AND e.event IN (
						'review.production_not_promoted', 'review.production_ancestry_unverified',
						'review.production_tree_unverified', 'review.production_managed_files_differ',
						'review.production_ref_changed', 'review.production_deployment_blocked')
					ORDER BY e.id DESC LIMIT 1)
					WHEN 'review.production_not_promoted' THEN 'Production branch has not advanced from the confirmed target'
					WHEN 'review.production_ancestry_unverified' THEN 'Production commit ancestry could not be verified'
					WHEN 'review.production_tree_unverified' THEN 'Production managed files could not be compared'
					WHEN 'review.production_managed_files_differ' THEN 'Production managed files differed from the reviewed commit'
					WHEN 'review.production_ref_changed' THEN 'Production branch changed during verification'
					WHEN 'review.production_deployment_blocked' THEN 'Production deployment verification blocked'
					ELSE 'Production release verification pending' END
				WHEN verified.report_pending = 1 THEN 'Completion report queued'
				ELSE 'Completion report pending'
			END, r.status IN ('completed', 'failed')
		FROM runs r JOIN sites s ON s.id = r.site_id JOIN clients c ON c.id = s.client_id
		LEFT JOIN run_steps current_stage ON current_stage.run_id = r.id AND current_stage.position = r.current_step
		JOIN accounts a ON a.id = ? AND a.disabled_at IS NULL AND a.role IN ('admin', 'manager')
		LEFT JOIN assembled_updates bundle ON bundle.run_id = r.id
		LEFT JOIN review_publications published ON published.run_id = r.id
		LEFT JOIN review_staging_approvals staged ON staged.run_id = published.run_id
		LEFT JOIN runs visual ON staged.run_id IS NULL AND visual.id = (
			SELECT max(link.check_run_id) FROM review_visual_checks link
			WHERE link.review_run_id = r.id AND link.reviewed_commit = published.commit_hash)
		LEFT JOIN visual_checks visual_result ON visual_result.run_id = visual.id
		LEFT JOIN review_production_handoffs handoff ON handoff.run_id = staged.run_id
		LEFT JOIN review_production_verifications verified ON verified.run_id = handoff.run_id
		WHERE r.id > ? AND (
			(r.status = 'paused' AND r.pause_reason IN ('approval', 'reconciliation'))
			OR (r.status = 'failed' AND r.scheduled_date IS NOT NULL
				AND s.status = 'active' AND c.status = 'active'
				AND NOT EXISTS (
					SELECT 1 FROM runs newer WHERE newer.site_id = r.site_id
						AND newer.scheduled_date > r.scheduled_date))
			OR (r.status = 'completed' AND published.run_id IS NOT NULL
				AND s.status = 'active' AND c.status = 'active'
				AND (verified.run_id IS NULL OR NOT EXISTS (
					SELECT 1 FROM run_events e WHERE e.run_id = r.id AND e.event = 'report.completion_generated'
				))
				AND (verified.run_id IS NOT NULL OR NOT EXISTS (
					SELECT 1 FROM runs newer JOIN review_publications p ON p.run_id = newer.id
					WHERE newer.site_id = r.site_id AND newer.id > r.id AND newer.status = 'completed'
				)))
			OR (r.status = 'completed' AND published.run_id IS NULL
				AND s.status = 'active' AND c.status = 'active'
				AND bundle.changed_paths = 0
				AND EXISTS (
					SELECT 1 FROM run_steps publish WHERE publish.run_id = r.id AND publish.name = 'publish_review')
				AND EXISTS (
					SELECT 1 FROM run_attempts pre JOIN staging_inspections i ON i.attempt_id = pre.id
					JOIN run_steps step ON step.run_id = pre.run_id AND step.position = pre.step
					WHERE pre.run_id = r.id AND pre.step = 0 AND step.name = 'preflight'
						AND pre.status = 'succeeded' AND i.core_version <> '')
				AND NOT EXISTS (
					SELECT 1 FROM run_events e WHERE e.run_id = r.id AND e.event = 'report.audit_generated'))
		)
			AND (`+siteAccess+`)
		ORDER BY r.id LIMIT 11`, actorID, afterRun)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []MaintenanceAttention
	for rows.Next() {
		var item MaintenanceAttention
		if err := rows.Scan(&item.RunID, &item.SiteID, &item.Site, &item.Client, &item.Reason, &item.InHistory); err != nil {
			return nil, err
		}
		pending = append(pending, item)
	}
	return pending, rows.Err()
}
