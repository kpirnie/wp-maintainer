// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package wpversion

import (
	"bytes"
	"regexp"
	"strings"
	"unicode"
)

var coreVersion = regexp.MustCompile(`(?m)^[\t ]*\$wp_version[\t ]*=[\t ]*['"]([0-9][0-9A-Za-z.+_-]{0,63})['"][\t ]*;`)

// Parse reads a literal core version declaration from a bounded PHP header.
func Parse(header []byte) string {
	match := coreVersion.FindSubmatch(header)
	if match == nil {
		return ""
	}
	return string(match[1])
}

// Header returns a bounded plugin or theme header field.
func Header(data []byte, field string) string {
	for line := range strings.SplitSeq(string(bytes.ReplaceAll(data, []byte("\r"), []byte("\n"))), "\n") {
		line = strings.TrimLeft(line, " \t")
		if strings.HasPrefix(line, "<?php") {
			line = strings.TrimPrefix(line, "<?php")
		}
		line = strings.TrimLeft(line, " \t/*#@")
		key, value, ok := strings.Cut(line, ":")
		if !ok || !strings.EqualFold(key, field) {
			continue
		}
		if end := strings.Index(value, "*/"); end >= 0 {
			value = value[:end]
		}
		if end := strings.Index(value, "?>"); end >= 0 {
			value = value[:end]
		}
		value = strings.TrimSpace(value)
		if value == "" || len(value) > 256 || strings.ContainsFunc(value, unicode.IsControl) {
			return ""
		}
		return value
	}
	return ""
}
