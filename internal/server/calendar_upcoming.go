// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package server

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/inventory"
	"github.com/kpirnie/wp-maintainer/internal/schedule"
	"github.com/kpirnie/wp-maintainer/internal/workflow"
)

type calendarForecast struct {
	schedule.Occurrence
	SiteID       int64
	Site, Client string
	Blackout     bool
}

type calendarBookingIssue struct {
	workflow.ScheduledPlanningIssue
	SiteID       int64
	Site, Client string
}

func (s *server) calendarForecasts(ctx context.Context, actorID int64, page *calendarListPage, now, from, through time.Time) ([]calendarForecast, error) {
	if page.Role == "user" {
		return nil, nil
	}
	rules, err := s.inventory.CalendarRules(ctx, actorID, page.SiteID, page.ClientID)
	if err != nil {
		return nil, err
	}
	var forecasts []calendarForecast
	for _, saved := range rules {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rule, err := schedule.New(schedule.Spec{
			FirstDate: saved.FirstDate, LocalTime: saved.LocalTime, TimeZone: saved.TimeZone,
			Frequency: schedule.Frequency(saved.Frequency), Interval: saved.Interval,
		})
		if err != nil {
			return nil, fmt.Errorf("load calendar schedule for site %d: %w", saved.SiteID, err)
		}
		if saved.HasPlanningIssue && s.scheduledReview && s.broker != nil && s.inspections != nil {
			due, pending, err := rule.LatestDue(now, saved.LastBookedDate)
			if err != nil {
				return nil, err
			}
			if pending && due.Date >= page.From && due.Date <= page.Through {
				issue, err := s.inspections.ScheduledPlanningIssue(ctx, actorID, saved.SiteID, now)
				if err != nil && !errors.Is(err, workflow.ErrForbidden) {
					return nil, err
				}
				if issue.Date == due.Date {
					page.Unbooked = append(page.Unbooked, calendarBookingIssue{issue, saved.SiteID, saved.Site, saved.Client})
				}
			}
		}
		if through.Before(now.Add(-36 * time.Hour)) {
			continue
		}
		// The query range is civil dates. Start early enough to include sites east of UTC.
		after := now
		if earliest := from.Add(-36 * time.Hour); earliest.After(after) {
			after = earliest
		}
		var occurrences []schedule.Occurrence
		for next, ok := rule.Next(after); ok && next.Date <= page.Through; next, ok = rule.Next(next.Due) {
			if next.Date >= page.From && next.Date > saved.LastBookedDate {
				occurrences = append(occurrences, next)
			}
		}
		if len(occurrences) == 0 {
			continue
		}
		blocked, err := s.schedules.UpcomingBlackouts(ctx, actorID, saved.SiteID, occurrences)
		if errors.Is(err, inventory.ErrForbidden) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for i, occurrence := range occurrences {
			forecasts = append(forecasts, calendarForecast{occurrence, saved.SiteID, saved.Site, saved.Client, blocked[i]})
		}
	}
	sort.SliceStable(page.Unbooked, func(i, j int) bool { return page.Unbooked[i].Date < page.Unbooked[j].Date })
	if len(page.Unbooked) > 100 {
		page.MoreUnbooked = true
		page.Unbooked = page.Unbooked[:100]
	}
	return forecasts, nil
}

func (p *calendarListPage) listForecasts(forecasts []calendarForecast) {
	sort.Slice(forecasts, func(i, j int) bool {
		if forecasts[i].Due.Equal(forecasts[j].Due) {
			return forecasts[i].SiteID < forecasts[j].SiteID
		}
		return forecasts[i].Due.Before(forecasts[j].Due)
	})
	if len(forecasts) > 100 {
		p.MoreForecasts = true
		forecasts = forecasts[:100]
	}
	p.Forecasts = forecasts
}
