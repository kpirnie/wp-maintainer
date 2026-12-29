// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/inventory"
)

// ReportVersion is the public version information for a prepared package.
type ReportVersion struct {
	Slug             string `json:"slug"`
	Version          string `json:"version"`
	PreviousVersion  string `json:"previous_version,omitempty"`
	PreflightVersion string `json:"preflight_version,omitempty"`
	ChangedPaths     *int   `json:"changed_paths,omitempty"`
}

// CompletionReport is a client-facing snapshot for a verified production release.
type CompletionReport struct {
	RunID                                                   int64
	SiteName, ClientName                                    string
	VerifiedAt                                              time.Time
	StagingApprovalHTTPStatus                               int
	ProductionHTTPStatus                                    int
	CoreVersion                                             string
	ScheduledDate                                           string
	PreflightCoreVersion, PreviousCoreVersion               string
	FilesystemSecurity                                      string
	DatabaseRefreshState                                    DatabaseRefreshReportState
	VisualComparisons                                       int
	Themes, Plugins                                         []ReportVersion
	CoreChangedPaths, ThemeChangedPaths, PluginChangedPaths *int
}

// ErrCompletionReportLimit indicates that the requested client range contains too many reports.
var ErrCompletionReportLimit = errors.New("The selected dates contain more than 200 reports. Choose a shorter range.")

// GenerateCompletionReport snapshots the public report facts for a verified release.
func (q *Queue) GenerateCompletionReport(ctx context.Context, actorID, siteID, runID int64) error {
	return q.generateCompletionReport(ctx, actorID, siteID, runID, false)
}

