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
	"time"

	"github.com/kpirnie/wp-maintainer/internal/inventory"
)

// Entry is an enabled recurrence or an explicit instruction to suppress scheduling.
type Entry struct {
	Enabled bool
	Spec    Spec
}

// Effective is a site's own rule and its fallback client rule.
type Effective struct {
	Site   *Entry
	Client *Entry
}

// Service stores calendar rules and evaluates due occurrences.
type Service struct{ db *sql.DB }

// NewService builds a calendar service backed by the application store.
func NewService(db *sql.DB) *Service { return &Service{db: db} }

// ForSite reads the override and inherited rule for an authorized site manager.
func (s *Service) ForSite(ctx context.Context, actorID, siteID int64) (Effective, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Effective{}, err
	}
	defer tx.Rollback()
	if err := inventory.RequireSiteManager(ctx, tx, actorID, siteID); err != nil {
		return Effective{}, err
	}
	override, err := load(ctx, tx, "site_id = ?", siteID)
	if err != nil {
		return Effective{}, err
	}
	inherited, err := load(ctx, tx, "client_id = (SELECT client_id FROM sites WHERE id = ?)", siteID)
	if err != nil {
		return Effective{}, err
	}
	return Effective{Site: override, Client: inherited}, tx.Commit()
}

// ForClient returns the client name and calendar rule for an authorized manager.
func (s *Service) ForClient(ctx context.Context, actorID, clientID int64) (inventory.Client, *Entry, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return inventory.Client{}, nil, err
	}
	defer tx.Rollback()
	if err := inventory.RequireClientManager(ctx, tx, actorID, clientID); err != nil {
		return inventory.Client{}, nil, err
	}
	client := inventory.Client{ID: clientID}
	if err := tx.QueryRowContext(ctx, "SELECT name, status FROM clients WHERE id = ?", clientID).Scan(&client.Name, &client.Status); err != nil {
		return inventory.Client{}, nil, err
	}
	entry, err := load(ctx, tx, "client_id = ?", clientID)
	if err != nil {
		return inventory.Client{}, nil, err
	}
	return client, entry, tx.Commit()
}

// SetSite sets a site's override. Nil restores client inheritance.
func (s *Service) SetSite(ctx context.Context, actorID, siteID int64, entry *Entry) error {
	return s.save(ctx, actorID, siteID, true, entry)
}

// SetClient sets a client default. Nil removes that default.
func (s *Service) SetClient(ctx context.Context, actorID, clientID int64, entry *Entry) error {
	return s.save(ctx, actorID, clientID, false, entry)
}

