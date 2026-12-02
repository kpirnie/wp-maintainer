// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package inventory

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"
)

// ErrArchived indicates a scope that is read-only until restored.
var ErrArchived = errors.New("archived clients and sites are read-only")

// ErrLifecycle indicates a missing resource or an invalid lifecycle transition.
var ErrLifecycle = errors.New("invalid or unavailable lifecycle transition")

// Status is the operator-controlled lifecycle state of a client or site.
type Status string

const (
	// Active allows maintenance runs when other admission checks pass.
	Active Status = "active"
	// Disabled blocks maintenance runs and permits settings changes.
	Disabled Status = "disabled"
	// Archived blocks maintenance runs and settings changes.
	Archived Status = "archived"
)

// SetSiteStatus applies an administrator-only site lifecycle transition.
func (s *Service) SetSiteStatus(ctx context.Context, actorID, siteID int64, next Status) error {
	return s.setStatus(ctx, actorID, siteID, next, true)
}

// SetClientStatus applies an administrator-only lifecycle transition to a client.
func (s *Service) SetClientStatus(ctx context.Context, actorID, clientID int64, next Status) error {
	return s.setStatus(ctx, actorID, clientID, next, false)
}

func (s *Service) setStatus(ctx context.Context, actorID, id int64, next Status, site bool) error {
	if next != Active && next != Disabled && next != Archived {
		return ErrLifecycle
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := requireAdmin(ctx, tx, actorID); err != nil {
		return err
	}

	table, kind, runScope := "clients", "client", "s.client_id"
	if site {
		table, kind, runScope = "sites", "site", "s.id"
		var parent Status
		err := tx.QueryRowContext(ctx, "SELECT c.status FROM sites s JOIN clients c ON c.id = s.client_id WHERE s.id = ?",
			id).Scan(&parent)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrLifecycle
		}
		if err != nil {
			return err
		}
		if parent == Archived {
			return ErrArchived
		}
	}
	var current Status
	err = tx.QueryRowContext(ctx, "SELECT status FROM "+table+" WHERE id = ?", id).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrLifecycle
	}
	if err != nil {
		return err
	}
	if current == next {
		return nil
	}
	if current == Archived && next != Disabled {
		return ErrLifecycle
	}

	var active bool
	err = tx.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM runs r JOIN sites s ON s.id = r.site_id
			WHERE `+runScope+` = ? AND r.status IN ('queued','running','pausing','paused','cancelling'))`,
		id).Scan(&active)
	if err != nil {
		return err
	}
	if active {
		return ErrActiveRun
	}
	if _, err := tx.ExecContext(ctx, "UPDATE "+table+" SET status = ?,"+
		" maintenance_resumed_at = CASE WHEN ? = 'active' THEN ? ELSE maintenance_resumed_at END WHERE id = ?", next, next, time.Now().Unix(), id); err != nil {
		return err
	}
	if err := record(ctx, tx, actorID, kind+".status."+string(next), kind+":"+strconv.FormatInt(id, 10)); err != nil {
		return err
	}
	return tx.Commit()
}

// RequireEditableSite verifies current management access and archive state in a write transaction.
func RequireEditableSite(ctx context.Context, q siteQuerier, actorID, siteID int64) error {
	site, err := scopedSite(ctx, q, actorID, siteID)
	if err != nil {
		return err
	}
	if !site.CanManage {
		return ErrForbidden
	}
	if site.Status == Archived || site.ClientStatus == Archived {
		return ErrArchived
	}
	return nil
}

// RequireEditableClient verifies current client access and archive state in a write transaction.
func RequireEditableClient(ctx context.Context, q siteQuerier, actorID, clientID int64) error {
	if err := RequireClientManager(ctx, q, actorID, clientID); err != nil {
		return err
	}
	var state Status
	if err := q.QueryRowContext(ctx, "SELECT status FROM clients WHERE id = ?", clientID).Scan(&state); err != nil {
		return err
	}
	if state == Archived {
		return ErrArchived
	}
	return nil
}
