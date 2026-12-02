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
	"time"

	"github.com/kpirnie/wp-maintainer/internal/broker"
	"github.com/kpirnie/wp-maintainer/internal/inventory"
)

//go:embed git_preflight.html
var gitPreflightHTML string

type gitPreflightPage struct {
	Site     inventory.Site
	Checkout broker.Checkout
}

func (s *server) gitPreflight(w http.ResponseWriter, r *http.Request) {
	actor, site, ok := s.requireSiteManager(w, r)
	if !ok {
		return
	}
	if site.Status == inventory.Archived || site.ClientStatus == inventory.Archived {
		http.Error(w, inventory.ErrArchived.Error(), http.StatusConflict)
		return
	}
	if s.broker == nil {
		http.Error(w, "Configure the Git execution broker first", http.StatusServiceUnavailable)
		return
	}
	config, err := s.inventory.Configuration(r.Context(), actor.ID, site.ID)
	if errors.Is(err, inventory.ErrForbidden) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	if config.Revision == 0 {
		http.Error(w, "Save the staging workspace in site settings first", http.StatusConflict)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	checkout, err := s.broker.Preflight(ctx, site.ID, config.Workspace)
	if err != nil {
		log.Printf("site %d Git checkout check: %v", site.ID, err)
		http.Error(w, "The execution broker could not inspect the configured checkout", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.view.ExecuteTemplate(w, "git-preflight", gitPreflightPage{Site: site, Checkout: checkout}); err != nil {
		log.Printf("Git checkout page: %v", err)
	}
}
