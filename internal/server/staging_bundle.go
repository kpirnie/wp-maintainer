// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package server

import (
	"database/sql"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/workflow"
)

func (s *server) stagingBundleDownload(w http.ResponseWriter, r *http.Request) {
	s.downloadBundle(w, r, false)
}

func (s *server) updatesBundleDownload(w http.ResponseWriter, r *http.Request) {
	s.downloadBundle(w, r, true)
}

func (s *server) downloadBundle(w http.ResponseWriter, r *http.Request, updates bool) {
	actor, site, ok := s.requireSiteManager(w, r)
	if !ok {
		return
	}
	runID, err := strconv.ParseInt(r.PathValue("run"), 10, 64)
	if err != nil || runID <= 0 || s.inspections == nil || s.broker == nil {
		http.NotFound(w, r)
		return
	}
	lookup := s.inspections.StagingBundleForRun
	filename := "staging-sync.bundle"
	if updates {
		lookup = s.inspections.AssembledBundleForRun
		filename = "staging-updates.bundle"
	}
	bundle, err := lookup(r.Context(), actor.ID, site.ID, runID)
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, workflow.ErrForbidden) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(110 * time.Second)); err != nil {
		s.internalError(w, err)
		return
	}
	body, size, err := s.broker.OpenStagingBundle(r.Context(), site.ID, bundle.Workspace, bundle.Base, bundle.Commit, bundle.Key, updates)
	if err != nil {
		http.Error(w, "Prepared bundle is unavailable", http.StatusBadGateway)
		return
	}
	defer body.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	if _, err := io.CopyN(w, body, size); err != nil {
		log.Printf("download prepared bundle for site %d: %v", site.ID, err)
	}
}