func (q *Queue) generateCompletionReport(ctx context.Context, actorID, siteID, runID int64, pendingOnly bool) error {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return err
	}
	if pendingOnly {
		var pending bool
		if err := tx.QueryRowContext(ctx, `
			SELECT EXISTS (SELECT 1 FROM review_production_verifications v JOIN runs r ON r.id = v.run_id
                JOIN sites site ON site.id = r.site_id AND site.status = 'active'
                JOIN clients client ON client.id = site.client_id AND client.status = 'active'
				WHERE v.run_id = ? AND r.site_id = ? AND v.actor_id = ? AND v.report_pending = 1)`,
			runID, siteID, actorID).Scan(&pending); err != nil {
			return err
		}
		if !pending {
			return nil
		}
	}
	result, err := tx.ExecContext(ctx, `
		INSERT INTO completion_reports (run_id, site_id, site_name, client_name, verified_at, core_version, themes, plugins, filesystem_security, visual_comparisons, production_http_status, preflight_core_version, theme_changed_paths, plugin_changed_paths, core_changed_paths, staging_approval_http_status, scheduled_date, previous_core_version, database_refresh_state)
		SELECT v.run_id, site.id, site.name, client.name, v.verified_at, COALESCE(core.package_version, ''),
			(SELECT json_group_array(json_object('slug', json_extract(pkg.value, '$.slug'),
				'version', json_extract(pkg.value, '$.version'), 'changed_paths', (
					SELECT value FROM json_each(theme.component_changes) WHERE key = json_extract(pkg.value, '$.slug')),
				'previous_version', (SELECT value FROM json_each(theme.previous_component_versions)
					WHERE key = json_extract(pkg.value, '$.slug')),
				'preflight_version', COALESCE((
					SELECT json_extract(installed.value, '$.version') FROM json_each(preflight.theme_versions) installed
					WHERE json_extract(installed.value, '$.entry') = json_extract(pkg.value, '$.slug')), '')))
				FROM json_each(theme.releases) pkg),
			(SELECT json_group_array(json_object('slug', json_extract(pkg.value, '$.slug'),
				'version', json_extract(pkg.value, '$.version'), 'changed_paths', (
					SELECT value FROM json_each(plugin.component_changes) WHERE key = json_extract(pkg.value, '$.slug')),
				'previous_version', (SELECT value FROM json_each(plugin.previous_component_versions)
					WHERE key = json_extract(pkg.value, '$.slug')),
				'preflight_version', COALESCE((
					SELECT json_extract(installed.value, '$.version') FROM json_each(preflight.plugin_versions) installed
					WHERE json_extract(installed.value, '$.entry') =
						json_extract(pkg.value, '$.slug') || '/' || json_extract(pkg.value, '$.entry')), '')))
				FROM json_each(plugin.releases) pkg),
			COALESCE((SELECT CASE json_extract(m.summary, '$.Execution')
				WHEN 'complete' THEN 'clean' WHEN 'limited' THEN 'limited' ELSE '' END
				FROM run_steps scan JOIN run_attempts a ON a.run_id = scan.run_id AND a.step = scan.position
				JOIN malware_checks m ON m.attempt_id = a.id AND m.passed = 1
				WHERE scan.run_id = r.id AND scan.name = ? AND a.status = 'succeeded'
					AND json_extract(m.summary, '$.PreparedUpdates') = 1
					AND json_extract(m.summary, '$.PreparedCommit') = approval.commit_hash
				ORDER BY a.id DESC LIMIT 1), ''),
			COALESCE((SELECT CASE WHEN checked.status = 'completed' AND result.outcome = 'succeeded'
				AND json_extract(CASE WHEN json_valid(result.summary) THEN result.summary ELSE '{}' END, '$.verdict') = 'pass'
				THEN CAST(json_extract(result.summary, '$.done') AS INTEGER) ELSE 0 END
				FROM review_visual_checks link JOIN runs checked ON checked.id = link.check_run_id
				LEFT JOIN visual_checks result ON result.run_id = checked.id
				WHERE link.review_run_id = r.id AND link.reviewed_commit = approval.commit_hash
				ORDER BY link.check_run_id DESC LIMIT 1), 0), v.production_http_status,
			COALESCE((SELECT i.compared_production_core
				FROM run_attempts a JOIN run_steps step ON step.run_id = a.run_id AND step.position = a.step
				JOIN staging_inspections i ON i.attempt_id = a.id
				WHERE a.run_id = r.id AND a.step = 0 AND step.name = ?
					AND a.status = 'succeeded' AND i.comparison_state = 'compared'
				ORDER BY a.id DESC LIMIT 1), ''), theme.changed_paths, plugin.changed_paths, core.changed_paths, approval.deployment_http_status, COALESCE(r.scheduled_date, ''), COALESCE(core.previous_core_version, ''), `+reportDatabaseRefreshState+`
		FROM review_production_verifications v JOIN runs r ON r.id = v.run_id
		JOIN review_staging_approvals approval ON approval.run_id = r.id
		JOIN sites site ON site.id = r.site_id JOIN clients client ON client.id = site.client_id
		LEFT JOIN staging_inspections preflight ON preflight.attempt_id = (
			SELECT max(a.id) FROM run_attempts a JOIN run_steps step ON step.run_id = a.run_id AND step.position = a.step
			WHERE a.run_id = r.id AND a.step = 0 AND a.status = 'succeeded' AND step.name = ?)
		LEFT JOIN core_preparations core ON core.run_id = r.id AND core.changed_paths IS NOT NULL
		LEFT JOIN component_preparations theme ON theme.run_id = r.id AND theme.kind = 'theme' AND theme.changed_paths IS NOT NULL
		LEFT JOIN component_preparations plugin ON plugin.run_id = r.id AND plugin.kind = 'plugin' AND plugin.changed_paths IS NOT NULL
		WHERE r.id = ? AND r.site_id = ? AND r.status = 'completed'
		ON CONFLICT(run_id) DO NOTHING`, PostUpdateScan, MaintenancePreflight, MaintenancePreflight, runID, siteID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 1 {
		operator := actorID
		if pendingOnly {
			operator = 0
		}
		if err := event(ctx, tx, runID, operator, 0, "report.completion_generated", time.Now().Unix()); err != nil {
			return err
		}
	} else {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM completion_reports WHERE run_id = ? AND site_id = ?)", runID, siteID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrTransition
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE review_production_verifications SET report_pending = 0 WHERE run_id = ? AND report_pending = 1", runID); err != nil {
		return err
	}
	return tx.Commit()
}

// CompletionReport reads one immutable report within the actor's current site scope.
func (q *Queue) CompletionReport(ctx context.Context, actorID, siteID, runID int64) (CompletionReport, error) {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return CompletionReport{}, err
	}
	defer tx.Rollback()
	if err := inventory.RequireSiteAccess(ctx, tx, actorID, siteID); err != nil {
		return CompletionReport{}, err
	}
	report, err := readCompletionReport(tx.QueryRowContext(ctx, `
		SELECT run_id, site_name, client_name, verified_at, core_version, themes, plugins, filesystem_security, visual_comparisons, COALESCE(production_http_status, 0), preflight_core_version, theme_changed_paths, plugin_changed_paths, core_changed_paths, COALESCE(staging_approval_http_status, 0), scheduled_date, previous_core_version, database_refresh_state
		FROM completion_reports WHERE run_id = ? AND site_id = ?`, runID, siteID))
	if err != nil {
		return CompletionReport{}, err
	}
	return report, tx.Commit()
}

