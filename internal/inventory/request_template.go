// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package inventory

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

// ErrRequestTemplate indicates invalid pull request draft text.
var ErrRequestTemplate = errors.New("Enter a single-line title up to 200 bytes and a description up to 1600 bytes")

// RequestTemplate contains the default text for manual production pull requests.
type RequestTemplate struct {
	Title, Description string
}

// ProductionRequestTemplate reads the saved default or returns the built-in text.
func (s *Service) ProductionRequestTemplate(ctx context.Context) (RequestTemplate, error) {
	var value RequestTemplate
	err := s.db.QueryRowContext(ctx, "SELECT title, description FROM production_request_template WHERE singleton = 1").
		Scan(&value.Title, &value.Description)
	if errors.Is(err, sql.ErrNoRows) {
		return RequestTemplate{
			Title: "WordPress maintenance updates for {target_branch}",
			Description: "Promote the WordPress updates approved on public staging.\n\n" +
				"Source branch: {source_branch}\nApproved commit: {approved_commit}\n" +
				"Target branch: {target_branch}\nTarget commit at handoff: {target_commit}",
		}, nil
	}
	return value, err
}

// SaveProductionRequestTemplate records an administrator's default draft text.
func (s *Service) SaveProductionRequestTemplate(ctx context.Context, actorID int64, value RequestTemplate) error {
	value.Title, value.Description = strings.TrimSpace(value.Title), strings.TrimSpace(value.Description)
	if len(value.Title) == 0 || len(value.Title) > 200 || !utf8.ValidString(value.Title) ||
		strings.ContainsAny(value.Title, "\r\n\x00") ||
		len(value.Description) == 0 || len(value.Description) > 1600 || !utf8.ValidString(value.Description) ||
		strings.ContainsRune(value.Description, 0) {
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
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO production_request_template (singleton, title, description) VALUES (1, ?, ?)
		ON CONFLICT(singleton) DO UPDATE SET title = excluded.title, description = excluded.description`, value.Title, value.Description); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO audit_events (actor_id, action, subject, occurred_at)
		VALUES (?, 'review.request_template_saved', 'global', ?)`, actorID, time.Now().Unix()); err != nil {
		return err
	}
	return tx.Commit()
}
