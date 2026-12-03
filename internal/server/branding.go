// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package server

import (
	_ "embed"
	"net/http"

	"github.com/kpirnie/wp-maintainer/assets"
)

//go:embed theme.css
var themeCSS string

func serveTheme(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	_, _ = w.Write([]byte(themeCSS))
}

func brandingHandler() http.Handler {
	return http.StripPrefix("/assets/", http.FileServerFS(assets.Branding))
}

//go:embed dialogs.js
var dialogsJS string

func serveDialogs(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	_, _ = w.Write([]byte(dialogsJS))
}
