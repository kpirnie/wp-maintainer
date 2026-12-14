// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/kpirnie/wp-maintainer/internal/inventory"
)

func (s *server) siteRunStatus(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAccount(w, r)
	if !ok {
		return
	}
	siteID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || siteID <= 0 || s.inspections == nil {
		http.NotFound(w, r)
		return
	}
	status, err := s.inspections.SiteRunStatus(r.Context(), actor.ID, siteID)
	if errors.Is(err, inventory.ErrForbidden) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(status)
}
