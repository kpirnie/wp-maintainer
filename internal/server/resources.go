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

	"github.com/kpirnie/wp-maintainer/internal/resources"
)

//go:embed resources.html
var resourcesHTML string

// Capacity supplies the resource measurements and settings used by the dashboard.
type Capacity struct {
	Service *resources.Service
	Monitor *resources.Monitor
}

type resourcePage struct {
	Sidebar                   sidebarView
	Policy                    resources.Policy
	Now                       resources.Snapshot
	Role, CSRF, Hold, Message string
}

func (s *server) resourceSettings(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAccount(w, r)
	if !ok {
		return
	}
	if actor.Role != "admin" && actor.Role != "manager" {
		http.NotFound(w, r)
		return
	}
	if s.capacity.Service == nil || s.capacity.Monitor == nil {
		http.NotFound(w, r)
		return
	}
	page := resourcePage{Role: actor.Role}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		if actor.Role != "admin" {
			http.Error(w, "Access denied", http.StatusForbidden)
			return
		}
		p, err := parseResourcePolicy(r)
		if err == nil {
			err = s.capacity.Service.Update(r.Context(), actor.ID, p)
		}
		switch {
		case err == nil:
			http.Redirect(w, r, "/resources", http.StatusSeeOther)
			return
		case errors.Is(err, resources.ErrPolicy):
			page.Message = err.Error()
			status = http.StatusBadRequest
		case errors.Is(err, resources.ErrForbidden):
			http.Error(w, "Access denied", http.StatusForbidden)
			return
		default:
			s.internalError(w, err)
			return
		}
	}

	var err error
	page.Policy, err = s.capacity.Service.Read(r.Context())
	if err != nil {
		s.internalError(w, err)
		return
	}
	page.Now = s.capacity.Monitor.Snapshot()
	page.Hold = page.Policy.HoldReason(page.Now, resources.Demand{})
	page.Sidebar, err = s.sidebar(r, actor.ID)
	if err != nil {
		s.internalError(w, err)
		return
	}
	page.CSRF = s.csrfToken(w, r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := s.view.ExecuteTemplate(w, "resources", page); err != nil {
		log.Printf("resource settings page: %v", err)
	}
}

func parseResourcePolicy(r *http.Request) (resources.Policy, error) {
	workers, e1 := strconv.Atoi(r.PostForm.Get("workers"))
	cpu, e2 := strconv.Atoi(r.PostForm.Get("cpu"))
	memory, e3 := strconv.ParseUint(r.PostForm.Get("memory"), 10, 64)
	disk, e4 := strconv.ParseUint(r.PostForm.Get("disk"), 10, 64)
	if e1 != nil || e2 != nil || e3 != nil || e4 != nil {
		return resources.Policy{}, resources.ErrPolicy
	}
	return resources.Policy{Workers: workers, CPUCeiling: cpu, MemoryFloorMiB: memory, DiskFloorMiB: disk}, nil
}
