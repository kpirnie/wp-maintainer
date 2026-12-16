// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"errors"
	"log"
	"time"
)

// RunReports processes persisted report requests on startup and once per minute.
func (q *Queue) RunReports(ctx context.Context, completionEnabled bool) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		if completionEnabled {
			if err := q.generateQueuedCompletionReports(ctx); err != nil && ctx.Err() == nil {
				log.Printf("generate queued completion reports: %v", err)
			}
		}
		if q.automaticNoChangeAudits {
			if err := q.generateQueuedNoChangeAudits(ctx); err != nil && ctx.Err() == nil {
				log.Printf("generate queued no-change audits: %v", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (q *Queue) generateQueuedCompletionReports(ctx context.Context) error {
	type pendingReport struct{ runID, siteID, actorID int64 }
	var after int64
	for {
		rows, err := q.db.QueryContext(ctx, `
			SELECT v.run_id, r.site_id, v.actor_id
			FROM review_production_verifications v JOIN runs r ON r.id = v.run_id
			JOIN sites site ON site.id = r.site_id AND site.status = 'active'
			JOIN clients client ON client.id = site.client_id AND client.status = 'active'
			JOIN accounts actor ON actor.id = v.actor_id AND actor.disabled_at IS NULL
				AND actor.role IN ('admin', 'manager')
			WHERE v.report_pending = 1 AND v.run_id > ? ORDER BY v.run_id LIMIT 50`, after)
		if err != nil {
			return err
		}
		var pending []pendingReport
		for rows.Next() {
			var item pendingReport
			if err := rows.Scan(&item.runID, &item.siteID, &item.actorID); err != nil {
				rows.Close()
				return err
			}
			pending = append(pending, item)
		}
		err = rows.Err()
		if closeErr := rows.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
		if len(pending) == 0 {
			return nil
		}
		for _, item := range pending {
			err := q.generateCompletionReport(ctx, item.actorID, item.siteID, item.runID, true)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil && !errors.Is(err, ErrForbidden) {
				log.Printf("generate queued completion report for run %d: %v", item.runID, err)
			}
			after = item.runID
		}
	}
}

func (q *Queue) generateQueuedNoChangeAudits(ctx context.Context) error {
	type pendingAudit struct{ runID, siteID int64 }
	var after int64
	for {
		rows, err := q.db.QueryContext(ctx, `
			SELECT b.run_id, r.site_id FROM assembled_updates b JOIN runs r ON r.id = b.run_id
			JOIN sites site ON site.id = r.site_id AND site.status = 'active'
			JOIN clients client ON client.id = site.client_id AND client.status = 'active'
			WHERE b.audit_pending = 1 AND r.status = 'completed' AND b.run_id > ? ORDER BY b.run_id LIMIT 50`, after)
		if err != nil {
			return err
		}
		var pending []pendingAudit
		for rows.Next() {
			var item pendingAudit
			if err := rows.Scan(&item.runID, &item.siteID); err != nil {
				rows.Close()
				return err
			}
			pending = append(pending, item)
		}
		err = rows.Err()
		if closeErr := rows.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
		if len(pending) == 0 {
			return nil
		}
		for _, item := range pending {
			err := q.generateAuditReport(ctx, 0, item.siteID, item.runID, true)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				log.Printf("generate queued no-change audit for run %d: %v", item.runID, err)
			}
			after = item.runID
		}
	}
}
