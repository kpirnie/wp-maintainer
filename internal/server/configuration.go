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

	"github.com/kpirnie/wp-maintainer/internal/auth"
	"github.com/kpirnie/wp-maintainer/internal/inventory"
)

//go:embed configuration.html
var configurationHTML string

type configurationPage struct {
	Site      inventory.Site
	Settings  inventory.Configuration
	Root      string
	CSRF      string
	Message   string
	HasBroker bool
	Archived  bool
	Controls  statusControls
}

func (s *server) siteConfiguration(w http.ResponseWriter, r *http.Request) {
	actor, site, ok := s.requireSiteManager(w, r)
	if !ok {
		return
	}
	settings, err := s.inventory.Configuration(r.Context(), actor.ID, site.ID)
	if errors.Is(err, inventory.ErrForbidden) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	s.renderConfiguration(w, r, http.StatusOK, configurationView(actor.Role, site, settings, ""))
}

func (s *server) saveConfiguration(w http.ResponseWriter, r *http.Request) {
	actor, site, ok := s.requireSiteManager(w, r)
	if !ok {
		return
	}
	revision, err := strconv.ParseInt(r.PostForm.Get("revision"), 10, 64)
	if err != nil || revision < 0 {
		http.Error(w, "Invalid revision", http.StatusBadRequest)
		return
	}
	settings := inventory.Configuration{
		Revision: revision, Workspace: r.PostForm.Get("workspace"), LiveURL: r.PostForm.Get("live_url"),
		LocalURL: r.PostForm.Get("local_url"), PublicStagingURL: r.PostForm.Get("public_staging_url"),
		GitRemote: r.PostForm.Get("git_remote"), ProductionBranch: r.PostForm.Get("production_branch"),
		StagingBranch: r.PostForm.Get("staging_branch"), UpdatesPrefix: r.PostForm.Get("updates_prefix"),
	}
	_, err = s.inventory.SaveConfiguration(r.Context(), actor.ID, site.ID, s.sitesRoot, settings)
	switch {
	case err == nil:
		http.Redirect(w, r, "/sites/"+strconv.FormatInt(site.ID, 10)+"/configuration", http.StatusSeeOther)
	case errors.Is(err, inventory.ErrForbidden):
		http.NotFound(w, r)
	case errors.Is(err, inventory.ErrConfiguration):
		// Re-read persisted settings so a submitted credential-bearing URL is never echoed.
		current, readErr := s.inventory.Configuration(r.Context(), actor.ID, site.ID)
		if errors.Is(readErr, inventory.ErrForbidden) {
			http.NotFound(w, r)
			return
		}
		if readErr != nil {
			s.internalError(w, readErr)
			return
		}
		s.renderConfiguration(w, r, http.StatusBadRequest, configurationView(actor.Role, site, current, err.Error()))
	case errors.Is(err, inventory.ErrArchived), errors.Is(err, inventory.ErrActiveRun), errors.Is(err, inventory.ErrStaleConfiguration), errors.Is(err, inventory.ErrWorkspaceOverlap):
		http.Error(w, err.Error(), http.StatusConflict)
	default:
		s.internalError(w, err)
	}
}

func (s *server) requireSiteManager(w http.ResponseWriter, r *http.Request) (auth.Principal, inventory.Site, bool) {
	actor, ok := s.requireAccount(w, r)
	if !ok {
		return auth.Principal{}, inventory.Site{}, false
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return auth.Principal{}, inventory.Site{}, false
	}
	site, err := s.inventory.SiteAccess(r.Context(), actor.ID, id)
	if errors.Is(err, inventory.ErrForbidden) || err == nil && !site.CanManage {
		http.NotFound(w, r)
		return auth.Principal{}, inventory.Site{}, false
	}
	if err != nil {
		s.internalError(w, err)
		return auth.Principal{}, inventory.Site{}, false
	}
	return actor, site, true
}

func (s *server) renderConfiguration(w http.ResponseWriter, r *http.Request, status int, page configurationPage) {
	page.Root = s.sitesRoot
	page.HasBroker = s.broker != nil
	page.CSRF = s.csrfToken(w, r)
	page.Controls.CSRF = page.CSRF
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := s.view.ExecuteTemplate(w, "configuration", page); err != nil {
		log.Printf("site configuration page: %v", err)
	}
}

func configurationView(role string, site inventory.Site, settings inventory.Configuration, message string) configurationPage {
	return configurationPage{
		Site: site, Settings: settings, Message: message,
		Archived: site.Status == inventory.Archived || site.ClientStatus == inventory.Archived,
		Controls: statusControls{
			Path:  "/sites/" + strconv.FormatInt(site.ID, 10) + "/status",
			State: site.Status, Allowed: role == "admin" && site.ClientStatus != inventory.Archived,
		},
	}
}
