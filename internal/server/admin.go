// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package server

import (
	"context"
	"crypto/rand"
	_ "embed"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/auth"
	"github.com/kpirnie/wp-maintainer/internal/inventory"
)

//go:embed admin.html
var adminHTML string

type adminPage struct {
	Accounts   []auth.Principal
	Managers   []auth.Principal
	Assignable []auth.Principal
	Sites      []inventory.Site
	Clients    []inventory.Client
	Enrollment *auth.Enrollment
	Draft      inventory.RequestTemplate
	Sidebar    sidebarView
	Selected   *auth.Profile
	Message    string
	Status     int
	ActorID    int64
	CSRF       string
	After      int64
	Next       int64
}

func (s *server) accounts(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	s.accountOverview(w, r, actor, r.URL.Query().Get("account"), "", http.StatusOK)
}

func (s *server) accountOverview(w http.ResponseWriter, r *http.Request, actor auth.Principal, username, message string, status int) {
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	accounts, err := s.auth.Accounts(r.Context(), actor.ID, after)
	if err != nil {
		s.adminError(w, err)
		return
	}
	page := adminPage{Accounts: accounts, After: after, ActorID: actor.ID, Status: status, Message: message}
	if username != "" {
		profile, err := s.auth.Profile(r.Context(), actor.ID, username)
		if err != nil {
			s.adminError(w, err)
			return
		}
		page.Selected = &profile
	}
	if len(accounts) == 100 {
		page.Next = accounts[len(accounts)-1].ID
	}
	for _, account := range accounts {
		if account.Role == "manager" {
			page.Managers = append(page.Managers, account)
		}
		if account.Role == "manager" || account.Role == "user" {
			page.Assignable = append(page.Assignable, account)
		}
	}
	if len(page.Assignable) > 0 {
		page.Sites, err = collectOptions(r.Context(), actor.ID, s.inventory.Sites, func(site inventory.Site) int64 { return site.ID })
		if err != nil {
			s.adminError(w, err)
			return
		}
	}
	if len(page.Managers) > 0 {
		page.Clients, err = collectOptions(r.Context(), actor.ID, s.inventory.Clients, func(client inventory.Client) int64 { return client.ID })
		if err != nil {
			s.adminError(w, err)
			return
		}
	}
	page.Draft, err = s.inventory.ProductionRequestTemplate(r.Context(), 0)
	if err != nil {
		s.internalError(w, err)
		return
	}
	s.renderAdmin(w, r, page)
}

func (s *server) saveProductionRequestTemplate(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	var clientID int64
	path := "/accounts#production-request-template"
	if raw := r.PathValue("id"); raw != "" {
		var err error
		clientID, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || clientID <= 0 {
			http.NotFound(w, r)
			return
		}
		path = detailPath("clients", clientID) + "#production-request-template"
	}
	value := &inventory.RequestTemplate{Title: r.PostForm.Get("title"), Description: r.PostForm.Get("description")}
	if r.PostForm.Get("action") == "inherit" {
		value = nil
	}
	err := s.inventory.SaveProductionRequestTemplate(r.Context(), actor.ID, clientID, value)
	if errors.Is(err, inventory.ErrRequestTemplate) {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err != nil {
		s.adminError(w, err)
		return
	}
	http.Redirect(w, r, path, http.StatusSeeOther)
}

func (s *server) createAccount(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	password := []byte(r.PostForm.Get("password"))
	defer clear(password)
	enrollment, err := s.auth.CreateAccount(r.Context(), actor.ID, r.PostForm.Get("username"), r.PostForm.Get("role"), password)
	if err != nil {
		s.adminError(w, err)
		return
	}
	s.renderAdmin(w, r, adminPage{Enrollment: &enrollment})
}

func (s *server) resetAccount(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	password := []byte(r.PostForm.Get("password"))
	defer clear(password)
	enrollment, err := s.auth.ResetAccount(r.Context(), actor.ID, id, password)
	if err != nil {
		s.adminError(w, err)
		return
	}
	if actor.ID == id {
		s.setCookie(w, s.sessionCookie, "", time.Time{}, -1)
	}
	s.renderAdmin(w, r, adminPage{Enrollment: &enrollment})
}

func (s *server) saveAccountProfile(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	profile := auth.Profile{
		Principal: auth.Principal{ID: id, Username: r.PostForm.Get("username")},
		FullName:  r.PostForm.Get("full_name"), Email: r.PostForm.Get("email"),
		Address: r.PostForm.Get("address"), Phone: r.PostForm.Get("phone"),
		AlternativePhone: r.PostForm.Get("alternative_phone"),
	}
	username, err := s.auth.UpdateProfile(r.Context(), actor.ID, profile)
	if errors.Is(err, auth.ErrProfileInput) || errors.Is(err, auth.ErrUsernameTaken) {
		status := http.StatusBadRequest
		if errors.Is(err, auth.ErrUsernameTaken) {
			status = http.StatusConflict
		}
		if r.PostForm.Get("original_username") != "" {
			s.accountOverview(w, r, actor, r.PostForm.Get("original_username"), err.Error(), status)
		} else {
			http.Error(w, err.Error(), status)
		}
		return
	}
	if err != nil {
		s.adminError(w, err)
		return
	}
	http.Redirect(w, r, "/accounts?account="+url.QueryEscape(username), http.StatusSeeOther)
}

func (s *server) accountStatus(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	action := r.PostForm.Get("status")
	if action != "disable" && action != "restore" {
		http.Error(w, "Invalid account status", http.StatusBadRequest)
		return
	}
	username, err := s.auth.SetAccountDisabled(r.Context(), actor.ID, id, action == "disable")
	if errors.Is(err, auth.ErrSelfDisable) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		s.adminError(w, err)
		return
	}
	http.Redirect(w, r, "/accounts?account="+url.QueryEscape(username), http.StatusSeeOther)
}