func readCompletionReport(row interface{ Scan(...any) error }) (CompletionReport, error) {
	var report CompletionReport
	var verified int64
	var themes, plugins string
	err := row.Scan(&report.RunID, &report.SiteName, &report.ClientName, &verified, &report.CoreVersion, &themes, &plugins, &report.FilesystemSecurity, &report.VisualComparisons, &report.ProductionHTTPStatus, &report.PreflightCoreVersion, &report.ThemeChangedPaths, &report.PluginChangedPaths, &report.CoreChangedPaths, &report.StagingApprovalHTTPStatus, &report.ScheduledDate, &report.PreviousCoreVersion, &report.DatabaseRefreshState)
	if err != nil {
		return CompletionReport{}, err
	}
	report.VerifiedAt = time.Unix(verified, 0).UTC()
	if err := json.Unmarshal([]byte(themes), &report.Themes); err != nil {
		return CompletionReport{}, err
	}
	if err := json.Unmarshal([]byte(plugins), &report.Plugins); err != nil {
		return CompletionReport{}, err
	}
	return report, nil
}

// SiteReportEntry lists a run's available completion and audit reports.
type SiteReportEntry struct {
	RunID                  int64
	CompletedAt, AuditedAt time.Time
}

// SiteReports lists saved reports in current site scope, newest run first.
func (q *Queue) SiteReports(ctx context.Context, actorID, siteID, before int64) ([]SiteReportEntry, error) {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := inventory.RequireSiteAccess(ctx, tx, actorID, siteID); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT run_id, MAX(completed_at), MAX(audited_at) FROM (
			SELECT run_id, verified_at AS completed_at, NULL AS audited_at FROM completion_reports
			WHERE site_id = ?1 AND (?2 = 0 OR run_id < ?2)
			UNION ALL
			SELECT run_id, NULL, inspected_at FROM audit_reports
			WHERE site_id = ?1 AND (?2 = 0 OR run_id < ?2)
		) GROUP BY run_id ORDER BY run_id DESC LIMIT 21`, siteID, before)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var reports []SiteReportEntry
	for rows.Next() {
		var report SiteReportEntry
		var completed, audited sql.NullInt64
		if err := rows.Scan(&report.RunID, &completed, &audited); err != nil {
			return nil, err
		}
		if completed.Valid {
			report.CompletedAt = time.Unix(completed.Int64, 0).UTC()
		}
		if audited.Valid {
			report.AuditedAt = time.Unix(audited.Int64, 0).UTC()
		}
		reports = append(reports, report)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return reports, tx.Commit()
}

// ScheduledRunCount summarizes one outcome among scheduled runs without a saved report.
type ScheduledRunCount struct {
	Outcome string
	Count   int
}

// ClientReportSummary groups saved reports within the selected client and date range.
type ClientReportSummary struct {
	Name       string
	Completed  []CompletionReport
	Audits     []AuditReport
	Unreported []ScheduledRunCount
}

// ClientReports reads saved reports in a date range for an actor with client-level access.
func (q *Queue) ClientReports(ctx context.Context, actorID, clientID int64, from, until time.Time, bySchedule bool) (ClientReportSummary, error) {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return ClientReportSummary{}, err
	}
	defer tx.Rollback()
	client, err := inventory.ReadClient(ctx, tx, actorID, clientID)
	if err != nil {
		return ClientReportSummary{}, err
	}
	const limit = 200
	var rangeFrom, rangeEnd any = from.Unix(), until.Unix()
	completionRange := "r.verified_at >= ? AND r.verified_at < ? ORDER BY r.verified_at DESC, r.run_id DESC"
	auditRange := "r.inspected_at >= ? AND r.inspected_at < ? ORDER BY r.inspected_at DESC, r.run_id DESC"
	if bySchedule {
		rangeFrom, rangeEnd = from.Format(time.DateOnly), until.AddDate(0, 0, -1).Format(time.DateOnly)
		completionRange = "r.scheduled_date <> '' AND r.scheduled_date >= ? AND r.scheduled_date <= ? ORDER BY r.scheduled_date DESC, r.verified_at DESC, r.run_id DESC"
		auditRange = "r.scheduled_date <> '' AND r.scheduled_date >= ? AND r.scheduled_date <= ? ORDER BY r.scheduled_date DESC, r.inspected_at DESC, r.run_id DESC"
	}
	summary := ClientReportSummary{Name: client.Name}
	rows, err := tx.QueryContext(ctx, `
		SELECT r.run_id, r.site_name, r.client_name, r.verified_at, r.core_version, r.themes, r.plugins, r.filesystem_security, r.visual_comparisons, COALESCE(r.production_http_status, 0), r.preflight_core_version, r.theme_changed_paths, r.plugin_changed_paths, r.core_changed_paths, COALESCE(r.staging_approval_http_status, 0), r.scheduled_date, r.previous_core_version, r.database_refresh_state
		FROM completion_reports r JOIN sites s ON s.id = r.site_id
		WHERE s.client_id = ? AND `+completionRange+` LIMIT ?`, clientID, rangeFrom, rangeEnd, limit+1)
	if err != nil {
		return ClientReportSummary{}, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(summary.Completed) == limit {
			return ClientReportSummary{Name: client.Name}, ErrCompletionReportLimit
		}
		report, err := readCompletionReport(rows)
		if err != nil {
			return ClientReportSummary{}, err
		}
		summary.Completed = append(summary.Completed, report)
	}
	if err := rows.Err(); err != nil {
		return ClientReportSummary{}, err
	}
	if err := rows.Close(); err != nil {
		return ClientReportSummary{}, err
	}
	audits, err := tx.QueryContext(ctx, `
		SELECT r.run_id, r.site_name, r.client_name, r.inspected_at, r.core_version, r.plugin_count, r.theme_count,
			r.comparison_recorded, r.files_added, r.files_modified, r.files_removed, r.files_replaced, r.production_core_version, r.no_managed_changes, r.saved_run_status, r.no_change_scan_coverage, r.scheduled_date, r.plugin_versions, r.theme_versions, r.registered_core_version, r.prepared_packages, r.unmatched_packages, r.unavailable_package_checks, r.public_core_offer_state, r.public_core_offer_version, r.public_plugin_offer_state, r.public_theme_offer_state, r.database_refresh_state
		FROM audit_reports r JOIN sites s ON s.id = r.site_id
		WHERE s.client_id = ? AND `+auditRange+` LIMIT ?`, clientID, rangeFrom, rangeEnd, limit-len(summary.Completed)+1)
	if err != nil {
		return ClientReportSummary{}, err
	}
	defer audits.Close()
	for audits.Next() {
		if len(summary.Completed)+len(summary.Audits) == limit {
			return ClientReportSummary{Name: client.Name}, ErrCompletionReportLimit
		}
		report, err := readAuditReport(audits)
		if err != nil {
			return ClientReportSummary{}, err
		}
		summary.Audits = append(summary.Audits, report)
	}
	if err := audits.Err(); err != nil {
		return ClientReportSummary{}, err
	}
	if err := audits.Close(); err != nil {
		return ClientReportSummary{}, err
	}
	if bySchedule {
		summary.Unreported, err = countUnreportedRuns(ctx, tx, clientID, from.Format(time.DateOnly), until.Format(time.DateOnly))
		if err != nil {
			return ClientReportSummary{}, err
		}
	}
	return summary, tx.Commit()
}

func countUnreportedRuns(ctx context.Context, tx *sql.Tx, clientID int64, from, until string) ([]ScheduledRunCount, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT CASE
			WHEN r.status <> 'completed' THEN upper(substr(r.status, 1, 1)) || substr(r.status, 2)
			WHEN EXISTS (SELECT 1 FROM review_production_verifications v WHERE v.run_id = r.id) THEN 'Production release verified'
			WHEN EXISTS (SELECT 1 FROM review_publications p WHERE p.run_id = r.id) THEN 'Review branch published'
			WHEN EXISTS (SELECT 1 FROM assembled_updates b WHERE b.run_id = r.id AND b.changed_paths = 0) THEN 'No net managed file changes'
			ELSE 'Completed checks or preparation' END AS outcome, count(*)
		FROM runs r JOIN sites s ON s.id = r.site_id
		WHERE s.client_id = ? AND r.scheduled_date >= ? AND r.scheduled_date < ?
			AND NOT EXISTS (SELECT 1 FROM completion_reports c WHERE c.run_id = r.id)
			AND NOT EXISTS (SELECT 1 FROM audit_reports a WHERE a.run_id = r.id)
		GROUP BY outcome ORDER BY outcome`, clientID, from, until)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var counts []ScheduledRunCount
	for rows.Next() {
		var count ScheduledRunCount
		if err := rows.Scan(&count.Outcome, &count.Count); err != nil {
			return nil, err
		}
		counts = append(counts, count)
	}
	return counts, rows.Err()
}
