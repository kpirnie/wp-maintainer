// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package managedfiles

import (
	"io/fs"
	"path"
	"strings"
)

// Standard WordPress root files are listed individually to keep installation
// configuration, local additions, and root-level uploads outside the scope.
var coreFiles = [...]string{
	"index.php", "license.txt", "readme.html", "wp-activate.php", "wp-blog-header.php",
	"wp-comments-post.php", "wp-config-sample.php", "wp-cron.php", "wp-links-opml.php",
	"wp-load.php", "wp-login.php", "wp-mail.php", "wp-settings.php", "wp-signup.php",
	"wp-trackback.php", "xmlrpc.php",
}
var managedTrees = [...]string{"wp-admin", "wp-includes", "wp-content/plugins", "wp-content/themes"}

// Managed reports whether a portable relative path is eligible for source synchronization.
func Managed(name string) bool {
	if name == "." || !fs.ValidPath(name) || strings.ContainsAny(name, "\\:\x00") {
		return false
	}
	for _, file := range coreFiles {
		if name == file {
			return true
		}
	}
	for _, tree := range managedTrees {
		if name == tree {
			return true
		}
		if rest, found := strings.CutPrefix(name, tree+"/"); found {
			for component := range strings.SplitSeq(rest, "/") {
				if excluded(component) {
					return false
				}
			}
			return true
		}
	}
	return false
}

func coreManaged(name string) bool {
	return Managed(name) && !strings.HasPrefix(name, "wp-content/")
}

func excluded(component string) bool {
	name := strings.ToLower(component)
	return name == ".git" || name == ".env" || strings.HasPrefix(name, ".env.") ||
		name == "wp-config.php" || name == "wordfence-waf.php" ||
		path.Ext(name) == ".log" || path.Ext(name) == ".sql" || strings.HasSuffix(name, ".sql.gz")
}
