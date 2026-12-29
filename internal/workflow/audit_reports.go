// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/inventory"
)

// InstalledVersion is the public name and declared version of one installed component.
type InstalledVersion struct {
	Name               string `json:"name"`
	Version            string `json:"version"`
	Entry              string `json:"entry,omitempty"`
	RegisteredVersion  string `json:"registered_version,omitempty"`
	PublicOfferVersion string `json:"public_offer_version,omitempty"`
	ParentTheme        string `json:"parent_theme,omitempty"`
	ParentVersion      string `json:"parent_version,omitempty"`
}

func encodeInstalledVersions(versions []InstalledVersion) (sql.NullString, error) {
	if versions == nil {
		return sql.NullString{}, nil
	}
	const maxComponentBytes = 16384
	payload := []byte{'['}
	for _, version := range versions {
		encoded, err := json.Marshal(version)
		if err != nil {
			return sql.NullString{}, err
		}
		if len(payload)+len(encoded)+2 > maxComponentBytes {
			break
		}
		if len(payload) > 1 {
			payload = append(payload, ',')
		}
		payload = append(payload, encoded...)
	}
	return sql.NullString{String: string(append(payload, ']')), Valid: true}, nil
}

// PublicComponentOfferState summarizes coverage of a public update lookup.
type PublicComponentOfferState string

const (
	PublicComponentOfferChecked     PublicComponentOfferState = "checked"
	PublicComponentOfferSkipped     PublicComponentOfferState = "skipped"
	PublicComponentOfferUnavailable PublicComponentOfferState = "unavailable"
)

// Label describes the coverage of the saved lookup.
func (s PublicComponentOfferState) Label() string {
	switch s {
	case PublicComponentOfferChecked:
		return "WordPress.org responded for the submitted inventory."
	case PublicComponentOfferSkipped:
		return "No eligible entries to submit."
	case PublicComponentOfferUnavailable:
		return "Could not check."
	default:
		return ""
	}
}

// AuditPackage is the public identity of an observed WordPress package.
type AuditPackage struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Version string `json:"version"`
}

// AuditReport captures WordPress inventory and the scope of any saved file comparison.
type AuditReport struct {
	RunID                                                  int64
	SiteName, ClientName, CoreVersion                      string
	ProductionCoreVersion, SavedRunStatus                  string
	RegisteredCoreVersion                                  string
	PublicCoreOfferState, PublicCoreOfferVersion           string
	PublicPluginOfferState, PublicThemeOfferState          PublicComponentOfferState
	DatabaseRefreshState                                   DatabaseRefreshReportState
	ScheduledDate                                          string
	NoChangeScanCoverage                                   string
	PreparedPackages, UnmatchedPackages                    []AuditPackage
	UnavailablePackageChecks                               []string
	InspectedAt                                            time.Time
	Plugins, Themes                                        int
	PluginVersions, ThemeVersions                          []InstalledVersion
	HasComparison, NoManagedChanges                        bool
	FilesAdded, FilesModified, FilesRemoved, FilesReplaced int
}

// PublicCoreOffer describes the saved WordPress.org en_US observation.
func (r AuditReport) PublicCoreOffer() string {
	switch r.PublicCoreOfferState {
	case "offered":
		return r.PublicCoreOfferVersion
	case "no_offer":
		return "No general upgrade offer returned."
	case "unavailable":
		return "Could not check."
	default:
		return ""
	}
}

// GenerateAuditReport saves the public inventory observations from a completed inspection attempt.
func (q *Queue) GenerateAuditReport(ctx context.Context, actorID, siteID, runID int64) error {
	return q.generateAuditReport(ctx, actorID, siteID, runID, false)
}

