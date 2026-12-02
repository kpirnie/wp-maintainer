// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package server

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/kpirnie/wp-maintainer/internal/inventory"
)

type statusControls struct {
	Path    string
	State   inventory.Status
	CSRF    string
	Allowed bool
}

func (s *server) lifecycle(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	target := inventory.Status(r.PostForm.Get("status"))
	switch r.PathValue("scope") {
	case "clients":
		err = s.inventory.SetClientStatus(r.Context(), actor.ID, id, target)
	case "sites":
		err = s.inventory.SetSiteStatus(r.Context(), actor.ID, id, target)
	default:
		http.NotFound(w, r)
		return
	}
	switch {
	case err == nil:
		destination := "/clients/" + strconv.FormatInt(id, 10) + "/schedule"
		if r.PathValue("scope") == "sites" {
			destination = "/sites/" + strconv.FormatInt(id, 10) + "/configuration"
		}
		http.Redirect(w, r, destination, http.StatusSeeOther)
	case errors.Is(err, inventory.ErrForbidden):
		http.Error(w, "Access denied", http.StatusForbidden)
	case errors.Is(err, inventory.ErrLifecycle):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, inventory.ErrActiveRun), errors.Is(err, inventory.ErrArchived):
		http.Error(w, err.Error(), http.StatusConflict)
	default:
		s.internalError(w, err)
	}
}
