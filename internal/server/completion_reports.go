// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package server

import (
	"bytes"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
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
	Unreported    []workflow.ScheduledRunCount
	Before        int64
	Download      bool
	PlainText     bool
	EmailDraft    bool
	From, Through string
	BySchedule    bool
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
		page.PlainText = r.URL.Query().Get("download") == "text"
		page.EmailDraft = r.URL.Query().Get("download") == "email"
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
	basis := r.URL.Query().Get("basis")
	if basis != "" && basis != "scheduled" {
		http.Error(w, "Choose a valid report date type", http.StatusBadRequest)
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
		http.Error(w, "Choose an inclusive date range of up to 366 days", http.StatusBadRequest)
		return
	}
	page := completionReportPage{ClientID: clientID, From: from, Through: through, BySchedule: basis == "scheduled"}
	summary, err := s.inspections.ClientReports(r.Context(), actor.ID, clientID, start, end.AddDate(0, 0, 1), page.BySchedule)
	page.Name, page.Reports, page.Audits, page.Unreported = summary.Name, summary.Completed, summary.Audits, summary.Unreported
	if errors.Is(err, workflow.ErrCompletionReportLimit) {
		page.Message = err.Error()
	} else if !s.completionReportAccess(w, r, err) {
		return
	}
	page.Download = page.Message == "" && r.URL.Query().Get("download") == "1"
	page.PlainText = page.Message == "" && r.URL.Query().Get("download") == "text"
	page.EmailDraft = page.Message == "" && r.URL.Query().Get("download") == "email"
	s.renderCompletionReports(w, page)
}

func (s *server) renderCompletionReports(w http.ResponseWriter, page completionReportPage) {
	var body bytes.Buffer
	contentType, extension := "text/html; charset=utf-8", ".html"
	switch {
	case page.EmailDraft:
		contentType, extension = "message/rfc822", ".eml"
		if err := s.writeReportEmailDraft(&body, page); err != nil {
			s.internalError(w, err)
			return
		}
	case page.PlainText:
		contentType, extension = "text/plain; charset=utf-8", ".txt"
		writePlainReports(&body, page)
	default:
		if err := s.view.ExecuteTemplate(&body, "completion-reports", page); err != nil {
			s.internalError(w, err)
			return
		}
	}
	if page.Download || page.PlainText || page.EmailDraft {
		filename := "updates-completed"
		if page.Audit != nil {
			filename = "updates-audit"
		} else if page.ClientID != 0 {
			filename = "client-maintenance-reports"
		}
		w.Header().Set("Content-Disposition", `attachment; filename="`+filename+extension+`"`)
	}
	w.Header().Set("Content-Type", contentType)
	if _, err := body.WriteTo(w); err != nil {
		return
	}
}

func writePlainReports(body *bytes.Buffer, page completionReportPage) {
	switch {
	case page.Audit != nil:
		fmt.Fprintf(body, "Updates audit\n%s · %s\n", page.Audit.SiteName, page.Audit.ClientName)
		writePlainAudit(body, *page.Audit)
	case page.Report != nil:
		fmt.Fprintf(body, "Updates completed\n%s · %s\n", page.Report.SiteName, page.Report.ClientName)
		writePlainCompletion(body, *page.Report)
	default:
		dateLabel := "UTC activity dates"
		if page.BySchedule {
			dateLabel = "site-local scheduled dates"
		}
		fmt.Fprintf(body, "Client maintenance summary\n%s · %s through %s (%s)\n", page.Name, page.From, page.Through, dateLabel)
		for _, report := range page.Reports {
			fmt.Fprintf(body, "\nUpdates completed · %s\n", report.SiteName)
			writePlainCompletion(body, report)
		}
		for _, audit := range page.Audits {
			fmt.Fprintf(body, "\nUpdates audit · %s\n", audit.SiteName)
			writePlainAudit(body, audit)
		}
		if len(page.Unreported) > 0 {
			fmt.Fprintln(body, "\nScheduled runs without a saved report")
			for _, row := range page.Unreported {
				fmt.Fprintf(body, "%s: %d\n", row.Outcome, row.Count)
			}
		}
		if len(page.Reports)+len(page.Audits)+len(page.Unreported) == 0 {
			fmt.Fprintln(body, "No saved reports fall within these dates.")
		}
	}
}