func (q *Queue) generateAuditReport(ctx context.Context, actorID, siteID, runID int64, pendingOnly bool) error {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if pendingOnly {
		var pending bool
		if err := tx.QueryRowContext(ctx, `
			SELECT EXISTS (SELECT 1 FROM assembled_updates b JOIN runs r ON r.id = b.run_id
				JOIN sites site ON site.id = r.site_id AND site.status = 'active'
				JOIN clients client ON client.id = site.client_id AND client.status = 'active'
				WHERE b.run_id = ? AND r.site_id = ? AND r.status = 'completed'
					AND r.scheduled_date IS NOT NULL AND b.changed_paths = 0 AND b.audit_pending = 1)`, runID, siteID).Scan(&pending); err != nil {
			return err
		}
		if !pending {
			return nil
		}
	} else if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `
		INSERT INTO audit_reports (run_id, site_id, site_name, client_name, inspected_at, core_version,
			plugin_count, theme_count, comparison_recorded, files_added, files_modified, files_removed, files_replaced, production_core_version, no_managed_changes, saved_run_status, no_change_scan_coverage, scheduled_date, plugin_versions, theme_versions, registered_core_version, prepared_packages, unmatched_packages, unavailable_package_checks, public_core_offer_state, public_core_offer_version, public_plugin_offer_state, public_theme_offer_state, database_refresh_state)
		SELECT r.id, site.id, site.name, client.name, a.ended_at, i.core_version, i.plugin_count, i.theme_count,
			i.comparison_state = 'compared', i.files_added, i.files_modified, i.files_removed, i.files_replaced,
			CASE WHEN i.comparison_state = 'compared' THEN i.compared_production_core ELSE '' END,
			bundle.run_id IS NOT NULL, r.status,
			COALESCE((SELECT CASE json_extract(m.summary, '$.Execution')
				WHEN 'complete' THEN 'complete' WHEN 'limited' THEN 'limited' ELSE '' END
				FROM run_steps scan JOIN run_attempts checked ON checked.run_id = scan.run_id AND checked.step = scan.position
				JOIN malware_checks m ON m.attempt_id = checked.id AND m.passed = 1
				WHERE scan.run_id = r.id AND scan.name = ? AND checked.status = 'succeeded'
					AND json_extract(m.summary, '$.PreparedUpdates') = 1
					AND json_extract(m.summary, '$.PreparedCommit') = COALESCE(
						NULLIF(bundle.verified_head, ''), NULLIF(plugin.prepared_commit, ''), NULLIF(theme.prepared_commit, ''),
						NULLIF(core.prepared_commit, ''), NULLIF(staging.prepared_commit, ''), bundle.staging_base)
				ORDER BY checked.id DESC LIMIT 1), ''), COALESCE(r.scheduled_date, ''),
			CASE WHEN i.plugin_versions IS NOT NULL THEN (
				SELECT json_group_array(json_patch(json_object('name', json_extract(value, '$.name'), 'version', json_extract(value, '$.version')),
					json_object('registered_version', json_extract(value, '$.registered_version'), 'public_offer_version', json_extract(value, '$.public_offer_version'))))
				FROM json_each(i.plugin_versions)) END,
			CASE WHEN i.theme_versions IS NOT NULL THEN (
				SELECT json_group_array(json_patch(json_object('name', json_extract(value, '$.name'), 'version', json_extract(value, '$.version')),
					json_object('registered_version', json_extract(value, '$.registered_version'), 'parent_theme', json_extract(value, '$.parent_theme'),
						'parent_version', json_extract(value, '$.parent_version'), 'public_offer_version', json_extract(value, '$.public_offer_version'))))
				FROM json_each(i.theme_versions)) END, i.registered_core_version,
			(SELECT json_group_array(json_object('kind', kind, 'name', name, 'version', version)) FROM (
				SELECT 'Core' AS kind, 'WordPress' AS name, core.package_version AS version WHERE core.changed_paths IS NOT NULL
				UNION ALL SELECT 'Theme', json_extract(value, '$.slug'), json_extract(value, '$.version')
					FROM json_each(theme.releases) WHERE theme.changed_paths IS NOT NULL
				UNION ALL SELECT 'Plugin', json_extract(value, '$.slug'), json_extract(value, '$.version')
					FROM json_each(plugin.releases) WHERE plugin.changed_paths IS NOT NULL)), i.unmatched_packages, i.unavailable_package_checks, i.public_core_offer_state, i.public_core_offer_version, i.public_plugin_offer_state, i.public_theme_offer_state, `+reportDatabaseRefreshState+`
		FROM runs r JOIN sites site ON site.id = r.site_id JOIN clients client ON client.id = site.client_id
		JOIN run_steps step ON step.run_id = r.id AND step.position = 0 AND step.name IN (?, ?)
		JOIN run_attempts a ON a.run_id = r.id AND a.step = 0 AND a.status IN ('succeeded', 'failed')
		JOIN staging_inspections i ON i.attempt_id = a.id AND i.core_version <> ''
		LEFT JOIN assembled_updates bundle ON bundle.run_id = r.id AND r.status = 'completed' AND bundle.changed_paths = 0
		LEFT JOIN staging_preparations staging ON staging.run_id = bundle.run_id AND staging.staging_base = bundle.staging_base
		LEFT JOIN core_preparations core ON core.run_id = staging.run_id
		LEFT JOIN component_preparations theme ON theme.run_id = staging.run_id AND theme.kind = 'theme'
		LEFT JOIN component_preparations plugin ON plugin.run_id = staging.run_id AND plugin.kind = 'plugin'
		WHERE r.id = ? AND r.site_id = ? AND r.status IN ('paused', 'cancelled', 'failed', 'completed') AND a.ended_at IS NOT NULL
		ORDER BY a.id DESC LIMIT 1
		ON CONFLICT(run_id) DO NOTHING`, PostUpdateScan, StagingInspection, MaintenancePreflight, runID, siteID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 1 {
		if err := event(ctx, tx, runID, actorID, 0, "report.audit_generated", time.Now().Unix()); err != nil {
			return err
		}
	} else {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM audit_reports WHERE run_id = ? AND site_id = ?)", runID, siteID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrTransition
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE assembled_updates SET audit_pending = 0 WHERE run_id = ? AND audit_pending = 1", runID); err != nil {
		return err
	}
	return tx.Commit()
}

