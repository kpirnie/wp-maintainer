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
	"github.com/kpirnie/wp-maintainer/internal/workflow"
)

//go:embed report_retention.html
var reportRetentionHTML string

type reportRetentionPage struct {
	Clients  []inventory.Client
	ClientID int64
	Before   string
	Preview  workflow.ReportRetentionPreview
}

func (s *server) reportRetention(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	if s.inspections == nil {
		http.NotFound(w, r)
		return
	}

	today := time.Now().UTC()
	date := r.URL.Query().Get("before")
	if date == "" {
		date = today.AddDate(0, 0, -90).Format(time.DateOnly)
	}
	before, err := time.Parse(time.DateOnly, date)
	if err != nil || before.After(today) {
		http.Error(w, "Choose a valid UTC cutoff date no later than today", http.StatusBadRequest)
		return
	}
	page := reportRetentionPage{Before: date}
	if raw := r.URL.Query().Get("client"); raw != "" {
		page.ClientID, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || page.ClientID < 0 {
			http.Error(w, "Invalid client", http.StatusBadRequest)
			return
		}
	}
	if page.ClientID != 0 {
		_, err := s.inventory.ClientDetails(r.Context(), actor.ID, page.ClientID)
		if errors.Is(err, inventory.ErrForbidden) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			s.internalError(w, err)
			return
		}
	}
	page.Clients, err = collectOptions(r.Context(), actor.ID, s.inventory.Clients, func(client inventory.Client) int64 { return client.ID })
	if err != nil {
		s.internalError(w, err)
		return
	}
	page.Preview, err = s.inspections.PreviewReportRetention(r.Context(), actor.ID, page.ClientID, before)
	if errors.Is(err, workflow.ErrForbidden) {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	var body bytes.Buffer
	if err := s.view.ExecuteTemplate(&body, "report-retention", page); err != nil {
		s.internalError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if _, err := body.WriteTo(w); err != nil {
		return
	}
}
