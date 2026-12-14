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
	"github.com/kpirnie/wp-maintainer/internal/visualregressor"
	"github.com/kpirnie/wp-maintainer/internal/workflow"
)

//go:embed account.html
var accountHTML string

type server struct {
	inspections           *workflow.Queue
	visual                *visualregressor.Client
	visualReportSlots     chan struct{}
	scheduledReview       bool
	reviewVisualRequired  bool
	requireLocalApproval  bool
	autoCompletionReports bool
	capacity              Capacity
	auth                  *auth.Service
	inventory             *inventory.Service
	schedules             *schedule.Service
	inventorySlots        chan struct{}
	broker                *broker.Client
	sitesRoot             string
	origin                string
	host                  string
	localPort             string
	secure                bool
	proxyIP               net.IP
	sessionCookie         string
	csrfCookie            string
	view                  *template.Template
}

type accountPage struct {
	Actor        *auth.Principal
	Setup        bool
	LocalPreview bool
	Sidebar      sidebarView
	Enrollment   *auth.Enrollment
	CSRF         string
	Message      string

	Sites                         []inventory.Site
	SiteAfter, NextSite           int64
	Attention                     []inventory.MaintenanceAttention
	AttentionAfter, NextAttention int64
}

// New builds the authenticated web interface for a fixed HTTPS or loopback HTTP origin.
func New(service *auth.Service, sites *inventory.Service, schedules *schedule.Service, execution *broker.Client, origin, sitesRoot string, proxyIP net.IP, capacity Capacity, inspections *workflow.Queue, visual *visualregressor.Client, reviewVisualRequired, autoCompletionReports, scheduledReview, requireLocalApproval bool) (http.Handler, error) {
	if !filepath.IsAbs(sitesRoot) || filepath.Clean(sitesRoot) != sitesRoot || sitesRoot == "/" {
		return nil, errors.New("sites directory must be an absolute path below the filesystem root")
	}
	publicURL, err := url.Parse(origin)
	if err != nil || publicURL.Hostname() == "" ||
		publicURL.User != nil || publicURL.Path != "" || publicURL.RawQuery != "" ||
		publicURL.ForceQuery || publicURL.Fragment != "" || origin != publicURL.Scheme+"://"+publicURL.Host {
		return nil, errors.New("public origin must have a scheme and host without a path")
	}
	secure := publicURL.Scheme == "https"
	if !secure && (publicURL.Scheme != "http" || !loopbackHost(publicURL.Hostname())) {
		return nil, errors.New("plain HTTP requires a localhost or loopback IP origin")
	}
	prefix := "__Host-wpm-"
	if !secure {
		prefix = "wpm-local-"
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
		_, err = view.New("maintenance-calendar").Parse(calendarListHTML)
	}
	if err == nil {
		_, err = view.New("installation").Parse(installationHTML)
	}
	if err == nil {
		_, err = view.New("git-preflight").Parse(gitPreflightHTML)
	}
	if err == nil {
		_, err = view.New("blackouts").Parse(blackoutsHTML)
	}
	if err == nil {
		_, err = view.New("resources").Parse(resourcesHTML)
	}
	if err == nil {
		_, err = view.New("completion-reports").Parse(completionReportsHTML)
	}
	if err == nil {
		_, err = view.New("report-retention").Parse(reportRetentionHTML)
	}
	if err == nil {
		_, err = view.New("run-events").Parse(runEventsHTML)
	}
	if err == nil {
		_, err = view.New("audit-history").Parse(auditHistoryHTML)
	}
	if err != nil {
		return nil, err
	}
	s := &server{capacity: capacity, inspections: inspections, visual: visual, visualReportSlots: make(chan struct{}, 2), scheduledReview: scheduledReview, requireLocalApproval: requireLocalApproval, reviewVisualRequired: reviewVisualRequired, autoCompletionReports: autoCompletionReports, auth: service, inventory: sites, schedules: schedules, broker: execution, inventorySlots: make(chan struct{}, 2), sitesRoot: sitesRoot, origin: origin, host: publicURL.Host, localPort: publicURL.Port(), secure: secure, proxyIP: proxyIP, sessionCookie: prefix + "session", csrfCookie: prefix + "csrf", view: view}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.account)
	mux.HandleFunc("GET /assets/theme.css", serveTheme)
	mux.HandleFunc("GET /assets/dialogs.js", serveDialogs)
	mux.Handle("GET /assets/logo.png", brandingHandler())
	mux.Handle("GET /assets/icon.png", brandingHandler())
	mux.HandleFunc("POST /login", s.login)
	mux.HandleFunc("POST /setup", s.setup)
	mux.HandleFunc("POST /logout", s.logout)
	mux.HandleFunc("POST /clients", s.createClient)
	mux.HandleFunc("POST /sites", s.createSite)
	mux.HandleFunc("GET /calendar", s.maintenanceCalendar)
	mux.HandleFunc("GET /accounts", s.accounts)
	mux.HandleFunc("GET /accounts/audit", s.auditHistory)
	mux.HandleFunc("POST /accounts/production-request-template", s.saveProductionRequestTemplate)
	mux.HandleFunc("GET /reports/retention", s.reportRetention)
	mux.HandleFunc("POST /reports/retention", s.purgeReports)
	mux.HandleFunc("POST /reports/retention/policy", s.saveReportRetentionPolicy)
	mux.HandleFunc("POST /accounts", s.createAccount)
	mux.HandleFunc("POST /accounts/{id}/reset", s.resetAccount)
	mux.HandleFunc("POST /accounts/{id}/profile", s.saveAccountProfile)
	mux.HandleFunc("POST /accounts/{id}/status", s.accountStatus)
	mux.HandleFunc("POST /assignments", s.assign)
	mux.HandleFunc("GET /sites/{id}/configuration", s.siteConfiguration)
	mux.HandleFunc("GET /sites/{id}/installation", s.installation)
	mux.HandleFunc("GET /sites/{id}/reports", s.completionReports)
	mux.HandleFunc("GET /sites/{id}/reports/{run}", s.completionReports)
	mux.HandleFunc("GET /sites/{id}/reports/{report}/{run}", s.completionReports)
	mux.HandleFunc("GET /clients/{id}/reports", s.clientCompletionReports)
	mux.HandleFunc("POST /clients/{id}/production-request-template", s.saveProductionRequestTemplate)
	mux.HandleFunc("POST /sites/{id}/git-preflight", s.gitPreflight)
	mux.HandleFunc("GET /sites/{id}/inspection/{run}/updates-bundle", s.updatesBundleDownload)
	mux.HandleFunc("GET /sites/{id}/inspection/{run}/bundle", s.stagingBundleDownload)
	mux.HandleFunc("GET /sites/{id}/inspection/{run}/files", s.inspectionFileReport)
	mux.HandleFunc("GET /sites/{id}/run-status", s.siteRunStatus)
	mux.HandleFunc("GET /sites/{id}/inspection/{run}/events", s.runEvents)
	mux.HandleFunc("GET /sites/{id}/inspection/{run}/visual-report", s.visualReport)
	mux.HandleFunc("GET /sites/{id}/inspection/{run}/scan-evidence", s.malwareScanEvidence)
	mux.HandleFunc("POST /sites/{id}/inspection", s.stagingInspection)
	mux.HandleFunc("POST /sites/{id}/configuration", s.saveConfiguration)
	mux.HandleFunc("GET /{scope}/{id}/schedule", s.calendar)
	mux.HandleFunc("GET /{scope}/{id}", s.calendar)
	mux.HandleFunc("POST /{scope}/{id}/details", s.saveDetails)
	mux.HandleFunc("GET /blackouts", s.blackouts)
	mux.HandleFunc("POST /blackouts", s.blackouts)
	mux.HandleFunc("GET /resources", s.resourceSettings)
	mux.HandleFunc("POST /resources", s.resourceSettings)
	mux.HandleFunc("GET /{scope}/{id}/blackouts", s.blackouts)
	mux.HandleFunc("POST /{scope}/{id}/blackouts", s.blackouts)
	mux.HandleFunc("POST /{scope}/{id}/schedule", s.calendar)
	mux.HandleFunc("POST /{scope}/{id}/status", s.lifecycle)
	return s.protect(mux), nil
}

