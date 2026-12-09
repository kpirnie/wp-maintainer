// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package server

import (
	"crypto/rand"
	"errors"
	"net/http"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/auth"
)

func (s *server) setupAllowed(r *http.Request) bool {
	return s.proxyIP == nil && peerIP(r.RemoteAddr).IsLoopback()
}

func (s *server) setup(w http.ResponseWriter, r *http.Request) {
	if !s.setupAllowed(r) {
		http.NotFound(w, r)
		return
	}
	password := []byte(r.PostForm.Get("password"))
	defer clear(password)
	if len(password) < 12 || len(password) > 1024 {
		s.render(w, r, http.StatusBadRequest, accountPage{Setup: true, Message: "Use a password between 12 and 1024 bytes."})
		return
	}
	enrollment, err := s.auth.Bootstrap(r.Context(), "admin", password)
	switch {
	case errors.Is(err, auth.ErrBootstrapped):
		http.Redirect(w, r, "/", http.StatusSeeOther)
	case errors.Is(err, auth.ErrRateLimit):
		http.Error(w, "Setup is busy. Try again shortly.", http.StatusTooManyRequests)
	case err != nil:
		s.internalError(w, err)
	default:
		s.setCookie(w, s.csrfCookie, rand.Text(), time.Time{}, 0)
		s.render(w, r, http.StatusOK, accountPage{Enrollment: &enrollment})
	}
}