// AuditReport reads an existing snapshot for a site the actor can access.
func (q *Queue) AuditReport(ctx context.Context, actorID, siteID, runID int64) (AuditReport, error) {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return AuditReport{}, err
	}
	defer tx.Rollback()
	if err := inventory.RequireSiteAccess(ctx, tx, actorID, siteID); err != nil {
		return AuditReport{}, err
	}
	report, err := readAuditReport(tx.QueryRowContext(ctx, `
		SELECT run_id, site_name, client_name, inspected_at, core_version, plugin_count, theme_count,
			comparison_recorded, files_added, files_modified, files_removed, files_replaced, production_core_version, no_managed_changes, saved_run_status, no_change_scan_coverage, scheduled_date, plugin_versions, theme_versions, registered_core_version, prepared_packages, unmatched_packages, unavailable_package_checks, public_core_offer_state, public_core_offer_version, public_plugin_offer_state, public_theme_offer_state, database_refresh_state
		FROM audit_reports WHERE run_id = ? AND site_id = ?`, runID, siteID))
	if err != nil {
		return AuditReport{}, err
	}
	return report, tx.Commit()
}

func readAuditReport(row interface{ Scan(...any) error }) (AuditReport, error) {
	var report AuditReport
	var inspected int64
	var plugins, themes sql.NullString
	var prepared, unmatched, unavailable string
	err := row.Scan(&report.RunID, &report.SiteName, &report.ClientName, &inspected, &report.CoreVersion,
		&report.Plugins, &report.Themes, &report.HasComparison, &report.FilesAdded, &report.FilesModified, &report.FilesRemoved, &report.FilesReplaced, &report.ProductionCoreVersion, &report.NoManagedChanges, &report.SavedRunStatus, &report.NoChangeScanCoverage, &report.ScheduledDate, &plugins, &themes, &report.RegisteredCoreVersion, &prepared, &unmatched, &unavailable, &report.PublicCoreOfferState, &report.PublicCoreOfferVersion, &report.PublicPluginOfferState, &report.PublicThemeOfferState, &report.DatabaseRefreshState)
	if err != nil {
		return AuditReport{}, err
	}
	if plugins.Valid {
		if err := json.Unmarshal([]byte(plugins.String), &report.PluginVersions); err != nil {
			return AuditReport{}, err
		}
	}
	if themes.Valid {
		if err := json.Unmarshal([]byte(themes.String), &report.ThemeVersions); err != nil {
			return AuditReport{}, err
		}
	}
	if err := json.Unmarshal([]byte(prepared), &report.PreparedPackages); err != nil {
		return AuditReport{}, err
	}
	if err := json.Unmarshal([]byte(unmatched), &report.UnmatchedPackages); err != nil {
		return AuditReport{}, err
	}
	if err := json.Unmarshal([]byte(unavailable), &report.UnavailablePackageChecks); err != nil {
		return AuditReport{}, err
	}
	report.InspectedAt = time.Unix(inspected, 0).UTC()
	return report, nil
}