func (s *server) assign(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	accountID, aErr := strconv.ParseInt(r.PostForm.Get("account"), 10, 64)
	resourceID, rErr := strconv.ParseInt(r.PostForm.Get("resource"), 10, 64)
	action := r.PostForm.Get("action")
	if aErr != nil || accountID <= 0 || rErr != nil || resourceID <= 0 || (action != "grant" && action != "revoke") {
		http.Error(w, "Invalid assignment", http.StatusBadRequest)
		return
	}

	var err error
	switch r.PostForm.Get("kind") {
	case "client":
		err = s.inventory.SetClientAccess(r.Context(), actor.ID, accountID, resourceID, action == "grant")
	case "site":
		err = s.inventory.SetSiteAccess(r.Context(), actor.ID, accountID, resourceID, action == "grant")
	default:
		http.Error(w, "Invalid assignment scope", http.StatusBadRequest)
		return
	}
	if err != nil {
		s.adminError(w, err)
		return
	}
	http.Redirect(w, r, "/accounts", http.StatusSeeOther)
}

func (s *server) requireAdmin(w http.ResponseWriter, r *http.Request) (auth.Principal, bool) {
	actor, ok := s.requireAccount(w, r)
	if ok && actor.Role != "admin" {
		http.Error(w, "Access denied", http.StatusForbidden)
		return auth.Principal{}, false
	}
	return actor, ok
}

func (s *server) adminError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, auth.ErrAdminRequired), errors.Is(err, inventory.ErrForbidden):
		http.Error(w, "Operation not permitted for this account or scope", http.StatusForbidden)
	case errors.Is(err, auth.ErrAccountInput):
		http.Error(w, "Use an ASCII username and a password between 12 and 1024 bytes", http.StatusBadRequest)
	case errors.Is(err, auth.ErrAccountMissing):
		http.Error(w, "Account not found", http.StatusNotFound)
	case errors.Is(err, auth.ErrUsernameTaken):
		http.Error(w, "Username already exists", http.StatusConflict)
	case errors.Is(err, auth.ErrRateLimit):
		http.Error(w, "Try again shortly", http.StatusTooManyRequests)
	default:
		s.internalError(w, err)
	}
}

func (s *server) renderAdmin(w http.ResponseWriter, r *http.Request, page adminPage) {
	if actor, err := s.authenticate(r, cookieValue(r, s.sessionCookie)); err == nil && actor.Role == "admin" {
		page.Sidebar, err = s.sidebar(r, actor.ID)
		if err != nil {
			s.internalError(w, err)
			return
		}
	}
	page.Sidebar.Accounts = true
	if page.Enrollment == nil {
		page.CSRF = s.csrfToken(w, r)
	} else {
		// Prevent a normal refresh of this one-time response from resubmitting its form.
		s.setCookie(w, s.csrfCookie, rand.Text(), time.Time{}, 0)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if page.Status != 0 {
		w.WriteHeader(page.Status)
	}
	if err := s.view.ExecuteTemplate(w, "admin", page); err != nil {
		log.Printf("account administration page: %v", err)
	}
}

func collectOptions[T any](ctx context.Context, actorID int64, list func(context.Context, int64, int64) ([]T, error), id func(T) int64) ([]T, error) {
	var options []T
	for cursor := int64(0); ; {
		batch, err := list(ctx, actorID, cursor)
		if err != nil {
			return nil, err
		}
		options = append(options, batch...)
		if len(batch) < 100 {
			return options, nil
		}
		cursor = id(batch[len(batch)-1])
	}
}