func (s *server) protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// Keep the Origin header on same-origin browser form submissions.
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; script-src 'self'; img-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		origin := s.requestOrigin(r.Host)
		if origin == "" || !s.validTransport(r) {
			http.Error(w, "Invalid request origin", http.StatusMisdirectedRequest)
			return
		}
		if r.Method == http.MethodPost {
			safeType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if r.Header.Get("Origin") != origin || safeType != "application/x-www-form-urlencoded" {
				http.Error(w, "Invalid form origin", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 8*1024)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid form", http.StatusBadRequest)
				return
			}
			expected := cookieValue(r, s.csrfCookie)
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
	if token := cookieValue(r, s.sessionCookie); token != "" {
		actor, err := s.authenticate(r, token)
		switch {
		case err == nil:
			page.Actor = &actor
			if err := s.loadInventory(r, &page); err != nil {
				s.internalError(w, err)
				return
			}
		case errors.Is(err, auth.ErrCredentials):
			s.setCookie(w, s.sessionCookie, "", time.Time{}, -1)
		default:
			s.internalError(w, err)
			return
		}
	}
	if page.Actor == nil && s.setupAllowed(r) {
		needed, err := s.auth.NeedsBootstrap(r.Context())
		if err != nil {
			s.internalError(w, err)
			return
		}
		page.Setup = needed
	}
	s.render(w, r, http.StatusOK, page)
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	source := s.clientIP(r)
	if source == nil {
		http.Error(w, "Invalid client address", http.StatusBadRequest)
		return
	}
	password := []byte(r.PostForm.Get("password"))
	defer clear(password)
	login := s.auth.Login
	if !s.secure {
		login = s.auth.LoginLocal
	}
	token, expires, err := login(r.Context(), source.String(), r.PostForm.Get("username"), password, r.PostForm.Get("factor"))
	switch {
	case errors.Is(err, auth.ErrCredentials):
		s.render(w, r, http.StatusUnauthorized, accountPage{Message: "Check your username, password, and verification code."})
	case errors.Is(err, auth.ErrRateLimit):
		w.Header().Set("Retry-After", "300")
		s.render(w, r, http.StatusTooManyRequests, accountPage{Message: "Too many attempts. Try again in five minutes."})
	case err != nil:
		s.internalError(w, err)
	default:
		s.setCookie(w, s.sessionCookie, token, expires, 0)
		s.setCookie(w, s.csrfCookie, rand.Text(), time.Time{}, 0)
		http.Redirect(w, r, "/", http.StatusSeeOther)
	}
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	if err := s.auth.Logout(r.Context(), cookieValue(r, s.sessionCookie)); err != nil {
		s.internalError(w, err)
		return
	}
	s.setCookie(w, s.sessionCookie, "", time.Time{}, -1)
	s.setCookie(w, s.csrfCookie, "", time.Time{}, -1)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *server) render(w http.ResponseWriter, r *http.Request, status int, page accountPage) {
	page.LocalPreview = !s.secure
	if page.Enrollment == nil {
		page.CSRF = s.csrfToken(w, r)
	}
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

func (s *server) setCookie(w http.ResponseWriter, name, value string, expires time.Time, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: "/", Expires: expires, MaxAge: maxAge,
		Secure: s.secure, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
}

func (s *server) csrfToken(w http.ResponseWriter, r *http.Request) string {
	token := cookieValue(r, s.csrfCookie)
	if len(token) != 26 {
		token = rand.Text()
		s.setCookie(w, s.csrfCookie, token, time.Time{}, 0)
	}
	return token
}

func loopbackHost(host string) bool {
	return host == "localhost" || net.ParseIP(host).IsLoopback()
}

func peerIP(address string) net.IP {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil
	}
	return net.ParseIP(host)
}

