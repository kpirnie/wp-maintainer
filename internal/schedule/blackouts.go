// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package schedule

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

	"github.com/kpirnie/wp-maintainer/internal/inventory"
)

// BlackoutScope identifies a global, client or site maintenance policy.
type BlackoutScope struct {
	ClientID int64
	SiteID   int64
}

// Blackout is a fixed UTC interval or a duration starting at each calendar recurrence.
type Blackout struct {
	ID              int64
	Name            string
	Start           time.Time
	End             time.Time
	Recurrence      Spec
	DurationMinutes int
}

// ErrBlackoutInput identifies a malformed blackout window.
var ErrBlackoutInput = errors.New("provide a name and a valid blackout interval or recurrence")

type blackoutQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

const blackoutColumns = "id, name, starts_at, ends_at, anchor_date, local_time, time_zone, frequency, interval, duration_minutes"

func (b Blackout) validate() error {
	if b.Name == "" || !utf8.ValidString(b.Name) || utf8.RuneCountInString(b.Name) > 128 ||
		strings.ContainsFunc(b.Name, unicode.IsControl) {
		return ErrBlackoutInput
	}
	if b.Recurrence.Frequency == "" {
		if b.Start.IsZero() || b.End.IsZero() || b.Start.Unix() >= b.End.Unix() ||
			b.Recurrence != (Spec{}) || b.DurationMinutes != 0 {
			return ErrBlackoutInput
		}
		return nil
	}
	if !b.Start.IsZero() || !b.End.IsZero() || b.DurationMinutes < 1 || b.DurationMinutes > 527040 {
		return ErrBlackoutInput
	}
	if _, err := New(b.Recurrence); err != nil {
		return fmt.Errorf("%w: %v", ErrBlackoutInput, err)
	}
	return nil
}

func (b Blackout) contains(now time.Time) (bool, error) {
	if b.Recurrence.Frequency == "" {
		return !now.Before(b.Start) && now.Before(b.End), nil
	}
	rule, err := New(b.Recurrence)
	if err != nil {
		return false, err
	}
	previous, ok, err := rule.LatestDue(now, "")
	if err != nil || !ok {
		return false, err
	}
	return now.Before(previous.Due.Add(time.Duration(b.DurationMinutes) * time.Minute)), nil
}

const siteBlackoutQuery = "SELECT " + blackoutColumns + ` FROM blackout_windows
		WHERE (site_id IS NULL AND client_id IS NULL)
			OR site_id = ?
			OR client_id = (SELECT client_id FROM sites WHERE id = ?)`

// Blocked evaluates the union of global, parent-client and site blackouts at a safe boundary.
func Blocked(ctx context.Context, q blackoutQuerier, siteID int64, now time.Time) (bool, error) {
	rows, err := q.QueryContext(ctx, siteBlackoutQuery, siteID, siteID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		window, err := scanBlackout(rows)
		if err != nil {
			return false, err
		}
		active, err := window.contains(now)
		if active || err != nil {
			return active, err
		}
	}
	return false, rows.Err()
}

