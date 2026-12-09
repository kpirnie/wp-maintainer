// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package inventory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ErrForbidden indicates that a resource is outside the caller's scope or authority.
var ErrForbidden = errors.New("operation is outside your access scope")

// ErrInvalidName indicates that an inventory name is missing or invalid.
var ErrInvalidName = errors.New("name must contain 1 to 128 printable characters")

// ErrConflict indicates that an inventory record already exists.
var ErrConflict = errors.New("a record with that name already exists")

// Service applies current account roles and assignments to inventory operations.
type Service struct{ db *sql.DB }

// New builds the inventory service.
func New(db *sql.DB) *Service { return &Service{db: db} }

// Client identifies a client available for site creation.
type Client struct {
	ID     int64
	Name   string
	Status Status
}

// Site identifies one installation or an entire WordPress network.
type Site struct {
	ID           int64
	ClientID     int64
	Name         string
	ClientName   string
	CanManage    bool
	Status       Status
	ClientStatus Status
}

const clientAccess = `
	a.role = 'admin'
	OR (a.role = 'manager' AND EXISTS (
		SELECT 1 FROM client_assignments ca WHERE ca.account_id = a.id AND ca.client_id = c.id
	))`

const siteAccess = `
	(` + clientAccess + `)
	OR (a.role IN ('manager', 'user') AND EXISTS (
		SELECT 1 FROM site_assignments sa WHERE sa.account_id = a.id AND sa.site_id = s.id
	))`

// Clients lists clients the actor administers or inherits site access from.
func (s *Service) Clients(ctx context.Context, actorID, afterID int64) ([]Client, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT c.id, c.name, c.status FROM clients c
		JOIN accounts a ON a.id = ? AND a.disabled_at IS NULL
		WHERE c.id > ? AND (`+clientAccess+`)
		ORDER BY c.id LIMIT 100`, actorID, afterID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var clients []Client
	for rows.Next() {
		var client Client
		if err := rows.Scan(&client.ID, &client.Name, &client.Status); err != nil {
			return nil, err
		}
		clients = append(clients, client)
	}
	return clients, rows.Err()
}

// ReadClient verifies client-level access within a caller's transaction.
func ReadClient(ctx context.Context, q siteQuerier, actorID, clientID int64) (Client, error) {
	var client Client
	err := q.QueryRowContext(ctx, `
		SELECT c.id, c.name, c.status FROM clients c
		JOIN accounts a ON a.id = ? AND a.disabled_at IS NULL
		WHERE c.id = ? AND (`+clientAccess+`)`, actorID, clientID).Scan(&client.ID, &client.Name, &client.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return Client{}, ErrForbidden
	}
	return client, err
}

// Sites lists only sites currently visible to the actor.
func (s *Service) Sites(ctx context.Context, actorID, afterID int64) ([]Site, error) {
	return s.listSites(ctx, actorID, 0, afterID)
}

// ClientSites lists accessible sites belonging to one client.
func (s *Service) ClientSites(ctx context.Context, actorID, clientID, afterID int64) ([]Site, error) {
	return s.listSites(ctx, actorID, clientID, afterID)
}

func (s *Service) listSites(ctx context.Context, actorID, clientID, afterID int64) ([]Site, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT s.id, c.id, s.name, c.name, a.role IN ('admin', 'manager'), s.status, c.status
		FROM sites s JOIN clients c ON c.id = s.client_id
		JOIN accounts a ON a.id = ? AND a.disabled_at IS NULL
		WHERE s.id > ? AND (?3 = 0 OR s.client_id = ?3) AND (`+siteAccess+`)
		ORDER BY s.id LIMIT 100`, actorID, afterID, clientID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sites []Site
	for rows.Next() {
		var site Site
		if err := rows.Scan(&site.ID, &site.ClientID, &site.Name, &site.ClientName, &site.CanManage, &site.Status, &site.ClientStatus); err != nil {
			return nil, err
		}
		sites = append(sites, site)
	}
	return sites, rows.Err()
}

// SiteAccess checks site visibility and reports whether the actor can manage it.
func (s *Service) SiteAccess(ctx context.Context, actorID, siteID int64) (Site, error) {
	return scopedSite(ctx, s.db, actorID, siteID)
}

