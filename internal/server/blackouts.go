// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package server

import (
	_ "embed"
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/auth"
	"github.com/kpirnie/wp-maintainer/internal/inventory"
	"github.com/kpirnie/wp-maintainer/internal/schedule"
)

//go:embed blackouts.html
var blackoutsHTML string

type blackoutPage struct {
	Sidebar                                     sidebarView
	ActorRole, Title, Path, Back, CSRF, Message string
	Editable                                    bool
	Windows                                     []schedule.Blackout
}

func (s *server) blackouts(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAccount(w, r)
	if !ok {
		return
	}
	page, scope, err := s.blackoutScope(r, actor)
	if errors.Is(err, inventory.ErrForbidden) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	if r.Method == http.MethodGet {
		s.renderBlackouts(w, r, actor.ID, scope, page, http.StatusOK)
		return
	}
	if !page.Editable {
		http.Error(w, inventory.ErrArchived.Error(), http.StatusConflict)
		return
	}

	switch r.PostForm.Get("action") {
	case "add":
		var window schedule.Blackout
		window, err = parseBlackout(r)
		if err == nil {
			err = s.schedules.AddBlackout(r.Context(), actor.ID, scope, window)
		}
	case "remove":
		var id int64
		id, err = strconv.ParseInt(r.PostForm.Get("window"), 10, 64)
		if err != nil || id <= 0 {
			http.Error(w, "Invalid blackout selection", http.StatusBadRequest)
			return
		}
		err = s.schedules.RemoveBlackout(r.Context(), actor.ID, scope, id)
	default:
		http.Error(w, "Invalid blackout action", http.StatusBadRequest)
		return
	}
	switch {
	case err == nil:
		http.Redirect(w, r, page.Path, http.StatusSeeOther)
	case errors.Is(err, schedule.ErrBlackoutInput):
		page.Message = err.Error()
		s.renderBlackouts(w, r, actor.ID, scope, page, http.StatusBadRequest)
	case errors.Is(err, inventory.ErrForbidden):
		http.NotFound(w, r)
	case errors.Is(err, inventory.ErrArchived):
		http.Error(w, err.Error(), http.StatusConflict)
	default:
		s.internalError(w, err)
	}
}

func (s *server) blackoutScope(r *http.Request, actor auth.Principal) (blackoutPage, schedule.BlackoutScope, error) {
	page := blackoutPage{ActorRole: actor.Role, Title: "Global", Path: "/blackouts", Back: "/", Editable: true}
	var scope schedule.BlackoutScope
	kind := r.PathValue("scope")
	if kind == "" {
		if actor.Role != "admin" {
			return page, scope, inventory.ErrForbidden
		}
		return page, scope, nil
	}

	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return page, scope, inventory.ErrForbidden
	}
	page.Back = detailPath(kind, id)
	page.Path = page.Back + "/blackouts"
	switch kind {
	case "clients":
		scope.ClientID = id
		client, _, err := s.schedules.ForClient(r.Context(), actor.ID, id)
		if err != nil {
			return page, scope, err
		}
		page.Title, page.Sidebar.ClientID = client.Name, id
		page.Editable = client.Status != inventory.Archived
	case "sites":
		scope.SiteID = id
		site, err := s.inventory.SiteAccess(r.Context(), actor.ID, id)
		if err != nil {
			return page, scope, err
		}
		if !site.CanManage {
			return page, scope, inventory.ErrForbidden
		}
		page.Title, page.Sidebar.ClientID = site.Name, site.ClientID
		page.Editable = site.Status != inventory.Archived && site.ClientStatus != inventory.Archived
	default:
		return page, scope, inventory.ErrForbidden
	}
	return page, scope, nil
}

func (s *server) renderBlackouts(w http.ResponseWriter, r *http.Request, actorID int64, scope schedule.BlackoutScope, page blackoutPage, status int) {
	var err error
	page.Windows, err = s.schedules.Blackouts(r.Context(), actorID, scope)
	if errors.Is(err, inventory.ErrForbidden) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	sidebar, err := s.sidebar(r, actorID)
	if err != nil {
		s.internalError(w, err)
		return
	}
	sidebar.ClientID = page.Sidebar.ClientID
	page.Sidebar = sidebar
	page.CSRF = s.csrfToken(w, r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := s.view.ExecuteTemplate(w, "blackouts", page); err != nil {
		log.Printf("blackout page: %v", err)
	}
}

func parseBlackout(r *http.Request) (schedule.Blackout, error) {
	window := schedule.Blackout{Name: r.PostForm.Get("name")}
	switch r.PostForm.Get("mode") {
	case "fixed":
		const layout = "2006-01-02T15:04"
		start, startErr := time.Parse(layout, r.PostForm.Get("start"))
		end, endErr := time.Parse(layout, r.PostForm.Get("end"))
		if startErr != nil || endErr != nil {
			return schedule.Blackout{}, schedule.ErrBlackoutInput
		}
		window.Start, window.End = start, end
	case "recurring":
		interval, _ := strconv.Atoi(r.PostForm.Get("interval"))
		duration, _ := strconv.Atoi(r.PostForm.Get("duration"))
		window.DurationMinutes = duration
		window.Recurrence = schedule.Spec{
			FirstDate: r.PostForm.Get("first_date"), LocalTime: r.PostForm.Get("local_time"),
			TimeZone: r.PostForm.Get("time_zone"), Frequency: schedule.Frequency(r.PostForm.Get("frequency")), Interval: interval,
		}
		if window.Recurrence.Frequency == "" {
			return schedule.Blackout{}, schedule.ErrBlackoutInput
		}
	default:
		return schedule.Blackout{}, schedule.ErrBlackoutInput
	}
	return window, nil
}
