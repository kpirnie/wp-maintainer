// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package server

import (
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"errors"
	"html/template"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/auth"
	"github.com/kpirnie/wp-maintainer/internal/broker"
	"github.com/kpirnie/wp-maintainer/internal/inventory"
	"github.com/kpirnie/wp-maintainer/internal/schedule"
)

const sessionCookie = "__Host-wpm-session"
const csrfCookie = "__Host-wpm-csrf"

//go:embed account.html
var accountHTML string

type server struct {
	auth        *auth.Service
	inventory   *inventory.Service
	schedules   *schedule.Service
	inspections chan struct{}
	broker      *broker.Client
	sitesRoot   string
	origin      string
	host        string
	view        *template.Template
}

type accountPage struct {
	Actor                                        *auth.Principal
	CSRF                                         string
	Message                                      string
	Clients                                      []inventory.Client
	Sites                                        []inventory.Site
	ClientAfter, SiteAfter, NextClient, NextSite int64
}

// New builds the authenticated web interface for a fixed HTTPS origin.
func New(service *auth.Service, sites *inventory.Service, schedules *schedule.Service, execution *broker.Client, origin, sitesRoot string) (http.Handler, error) {
	if !filepath.IsAbs(sitesRoot) || filepath.Clean(sitesRoot) != sitesRoot || sitesRoot == "/" {
		return nil, errors.New("sites directory must be an absolute path below the filesystem root")
	}
	publicURL, err := url.Parse(origin)
	if err != nil || publicURL.Scheme != "https" || publicURL.Hostname() == "" ||
		publicURL.User != nil || publicURL.Path != "" || publicURL.RawQuery != "" ||
		publicURL.ForceQuery || publicURL.Fragment != "" || origin != "https://"+publicURL.Host {
		return nil, errors.New("public origin must be an HTTPS origin without a path")
	}
	view, err := template.New("account").Parse(accountHTML)
	if err == nil {
		_, err = view.New("admin").Parse(adminHTML)
	}
	if err == nil {
		_, err = view.New("configuration").Parse(configurationHTML)
	}
	if err == nil {
		_, err = view.New("schedule").Parse(scheduleHTML)
	}
	if err == nil {
		_, err = view.New("installation").Parse(installationHTML)
	}
	if err == nil {
		_, err = view.New("git-preflight").Parse(gitPreflightHTML)
	}
	if err != nil {
		return nil, err
	}
	s := &server{auth: service, inventory: sites, schedules: schedules, broker: execution, inspections: make(chan struct{}, 2), sitesRoot: sitesRoot, origin: origin, host: publicURL.Host, view: view}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.account)
	mux.HandleFunc("POST /login", s.login)
	mux.HandleFunc("POST /logout", s.logout)
	mux.HandleFunc("POST /clients", s.createClient)
	mux.HandleFunc("POST /sites", s.createSite)
	mux.HandleFunc("GET /accounts", s.accounts)
	mux.HandleFunc("POST /accounts", s.createAccount)
	mux.HandleFunc("POST /accounts/{id}/reset", s.resetAccount)
	mux.HandleFunc("POST /assignments", s.assign)
	mux.HandleFunc("GET /sites/{id}/configuration", s.siteConfiguration)
	mux.HandleFunc("GET /sites/{id}/installation", s.installation)
	mux.HandleFunc("POST /sites/{id}/git-preflight", s.gitPreflight)
	mux.HandleFunc("POST /sites/{id}/configuration", s.saveConfiguration)
	mux.HandleFunc("GET /{scope}/{id}/schedule", s.calendar)
	mux.HandleFunc("POST /{scope}/{id}/schedule", s.calendar)
	mux.HandleFunc("POST /{scope}/{id}/status", s.lifecycle)
	return s.protect(mux), nil
}

func (s *server) protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		if r.TLS == nil || r.Host != s.host {
			http.Error(w, "Invalid request origin", http.StatusMisdirectedRequest)
			return
		}
		if r.Method == http.MethodPost {
			safeType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if r.Header.Get("Origin") != s.origin || safeType != "application/x-www-form-urlencoded" {
				http.Error(w, "Invalid form origin", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 8*1024)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid form", http.StatusBadRequest)
				return
			}
			expected := cookieValue(r, csrfCookie)
			actual := r.PostForm.Get("csrf")
			if len(expected) != 26 || subtle.ConstantTimeCompare([]byte(expected), []byte(actual)) != 1 {
				http.Error(w, "Invalid form token", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *server) account(w http.ResponseWriter, r *http.Request) {
	var page accountPage
	if token := cookieValue(r, sessionCookie); token != "" {
		actor, err := s.auth.Authenticate(r.Context(), token)
		switch {
		case err == nil:
			page.Actor = &actor
			if err := s.loadInventory(r, &page); err != nil {
				s.internalError(w, err)
				return
			}
		case errors.Is(err, auth.ErrCredentials):
			setCookie(w, sessionCookie, "", time.Time{}, -1)
		default:
			s.internalError(w, err)
			return
		}
	}
	s.render(w, r, http.StatusOK, page)
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	source, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		http.Error(w, "Invalid client address", http.StatusBadRequest)
		return
	}
	password := []byte(r.PostForm.Get("password"))
	defer clear(password)
	token, expires, err := s.auth.Login(r.Context(), source, r.PostForm.Get("username"), password, r.PostForm.Get("factor"))
	switch {
	case errors.Is(err, auth.ErrCredentials):
		s.render(w, r, http.StatusUnauthorized, accountPage{Message: "Check your username, password, and verification code."})
	case errors.Is(err, auth.ErrRateLimit):
		w.Header().Set("Retry-After", "300")
		s.render(w, r, http.StatusTooManyRequests, accountPage{Message: "Too many attempts. Try again in five minutes."})
	case err != nil:
		s.internalError(w, err)
	default:
		setCookie(w, sessionCookie, token, expires, 0)
		setCookie(w, csrfCookie, rand.Text(), time.Time{}, 0)
		http.Redirect(w, r, "/", http.StatusSeeOther)
	}
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	if err := s.auth.Logout(r.Context(), cookieValue(r, sessionCookie)); err != nil {
		s.internalError(w, err)
		return
	}
	setCookie(w, sessionCookie, "", time.Time{}, -1)
	setCookie(w, csrfCookie, "", time.Time{}, -1)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *server) render(w http.ResponseWriter, r *http.Request, status int, page accountPage) {
	page.CSRF = csrfToken(w, r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := s.view.Execute(w, page); err != nil {
		log.Printf("account page: %v", err)
	}
}

func (*server) internalError(w http.ResponseWriter, err error) {
	log.Printf("account request: %v", err)
	http.Error(w, "Request could not be completed", http.StatusInternalServerError)
}

func cookieValue(r *http.Request, name string) string {
	cookie, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return cookie.Value
}

func setCookie(w http.ResponseWriter, name, value string, expires time.Time, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: "/", Expires: expires, MaxAge: maxAge,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
}

func csrfToken(w http.ResponseWriter, r *http.Request) string {
	token := cookieValue(r, csrfCookie)
	if len(token) != 26 {
		token = rand.Text()
		setCookie(w, csrfCookie, token, time.Time{}, 0)
	}
	return token
}