func (s *server) requestOrigin(authority string) string {
	if authority == s.host {
		return s.origin
	}
	if s.secure {
		return ""
	}

	// Local aliases have separate browser origins. Accept the requested alias
	// on the configured port and validate form submissions against that origin.
	for _, host := range [...]string{"localhost", "127.0.0.1", "::1"} {
		alias := host
		if s.localPort != "" {
			alias = net.JoinHostPort(host, s.localPort)
		} else if host == "::1" {
			alias = "[::1]"
		}
		if authority == alias {
			return "http://" + authority
		}
	}
	return ""
}

func (s *server) validTransport(r *http.Request) bool {
	if s.proxyIP != nil {
		protocol := r.Header.Values("X-Forwarded-Proto")
		return r.TLS == nil && s.proxyIP.Equal(peerIP(r.RemoteAddr)) &&
			len(protocol) == 1 && protocol[0] == "https" && s.clientIP(r) != nil
	}
	return (r.TLS != nil) == s.secure && (s.secure || peerIP(r.RemoteAddr).IsLoopback())
}

func (s *server) clientIP(r *http.Request) net.IP {
	if s.proxyIP == nil {
		return peerIP(r.RemoteAddr)
	}
	values := r.Header.Values("X-Real-IP")
	if len(values) != 1 {
		return nil
	}
	return net.ParseIP(values[0])
}

func (s *server) authenticate(r *http.Request, token string) (auth.Principal, error) {
	if !s.secure {
		return s.auth.AuthenticateLocal(r.Context(), token)
	}
	return s.auth.Authenticate(r.Context(), token)
}
