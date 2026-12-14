// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package server

import (
	"bytes"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/auth"
	"github.com/kpirnie/wp-maintainer/internal/inventory"
	"github.com/kpirnie/wp-maintainer/internal/workflow"
)

//go:embed report_retention.html
var reportRetentionHTML string

type reportRetentionPage struct {
	Clients  []inventory.Client
	ClientID int64
	Before   string
	AllDates bool
	Kind     string
	CSRF     string
	Preview  workflow.ReportRetentionPreview
	Policy   workflow.ReportRetentionPolicy
}

func (s *server) reportRetention(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	if s.inspections == nil {
		http.NotFound(w, r)
		return
	}

	values := r.URL.Query()
	clientID, err := reportRetentionClient(values)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	kind, err := reportRetentionKind(values)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	page := reportRetentionPage{ClientID: clientID, Kind: kind, CSRF: s.csrfToken(w, r)}
	if page.ClientID != 0 {
		_, err := s.inventory.ClientDetails(r.Context(), actor.ID, page.ClientID)
		if errors.Is(err, inventory.ErrForbidden) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			s.internalError(w, err)
			return
		}
	}
	page.Clients, err = collectOptions(r.Context(), actor.ID, s.inventory.Clients, func(client inventory.Client) int64 { return client.ID })
	if err != nil {
		s.internalError(w, err)
		return
	}
	page.Policy, err = s.inspections.ReportRetentionPolicy(r.Context(), actor.ID, clientID)
	if errors.Is(err, workflow.ErrForbidden) {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	if values.Get("before") == "" {
		values.Set("before", time.Now().UTC().AddDate(0, 0, -page.Policy.Days()).Format(time.DateOnly))
	}
	before, err := reportRetentionCutoff(values)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	page.Before = values.Get("before")
	page.AllDates = !before.Valid
	page.Preview, err = s.inspections.PreviewReportRetention(r.Context(), actor.ID, page.ClientID, before, kind)
	if errors.Is(err, workflow.ErrForbidden) {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	var body bytes.Buffer
	if err := s.view.ExecuteTemplate(&body, "report-retention", page); err != nil {
		s.internalError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if _, err := body.WriteTo(w); err != nil {
		return
	}
}

func reportRetentionCutoff(values url.Values) (sql.NullInt64, error) {
	switch values.Get("dates") {
	case "all":
		return sql.NullInt64{}, nil
	case "":
	default:
		return sql.NullInt64{}, errors.New("Choose a valid date scope")
	}
	before, err := time.Parse(time.DateOnly, values.Get("before"))
	if err != nil || before.After(time.Now().UTC()) {
		return sql.NullInt64{}, errors.New("Choose a valid UTC cutoff date no later than today")
	}
	return sql.NullInt64{Int64: before.Unix(), Valid: true}, nil
}

func reportRetentionClient(values url.Values) (int64, error) {
	var clientID int64
	if raw := values.Get("client"); raw != "" {
		var err error
		clientID, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || clientID < 0 {
			return 0, errors.New("Invalid client")
		}
	}
	return clientID, nil
}

func reportRetentionKind(values url.Values) (string, error) {
	kind := values.Get("kind")
	switch kind {
	case "", "completed", "audit":
		return kind, nil
	default:
		return "", errors.New("Choose a valid report type")
	}
}

func (s *server) purgeReports(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	if s.inspections == nil {
		http.NotFound(w, r)
		return
	}
	clientID, err := reportRetentionClient(r.PostForm)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	before, err := reportRetentionCutoff(r.PostForm)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	kind, err := reportRetentionKind(r.PostForm)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	selection := r.PostForm.Get("selection")
	source := s.clientIP(r)
	if decoded, err := hex.DecodeString(selection); err != nil || len(decoded) != 32 ||
		r.PostForm.Get("confirm") != "yes" || source == nil {
		http.Error(w, "Preview and confirm the report selection before purging", http.StatusBadRequest)
		return
	}
	password := []byte(r.PostForm.Get("password"))
	defer clear(password)
	err = s.auth.AuthorizeAdminAction(r.Context(), source.String(), actor, password, r.PostForm.Get("factor"), func(tx *sql.Tx) error {
		return workflow.PurgeReports(r.Context(), tx, actor.ID, clientID, before, kind, selection)
	})
	switch {
	case err == nil:
		params := url.Values{"client": {strconv.FormatInt(clientID, 10)}, "before": {r.PostForm.Get("before")}, "kind": {kind}, "dates": {r.PostForm.Get("dates")}}
		http.Redirect(w, r, "/reports/retention?"+params.Encode(), http.StatusSeeOther)
	case errors.Is(err, auth.ErrCredentials):
		http.Error(w, "The administrator password or fresh authenticator code was invalid", http.StatusUnauthorized)
	case errors.Is(err, auth.ErrRateLimit):
		w.Header().Set("Retry-After", "300")
		http.Error(w, "Too many attempts. Try again in five minutes.", http.StatusTooManyRequests)
	case errors.Is(err, workflow.ErrTransition):
		http.Error(w, "The report selection changed. Preview the counts again before purging.", http.StatusConflict)
	case errors.Is(err, workflow.ErrForbidden):
		http.Error(w, "Access denied", http.StatusForbidden)
	default:
		s.internalError(w, err)
	}
}

func (s *server) saveReportRetentionPolicy(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	if s.inspections == nil {
		http.NotFound(w, r)
		return
	}
	clientID, err := reportRetentionClient(r.PostForm)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var days int
	if raw := r.PostForm.Get("days"); raw != "" {
		days, err = strconv.Atoi(raw)
	}
	if err != nil || days < 0 || days > 3650 || (clientID == 0 && days == 0) {
		http.Error(w, "Enter a retention period from 1 to 3650 days", http.StatusBadRequest)
		return
	}
	err = s.inspections.SaveReportRetentionPolicy(r.Context(), actor.ID, clientID, days)
	switch {
	case err == nil:
		http.Redirect(w, r, "/reports/retention?client="+strconv.FormatInt(clientID, 10), http.StatusSeeOther)
	case errors.Is(err, workflow.ErrForbidden):
		http.Error(w, "Access denied", http.StatusForbidden)
	case errors.Is(err, workflow.ErrTransition):
		http.NotFound(w, r)
	default:
		s.internalError(w, err)
	}
}