func writePlainCompletion(body *bytes.Buffer, report workflow.CompletionReport) {
	fmt.Fprintf(body, "Production release verified %s\n", report.VerifiedAt.Format("Jan 2, 2006 15:04 MST"))
	if text := report.DatabaseRefreshState.Label(); text != "" {
		fmt.Fprintln(body, text)
	}
	if report.ScheduledDate != "" {
		fmt.Fprintf(body, "Scheduled maintenance date: %s\n", report.ScheduledDate)
	}
	if report.PreflightCoreVersion != "" {
		fmt.Fprintf(body, "WordPress version in the preflight production snapshot: %s\n", report.PreflightCoreVersion)
	}
	if report.CoreVersion != "" || len(report.Themes) > 0 || len(report.Plugins) > 0 {
		fmt.Fprintln(body, "Release packages")
	}
	if report.CoreVersion != "" {
		fmt.Fprintf(body, "WordPress %s\n", report.CoreVersion)
		if report.PreviousCoreVersion != "" {
			fmt.Fprintf(body, "WordPress version before applying the core package: %s\n", report.PreviousCoreVersion)
		}
		if report.CoreChangedPaths != nil {
			fmt.Fprintf(body, "Changed paths in core bundle: %d\n", *report.CoreChangedPaths)
		}
	}
	for _, group := range []struct {
		name         string
		versions     []workflow.ReportVersion
		changedPaths *int
	}{{"Themes", report.Themes, report.ThemeChangedPaths}, {"Plugins", report.Plugins, report.PluginChangedPaths}} {
		if len(group.versions) == 0 {
			continue
		}
		fmt.Fprintln(body, group.name)
		if group.changedPaths != nil {
			fmt.Fprintf(body, "Changed paths in bundle: %d\n", *group.changedPaths)
		}
		for _, item := range group.versions {
			fmt.Fprintf(body, "- %s %s", item.Slug, item.Version)
			if item.PreviousVersion != "" {
				fmt.Fprintf(body, " (before package: %s)", item.PreviousVersion)
			} else if item.PreflightVersion != "" {
				fmt.Fprintf(body, " (preflight staging: %s)", item.PreflightVersion)
			}
			if item.ChangedPaths != nil {
				fmt.Fprintf(body, " · Changed paths: %d", *item.ChangedPaths)
			}
			fmt.Fprintln(body)
		}
	}
	if report.StagingApprovalHTTPStatus != 0 {
		fmt.Fprintf(body, "The public staging health endpoint returned HTTP %d at approval.\n", report.StagingApprovalHTTPStatus)
	}
	if report.ProductionHTTPStatus != 0 {
		fmt.Fprintf(body, "The production health endpoint returned HTTP %d during verification.\n", report.ProductionHTTPStatus)
	}
	if report.FilesystemSecurity != "" {
		fmt.Fprintln(body, "The filesystem malware scan found no issues requiring review in the checks that ran.")
		if report.FilesystemSecurity == "limited" {
			fmt.Fprintln(body, "Scan coverage was limited.")
		}
	} else {
		fmt.Fprintln(body, "Filesystem malware scan coverage is unavailable in this report.")
	}
	if report.VisualComparisons == 1 {
		fmt.Fprintln(body, "1 visual comparison passed.")
	} else if report.VisualComparisons > 1 {
		fmt.Fprintf(body, "%d visual comparisons passed.\n", report.VisualComparisons)
	} else {
		fmt.Fprintln(body, "Visual comparison coverage is unavailable in this report.")
	}
}

