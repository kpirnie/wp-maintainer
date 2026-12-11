// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"fmt"
	"log"
	"time"
)

// RunReportRetention checks daily report expiry on startup and after each hourly tick.
func (q *Queue) RunReportRetention(ctx context.Context) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		if err := q.ExpireReports(ctx, time.Now()); err != nil && ctx.Err() == nil {
			log.Printf("expire maintenance reports: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// ExpireReports purges expired reports once per UTC date using each client's retention policy.
func (q *Queue) ExpireReports(ctx context.Context, now time.Time) error {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	today := now.UTC().Format(time.DateOnly)

	// Preserve the daily cursor in the same transaction as the deletes so a failed pass can retry.
	result, err := tx.ExecContext(ctx, `
		INSERT INTO report_retention_cursor (singleton, finished_date) VALUES (1, ?)
		ON CONFLICT(singleton) DO UPDATE SET finished_date = excluded.finished_date
		WHERE report_retention_cursor.finished_date < excluded.finished_date`, today)
	if err != nil {
		return err
	}
	won, err := result.RowsAffected()
	if err != nil || won == 0 {
		return err
	}

	var counts ReportRetentionPreview
	for _, report := range []struct {
		table, observedAt string
		count             *int
	}{
		{"completion_reports", "verified_at", &counts.Completed},
		{"audit_reports", "inspected_at", &counts.Audits},
	} {
		// The target table and date column are fixed. Terminal runs are the only eligible sources.
		result, err := tx.ExecContext(ctx, "DELETE FROM "+report.table+" WHERE run_id IN ("+`
			SELECT saved.run_id FROM `+report.table+` saved
			JOIN runs r ON r.id = saved.run_id JOIN sites site ON site.id = saved.site_id
			LEFT JOIN client_report_retention client ON client.client_id = site.client_id
			JOIN report_retention_default defaults ON defaults.singleton = 1
			WHERE r.status IN ('cancelled', 'failed', 'completed') AND saved.`+report.observedAt+`
				< unixepoch(date(?, printf('-%d days', COALESCE(client.days, defaults.days)))))`, today)
		if err != nil {
			return err
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return err
		}
		*report.count = int(affected)
	}
	if counts.Completed+counts.Audits != 0 {
		subject := fmt.Sprintf("date=%s completed=%d audit=%d", today, counts.Completed, counts.Audits)
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO audit_events (action, subject, occurred_at) VALUES ('reports.expired', ?, ?)`, subject, now.Unix()); err != nil {
			return err
		}
	}
	return tx.Commit()
}
