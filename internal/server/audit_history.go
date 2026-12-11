// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package server

import (
	"bytes"
	_ "embed"
	"net/http"
	"strconv"
	"strings"

	"github.com/kpirnie/wp-maintainer/internal/auth"
)

//go:embed audit_history.html
var auditHistoryHTML string

type auditHistoryPage struct {
	Records []auth.AuditEvent
	Before  int64
	Action  string
}

func (s *server) auditHistory(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	var before int64
	if raw := r.URL.Query().Get("before"); raw != "" {
		var err error
		before, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || before <= 0 {
			http.NotFound(w, r)
			return
		}
	}
	const pageSize = 50
	action := strings.TrimSpace(r.URL.Query().Get("action"))
	if len(action) > 64 {
		http.Error(w, "Enter an audit action with at most 64 characters", http.StatusBadRequest)
		return
	}
	records, err := s.auth.AuditHistory(r.Context(), actor.ID, before, action, pageSize+1)
	if err != nil {
		s.adminError(w, err)
		return
	}
	page := auditHistoryPage{Records: records, Action: action}
	if len(records) > pageSize {
		page.Records = records[:pageSize]
		page.Before = page.Records[pageSize-1].ID
	}
	var body bytes.Buffer
	if err := s.view.ExecuteTemplate(&body, "audit-history", page); err != nil {
		s.internalError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = body.WriteTo(w)
}
