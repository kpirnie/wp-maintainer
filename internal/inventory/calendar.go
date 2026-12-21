// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package inventory

import "context"

// CalendarRun is the scoped status of a booked maintenance occurrence.
type CalendarRun struct {
	RunID, SiteID                       int64
	Site, Client, Date, State           string
	BlackoutHeld, NoChanges             bool
	CanManage                           bool
	ReviewPublished, ProductionVerified bool
}

// HistoryBefore includes this run at the top of its site's history page.
func (r CalendarRun) HistoryBefore() int64 { return r.RunID + 1 }

const calendarScope = `
		FROM runs r JOIN sites s ON s.id = r.site_id JOIN clients c ON c.id = s.client_id
		JOIN accounts a ON a.id = ?1 AND a.disabled_at IS NULL
		LEFT JOIN assembled_updates bundle ON bundle.run_id = r.id
			AND r.status = 'completed' AND bundle.changed_paths = 0
		WHERE (?2 = 0 OR s.id = ?2) AND (?3 = 0 OR c.id = ?3) AND r.scheduled_date BETWEEN ?4 AND ?5
			AND (` + siteAccess + `)`

// CalendarRuns lists booked occurrences within current scope, most recent date first.
func (s *Service) CalendarRuns(ctx context.Context, actorID, siteID, clientID int64, from, through, beforeDate string, beforeRun int64) ([]CalendarRun, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.id, s.id, s.name, c.name, r.scheduled_date, r.status,
			r.blackout_held_at IS NOT NULL, bundle.run_id IS NOT NULL, a.role IN ('admin', 'manager'),
			EXISTS (SELECT 1 FROM review_publications p WHERE p.run_id = r.id),
			EXISTS (SELECT 1 FROM review_production_verifications v WHERE v.run_id = r.id)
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
		if err := rows.Scan(&run.RunID, &run.SiteID, &run.Site, &run.Client, &run.Date, &run.State, &run.BlackoutHeld, &run.NoChanges, &run.CanManage, &run.ReviewPublished, &run.ProductionVerified); err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

// CalendarDateCount summarizes booked occurrences on one scheduled date.
type CalendarDateCount struct {
	Date                            string
	Booked, Failed, Held, NoChanges int
}

// CalendarCounts returns per-date totals within the actor's current visible site scope.
func (s *Service) CalendarCounts(ctx context.Context, actorID, siteID, clientID int64, from, through string) ([]CalendarDateCount, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.scheduled_date, count(*), sum(r.status = 'failed'), sum(r.blackout_held_at IS NOT NULL), count(bundle.run_id)
		`+calendarScope+` GROUP BY r.scheduled_date`, actorID, siteID, clientID, from, through)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var dates []CalendarDateCount
	for rows.Next() {
		var day CalendarDateCount
		if err := rows.Scan(&day.Date, &day.Booked, &day.Failed, &day.Held, &day.NoChanges); err != nil {
			return nil, err
		}
		dates = append(dates, day)
	}
	return dates, rows.Err()
}

// CalendarRule is an effective site schedule visible to a manager.
type CalendarRule struct {
	SiteID                              int64
	Site, Client, FirstDate, LocalTime  string
	TimeZone, Frequency, LastBookedDate string
	Interval                            int
	HasPlanningIssue                    bool
}

// CalendarRules lists active schedules that the actor can manage.
func (s *Service) CalendarRules(ctx context.Context, actorID, siteID, clientID int64) ([]CalendarRule, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT s.id, s.name, c.name, chosen.anchor_date, chosen.local_time, chosen.time_zone, chosen.frequency,
			chosen.interval, COALESCE((SELECT max(r.scheduled_date) FROM runs r WHERE r.site_id = s.id), ''),
			EXISTS (SELECT 1 FROM scheduled_planning_issues issue WHERE issue.site_id = s.id)
		FROM sites s JOIN clients c ON c.id = s.client_id AND c.status = 'active'
		JOIN accounts a ON a.id = ?1 AND a.disabled_at IS NULL AND a.role IN ('admin', 'manager')
		LEFT JOIN schedules site ON site.site_id = s.id
		LEFT JOIN schedules client ON client.client_id = c.id
		JOIN schedules chosen ON chosen.id = COALESCE(site.id, client.id) AND chosen.enabled = 1
		WHERE (?2 = 0 OR s.id = ?2) AND (?3 = 0 OR c.id = ?3) AND s.status = 'active'
			AND EXISTS (SELECT 1 FROM site_configurations config WHERE config.site_id = s.id)
			AND (`+siteAccess+`)`, actorID, siteID, clientID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var rules []CalendarRule
	for rows.Next() {
		var rule CalendarRule
		if err := rows.Scan(&rule.SiteID, &rule.Site, &rule.Client, &rule.FirstDate, &rule.LocalTime,
			&rule.TimeZone, &rule.Frequency, &rule.Interval, &rule.LastBookedDate, &rule.HasPlanningIssue); err != nil {
			return nil, err
		}
		rules = append(rules, rule)
	}
	return rules, rows.Err()
}
