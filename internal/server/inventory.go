// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package server

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/kpirnie/wp-maintainer/internal/auth"
	"github.com/kpirnie/wp-maintainer/internal/inventory"
)

func (s *server) loadInventory(r *http.Request, page *accountPage) error {
	var err error
	page.Sidebar, err = s.sidebar(r, page.Actor.ID)
	if err != nil {
		return err
	}
	page.SiteAfter, _ = strconv.ParseInt(r.URL.Query().Get("sites_after"), 10, 64)
	if page.Actor.Role == "admin" || page.Actor.Role == "manager" {
		page.AttentionAfter, _ = strconv.ParseInt(r.URL.Query().Get("attention_after"), 10, 64)
		page.Attention, err = s.inventory.MaintenanceAttention(r.Context(), page.Actor.ID, page.AttentionAfter)
		if err != nil {
			return err
		}
		if len(page.Attention) > 10 {
			page.Attention = page.Attention[:10]
			page.NextAttention = page.Attention[9].RunID
		}
	}
	page.Sites, err = s.inventory.Sites(r.Context(), page.Actor.ID, page.SiteAfter)
	if err != nil {
		return err
	}
	if len(page.Sites) == 100 {
		page.NextSite = page.Sites[len(page.Sites)-1].ID
	}
	return nil
}

func (s *server) createClient(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAccount(w, r)
	if !ok {
		return
	}
	id, err := s.inventory.CreateClient(r.Context(), actor.ID, r.PostForm.Get("name"))
	if err == nil {
		http.Redirect(w, r, detailPath("clients", id), http.StatusSeeOther)
		return
	}
	s.inventoryResponse(w, r, actor, err)
}

func (s *server) createSite(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAccount(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PostForm.Get("client"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "Select a client", http.StatusBadRequest)
		return
	}
	siteID, err := s.inventory.CreateSite(r.Context(), actor.ID, id, r.PostForm.Get("name"))
	if err == nil {
		http.Redirect(w, r, detailPath("sites", siteID), http.StatusSeeOther)
		return
	}
	s.inventoryResponse(w, r, actor, err)
}

func (s *server) requireAccount(w http.ResponseWriter, r *http.Request) (auth.Principal, bool) {
	actor, err := s.authenticate(r, cookieValue(r, s.sessionCookie))
	switch {
	case errors.Is(err, auth.ErrCredentials):
		http.Error(w, "Sign in to continue", http.StatusUnauthorized)
	case err != nil:
		s.internalError(w, err)
	default:
		return actor, true
	}
	return auth.Principal{}, false
}

func (s *server) inventoryResponse(w http.ResponseWriter, r *http.Request, actor auth.Principal, err error) {
	switch {
	case err == nil:
		http.Redirect(w, r, "/", http.StatusSeeOther)
	case errors.Is(err, inventory.ErrArchived):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, inventory.ErrForbidden):
		http.Error(w, "Access denied", http.StatusForbidden)
	case errors.Is(err, inventory.ErrInvalidName), errors.Is(err, inventory.ErrConflict):
		page := accountPage{Actor: &actor, Message: err.Error()}
		if err := s.loadInventory(r, &page); err != nil {
			s.internalError(w, err)
			return
		}
		status := http.StatusBadRequest
		if errors.Is(err, inventory.ErrConflict) {
			status = http.StatusConflict
		}
		s.render(w, r, status, page)
	default:
		s.internalError(w, err)
	}
}