func writePlainAudit(body *bytes.Buffer, audit workflow.AuditReport) {
	fmt.Fprintf(body, "Staging inventory observed %s\nWordPress %s\nInstalled plugins: %d\nInstalled themes: %d\n",
		audit.InspectedAt.Format("Jan 2, 2006 15:04 MST"), audit.CoreVersion, audit.Plugins, audit.Themes)
	if audit.RegisteredCoreVersion != "" {
		fmt.Fprintf(body, "Registered WordPress package: %s\n", audit.RegisteredCoreVersion)
	}
	if offer := audit.PublicCoreOffer(); offer != "" {
		fmt.Fprintf(body, "Public WordPress.org core offer (en_US): %s\n", offer)
	}
	if label := audit.PublicPluginOfferState.Label(); label != "" {
		fmt.Fprintf(body, "Public plugin update check: %s\n", label)
	}
	if label := audit.PublicThemeOfferState.Label(); label != "" {
		fmt.Fprintf(body, "Public theme update check: %s\n", label)
	}
	if text := audit.DatabaseRefreshState.Label(); text != "" {
		fmt.Fprintln(body, text)
	}
	if audit.ScheduledDate != "" {
		fmt.Fprintf(body, "Scheduled maintenance date: %s\n", audit.ScheduledDate)
	}
	for _, group := range []struct {
		name     string
		total    int
		versions []workflow.InstalledVersion
	}{{"Plugin versions", audit.Plugins, audit.PluginVersions}, {"Theme versions", audit.Themes, audit.ThemeVersions}} {
		if len(group.versions) == 0 {
			if group.total > 0 {
				fmt.Fprintf(body, "%s were not recorded in this audit.\n", group.name)
			}
			continue
		}
		fmt.Fprintln(body, group.name)
		for _, component := range group.versions {
			version := component.Version
			if version == "" {
				version = "version unavailable"
			}
			fmt.Fprintf(body, "- %s · %s", component.Name, version)
			if component.ParentTheme != "" {
				fmt.Fprintf(body, " (declared parent: %s", component.ParentTheme)
				if component.ParentVersion != "" {
					fmt.Fprintf(body, " %s", component.ParentVersion)
				}
				fmt.Fprint(body, ")")
			}
			if component.RegisteredVersion != "" {
				fmt.Fprintf(body, " (registered package: %s)", component.RegisteredVersion)
			}
			if component.PublicOfferVersion != "" {
				fmt.Fprintf(body, " (WordPress.org offer: %s)", component.PublicOfferVersion)
			}
			fmt.Fprintln(body)
		}
		if omitted := group.total - len(group.versions); omitted > 0 {
			fmt.Fprintf(body, "%d entries omitted from the saved version list.\n", omitted)
		}
	}
	if len(audit.UnavailablePackageChecks) > 0 {
		fmt.Fprintf(body, "Package registration checks unavailable for %s.\n", strings.Join(audit.UnavailablePackageChecks, ", "))
	}
	if len(audit.UnmatchedPackages) > 0 {
		fmt.Fprintln(body, "Registered packages without a matching staging entry")
		for _, pkg := range audit.UnmatchedPackages {
			fmt.Fprintf(body, "- %s · %s %s\n", pkg.Kind, pkg.Name, pkg.Version)
		}
	}
	if audit.SavedRunStatus != "" {
		fmt.Fprintf(body, "Run status when audit was saved: %s\n", audit.SavedRunStatus)
	}
	if audit.NoManagedChanges {
		fmt.Fprintln(body, "The prepared updates had no net changes to managed files.")
	}
	if len(audit.PreparedPackages) > 0 {
		fmt.Fprintln(body, "Prepared packages")
		for _, pkg := range audit.PreparedPackages {
			fmt.Fprintf(body, "- %s · %s %s\n", pkg.Kind, pkg.Name, pkg.Version)
		}
	}
	if audit.NoChangeScanCoverage != "" {
		fmt.Fprintln(body, "The filesystem malware scan found no issues requiring review in the checks that ran.")
		if audit.NoChangeScanCoverage == "limited" {
			fmt.Fprintln(body, "Scan coverage was limited.")
		}
	} else if audit.NoManagedChanges {
		fmt.Fprintln(body, "Post-update filesystem scan coverage is unavailable in this audit.")
	}
	if audit.HasComparison {
		fmt.Fprintln(body, "Managed files compared with the production snapshot")
		if audit.ProductionCoreVersion != "" {
			fmt.Fprintf(body, "WordPress version in the production snapshot: %s\n", audit.ProductionCoreVersion)
		}
		fmt.Fprintf(body, "Added in production: %d\nModified in production: %d\nRemoved in production: %d\nReplaced in production: %d\n",
			audit.FilesAdded, audit.FilesModified, audit.FilesRemoved, audit.FilesReplaced)
	} else {
		fmt.Fprintln(body, "No production file comparison was recorded.")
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
