// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package auth

import (
	"context"
	"database/sql"
	"errors"
	"net/mail"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Profile holds administrative account contact information.
type Profile struct {
	Principal
	Disabled                                          bool
	FullName, Email, Address, Phone, AlternativePhone string
}

// ErrProfileInput indicates invalid profile fields.
var ErrProfileInput = errors.New("check the username, email, address, and phone fields")

// Profile loads an account profile for an administrator.
func (s *Service) Profile(ctx context.Context, actorID int64, username string) (Profile, error) {
	var p Profile
	err := s.db.QueryRowContext(ctx, `
		SELECT a.id, a.username, a.role, a.full_name, a.email, a.address, a.phone, a.alternative_phone, a.disabled_at IS NOT NULL
		FROM accounts a JOIN accounts actor ON actor.id = ? AND actor.role = 'admin' AND actor.disabled_at IS NULL
		WHERE a.username = ?`, actorID, normalizeUsername(username)).
		Scan(&p.ID, &p.Username, &p.Role, &p.FullName, &p.Email, &p.Address, &p.Phone, &p.AlternativePhone, &p.Disabled)
	if errors.Is(err, sql.ErrNoRows) {
		return Profile{}, ErrAccountMissing
	}
	return p, err
}

// UpdateProfile saves account contact information with a case-insensitive unique username.
func (s *Service) UpdateProfile(ctx context.Context, actorID int64, p Profile) (string, error) {
	p.Username = normalizeUsername(p.Username)
	p.FullName = strings.TrimSpace(p.FullName)
	p.Email = strings.TrimSpace(p.Email)
	p.Address = strings.TrimSpace(p.Address)
	p.Phone = strings.TrimSpace(p.Phone)
	p.AlternativePhone = strings.TrimSpace(p.AlternativePhone)
	if p.Username == "" || !profileText(p.FullName, 128, false) || !profileText(p.Address, 512, true) ||
		!profileText(p.Phone, 64, false) || !profileText(p.AlternativePhone, 64, false) {
		return "", ErrProfileInput
	}
	if p.Email != "" {
		address, err := mail.ParseAddress(p.Email)
		if err != nil || len(p.Email) > 254 || address.Address != p.Email {
			return "", ErrProfileInput
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := requireAdmin(ctx, tx, actorID); err != nil {
		return "", err
	}
	var exists, taken bool
	err = tx.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM accounts WHERE id = ?1),
			EXISTS (SELECT 1 FROM accounts WHERE username = ?2 AND id <> ?1)`, p.ID, p.Username).Scan(&exists, &taken)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", ErrAccountMissing
	}
	if taken {
		return "", ErrUsernameTaken
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE accounts SET username = ?, full_name = ?, email = ?, address = ?, phone = ?, alternative_phone = ?
		WHERE id = ?`, p.Username, p.FullName, p.Email, p.Address, p.Phone, p.AlternativePhone, p.ID); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO audit_events (actor_id, action, subject, occurred_at) VALUES (?, 'account.profile.update', ?, ?)`,
		actorID, "account:"+strconv.FormatInt(p.ID, 10), time.Now().Unix()); err != nil {
		return "", err
	}
	return p.Username, tx.Commit()
}

func profileText(value string, limit int, multiline bool) bool {
	return utf8.ValidString(value) && utf8.RuneCountInString(value) <= limit &&
		!strings.ContainsFunc(value, func(c rune) bool {
			return unicode.IsControl(c) && !(multiline && (c == '\n' || c == '\r'))
		})
}
