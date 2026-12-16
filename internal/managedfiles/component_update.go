// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package managedfiles

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/kpirnie/wp-maintainer/internal/wpversion"
)

// ComponentPackage pins a directory-based plugin or theme release.
type ComponentPackage struct {
	Kind, Slug, Entry, Version, SHA256 string
}

// ErrUpdateTargetMissing indicates that the checkout lacks the registered component entry.
var ErrUpdateTargetMissing = errors.New("component is not installed at the expected path")

var componentSlug = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$")
var pluginEntry = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}[.]php$")

// ApplyComponentPackage updates only the specified installed plugin or theme in a disposable checkout.
func ApplyComponentPackage(ctx context.Context, archive string, pkg ComponentPackage, checkout, scratch string, budget Budget) ([]Change, string, error) {
	want, err := hex.DecodeString(pkg.SHA256)
	if err != nil || len(want) != sha256.Size || pkg.Version == "" || !componentSlug.MatchString(pkg.Slug) {
		return nil, "", errors.New("component package requires a slug, SHA-256 checksum, and expected version")
	}
	var directory, title, file string
	switch pkg.Kind {
	case "plugin":
		if !pluginEntry.MatchString(pkg.Entry) {
			return nil, "", errors.New("plugin package requires its main PHP filename")
		}
		directory, title, file = "plugins", "Plugin Name", pkg.Entry
	case "theme":
		if pkg.Entry != "" && pkg.Entry != "style.css" {
			return nil, "", errors.New("theme package must use style.css")
		}
		directory, title, file = "themes", "Theme Name", "style.css"
	default:
		return nil, "", errors.New("component package must be a plugin or theme")
	}
	if budget.Entries < 1 || budget.Entries > 500000 || budget.Bytes < 1 {
		return nil, "", errors.New("invalid WordPress package budget")
	}
	scratch, err = cleanRoot(scratch)
	if err != nil {
		return nil, "", err
	}
	checkout, err = cleanRoot(checkout)
	if err != nil {
		return nil, "", err
	}
	if scratch == checkout || strings.HasPrefix(scratch, checkout+string(filepath.Separator)) {
		return nil, "", errors.New("package scratch must be outside the checkout")
	}
	scope := path.Join("wp-content", directory, pkg.Slug)
	installed, err := cleanRoot(filepath.Join(checkout, filepath.FromSlash(scope)))
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", ErrUpdateTargetMissing
	}
	if err != nil {
		return nil, "", err
	}
	current, err := readComponentHeader(installed, file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, "", err
	}
	if err != nil || wpversion.Header(current, title) == "" {
		return nil, "", ErrUpdateTargetMissing
	}

	work, err := os.MkdirTemp(scratch, "wpm-component-")
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(work)
	zipPath := filepath.Join(work, "component.zip")
	if err := copyUpdateArchive(ctx, archive, zipPath, pkg.SHA256); err != nil {
		return nil, "", err
	}
	candidate := filepath.Join(work, "candidate")
	if err := os.Mkdir(candidate, 0700); err != nil {
		return nil, "", err
	}
	if err := extractPackage(ctx, zipPath, candidate, pkg.Slug, scope, budget, Managed); err != nil {
		return nil, "", err
	}
	header, err := readComponentHeader(filepath.Join(candidate, filepath.FromSlash(scope)), file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, "", err
	}
	if err != nil || wpversion.Header(header, title) == "" || wpversion.Header(header, "Version") != pkg.Version {
		return nil, "", ErrUpdateArchiveRelease
	}
	changes, err := applyCandidate(ctx, candidate, checkout, budget, scope)
	return changes, wpversion.Header(current, "Version"), err
}

func readComponentHeader(directory, filename string) ([]byte, error) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file, err := root.OpenFile(filename, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("component header must be a regular file")
	}
	return io.ReadAll(io.LimitReader(file, 8192))
}
