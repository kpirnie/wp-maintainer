// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"encoding/json"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/inventory"
)

// ReportVersion is the public version information for a prepared package.
type ReportVersion struct {
	Slug    string `json:"slug"`
	Version string `json:"version"`
}

// CompletionReport is a client-facing snapshot for a verified production release.
type CompletionReport struct {
	RunID                int64
	SiteName, ClientName string
	VerifiedAt           time.Time
	CoreVersion          string
	Themes, Plugins      []ReportVersion
}

// GenerateCompletionReport snapshots the public report facts for a verified release.
func (q *Queue) GenerateCompletionReport(ctx context.Context, actorID, siteID, runID int64) error {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `
		INSERT INTO completion_reports (run_id, site_id, site_name, client_name, verified_at, core_version, themes, plugins)
		SELECT v.run_id, site.id, site.name, client.name, v.verified_at, COALESCE(core.package_version, ''),
			COALESCE((SELECT json_group_array(json_object('slug', json_extract(value, '$.slug'), 'version', json_extract(value, '$.version')))
				FROM json_each(theme.releases)), '[]'),
			COALESCE((SELECT json_group_array(json_object('slug', json_extract(value, '$.slug'), 'version', json_extract(value, '$.version')))
				FROM json_each(plugin.releases)), '[]')
		FROM review_production_verifications v JOIN runs r ON r.id = v.run_id
		JOIN sites site ON site.id = r.site_id JOIN clients client ON client.id = site.client_id
		LEFT JOIN core_preparations core ON core.run_id = r.id AND core.changed_paths IS NOT NULL
		LEFT JOIN component_preparations theme ON theme.run_id = r.id AND theme.kind = 'theme' AND theme.changed_paths IS NOT NULL
		LEFT JOIN component_preparations plugin ON plugin.run_id = r.id AND plugin.kind = 'plugin' AND plugin.changed_paths IS NOT NULL
		WHERE r.id = ? AND r.site_id = ? AND r.status = 'completed'
		ON CONFLICT(run_id) DO NOTHING`, runID, siteID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 1 {
		if err := event(ctx, tx, runID, actorID, 0, "report.completion_generated", time.Now().Unix()); err != nil {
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
	var report CompletionReport
	var verified int64
	var themes, plugins string
	err = tx.QueryRowContext(ctx, `
		SELECT run_id, site_name, client_name, verified_at, core_version, themes, plugins
		FROM completion_reports WHERE run_id = ? AND site_id = ?`, runID, siteID).
		Scan(&report.RunID, &report.SiteName, &report.ClientName, &verified, &report.CoreVersion, &themes, &plugins)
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
	return report, tx.Commit()
}

// SiteCompletionReports lists completed reports in current site scope, newest run first.
func (q *Queue) SiteCompletionReports(ctx context.Context, actorID, siteID, before int64) ([]CompletionReport, error) {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := inventory.RequireSiteAccess(ctx, tx, actorID, siteID); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT run_id, site_name, verified_at FROM completion_reports
		WHERE site_id = ? AND (? = 0 OR run_id < ?) ORDER BY run_id DESC LIMIT 21`, siteID, before, before)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var reports []CompletionReport
	for rows.Next() {
		var report CompletionReport
		var verified int64
		if err := rows.Scan(&report.RunID, &report.SiteName, &verified); err != nil {
			return nil, err
		}
		report.VerifiedAt = time.Unix(verified, 0).UTC()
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
