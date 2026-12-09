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
	"time"

	"github.com/kpirnie/wp-maintainer/internal/inventory"
	"github.com/kpirnie/wp-maintainer/internal/workflow"
)

//go:embed completion_reports.html
var completionReportsHTML string

type completionReportPage struct {
	ClientID      int64
	SiteID        int64
	Name          string
	Report        *workflow.CompletionReport
	Audit         *workflow.AuditReport
	Audits        []workflow.AuditReport
	Entries       []workflow.SiteReportEntry
	Reports       []workflow.CompletionReport
	Before        int64
	Download      bool
	From, Through string
	Message       string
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
		switch r.PathValue("report") {
		case "":
			report, err := s.inspections.CompletionReport(r.Context(), actor.ID, siteID, runID)
			if !s.completionReportAccess(w, r, err) {
				return
			}
			page.Name, page.Report = report.SiteName, &report
		case "audit":
			report, err := s.inspections.AuditReport(r.Context(), actor.ID, siteID, runID)
			if !s.completionReportAccess(w, r, err) {
				return
			}
			page.Name, page.Audit = report.SiteName, &report
		default:
			http.NotFound(w, r)
			return
		}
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
		page.Entries, err = s.inspections.SiteReports(r.Context(), actor.ID, siteID, before)
		if !s.completionReportAccess(w, r, err) {
			return
		}
		const pageSize = 20
		if len(page.Entries) > pageSize {
			page.Entries = page.Entries[:pageSize]
			page.Before = page.Entries[pageSize-1].RunID
		}
	}

	s.renderCompletionReports(w, page)
}

func (s *server) clientCompletionReports(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAccount(w, r)
	if !ok {
		return
	}
	clientID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || clientID <= 0 || s.inspections == nil {
		http.NotFound(w, r)
		return
	}
	today := time.Now().UTC()
	from, through := r.URL.Query().Get("from"), r.URL.Query().Get("through")
	if from == "" && through == "" {
		from, through = today.AddDate(0, 0, -29).Format(time.DateOnly), today.Format(time.DateOnly)
	}
	start, startErr := time.Parse(time.DateOnly, from)
	end, endErr := time.Parse(time.DateOnly, through)
	if startErr != nil || endErr != nil || end.Before(start) || !end.Before(start.AddDate(0, 0, 366)) {
		http.Error(w, "Choose an inclusive UTC date range of up to 366 days", http.StatusBadRequest)
		return
	}
	page := completionReportPage{ClientID: clientID, From: from, Through: through}
	summary, err := s.inspections.ClientReports(r.Context(), actor.ID, clientID, start, end.AddDate(0, 0, 1))
	page.Name, page.Reports, page.Audits = summary.Name, summary.Completed, summary.Audits
	if errors.Is(err, workflow.ErrCompletionReportLimit) {
		page.Message = err.Error()
	} else if !s.completionReportAccess(w, r, err) {
		return
	}
	page.Download = page.Message == "" && r.URL.Query().Get("download") == "1"
	s.renderCompletionReports(w, page)
}

func (s *server) renderCompletionReports(w http.ResponseWriter, page completionReportPage) {
	var body bytes.Buffer
	if err := s.view.ExecuteTemplate(&body, "completion-reports", page); err != nil {
		s.internalError(w, err)
		return
	}
	if page.Download {
		filename := "updates-completed.html"
		if page.Audit != nil {
			filename = "updates-audit.html"
		} else if page.ClientID != 0 {
			filename = "client-maintenance-reports.html"
		}
		w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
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
