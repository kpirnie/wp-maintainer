// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package inventory

import "context"

// CalendarRun is the scoped status of a booked maintenance occurrence.
type CalendarRun struct {
	RunID, SiteID             int64
	Site, Client, Date, State string
	BlackoutHeld              bool
	CanManage                 bool
}

// HistoryBefore includes this run at the top of its site's history page.
func (r CalendarRun) HistoryBefore() int64 { return r.RunID + 1 }

const calendarScope = `
		FROM runs r JOIN sites s ON s.id = r.site_id JOIN clients c ON c.id = s.client_id
		JOIN accounts a ON a.id = ?1 AND a.disabled_at IS NULL
		WHERE (?2 = 0 OR s.id = ?2) AND (?3 = 0 OR c.id = ?3) AND r.scheduled_date BETWEEN ?4 AND ?5
			AND (` + siteAccess + `)`

// CalendarRuns lists booked occurrences within current scope, most recent date first.
func (s *Service) CalendarRuns(ctx context.Context, actorID, siteID, clientID int64, from, through, beforeDate string, beforeRun int64) ([]CalendarRun, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.id, s.id, s.name, c.name, r.scheduled_date, r.status,
			r.blackout_held_at IS NOT NULL, a.role IN ('admin', 'manager')
		`+calendarScope+`
			AND (?6 = '' OR r.scheduled_date < ?6 OR (r.scheduled_date = ?6 AND r.id < ?7))
		ORDER BY r.scheduled_date DESC, r.id DESC LIMIT 101`, actorID, siteID, clientID, from, through, beforeDate, beforeRun)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var runs []CalendarRun
	for rows.Next() {
		var run CalendarRun
		if err := rows.Scan(&run.RunID, &run.SiteID, &run.Site, &run.Client, &run.Date, &run.State, &run.BlackoutHeld, &run.CanManage); err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

// CalendarDateCount summarizes booked occurrences on one scheduled date.
type CalendarDateCount struct {
	Date                 string
	Booked, Failed, Held int
}

// CalendarCounts returns per-date totals within the actor's current visible site scope.
func (s *Service) CalendarCounts(ctx context.Context, actorID, siteID, clientID int64, from, through string) ([]CalendarDateCount, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.scheduled_date, count(*), sum(r.status = 'failed'), sum(r.blackout_held_at IS NOT NULL)
		`+calendarScope+` GROUP BY r.scheduled_date`, actorID, siteID, clientID, from, through)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var dates []CalendarDateCount
	for rows.Next() {
		var day CalendarDateCount
		if err := rows.Scan(&day.Date, &day.Booked, &day.Failed, &day.Held); err != nil {
			return nil, err
		}
		dates = append(dates, day)
	}
	return dates, rows.Err()
}
