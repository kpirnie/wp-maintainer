// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package server

import (
	"bytes"
	_ "embed"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/inventory"
)

//go:embed calendar_list.html
var calendarListHTML string

type calendarListPage struct {
	Role, From, Through string
	View, Date, Period  string
	Previous, Following string
	Weeks               [][]calendarDay
	SiteID, ClientID    int64
	Sites               []inventory.Site
	Clients             []inventory.Client
	Runs                []inventory.CalendarRun
	Forecasts           []calendarForecast
	MoreForecasts       bool
	Unbooked            []calendarBookingIssue
	MoreUnbooked        bool
	Next                *inventory.CalendarRun
	HasCursor           bool
}

type calendarDay struct {
	Date                      string
	Number                    int
	Outside                   bool
	Planned, PlannedBlackouts int
	Count                     inventory.CalendarDateCount
}

func (s *server) maintenanceCalendar(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAccount(w, r)
	if !ok {
		return
	}
	values := r.URL.Query()
	today := time.Now().UTC()
	page := calendarListPage{Role: actor.Role, View: values.Get("view")}
	switch page.View {
	case "", "list":
		page.View = "list"
	case "week", "month":
	default:
		http.Error(w, "Choose list, week, or month", http.StatusBadRequest)
		return
	}
	var from, through time.Time
	if page.View == "list" {
		page.From, page.Through = values.Get("from"), values.Get("through")
		if page.From == "" && page.Through == "" {
			page.From, page.Through = today.AddDate(0, 0, -14).Format(time.DateOnly), today.AddDate(0, 0, 14).Format(time.DateOnly)
		}
		var fromErr, throughErr error
		from, fromErr = time.Parse(time.DateOnly, page.From)
		through, throughErr = time.Parse(time.DateOnly, page.Through)
		if fromErr != nil || throughErr != nil || through.Before(from) || !through.Before(from.AddDate(0, 0, 93)) {
			http.Error(w, "Choose an inclusive date range of up to 93 days", http.StatusBadRequest)
			return
		}
		page.Date = page.Through
		if current := today.Format(time.DateOnly); current >= page.From && current <= page.Through {
			page.Date = current
		}
	} else {
		anchor := today
		if raw := values.Get("date"); raw != "" {
			var err error
			anchor, err = time.Parse(time.DateOnly, raw)
			if err != nil {
				http.Error(w, "Choose a valid calendar date", http.StatusBadRequest)
				return
			}
		}
		from, through = page.setPeriod(anchor)
	}
	var err error
	if raw := values.Get("site"); raw != "" {
		page.SiteID, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || page.SiteID < 0 {
			http.Error(w, "Choose a valid site", http.StatusBadRequest)
			return
		}
	}
	if raw := values.Get("client"); raw != "" {
		page.ClientID, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || page.ClientID < 0 {
			http.Error(w, "Choose a valid client", http.StatusBadRequest)
			return
		}
	}
	if page.SiteID != 0 {
		_, err := s.inventory.SiteAccess(r.Context(), actor.ID, page.SiteID)
		if errors.Is(err, inventory.ErrForbidden) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			s.internalError(w, err)
			return
		}
	}
	page.Sites, err = collectOptions(r.Context(), actor.ID, s.inventory.Sites, func(site inventory.Site) int64 { return site.ID })
	if err != nil {
		s.internalError(w, err)
		return
	}
	visibleClients := make(map[int64]bool)
	for _, site := range page.Sites {
		if !visibleClients[site.ClientID] {
			page.Clients = append(page.Clients, inventory.Client{ID: site.ClientID, Name: site.ClientName})
			visibleClients[site.ClientID] = true
		}
	}
	if page.ClientID != 0 && !visibleClients[page.ClientID] {
		http.NotFound(w, r)
		return
	}
	sort.Slice(page.Clients, func(i, j int) bool { return page.Clients[i].Name < page.Clients[j].Name })
	forecasts, err := s.calendarForecasts(r.Context(), actor.ID, &page, today, from, through)
	if err != nil {
		s.internalError(w, err)
		return
	}
	if page.View == "list" {
		page.listForecasts(forecasts)
		var beforeRun int64
		beforeDate, rawRun := values.Get("before_date"), values.Get("before_run")
		if beforeDate != "" || rawRun != "" {
			parsedDate, dateErr := time.Parse(time.DateOnly, beforeDate)
			beforeRun, err = strconv.ParseInt(rawRun, 10, 64)
			if dateErr != nil || err != nil || beforeRun <= 0 || parsedDate.Before(from) || parsedDate.After(through) {
				http.Error(w, "Invalid calendar page", http.StatusBadRequest)
				return
			}
			page.HasCursor = true
		}
		page.Runs, err = s.inventory.CalendarRuns(r.Context(), actor.ID, page.SiteID, page.ClientID, page.From, page.Through, beforeDate, beforeRun)
		if len(page.Runs) > 100 {
			page.Next = &page.Runs[99]
			page.Runs = page.Runs[:100]
		}
	} else {
		var counts []inventory.CalendarDateCount
		counts, err = s.inventory.CalendarCounts(r.Context(), actor.ID, page.SiteID, page.ClientID, page.From, page.Through)
		page.buildGrid(from, through, counts, forecasts)
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	var body bytes.Buffer
	if err := s.view.ExecuteTemplate(&body, "maintenance-calendar", page); err != nil {
		s.internalError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = body.WriteTo(w)
}

func (p *calendarListPage) setPeriod(anchor time.Time) (time.Time, time.Time) {
	anchor = time.Date(anchor.Year(), anchor.Month(), anchor.Day(), 0, 0, 0, 0, time.UTC)
	p.Date = anchor.Format(time.DateOnly)
	from := startOfWeek(anchor)
	through, previous, following := from.AddDate(0, 0, 6), from.AddDate(0, 0, -7), from.AddDate(0, 0, 7)
	if p.View == "month" {
		from = time.Date(anchor.Year(), anchor.Month(), 1, 0, 0, 0, 0, time.UTC)
		following = from.AddDate(0, 1, 0)
		through, previous = following.AddDate(0, 0, -1), from.AddDate(0, -1, 0)
		p.Period = from.Format("January 2006")
	} else {
		p.Period = from.Format("Jan 2, 2006") + " to " + through.Format("Jan 2, 2006")
	}
	p.From, p.Through = from.Format(time.DateOnly), through.Format(time.DateOnly)
	if previous.Year() >= 0 {
		p.Previous = previous.Format(time.DateOnly)
	}
	if following.Year() <= 9999 {
		p.Following = following.Format(time.DateOnly)
	}
	return from, through
}

func (p *calendarListPage) buildGrid(from, through time.Time, counts []inventory.CalendarDateCount, forecasts []calendarForecast) {
	byDate := make(map[string]inventory.CalendarDateCount, len(counts))
	for _, count := range counts {
		byDate[count.Date] = count
	}
	planned := make(map[string]int)
	plannedBlackouts := make(map[string]int)
	for _, occurrence := range forecasts {
		planned[occurrence.Date]++
		if occurrence.Blackout {
			plannedBlackouts[occurrence.Date]++
		}
	}
	last := startOfWeek(through).AddDate(0, 0, 6)
	for day := startOfWeek(from); !day.After(last); day = day.AddDate(0, 0, 1) {
		if day.Weekday() == time.Monday {
			p.Weeks = append(p.Weeks, nil)
		}
		date := day.Format(time.DateOnly)
		week := len(p.Weeks) - 1
		p.Weeks[week] = append(p.Weeks[week], calendarDay{
			Date: date, Number: day.Day(), Outside: day.Before(from) || day.After(through), Count: byDate[date], Planned: planned[date], PlannedBlackouts: plannedBlackouts[date],
		})
	}
}

func startOfWeek(day time.Time) time.Time {
	daysSinceMonday := (int(day.Weekday()) + 6) % 7
	return day.AddDate(0, 0, -daysSinceMonday)
}
