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

type sidebarView struct {
	Clients  []inventory.Client
	ClientID int64
	Accounts bool
}

func (s *server) sidebar(r *http.Request, actorID int64) (sidebarView, error) {
	clients, err := collectOptions(r.Context(), actorID, s.inventory.Clients, func(client inventory.Client) int64 { return client.ID })
	return sidebarView{Clients: clients}, err
}

func detailPath(scope string, id int64) string {
	return "/" + scope + "/" + strconv.FormatInt(id, 10)
}

func (s *server) saveDetails(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAccount(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	scope := r.PathValue("scope")
	switch scope {
	case "clients":
		err = s.inventory.UpdateClient(r.Context(), actor.ID, id, inventory.ClientDetails{
			Name: r.PostForm.Get("name"), ContactName: r.PostForm.Get("contact_name"),
			ContactEmail: r.PostForm.Get("contact_email"), Notes: r.PostForm.Get("notes"),
		})
	case "sites":
		err = s.inventory.RenameSite(r.Context(), actor.ID, id, r.PostForm.Get("name"))
	default:
		http.NotFound(w, r)
		return
	}
	switch {
	case err == nil:
		http.Redirect(w, r, detailPath(scope, id), http.StatusSeeOther)
	case errors.Is(err, inventory.ErrForbidden):
		http.NotFound(w, r)
	case errors.Is(err, inventory.ErrArchived), errors.Is(err, inventory.ErrConflict), errors.Is(err, inventory.ErrActiveRun):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, inventory.ErrInvalidName), errors.Is(err, inventory.ErrClientDetails):
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		s.internalError(w, err)
	}
}
