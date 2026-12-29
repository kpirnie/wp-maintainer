// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

// ReportRetentionPreview counts saved reports eligible for a selected retention cutoff.
type ReportRetentionPreview struct {
	Completed, Audits int
	TextBytes         int64
	Selection         string
}

const retentionSelection = `
	SELECT 'completed' AS kind, report.run_id,
		octet_length(report.site_name) + octet_length(report.client_name) + octet_length(report.core_version)
		+ octet_length(report.themes) + octet_length(report.plugins) + octet_length(report.filesystem_security)
		+ octet_length(report.preflight_core_version) + octet_length(report.scheduled_date) + octet_length(report.previous_core_version) + octet_length(report.database_refresh_state) AS text_bytes,
		COALESCE((SELECT max(e.id) FROM run_events e
			WHERE e.run_id = report.run_id AND e.event = 'report.completion_generated'), 0) AS generation_event
		FROM completion_reports report
		JOIN runs r ON r.id = report.run_id JOIN sites site ON site.id = report.site_id
		WHERE r.status = 'completed' AND (?1 IS NULL OR report.verified_at < ?1) AND (?2 = 0 OR site.client_id = ?2) AND (?3 = '' OR ?3 = 'completed')
	UNION ALL
	SELECT 'audit', report.run_id,
		octet_length(report.site_name) + octet_length(report.client_name) + octet_length(report.core_version)
		+ octet_length(report.production_core_version) + octet_length(report.saved_run_status)
		+ octet_length(report.no_change_scan_coverage) + octet_length(report.scheduled_date)
		+ COALESCE(octet_length(report.plugin_versions), 0) + COALESCE(octet_length(report.theme_versions), 0)
		+ octet_length(report.registered_core_version) + octet_length(report.prepared_packages) + octet_length(report.unmatched_packages) + octet_length(report.unavailable_package_checks)
		+ octet_length(report.public_core_offer_state) + octet_length(report.public_core_offer_version)
		+ octet_length(report.public_plugin_offer_state) + octet_length(report.public_theme_offer_state) + octet_length(report.database_refresh_state),
		COALESCE((SELECT max(e.id) FROM run_events e
			WHERE e.run_id = report.run_id AND e.event = 'report.audit_generated'), 0)
		FROM audit_reports report
		JOIN runs r ON r.id = report.run_id JOIN sites site ON site.id = report.site_id
		WHERE r.status IN ('cancelled', 'failed', 'completed') AND (?1 IS NULL OR report.inspected_at < ?1) AND (?2 = 0 OR site.client_id = ?2) AND (?3 = '' OR ?3 = 'audit')
	ORDER BY kind, run_id`

// PreviewReportRetention counts reports and their saved text bytes without modifying any saved data.
func (q *Queue) PreviewReportRetention(ctx context.Context, actorID, clientID int64, before sql.NullInt64, reportKind string) (ReportRetentionPreview, error) {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return ReportRetentionPreview{}, err
	}
	defer tx.Rollback()
	preview, err := readRetentionSelection(ctx, tx, actorID, clientID, before, reportKind)
	if err != nil {
		return ReportRetentionPreview{}, err
	}
	return preview, tx.Commit()
}

func readRetentionSelection(ctx context.Context, tx *sql.Tx, actorID, clientID int64, before sql.NullInt64, reportKind string) (ReportRetentionPreview, error) {
	if err := requireReportAdmin(ctx, tx, actorID); err != nil {
		return ReportRetentionPreview{}, err
	}
	rows, err := tx.QueryContext(ctx, retentionSelection, before, clientID, reportKind)
	if err != nil {
		return ReportRetentionPreview{}, err
	}
	defer rows.Close()
	var preview ReportRetentionPreview
	digest := sha256.New()
	fmt.Fprintf(digest, "%d:%d:%t:%s\n", clientID, before.Int64, before.Valid, reportKind)
	for rows.Next() {
		var kind string
		var runID, textBytes, generationEvent int64
		if err := rows.Scan(&kind, &runID, &textBytes, &generationEvent); err != nil {
			return ReportRetentionPreview{}, err
		}
		fmt.Fprintf(digest, "%s:%d:%d\n", kind, runID, generationEvent)
		preview.TextBytes += textBytes
		if kind == "completed" {
			preview.Completed++
		} else {
			preview.Audits++
		}
	}
	if err := rows.Err(); err != nil {
		return ReportRetentionPreview{}, err
	}
	preview.Selection = hex.EncodeToString(digest.Sum(nil))
	return preview, nil
}

