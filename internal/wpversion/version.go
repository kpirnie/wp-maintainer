// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package wpversion

import "regexp"

var coreVersion = regexp.MustCompile(`(?m)^[\t ]*\$wp_version[\t ]*=[\t ]*['"]([0-9][0-9A-Za-z.+_-]{0,63})['"][\t ]*;`)

// Parse reads a literal core version declaration from a bounded PHP header.
func Parse(header []byte) string {
	match := coreVersion.FindSubmatch(header)
	if match == nil {
		return ""
	}
	return string(match[1])
}
