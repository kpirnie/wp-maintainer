// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package server

import (
	"bytes"
	_ "embed"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/inventory"
)

//go:embed calendar_list.html
var calendarListHTML string

type calendarListPage struct {
	Role, From, Through string
	SiteID              int64
	Sites               []inventory.Site
	Runs                []inventory.CalendarRun
	Next                *inventory.CalendarRun
	HasCursor           bool
}

func (s *server) maintenanceCalendar(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAccount(w, r)
	if !ok {
		return
	}
	values := r.URL.Query()
	today := time.Now().UTC()
	page := calendarListPage{Role: actor.Role, From: values.Get("from"), Through: values.Get("through")}
	if page.From == "" && page.Through == "" {
		page.From, page.Through = today.AddDate(0, 0, -29).Format(time.DateOnly), today.Format(time.DateOnly)
	}
	from, fromErr := time.Parse(time.DateOnly, page.From)
	through, throughErr := time.Parse(time.DateOnly, page.Through)
	if fromErr != nil || throughErr != nil || through.Before(from) || !through.Before(from.AddDate(0, 0, 93)) {
		http.Error(w, "Choose an inclusive date range of up to 93 days", http.StatusBadRequest)
		return
	}
	var err error
	if raw := values.Get("site"); raw != "" {
		page.SiteID, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || page.SiteID < 0 {
			http.Error(w, "Choose a valid site", http.StatusBadRequest)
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
	page.Sites, err = collectOptions(r.Context(), actor.ID, s.inventory.Sites, func(site inventory.Site) int64 { return site.ID })
	if err != nil {
		s.internalError(w, err)
		return
	}
	page.Runs, err = s.inventory.CalendarRuns(r.Context(), actor.ID, page.SiteID, page.From, page.Through, beforeDate, beforeRun)
	if err != nil {
		s.internalError(w, err)
		return
	}
	if len(page.Runs) > 100 {
		page.Next = &page.Runs[99]
		page.Runs = page.Runs[:100]
	}
	var body bytes.Buffer
	if err := s.view.ExecuteTemplate(&body, "maintenance-calendar", page); err != nil {
		s.internalError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = body.WriteTo(w)
}
