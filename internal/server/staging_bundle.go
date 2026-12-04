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
	actor, site, ok := s.requireSiteManager(w, r)
	if !ok {
		return
	}
	runID, err := strconv.ParseInt(r.PathValue("run"), 10, 64)
	if err != nil || runID <= 0 || s.inspections == nil || s.broker == nil {
		http.NotFound(w, r)
		return
	}
	bundle, err := s.inspections.StagingBundleForRun(r.Context(), actor.ID, site.ID, runID)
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
	body, size, err := s.broker.OpenStagingBundle(r.Context(), site.ID, bundle.Workspace, bundle.Base, bundle.Commit, bundle.Key)
	if err != nil {
		http.Error(w, "Staging bundle is unavailable", http.StatusBadGateway)
		return
	}
	defer body.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="staging-sync.bundle"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	if _, err := io.CopyN(w, body, size); err != nil {
		log.Printf("download staging bundle for site %d: %v", site.ID, err)
	}
}
