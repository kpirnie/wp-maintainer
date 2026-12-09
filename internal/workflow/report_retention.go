// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"time"
)

// ReportRetentionPreview counts saved reports eligible for a selected retention cutoff.
type ReportRetentionPreview struct {
	Completed, Audits int
}

// PreviewReportRetention counts reports without modifying any saved data.
func (q *Queue) PreviewReportRetention(ctx context.Context, actorID, clientID int64, before time.Time) (ReportRetentionPreview, error) {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return ReportRetentionPreview{}, err
	}
	defer tx.Rollback()

	var allowed bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM accounts WHERE id = ? AND role = 'admin' AND disabled_at IS NULL)`,
		actorID).Scan(&allowed); err != nil {
		return ReportRetentionPreview{}, err
	}
	if !allowed {
		return ReportRetentionPreview{}, ErrForbidden
	}
	var counts ReportRetentionPreview
	err = tx.QueryRowContext(ctx, `
		SELECT
			(SELECT count(*) FROM completion_reports report
				JOIN runs r ON r.id = report.run_id JOIN sites site ON site.id = report.site_id
				WHERE r.status = 'completed' AND report.verified_at < ?1 AND (?2 = 0 OR site.client_id = ?2)),
			(SELECT count(*) FROM audit_reports report
				JOIN runs r ON r.id = report.run_id JOIN sites site ON site.id = report.site_id
				WHERE r.status IN ('failed', 'completed') AND report.inspected_at < ?1 AND (?2 = 0 OR site.client_id = ?2))`,
		before.Unix(), clientID).Scan(&counts.Completed, &counts.Audits)
	if err != nil {
		return ReportRetentionPreview{}, err
	}
	return counts, tx.Commit()
}