func (s *Service) save(ctx context.Context, actorID, scopeID int64, site bool, entry *Entry) error {
	if entry != nil {
		if entry.Enabled {
			if _, err := New(entry.Spec); err != nil {
				return err
			}
		} else {
			entry = &Entry{}
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	column, kind := "client_id", "client"
	if site {
		column, kind = "site_id", "site"
		if err := inventory.RequireEditableSite(ctx, tx, actorID, scopeID); err != nil {
			return err
		}
		var active bool
		if err := tx.QueryRowContext(ctx, `
			SELECT EXISTS (SELECT 1 FROM runs WHERE site_id = ?
				AND status IN ('queued', 'running', 'pausing', 'paused', 'cancelling'))`, scopeID).Scan(&active); err != nil {
			return err
		}
		if active {
			return inventory.ErrActiveRun
		}
	} else if err := inventory.RequireEditableClient(ctx, tx, actorID, scopeID); err != nil {
		return err
	}

	if entry == nil {
		_, err = tx.ExecContext(ctx, "DELETE FROM schedules WHERE "+column+" = ?", scopeID)
	} else {
		// column comes solely from the site/client choice above.
		_, err = tx.ExecContext(ctx, `
			INSERT INTO schedules (`+column+`, enabled, anchor_date, local_time, time_zone, frequency, interval)
			VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT(`+column+`) DO UPDATE SET enabled = excluded.enabled,
				anchor_date = excluded.anchor_date, local_time = excluded.local_time,
				time_zone = excluded.time_zone, frequency = excluded.frequency, interval = excluded.interval`,
			scopeID, entry.Enabled, entry.Spec.FirstDate, entry.Spec.LocalTime, entry.Spec.TimeZone,
			entry.Spec.Frequency, entry.Spec.Interval)
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO audit_events (actor_id, action, subject, occurred_at) VALUES (?, 'schedule.change', ?, ?)`,
		actorID, kind+":"+strconv.FormatInt(scopeID, 10), time.Now().Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

func load(ctx context.Context, tx *sql.Tx, where string, id int64) (*Entry, error) {
	var out Entry
	err := tx.QueryRowContext(ctx, `
		SELECT enabled, anchor_date, local_time, time_zone, frequency, interval FROM schedules WHERE `+where, id).
		Scan(&out.Enabled, &out.Spec.FirstDate, &out.Spec.LocalTime, &out.Spec.TimeZone, &out.Spec.Frequency, &out.Spec.Interval)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// Candidate identifies an idle site with a due scheduled occurrence and its latest settings.
type Candidate struct {
	SiteID                                               int64
	Revision                                             int64
	Workspace, UpdatesPrefix, LocalURL, PublicStagingURL string
	Occurrence
}

// Due evaluates a page of eligible sites and selects at most one missed occurrence per site.
// afterSite is a pagination cursor. The next cursor is zero at the end of the scan.
func (s *Service) Due(ctx context.Context, now time.Time, afterSite int64) ([]Candidate, int64, error) {
	return dueCandidates(ctx, s.db, now, afterSite, 0)
}

// DueForSite re-evaluates one candidate inside the booking transaction.
func DueForSite(ctx context.Context, tx *sql.Tx, now time.Time, siteID int64) (Candidate, bool, error) {
	candidates, _, err := dueCandidates(ctx, tx, now, 0, siteID)
	if err != nil || len(candidates) == 0 {
		return Candidate{}, false, err
	}
	return candidates[0], true, nil
}

func dueCandidates(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, now time.Time, afterSite, siteID int64) ([]Candidate, int64, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT s.id, c.revision, c.workspace, c.updates_prefix, c.local_url, c.public_staging_url, chosen.anchor_date, chosen.local_time,
			chosen.time_zone, chosen.frequency, chosen.interval,
			COALESCE((SELECT max(r.scheduled_date) FROM runs r WHERE r.site_id = s.id), ''),
			max(s.maintenance_resumed_at, cl.maintenance_resumed_at)
		FROM sites s JOIN clients cl ON cl.id = s.client_id AND cl.status = 'active'
		JOIN site_configurations c ON c.site_id = s.id AND c.revision =
			(SELECT max(sc.revision) FROM site_configurations sc WHERE sc.site_id = s.id)
		LEFT JOIN schedules site ON site.site_id = s.id
		LEFT JOIN schedules client ON client.client_id = s.client_id
		JOIN schedules chosen ON chosen.id = COALESCE(site.id, client.id) AND chosen.enabled = 1
		WHERE s.id > ?1 AND (?2 = 0 OR s.id = ?2) AND s.status = 'active' AND NOT EXISTS (
			SELECT 1 FROM runs r WHERE r.site_id = s.id
			AND r.status IN ('queued', 'running', 'pausing', 'paused', 'cancelling')
		)
		ORDER BY s.id LIMIT 100`, afterSite, siteID)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var due []Candidate
	var cursor int64
	var count int
	for rows.Next() {
		var candidate Candidate
		var spec Spec
		var previous string
		var resumedAt int64
		if err := rows.Scan(&candidate.SiteID, &candidate.Revision, &candidate.Workspace, &candidate.UpdatesPrefix, &candidate.LocalURL, &candidate.PublicStagingURL, &spec.FirstDate,
			&spec.LocalTime, &spec.TimeZone, &spec.Frequency, &spec.Interval, &previous, &resumedAt); err != nil {
			return nil, 0, err
		}
		count++
		cursor = candidate.SiteID
		rule, err := New(spec)
		if err != nil {
			return nil, 0, fmt.Errorf("load rule for site %d: %w", candidate.SiteID, err)
		}
		occurrence, ok, err := rule.LatestDue(now, previous)
		if err != nil {
			return nil, 0, err
		}
		if ok && occurrence.Due.Unix() >= resumedAt {
			candidate.Occurrence = occurrence
			due = append(due, candidate)
		}
	}
	if count < 100 {
		cursor = 0
	}
	return due, cursor, rows.Err()
}
