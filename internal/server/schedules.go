// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package server

import (
	"context"
	_ "embed"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/inventory"
	"github.com/kpirnie/wp-maintainer/internal/schedule"
	"github.com/kpirnie/wp-maintainer/internal/workflow"
)

//go:embed schedule.html
var scheduleHTML string

type schedulePage struct {
	VisualEnabled     bool
	VisualReports     bool
	Draft             *inventory.RequestTemplate
	Inspection        *workflow.InspectionRun
	InspectionHistory []workflow.InspectionRun
	EarlierChecks     int64
	SelectedCheck     int64
	BrowsingHistory   bool
	InspectionEnabled bool
	InspectionBroker  bool
	ReportsEnabled    bool
	RunStatus         *workflow.SiteRunSummary
	RunStatusPath     string
	PlanningIssue     workflow.ScheduledPlanningIssue
	Title             string
	Path              string
	CSRF              string
	Mode              string
	Site              bool
	Spec              schedule.Spec
	Upcoming          []schedule.Occurrence
	UpcomingBlackouts []bool
	ScheduleZone      string
	Message           string
	Archived          bool
	Controls          statusControls
	Sidebar           sidebarView
	Profile           inventory.ClientDetails
	SiteInfo          inventory.Site
	SiteSettings      configurationPage
	Sites             []inventory.Site
	ClientID          int64
	CanEdit           bool
	ActorRole         string
}