// PurgeReports deletes only the previewed reports inside a reauthenticated administrator transaction.
func PurgeReports(ctx context.Context, tx *sql.Tx, actorID, clientID int64, before sql.NullInt64, reportKind, selection string) error {
	preview, err := readRetentionSelection(ctx, tx, actorID, clientID, before, reportKind)
	if err != nil {
		return err
	}
	if preview.Selection != selection || preview.Completed+preview.Audits == 0 {
		return ErrTransition
	}
	for _, purge := range []struct{ table, kind string }{
		{"completion_reports", "completed"},
		{"audit_reports", "audit"},
	} {
		// Both table names come from this fixed list. Client and cutoff remain bound parameters.
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+purge.table+" WHERE run_id IN (SELECT run_id FROM ("+
			retentionSelection+") WHERE kind = ?4)", before, clientID, reportKind, purge.kind); err != nil {
			return err
		}
	}
	cutoff := "all"
	if before.Valid {
		cutoff = time.Unix(before.Int64, 0).UTC().Format(time.DateOnly)
	}
	if reportKind == "" {
		reportKind = "all"
	}
	subject := fmt.Sprintf("client=%d before=%s kind=%s completed=%d audit=%d text_bytes=%d",
		clientID, cutoff, reportKind, preview.Completed, preview.Audits, preview.TextBytes)
	_, err = tx.ExecContext(ctx, `
		INSERT INTO audit_events (actor_id, action, subject, occurred_at) VALUES (?, 'reports.purge', ?, ?)`,
		actorID, subject, time.Now().Unix())
	return err
}

// ReportRetentionPolicy is the global default and the optional client-specific age limit.
type ReportRetentionPolicy struct {
	DefaultDays int
	ClientDays  int
}

// Days returns the applicable report retention period.
func (p ReportRetentionPolicy) Days() int {
	if p.ClientDays != 0 {
		return p.ClientDays
	}
	return p.DefaultDays
}

// ReportRetentionPolicy returns the saved policy for an administrator.
func (q *Queue) ReportRetentionPolicy(ctx context.Context, actorID, clientID int64) (ReportRetentionPolicy, error) {
	var policy ReportRetentionPolicy
	err := q.db.QueryRowContext(ctx, `
		SELECT defaults.days, COALESCE(client.days, 0)
		FROM report_retention_default defaults
		JOIN accounts actor ON actor.id = ? AND actor.role = 'admin' AND actor.disabled_at IS NULL
		LEFT JOIN client_report_retention client ON client.client_id = ?
		WHERE defaults.singleton = 1`, actorID, clientID).Scan(&policy.DefaultDays, &policy.ClientDays)
	if errors.Is(err, sql.ErrNoRows) {
		return ReportRetentionPolicy{}, ErrForbidden
	}
	return policy, err
}

// SaveReportRetentionPolicy sets the default or a client override without deleting reports.
func (q *Queue) SaveReportRetentionPolicy(ctx context.Context, actorID, clientID int64, days int) error {
	if clientID < 0 || days < 0 || days > 3650 || (clientID == 0 && days == 0) {
		return ErrTransition
	}
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := requireReportAdmin(ctx, tx, actorID); err != nil {
		return err
	}
	if clientID != 0 {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM clients WHERE id = ?)", clientID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrTransition
		}
	}
	switch {
	case clientID == 0:
		_, err = tx.ExecContext(ctx, "UPDATE report_retention_default SET days = ? WHERE singleton = 1", days)
	case days == 0:
		_, err = tx.ExecContext(ctx, "DELETE FROM client_report_retention WHERE client_id = ?", clientID)
	default:
		_, err = tx.ExecContext(ctx, `
			INSERT INTO client_report_retention (client_id, days) VALUES (?, ?)
			ON CONFLICT(client_id) DO UPDATE SET days = excluded.days`, clientID, days)
	}
	if err != nil {
		return err
	}
	subject := fmt.Sprintf("client=%d days=%d", clientID, days)
	_, err = tx.ExecContext(ctx, `
		INSERT INTO audit_events (actor_id, action, subject, occurred_at)
		VALUES (?, 'reports.retention_policy', ?, ?)`, actorID, subject, time.Now().Unix())
	if err != nil {
		return err
	}
	return tx.Commit()
}

func requireReportAdmin(ctx context.Context, tx *sql.Tx, actorID int64) error {
	var allowed bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM accounts WHERE id = ? AND role = 'admin' AND disabled_at IS NULL)`,
		actorID).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return ErrForbidden
	}
	return nil
}