// UpcomingBlackouts evaluates the blackout policy at each displayed site occurrence.
func (s *Service) UpcomingBlackouts(ctx context.Context, actorID, siteID int64, occurrences []Occurrence) ([]bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := inventory.RequireSiteManager(ctx, tx, actorID, siteID); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, siteBlackoutQuery, siteID, siteID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	blocked := make([]bool, len(occurrences))
	remaining := len(occurrences)
	for remaining > 0 && rows.Next() {
		window, err := scanBlackout(rows)
		if err != nil {
			return nil, err
		}
		for i, occurrence := range occurrences {
			if blocked[i] {
				continue
			}
			active, err := window.contains(occurrence.Due)
			if err != nil {
				return nil, err
			}
			if active {
				blocked[i] = true
				remaining--
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return blocked, tx.Commit()
}

// Blackouts lists the windows configured directly at an authorized scope.
func (s *Service) Blackouts(ctx context.Context, actorID int64, scope BlackoutScope) ([]Blackout, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := blackoutAccess(ctx, tx, actorID, scope, false); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+blackoutColumns+` FROM blackout_windows
		WHERE client_id IS NULLIF(?,0) AND site_id IS NULLIF(?,0) ORDER BY id DESC`, scope.ClientID, scope.SiteID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var windows []Blackout
	for rows.Next() {
		window, err := scanBlackout(rows)
		if err != nil {
			return nil, err
		}
		windows = append(windows, window)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return windows, tx.Commit()
}

// AddBlackout records a policy window and its audit entry.
func (s *Service) AddBlackout(ctx context.Context, actorID int64, scope BlackoutScope, window Blackout) error {
	window.Name = strings.TrimSpace(window.Name)
	if err := window.validate(); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := blackoutAccess(ctx, tx, actorID, scope, true); err != nil {
		return err
	}

	var start, end int64
	if window.Recurrence.Frequency == "" {
		start, end = window.Start.Unix(), window.End.Unix()
	}
	var id int64
	err = tx.QueryRowContext(ctx, `
		INSERT INTO blackout_windows (client_id, site_id, name, starts_at, ends_at,
			anchor_date, local_time, time_zone, frequency, interval, duration_minutes)
		VALUES (NULLIF(?,0), NULLIF(?,0), ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		scope.ClientID, scope.SiteID, window.Name, start, end, window.Recurrence.FirstDate,
		window.Recurrence.LocalTime, window.Recurrence.TimeZone, window.Recurrence.Frequency,
		window.Recurrence.Interval, window.DurationMinutes).Scan(&id)
	if err != nil {
		return err
	}
	return recordBlackout(ctx, tx, actorID, id, "blackout.add")
}

// RemoveBlackout removes a window from its authorized scope.
func (s *Service) RemoveBlackout(ctx context.Context, actorID int64, scope BlackoutScope, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := blackoutAccess(ctx, tx, actorID, scope, true); err != nil {
		return err
	}
	err = tx.QueryRowContext(ctx, `
		DELETE FROM blackout_windows WHERE id = ? AND client_id IS NULLIF(?,0) AND site_id IS NULLIF(?,0)
		RETURNING id`, id, scope.ClientID, scope.SiteID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return inventory.ErrForbidden
	}
	if err != nil {
		return err
	}
	return recordBlackout(ctx, tx, actorID, id, "blackout.remove")
}

func recordBlackout(ctx context.Context, tx *sql.Tx, actorID, id int64, action string) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO audit_events (actor_id, action, subject, occurred_at) VALUES (?,?,?,?)`,
		actorID, action, "blackout:"+strconv.FormatInt(id, 10), time.Now().Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

func blackoutAccess(ctx context.Context, tx *sql.Tx, actorID int64, scope BlackoutScope, edit bool) error {
	if scope.ClientID < 0 || scope.SiteID < 0 || (scope.ClientID != 0 && scope.SiteID != 0) {
		return inventory.ErrForbidden
	}
	if scope.SiteID != 0 {
		if edit {
			return inventory.RequireEditableSite(ctx, tx, actorID, scope.SiteID)
		}
		return inventory.RequireSiteManager(ctx, tx, actorID, scope.SiteID)
	}
	if scope.ClientID != 0 {
		if edit {
			return inventory.RequireEditableClient(ctx, tx, actorID, scope.ClientID)
		}
		return inventory.RequireClientManager(ctx, tx, actorID, scope.ClientID)
	}
	var admin bool
	err := tx.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM accounts WHERE id = ? AND disabled_at IS NULL AND role = 'admin')`, actorID).Scan(&admin)
	if err != nil {
		return err
	}
	if !admin {
		return inventory.ErrForbidden
	}
	return nil
}

func scanBlackout(rows *sql.Rows) (Blackout, error) {
	var w Blackout
	var start, end int64
	err := rows.Scan(&w.ID, &w.Name, &start, &end, &w.Recurrence.FirstDate, &w.Recurrence.LocalTime,
		&w.Recurrence.TimeZone, &w.Recurrence.Frequency, &w.Recurrence.Interval, &w.DurationMinutes)
	if w.Recurrence.Frequency == "" {
		w.Start, w.End = time.Unix(start, 0).UTC(), time.Unix(end, 0).UTC()
	}
	return w, err
}