func (s *server) calendar(w http.ResponseWriter, r *http.Request) {
	isSite := r.PathValue("scope") == "sites"
	if !isSite && r.PathValue("scope") != "clients" {
		http.NotFound(w, r)
		return
	}

	actor, ok := s.requireAccount(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}

	page := schedulePage{Path: detailPath(r.PathValue("scope"), id) + "/schedule", Site: isSite, ActorRole: actor.Role}
	page.Sidebar, err = s.sidebar(r, actor.ID)
	if err != nil {
		s.internalError(w, err)
		return
	}
	var selected, inherited *schedule.Entry
	var maintenanceEnabled bool
	if isSite {
		var site inventory.Site
		site, err = s.inventory.SiteAccess(r.Context(), actor.ID, id)
		if err == nil {
			page.SiteInfo, page.Title, page.Sidebar.ClientID = site, site.Name, site.ClientID
			maintenanceEnabled = site.Status == inventory.Active && site.ClientStatus == inventory.Active
			page.Archived = site.Status == inventory.Archived || site.ClientStatus == inventory.Archived
			page.CanEdit = site.CanManage
			page.ReportsEnabled = s.inspections != nil
			if !site.CanManage && s.inspections != nil && r.Method == http.MethodGet {
				page.RunStatus, err = s.inspections.SiteRunStatus(r.Context(), actor.ID, id)
				page.RunStatusPath = detailPath("sites", id) + "/run-status"
			}
			if site.CanManage {
				var effective schedule.Effective
				effective, err = s.schedules.ForSite(r.Context(), actor.ID, id)
				selected, inherited = effective.Site, effective.Client
				if err == nil {
					var settings inventory.Configuration
					settings, err = s.inventory.Configuration(r.Context(), actor.ID, id)
					page.SiteSettings = configurationView(actor.Role, site, settings, "")
					page.SiteSettings.Root, page.SiteSettings.HasBroker = s.sitesRoot, s.broker != nil
					page.Controls = page.SiteSettings.Controls
					if err == nil && s.inspections != nil && r.Method == http.MethodGet {
						page.InspectionBroker = s.broker != nil
						if s.scheduledReview && page.InspectionBroker && maintenanceEnabled {
							page.PlanningIssue, err = s.inspections.ScheduledPlanningIssue(r.Context(), actor.ID, id, time.Now())
							if errors.Is(err, workflow.ErrForbidden) {
								http.NotFound(w, r)
								return
							}
							if err != nil {
								s.internalError(w, err)
								return
							}
						}
						page.VisualReports = s.visual != nil
						page.VisualEnabled = page.VisualReports && maintenanceEnabled && settings.Revision != 0
						page.InspectionEnabled = page.InspectionBroker && maintenanceEnabled && settings.Revision != 0
						var runs []workflow.InspectionRun
						runs, err = s.inspections.RecentInspections(r.Context(), actor.ID, id)
						if len(runs) > 0 {
							page.Inspection, page.InspectionHistory = &runs[0], runs[1:]
						}
						if raw := r.URL.Query().Get("before_check"); err == nil && raw != "" {
							before, parseErr := strconv.ParseInt(raw, 10, 64)
							if parseErr != nil || before <= 0 {
								http.NotFound(w, r)
								return
							}
							page.BrowsingHistory = true
							page.SelectedCheck = before - 1
							page.InspectionHistory, err = s.inspections.EarlierInspections(r.Context(), actor.ID, id, before)
							if len(page.InspectionHistory) != 0 && page.Inspection != nil && page.InspectionHistory[0].ID == page.Inspection.ID {
								page.InspectionHistory = page.InspectionHistory[1:]
							}
						}
						if len(page.InspectionHistory) > 9 {
							page.InspectionHistory = page.InspectionHistory[:9]
							page.EarlierChecks = page.InspectionHistory[8].ID
						}
						if err == nil {
							var draft inventory.RequestTemplate
							draft, err = s.inventory.ProductionRequestTemplate(r.Context(), site.ClientID)
							if err == nil {
								fillProductionRequestDraft(page.Inspection, site.Name, draft)
								for i := range page.InspectionHistory {
									fillProductionRequestDraft(&page.InspectionHistory[i], site.Name, draft)
								}
							}
						}
					}
				}
			} else if r.Method != http.MethodGet {
				err = inventory.ErrForbidden
			}
		}
	} else {
		var client inventory.Client
		client, selected, err = s.schedules.ForClient(r.Context(), actor.ID, id)
		if err == nil {
			page.Title, page.ClientID, page.Sidebar.ClientID = client.Name, id, id
			page.ReportsEnabled = s.inspections != nil
			maintenanceEnabled = client.Status == inventory.Active
			page.Archived, page.CanEdit = client.Status == inventory.Archived, true
			page.Controls = statusControls{Path: detailPath("clients", id) + "/status", State: client.Status, Allowed: actor.Role == "admin"}
			page.Profile, err = s.inventory.ClientDetails(r.Context(), actor.ID, id)
		}
		if err == nil {
			page.Sites, err = collectOptions(r.Context(), actor.ID, func(ctx context.Context, memberID, after int64) ([]inventory.Site, error) {
				return s.inventory.ClientSites(ctx, memberID, id, after)
			}, func(site inventory.Site) int64 { return site.ID })
		}
	}
	if errors.Is(err, inventory.ErrForbidden) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}

	page.Mode = "off"
	page.Spec = schedule.Spec{
		FirstDate: time.Now().UTC().Format(time.DateOnly), LocalTime: "02:00", TimeZone: "UTC",
		Frequency: schedule.Weekly, Interval: 1,
	}
	effective := selected
	if selected == nil && isSite {
		page.Mode = "inherit"
		effective = inherited
	}
	if selected != nil && selected.Enabled {
		page.Mode = "on"
	}
	if effective != nil && effective.Enabled {
		page.Spec = effective.Spec
		rule, err := schedule.New(effective.Spec)
		if err != nil {
			s.internalError(w, err)
			return
		}
		if maintenanceEnabled {
			page.ScheduleZone = effective.Spec.TimeZone
			after := time.Now()
			for range 5 {
				next, ok := rule.Next(after)
				if !ok {
					break
				}
				page.Upcoming = append(page.Upcoming, next)
				after = next.Due
			}
		}
	}
	if isSite && len(page.Upcoming) != 0 {
		page.UpcomingBlackouts, err = s.schedules.UpcomingBlackouts(r.Context(), actor.ID, id, page.Upcoming)
		if errors.Is(err, inventory.ErrForbidden) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			s.internalError(w, err)
			return
		}
	}
	if r.Method == http.MethodGet {
		if !isSite && actor.Role == "admin" {
			draft, err := s.inventory.ProductionRequestTemplate(r.Context(), id)
			if err != nil {
				s.internalError(w, err)
				return
			}
			page.Draft = &draft
		}
		if page.RunStatusPath != "" {
			policy := w.Header().Get("Content-Security-Policy")
			w.Header().Set("Content-Security-Policy", policy+"; connect-src "+s.requestOrigin(r.Host)+page.RunStatusPath)
		}
		s.renderSchedule(w, r, http.StatusOK, page)
		return
	}

	var entry *schedule.Entry
	switch mode := r.PostForm.Get("mode"); {
	case mode == "inherit" && isSite:
	case mode == "off":
		entry = &schedule.Entry{}
	case mode == "on":
		interval, _ := strconv.Atoi(r.PostForm.Get("interval"))
		spec := schedule.Spec{FirstDate: r.PostForm.Get("first_date"), LocalTime: r.PostForm.Get("local_time"),
			TimeZone: r.PostForm.Get("time_zone"), Frequency: schedule.Frequency(r.PostForm.Get("frequency")), Interval: interval}
		if _, err := schedule.New(spec); err != nil {
			page.Mode, page.Spec, page.Upcoming = mode, spec, nil
			page.Message = "Enter a valid date, local time, IANA time zone, frequency, and interval."
			s.renderSchedule(w, r, http.StatusBadRequest, page)
			return
		}
		entry = &schedule.Entry{Enabled: true, Spec: spec}
	default:
		http.Error(w, "Invalid schedule mode", http.StatusBadRequest)
		return
	}

	if isSite {
		err = s.schedules.SetSite(r.Context(), actor.ID, id, entry)
	} else {
		err = s.schedules.SetClient(r.Context(), actor.ID, id, entry)
	}
	switch {
	case err == nil:
		http.Redirect(w, r, detailPath(r.PathValue("scope"), id), http.StatusSeeOther)
	case errors.Is(err, inventory.ErrForbidden):
		http.NotFound(w, r)
	case errors.Is(err, inventory.ErrActiveRun), errors.Is(err, inventory.ErrArchived):
		http.Error(w, err.Error(), http.StatusConflict)
	default:
		s.internalError(w, err)
	}
}

func (s *server) renderSchedule(w http.ResponseWriter, r *http.Request, status int, page schedulePage) {
	page.CSRF = s.csrfToken(w, r)
	page.Controls.CSRF = page.CSRF
	page.SiteSettings.CSRF = page.CSRF
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := s.view.ExecuteTemplate(w, "schedule", page); err != nil {
		log.Printf("schedule page: %v", err)
	}
}

func fillProductionRequestDraft(run *workflow.InspectionRun, site string, draft inventory.RequestTemplate) {
	if run == nil || run.ProductionTarget == "" || !run.ProductionVerifiedAt.IsZero() || run.ProductionRequestNumber != 0 {
		return
	}
	values := strings.NewReplacer(
		"{site}", site,
		"{source_branch}", run.PublishedBranch,
		"{target_branch}", run.ProductionTarget,
		"{approved_commit}", run.PublishedCommit,
		"{target_commit}", run.ProductionTargetHead,
	)
	run.ProductionRequestTitle = values.Replace(draft.Title)
	run.ProductionRequestDescription = values.Replace(draft.Description)
}
