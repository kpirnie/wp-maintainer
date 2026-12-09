// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package server

import (
	"bytes"
	"database/sql"
	_ "embed"
	"errors"
	"net/http"
	"strconv"

	"github.com/kpirnie/wp-maintainer/internal/inventory"
	"github.com/kpirnie/wp-maintainer/internal/workflow"
)

//go:embed completion_reports.html
var completionReportsHTML string

type completionReportPage struct {
	SiteID   int64
	Name     string
	Report   *workflow.CompletionReport
	Reports  []workflow.CompletionReport
	Before   int64
	Download bool
}

func (s *server) completionReports(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAccount(w, r)
	if !ok {
		return
	}
	siteID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || siteID <= 0 || s.inspections == nil {
		http.NotFound(w, r)
		return
	}
	page := completionReportPage{SiteID: siteID}
	if raw := r.PathValue("run"); raw != "" {
		runID, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || runID <= 0 {
			http.NotFound(w, r)
			return
		}
		report, err := s.inspections.CompletionReport(r.Context(), actor.ID, siteID, runID)
		if !s.completionReportAccess(w, r, err) {
			return
		}
		page.Name, page.Report = report.SiteName, &report
		page.Download = r.URL.Query().Get("download") == "1"
	} else {
		var before int64
		if raw := r.URL.Query().Get("before"); raw != "" {
			before, err = strconv.ParseInt(raw, 10, 64)
			if err != nil || before <= 0 {
				http.NotFound(w, r)
				return
			}
		}
		site, err := s.inventory.SiteAccess(r.Context(), actor.ID, siteID)
		if !s.completionReportAccess(w, r, err) {
			return
		}
		page.Name = site.Name
		page.Reports, err = s.inspections.SiteCompletionReports(r.Context(), actor.ID, siteID, before)
		if !s.completionReportAccess(w, r, err) {
			return
		}
		const pageSize = 20
		if len(page.Reports) > pageSize {
			page.Reports = page.Reports[:pageSize]
			page.Before = page.Reports[pageSize-1].RunID
		}
	}

	var body bytes.Buffer
	if err := s.view.ExecuteTemplate(&body, "completion-reports", page); err != nil {
		s.internalError(w, err)
		return
	}
	if page.Download {
		w.Header().Set("Content-Disposition", `attachment; filename="updates-completed.html"`)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if _, err := body.WriteTo(w); err != nil {
		return
	}
}

func (s *server) completionReportAccess(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, inventory.ErrForbidden), errors.Is(err, sql.ErrNoRows):
		http.NotFound(w, r)
	default:
		s.internalError(w, err)
	}
	return false
}
