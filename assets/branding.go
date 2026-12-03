// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package assets

import "embed"

// Branding contains the approved logo and favicon.
//
//go:embed logo.png icon.png
var Branding embed.FS
