// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package inventory

import "context"

// MaintenanceAttention identifies a scoped run waiting for an operator decision.
type MaintenanceAttention struct {
	RunID, SiteID int64
	Site, Client  string
	Reason        string
}

// MaintenanceAttention returns the oldest pending approvals and reconciliations the actor can handle.
func (s *Service) MaintenanceAttention(ctx context.Context, actorID, afterRun int64) ([]MaintenanceAttention, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.id, s.id, s.name, c.name,
			CASE r.pause_reason WHEN 'approval' THEN 'Approval required' ELSE 'Reconciliation required' END
		FROM runs r JOIN sites s ON s.id = r.site_id JOIN clients c ON c.id = s.client_id
		JOIN accounts a ON a.id = ? AND a.disabled_at IS NULL AND a.role IN ('admin', 'manager')
		WHERE r.id > ? AND r.status = 'paused' AND r.pause_reason IN ('approval', 'reconciliation')
			AND (`+siteAccess+`)
		ORDER BY r.id LIMIT 11`, actorID, afterRun)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []MaintenanceAttention
	for rows.Next() {
		var item MaintenanceAttention
		if err := rows.Scan(&item.RunID, &item.SiteID, &item.Site, &item.Client, &item.Reason); err != nil {
			return nil, err
		}
		pending = append(pending, item)
	}
	return pending, rows.Err()
}
