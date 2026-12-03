// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package server

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/kpirnie/wp-maintainer/internal/inventory"
	"github.com/kpirnie/wp-maintainer/internal/workflow"
)

func (s *server) stagingInspection(w http.ResponseWriter, r *http.Request) {
	actor, site, ok := s.requireSiteManager(w, r)
	if !ok {
		return
	}
	if s.inspections == nil {
		http.Error(w, "Configure the Git execution broker first", http.StatusServiceUnavailable)
		return
	}
	var err error
	switch r.PostForm.Get("action") {
	case "start":
		if s.broker == nil {
			http.Error(w, "Configure the Git execution broker first", http.StatusServiceUnavailable)
			return
		}
		var config inventory.Configuration
		config, err = s.inventory.Configuration(r.Context(), actor.ID, site.ID)
		if err == nil {
			if config.Revision == 0 {
				err = workflow.ErrConfigurationChanged
			} else {
				_, err = s.inspections.Enqueue(r.Context(), actor.ID, workflow.Plan{
					SiteID: site.ID, Workspace: config.Workspace, ConfigurationRevision: config.Revision,
					Steps: []workflow.Step{{Name: workflow.StagingInspection}},
				})
			}
		}
	case "cancel":
		var run *workflow.InspectionRun
		run, err = s.inspections.LatestInspection(r.Context(), actor.ID, site.ID)
		id, parseErr := strconv.ParseInt(r.PostForm.Get("run"), 10, 64)
		if err == nil {
			if run == nil || parseErr != nil || run.ID != id {
				err = workflow.ErrTransition
			} else {
				err = s.inspections.Transition(r.Context(), actor.ID, run.ID, workflow.Cancel)
			}
		}
	default:
		http.Error(w, "Invalid staging inspection action", http.StatusBadRequest)
		return
	}
	switch {
	case err == nil:
		http.Redirect(w, r, detailPath("sites", site.ID)+"#staging-inspection", http.StatusSeeOther)
	case errors.Is(err, workflow.ErrBusy), errors.Is(err, workflow.ErrTransition), errors.Is(err, workflow.ErrSiteUnavailable), errors.Is(err, workflow.ErrConfigurationChanged):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, inventory.ErrForbidden), errors.Is(err, workflow.ErrForbidden):
		http.NotFound(w, r)
	default:
		s.internalError(w, err)
	}
}
