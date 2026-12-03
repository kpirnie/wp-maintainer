// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package inventory

import (
	"context"
	"database/sql"
	"errors"
	"net/mail"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ClientDetails holds the editable client profile.
type ClientDetails struct {
	Name, ContactName, ContactEmail, Notes string
}

// ErrClientDetails indicates invalid contact or notes fields.
var ErrClientDetails = errors.New("provide a valid contact email and keep contact names within 128 characters and notes within 2,000 characters")

// ClientDetails returns the profile to a manager of the client.
func (s *Service) ClientDetails(ctx context.Context, actorID, id int64) (ClientDetails, error) {
	var details ClientDetails
	err := s.db.QueryRowContext(ctx, `
		SELECT c.name, c.contact_name, c.contact_email, c.notes FROM clients c
		JOIN accounts a ON a.id = ? AND a.disabled_at IS NULL
		WHERE c.id = ? AND (`+clientAccess+`)`, actorID, id).
		Scan(&details.Name, &details.ContactName, &details.ContactEmail, &details.Notes)
	if errors.Is(err, sql.ErrNoRows) {
		return ClientDetails{}, ErrForbidden
	}
	return details, err
}

// UpdateClient saves the authorized client's contact details and name.
func (s *Service) UpdateClient(ctx context.Context, actorID, id int64, details ClientDetails) error {
	name, err := validateName(details.Name)
	if err != nil {
		return err
	}
	contact := strings.TrimSpace(details.ContactName)
	if contact != "" {
		if _, err := validateName(contact); err != nil {
			return ErrClientDetails
		}
	}
	email := strings.TrimSpace(details.ContactEmail)
	if email != "" {
		address, err := mail.ParseAddress(email)
		if len(email) > 254 || err != nil || address.Address != email {
			return ErrClientDetails
		}
	}
	notes := strings.TrimSpace(details.Notes)
	if !utf8.ValidString(notes) || utf8.RuneCountInString(notes) > 2000 || strings.ContainsRune(notes, 0) {
		return ErrClientDetails
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := RequireEditableClient(ctx, tx, actorID, id); err != nil {
		return err
	}
	var saved int64
	err = tx.QueryRowContext(ctx, `
		UPDATE clients SET name = ?1, contact_name = ?2, contact_email = ?3, notes = ?4
		WHERE id = ?5 AND NOT EXISTS (SELECT 1 FROM clients WHERE id <> ?5 AND name = ?1)
		RETURNING id`, name, contact, email, notes, id).Scan(&saved)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	if err := record(ctx, tx, actorID, "client.update", "client:"+strconv.FormatInt(id, 10)); err != nil {
		return err
	}
	return tx.Commit()
}

// RenameSite changes the label of an editable site that has no active run.
func (s *Service) RenameSite(ctx context.Context, actorID, id int64, name string) error {
	name, err := validateName(name)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := RequireEditableSite(ctx, tx, actorID, id); err != nil {
		return err
	}
	var active bool
	err = tx.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM runs WHERE site_id = ?
			AND status IN ('queued','running','pausing','paused','cancelling'))`, id).Scan(&active)
	if err != nil {
		return err
	}
	if active {
		return ErrActiveRun
	}
	var saved int64
	err = tx.QueryRowContext(ctx, `
		UPDATE sites AS target SET name = ?1 WHERE id = ?2
		AND NOT EXISTS (SELECT 1 FROM sites AS other
			WHERE other.client_id = target.client_id AND other.name = ?1 AND other.id <> target.id)
		RETURNING id`, name, id).Scan(&saved)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	if err := record(ctx, tx, actorID, "site.rename", "site:"+strconv.FormatInt(id, 10)); err != nil {
		return err
	}
	return tx.Commit()
}
