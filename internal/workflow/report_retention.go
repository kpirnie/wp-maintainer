// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"time"
)

// ReportRetentionPreview counts saved reports eligible for a selected retention cutoff.
type ReportRetentionPreview struct {
	Completed, Audits int
	Selection         string
}

const retentionSelection = `
	SELECT 'completed' AS kind, report.run_id FROM completion_reports report
		JOIN runs r ON r.id = report.run_id JOIN sites site ON site.id = report.site_id
		WHERE r.status = 'completed' AND report.verified_at < ?1 AND (?2 = 0 OR site.client_id = ?2)
	UNION ALL
	SELECT 'audit', report.run_id FROM audit_reports report
		JOIN runs r ON r.id = report.run_id JOIN sites site ON site.id = report.site_id
		WHERE r.status IN ('failed', 'completed') AND report.inspected_at < ?1 AND (?2 = 0 OR site.client_id = ?2)
	ORDER BY kind, run_id`

// PreviewReportRetention counts reports without modifying any saved data.
func (q *Queue) PreviewReportRetention(ctx context.Context, actorID, clientID int64, before time.Time) (ReportRetentionPreview, error) {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return ReportRetentionPreview{}, err
	}
	defer tx.Rollback()
	preview, err := readRetentionSelection(ctx, tx, actorID, clientID, before)
	if err != nil {
		return ReportRetentionPreview{}, err
	}
	return preview, tx.Commit()
}

func readRetentionSelection(ctx context.Context, tx *sql.Tx, actorID, clientID int64, before time.Time) (ReportRetentionPreview, error) {
	var allowed bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM accounts WHERE id = ? AND role = 'admin' AND disabled_at IS NULL)`,
		actorID).Scan(&allowed); err != nil {
		return ReportRetentionPreview{}, err
	}
	if !allowed {
		return ReportRetentionPreview{}, ErrForbidden
	}
	rows, err := tx.QueryContext(ctx, retentionSelection, before.Unix(), clientID)
	if err != nil {
		return ReportRetentionPreview{}, err
	}
	defer rows.Close()
	var preview ReportRetentionPreview
	digest := sha256.New()
	fmt.Fprintf(digest, "%d:%d\n", clientID, before.Unix())
	for rows.Next() {
		var kind string
		var runID int64
		if err := rows.Scan(&kind, &runID); err != nil {
			return ReportRetentionPreview{}, err
		}
		fmt.Fprintf(digest, "%s:%d\n", kind, runID)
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
func PurgeReports(ctx context.Context, tx *sql.Tx, actorID, clientID int64, before time.Time, selection string) error {
	preview, err := readRetentionSelection(ctx, tx, actorID, clientID, before)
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
			retentionSelection+") WHERE kind = ?3)", before.Unix(), clientID, purge.kind); err != nil {
			return err
		}
	}
	subject := fmt.Sprintf("client=%d before=%s completed=%d audit=%d", clientID, before.UTC().Format(time.DateOnly), preview.Completed, preview.Audits)
	_, err = tx.ExecContext(ctx, `
		INSERT INTO audit_events (actor_id, action, subject, occurred_at) VALUES (?, 'reports.purge', ?, ?)`,
		actorID, subject, time.Now().Unix())
	return err
}
