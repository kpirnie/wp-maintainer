// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package inventory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// ErrRequestTemplate indicates invalid pull request draft text.
var ErrRequestTemplate = errors.New("Enter a single-line title up to 200 bytes and a description up to 1600 bytes")

// RequestTemplate contains the default text for manual production pull requests.
type RequestTemplate struct {
	Title, Description string
	Inherited          bool
}

// ProductionRequestTemplate reads the client override, global default, or built-in text.
func (s *Service) ProductionRequestTemplate(ctx context.Context, clientID int64) (RequestTemplate, error) {
	var value RequestTemplate
	var global bool
	err := s.db.QueryRowContext(ctx, `
		SELECT title, description, 0 AS global FROM client_production_request_templates WHERE client_id = ?
		UNION ALL
		SELECT title, description, 1 FROM production_request_template WHERE singleton = 1
		ORDER BY global LIMIT 1`, clientID).Scan(&value.Title, &value.Description, &global)
	if errors.Is(err, sql.ErrNoRows) {
		return RequestTemplate{
			Title:     "WordPress maintenance updates for {target_branch}",
			Inherited: clientID != 0,
			Description: "Promote the WordPress updates approved on public staging.\n\n" +
				"Source branch: {source_branch}\nApproved commit: {approved_commit}\n" +
				"Target branch: {target_branch}\nTarget commit at handoff: {target_commit}",
		}, nil
	}
	value.Inherited = global && clientID != 0
	return value, err
}

// SaveProductionRequestTemplate updates the global default or a client override. A nil client template restores inheritance.
func (s *Service) SaveProductionRequestTemplate(ctx context.Context, actorID, clientID int64, value *RequestTemplate) error {
	var title, description string
	if value != nil {
		title, description = strings.TrimSpace(value.Title), strings.TrimSpace(value.Description)
		if len(title) == 0 || len(title) > 200 || !utf8.ValidString(title) ||
			strings.ContainsAny(title, "\r\n\x00") ||
			len(description) == 0 || len(description) > 1600 || !utf8.ValidString(description) ||
			strings.ContainsRune(description, 0) {
			return ErrRequestTemplate
		}
	} else if clientID == 0 {
		return ErrRequestTemplate
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := requireAdmin(ctx, tx, actorID); err != nil {
		return err
	}
	action, subject := "review.request_template_saved", "global"
	if clientID != 0 {
		if _, err := ReadClient(ctx, tx, actorID, clientID); err != nil {
			return err
		}
		subject = fmt.Sprintf("client=%d", clientID)
	}
	switch {
	case clientID == 0:
		_, err = tx.ExecContext(ctx, `
			INSERT INTO production_request_template (singleton, title, description) VALUES (1, ?, ?)
			ON CONFLICT(singleton) DO UPDATE SET title = excluded.title, description = excluded.description`, title, description)
	case value == nil:
		action = "review.request_template_inherited"
		_, err = tx.ExecContext(ctx, "DELETE FROM client_production_request_templates WHERE client_id = ?", clientID)
	default:
		_, err = tx.ExecContext(ctx, `
			INSERT INTO client_production_request_templates (client_id, title, description) VALUES (?, ?, ?)
			ON CONFLICT(client_id) DO UPDATE SET title = excluded.title, description = excluded.description`, clientID, title, description)
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO audit_events (actor_id, action, subject, occurred_at) VALUES (?, ?, ?, ?)`,
		actorID, action, subject, time.Now().Unix()); err != nil {
		return err
	}
	return tx.Commit()
}
