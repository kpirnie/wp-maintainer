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
	"time"

	"github.com/kpirnie/wp-maintainer/internal/inventory"
	"github.com/kpirnie/wp-maintainer/internal/wordpress"
)

//go:embed installation.html
var installationHTML string

type installationPage struct {
	Site    inventory.Site
	Core    string
	Plugins []wordpress.Component
	Themes  []wordpress.Component
	Page    int
	Next    int
}

func (s *server) installation(w http.ResponseWriter, r *http.Request) {
	actor, site, ok := s.requireSiteManager(w, r)
	if !ok {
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
	select {
	case s.inventorySlots <- struct{}{}:
		defer func() { <-s.inventorySlots }()
	default:
		http.Error(w, "Installation inspection is busy. Try again shortly.", http.StatusServiceUnavailable)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	found, err := wordpress.Inspect(ctx, s.sitesRoot, config.Workspace)
	if err != nil {
		log.Printf("site %d installation inventory: %v", site.ID, err)
		http.Error(w, "The staging installation inventory could not be read", http.StatusUnprocessableEntity)
		return
	}

	num, _ := strconv.Atoi(r.URL.Query().Get("page"))
	const pageSize = 100
	lastPage := (max(len(found.Themes), len(found.Plugins)) - 1) / pageSize
	num = max(0, min(num, lastPage))
	offset := num * pageSize
	page := installationPage{
		Site: site, Core: found.CoreVersion, Page: num,
		Plugins: componentPage(found.Plugins, offset, pageSize),
		Themes:  componentPage(found.Themes, offset, pageSize),
	}
	if num < lastPage {
		page.Next = num + 1
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.view.ExecuteTemplate(w, "installation", page); err != nil {
		log.Printf("installation page: %v", err)
	}
}

func componentPage(items []wordpress.Component, start, limit int) []wordpress.Component {
	if start >= len(items) {
		return nil
	}
	return items[start:min(start+limit, len(items))]
}