func scopedSite(ctx context.Context, q siteQuerier, actorID, siteID int64) (Site, error) {
	var site Site
	err := q.QueryRowContext(ctx, `
		SELECT s.id, c.id, s.name, c.name, a.role IN ('admin', 'manager'), s.status, c.status
		FROM sites s JOIN clients c ON c.id = s.client_id
		JOIN accounts a ON a.id = ? AND a.disabled_at IS NULL
		WHERE s.id = ? AND (`+siteAccess+`)`, actorID, siteID).
		Scan(&site.ID, &site.ClientID, &site.Name, &site.ClientName, &site.CanManage, &site.Status, &site.ClientStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return Site{}, ErrForbidden
	}
	return site, err
}

type siteQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// RequireSiteAccess verifies current read access within a caller's transaction.
func RequireSiteAccess(ctx context.Context, q siteQuerier, actorID, siteID int64) error {
	_, err := scopedSite(ctx, q, actorID, siteID)
	return err
}

// RequireSiteManager verifies current management scope within a caller's transaction.
func RequireSiteManager(ctx context.Context, q siteQuerier, actorID, siteID int64) error {
	var allowed bool
	err := q.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM sites s JOIN clients c ON c.id = s.client_id
			JOIN accounts a ON a.id = ? AND a.disabled_at IS NULL AND a.role IN ('admin', 'manager')
			WHERE s.id = ? AND (`+siteAccess+`)
		)`, actorID, siteID).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrForbidden
	}
	return nil
}

// CreateClient creates a client and its audit record for an active administrator.
func (s *Service) CreateClient(ctx context.Context, actorID int64, name string) (int64, error) {
	name, err := validateName(name)
	if err != nil {
		return 0, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := requireAdmin(ctx, tx, actorID); err != nil {
		return 0, err
	}
	var id int64
	err = tx.QueryRowContext(ctx, `
		INSERT INTO clients (name) VALUES (?)
		ON CONFLICT(name) DO NOTHING RETURNING id`, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrConflict
	}
	if err != nil {
		return 0, err
	}
	if err := record(ctx, tx, actorID, "client.create", "client:"+strconv.FormatInt(id, 10)); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// CreateSite creates a site under a client the current actor is allowed to manage.
func (s *Service) CreateSite(ctx context.Context, actorID, clientID int64, name string) (int64, error) {
	name, err := validateName(name)
	if err != nil {
		return 0, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := RequireEditableClient(ctx, tx, actorID, clientID); err != nil {
		return 0, err
	}
	var id int64
	err = tx.QueryRowContext(ctx, `
		INSERT INTO sites (client_id, name) VALUES (?, ?)
		ON CONFLICT(client_id, name) DO NOTHING RETURNING id`, clientID, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrConflict
	}
	if err != nil {
		return 0, err
	}
	if err := record(ctx, tx, actorID, "site.create", "site:"+strconv.FormatInt(id, 10)); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// RequireClientManager checks whether the account administers the client or inherits it.
func RequireClientManager(ctx context.Context, q siteQuerier, actorID, clientID int64) error {
	var allowed bool
	err := q.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM clients c JOIN accounts a ON a.id = ? AND a.disabled_at IS NULL
			WHERE c.id = ? AND (`+clientAccess+`)
		)`, actorID, clientID).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrForbidden
	}
	return nil
}

func requireAdmin(ctx context.Context, tx *sql.Tx, actorID int64) error {
	var allowed bool
	err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM accounts WHERE id = ? AND role = 'admin' AND disabled_at IS NULL)`,
		actorID).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrForbidden
	}
	return nil
}

func validateName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if len(name) == 0 || len(name) > 512 || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 128 {
		return "", ErrInvalidName
	}
	for _, c := range name {
		if !unicode.IsPrint(c) {
			return "", ErrInvalidName
		}
	}
	return name, nil
}

func record(ctx context.Context, tx *sql.Tx, actorID int64, action, subject string) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO audit_events (actor_id, action, subject, occurred_at) VALUES (?, ?, ?, ?)`,
		actorID, action, subject, time.Now().Unix())
	if err != nil {
		return fmt.Errorf("audit inventory change: %w", err)
	}
	return nil
}
