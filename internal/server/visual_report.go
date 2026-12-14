// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package server

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/visualregressor"
	"github.com/kpirnie/wp-maintainer/internal/workflow"
)

func (s *server) visualReport(w http.ResponseWriter, r *http.Request) {
	actor, site, ok := s.requireSiteManager(w, r)
	if !ok {
		return
	}
	runID, err := strconv.ParseInt(r.PathValue("run"), 10, 64)
	if err != nil || runID <= 0 || s.visual == nil || s.inspections == nil {
		http.NotFound(w, r)
		return
	}
	projectID, remoteID, err := s.inspections.VisualReportReceipt(r.Context(), actor.ID, site.ID, runID, s.visual.Endpoint())
	if !s.visualReportAccess(w, r, err) {
		return
	}
	select {
	case s.visualReportSlots <- struct{}{}:
		defer func() { <-s.visualReportSlots }()
	default:
		http.Error(w, "Visual report downloads are busy. Try again shortly.", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	progress, err := s.visual.Status(ctx, remoteID)
	if err != nil {
		visualReportProviderError(w, err)
		return
	}
	if progress.ProjectID != projectID || progress.Status != "complete" {
		http.NotFound(w, r)
		return
	}
	var body bytes.Buffer
	if err := s.visual.DownloadReport(ctx, remoteID, &body); err != nil {
		visualReportProviderError(w, err)
		return
	}
	// Scope can change while the provider is sending the file.
	if _, _, err := s.inspections.VisualReportReceipt(r.Context(), actor.ID, site.ID, runID, s.visual.Endpoint()); !s.visualReportAccess(w, r, err) {
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", `attachment; filename="visual-check.pdf"`)
	w.Header().Set("Content-Length", strconv.Itoa(body.Len()))
	_, _ = body.WriteTo(w)
}

func (s *server) visualReportAccess(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, workflow.ErrForbidden), errors.Is(err, sql.ErrNoRows), errors.Is(err, workflow.ErrTransition):
		http.NotFound(w, r)
	default:
		s.internalError(w, err)
	}
	return false
}

func visualReportProviderError(w http.ResponseWriter, err error) {
	var providerErr *visualregressor.HTTPError
	if errors.As(err, &providerErr) && (providerErr.Status == http.StatusNotFound ||
		providerErr.Status == http.StatusForbidden || providerErr.Status == http.StatusPaymentRequired) {
		http.Error(w, "This PDF is unavailable from Visual Regressor", http.StatusNotFound)
		return
	}
	http.Error(w, "Could not retrieve the Visual Regressor PDF", http.StatusBadGateway)
}
