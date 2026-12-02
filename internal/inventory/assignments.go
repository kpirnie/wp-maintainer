// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package inventory

import (
	"context"
	"database/sql"
	"strconv"
)

// SetClientAccess grants or revokes inherited access for a manager.
func (s *Service) SetClientAccess(ctx context.Context, actorID, accountID, clientID int64, grant bool) error {
	return s.setAccess(ctx, actorID, accountID, clientID, grant, clientAssignment)
}

// SetSiteAccess grants or revokes direct site access for a manager or user.
func (s *Service) SetSiteAccess(ctx context.Context, actorID, accountID, siteID int64, grant bool) error {
	return s.setAccess(ctx, actorID, accountID, siteID, grant, siteAssignment)
}

type assignment struct {
	kind     string
	validate string
	insert   string
	remove   string
}

var clientAssignment = assignment{
	kind: "client",
	validate: `SELECT EXISTS (SELECT 1 FROM accounts a CROSS JOIN clients c
		WHERE a.id = ? AND c.id = ? AND a.role = 'manager' AND a.disabled_at IS NULL)`,
	insert: "INSERT INTO client_assignments (account_id, client_id) VALUES (?, ?) ON CONFLICT DO NOTHING",
	remove: "DELETE FROM client_assignments WHERE account_id = ? AND client_id = ?",
}

var siteAssignment = assignment{
	kind: "site",
	validate: `SELECT EXISTS (SELECT 1 FROM accounts a CROSS JOIN sites s
		WHERE a.id = ? AND s.id = ? AND a.role IN ('manager', 'user') AND a.disabled_at IS NULL)`,
	insert: "INSERT INTO site_assignments (account_id, site_id) VALUES (?, ?) ON CONFLICT DO NOTHING",
	remove: "DELETE FROM site_assignments WHERE account_id = ? AND site_id = ?",
}

func (s *Service) setAccess(ctx context.Context, actorID, accountID, resourceID int64, grant bool, assignment assignment) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := requireAdmin(ctx, tx, actorID); err != nil {
		return err
	}

	var change sql.Result
	action := "access." + assignment.kind + ".revoke"
	if grant {
		var allowed bool
		if err := tx.QueryRowContext(ctx, assignment.validate, accountID, resourceID).Scan(&allowed); err != nil {
			return err
		}
		if !allowed {
			return ErrForbidden
		}
		change, err = tx.ExecContext(ctx, assignment.insert, accountID, resourceID)
		action = "access." + assignment.kind + ".grant"
	} else {
		change, err = tx.ExecContext(ctx, assignment.remove, accountID, resourceID)
	}
	if err != nil {
		return err
	}
	count, err := change.RowsAffected()
	if err != nil {
		return err
	}
	if count != 0 {
		subject := "account:" + strconv.FormatInt(accountID, 10) + "/" + assignment.kind + ":" + strconv.FormatInt(resourceID, 10)
		if err := record(ctx, tx, actorID, action, subject); err != nil {
			return err
		}
	}
	return tx.Commit()
}
