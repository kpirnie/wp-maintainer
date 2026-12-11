// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package server

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/kpirnie/wp-maintainer/internal/workflow"
)

//go:embed run_events.html
var runEventsHTML string

type runEventsPage struct {
	SiteID, RunID, Before, Cursor int64
	Site, Role                    string
	Events                        []workflow.RunEvent
}

func (s *server) runEvents(w http.ResponseWriter, r *http.Request) {
	actor, site, ok := s.requireSiteManager(w, r)
	if !ok {
		return
	}
	runID, err := strconv.ParseInt(r.PathValue("run"), 10, 64)
	if err != nil || runID <= 0 || s.inspections == nil {
		http.NotFound(w, r)
		return
	}
	var before int64
	if raw := r.URL.Query().Get("before"); raw != "" {
		before, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || before <= 0 {
			http.NotFound(w, r)
			return
		}
	}
	const pageSize = 50
	events, err := s.inspections.RunEvents(r.Context(), actor.ID, site.ID, runID, before, pageSize+1)
	if errors.Is(err, workflow.ErrForbidden) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	page := runEventsPage{SiteID: site.ID, RunID: runID, Site: site.Name, Role: actor.Role, Events: events, Cursor: before}
	if len(events) > pageSize {
		page.Events = events[:pageSize]
		page.Before = page.Events[pageSize-1].ID
	}
	var body bytes.Buffer
	if r.URL.Query().Get("download") == "json" {
		payload := struct {
			RunID  int64               `json:"run_id"`
			Events []workflow.RunEvent `json:"events"`
			Before int64               `json:"next_before,omitempty"`
		}{RunID: runID, Events: page.Events, Before: page.Before}
		if err := json.NewEncoder(&body).Encode(payload); err != nil {
			s.internalError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", `attachment; filename="maintenance-run-events.json"`)
		_, _ = body.WriteTo(w)
		return
	}
	if err := s.view.ExecuteTemplate(&body, "run-events", page); err != nil {
		s.internalError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if _, err := body.WriteTo(w); err != nil {
		return
	}
}
