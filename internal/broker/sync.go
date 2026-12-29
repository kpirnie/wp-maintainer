// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/managedfiles"
)

const syncPreviewRoute = "/v1/files/sync-preview"
const syncReadyRoute = "/v1/files/sync-ready"
const syncGitReadinessHeader = "X-WP-Maintainer-Git-Readiness"
const syncDatabaseReadinessHeader = "X-WP-Maintainer-Database-Readiness"

var syncKey = regexp.MustCompile("^[a-f0-9]{48}$")

// SyncReadiness describes the broker's production sync and review publishing registration.
type SyncReadiness struct {
	ReviewPrefix         string `json:"review_prefix,omitempty"`
	DatabaseCutoverReady *bool  `json:"database_cutover_ready,omitempty"`
	GitImageReady        *bool  `json:"git_image_ready,omitempty"`
	Ready                bool   `json:"ready"`
}

// SyncReadiness reads production sync readiness and the enabled review prefix together.
func (c *Client) SyncReadiness(ctx context.Context, siteID int64, path string) (SyncReadiness, error) {
	var result SyncReadiness
	err := c.call(ctx, syncReadyRoute, request{SiteID: siteID, Path: path}, &result)
	return result, err
}

type syncPreviewRequest struct {
	request
	Base string `json:"base"`
	Key  string `json:"key,omitempty"`
}

// SyncPreview describes a verified production sync preview from a pinned Git base.
type SyncPreview struct {
	VerifiedHead              string            `json:"verified_head,omitempty"`
	Base                      string            `json:"base"`
	Changed                   int               `json:"changed"`
	Commit                    string            `json:"commit,omitempty"`
	PreviousCoreVersion       string            `json:"previous_core_version,omitempty"`
	PreviousComponentVersions map[string]string `json:"previous_component_versions,omitempty"`
	ComponentChanges          map[string]int    `json:"component_changes,omitempty"`
}

func (e Engine) previewSync(ctx context.Context, site Site, base, key string) (SyncPreview, error) {
	if !validObjectID(base) || strings.Trim(base, "0") == "" || site.Source == "" {
		return SyncPreview{}, errors.New("production sync requires a base commit and a registered snapshot")
	}
	parent := filepath.Dir(site.Host)
	if key != "" {
		if !syncKey.MatchString(key) {
			return SyncPreview{}, errors.New("invalid production sync artifact key")
		}
		if err := safeArtifactRoot(e.SyncArtifacts); err != nil {
			return SyncPreview{}, err
		}
		parent = e.SyncArtifacts
		saved, err := readSyncArtifact(parent, key, site.ID, base)
		if err == nil || !errors.Is(err, os.ErrNotExist) {
			return saved, err
		}
	}
	if err := safeDirectory(site.Source); err != nil {
		return SyncPreview{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 85*time.Second)
	defer cancel()
	tree, err := e.runGit(ctx, site.Host, "ls-tree", "-rlz", base)
	if err != nil {
		return SyncPreview{}, err
	}
	if err := checkSyncTree(tree); err != nil {
		return SyncPreview{}, err
	}
	// The scratch mount must sit under protected ancestors. /tmp itself is writable by other users.
	// Use the same operator-owned location as the checkout without entering that checkout.
	root, err := os.MkdirTemp(parent, ".wpm-sync-")
	if err != nil {
		return SyncPreview{}, err
	}
	defer os.RemoveAll(root)
	checkout := filepath.Join(root, "checkout")
	if err := os.Mkdir(checkout, 0700); err != nil {
		return SyncPreview{}, err
	}
	git := func(args ...string) ([]byte, error) {
		result, err := e.runGitIn(ctx, site.Host, checkout, args...)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", args[0], err)
		}
		return result, nil
	}

	format := "sha1"
	if len(base) == 64 {
		format = "sha256"
	}
	if _, err := git("init", "--quiet", "--template=", "--object-format="+format); err != nil {
		return SyncPreview{}, err
	}
	if _, err := git("fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "--depth=1", "/workspace", base); err != nil {
		return SyncPreview{}, err
	}
	if _, err := git("checkout", "--quiet", "--detach", base); err != nil {
		return SyncPreview{}, err
	}
	budget := managedfiles.Budget{Entries: 100000, Bytes: 2 << 30}
	candidate, err := managedfiles.BuildCandidate(ctx, site.Source, root, budget)
	if err != nil {
		return SyncPreview{}, err
	}
	changes, err := managedfiles.ApplyCandidate(ctx, candidate, checkout, budget)
	if err != nil {
		return SyncPreview{}, err
	}
	preview := SyncPreview{Base: base}
	if len(changes) == 0 {
		return saveSyncArtifact(parent, root, key, site.ID, preview, "")
	}

	if _, err := git("add", "--force", "--all", "--", "."); err != nil {
		return SyncPreview{}, err
	}
	// Directory-only changes have no Git representation. Inspect the actual staged file set.
	paths, err := git("diff", "--cached", "--name-only", "--no-renames", "-z", base, "--")
	if err != nil {
		return SyncPreview{}, err
	}
	for name := range strings.SplitSeq(string(paths), "\x00") {
		if name == "" {
			continue
		}
		if !managedfiles.Managed(name) {
			return SyncPreview{}, errors.New("production sync would change an unmanaged path")
		}
		preview.Changed++
	}
	if preview.Changed == 0 {
		return saveSyncArtifact(parent, root, key, site.ID, preview, "")
	}
	if _, err := git("commit", "--quiet", "--no-gpg-sign", "--author=WP Maintainer <maintainer@localhost>",
		"-m", "Synchronize managed production files"); err != nil {
		return SyncPreview{}, err
	}
	if key == "" {
		return preview, nil
	}
	head, err := git("rev-parse", "--verify", "HEAD")
	if err != nil {
		return SyncPreview{}, err
	}
	preview.Commit = strings.TrimSpace(string(head))
	if !validObjectID(preview.Commit) {
		return SyncPreview{}, errors.New("invalid production sync commit")
	}
	const ref = "refs/heads/wp-maintainer-production"
	if _, err := git("update-ref", ref, preview.Commit); err != nil {
		return SyncPreview{}, err
	}
	if _, err := git("bundle", "create", "/scratch/.git/production.bundle", ref, "^"+base); err != nil {
		return SyncPreview{}, err
	}
	return saveSyncArtifact(parent, root, key, site.ID, preview, filepath.Join(checkout, ".git", "production.bundle"))
}

func checkSyncTree(tree []byte) error {
	remaining := int64(2 << 30)
	for record := range strings.SplitSeq(string(tree), "\x00") {
		if record == "" {
			continue
		}
		header, _, ok := strings.Cut(record, "\t")
		parts := strings.Fields(header)
		if !ok || len(parts) != 4 || parts[1] != "blob" {
			return errors.New("production sync base contains an unsupported Git entry")
		}
		size, err := strconv.ParseInt(parts[3], 10, 64)
		if err != nil || size < 0 || size > remaining {
			return errors.New("production sync base exceeds its checkout size limit")
		}
		remaining -= size
	}
	return nil
}

// PreviewSync builds and checks a production sync commit in a disposable checkout.
func (c *Client) PreviewSync(ctx context.Context, siteID int64, path, base string) (SyncPreview, error) {
	var result SyncPreview
	err := c.call(ctx, syncPreviewRoute, syncPreviewRequest{request: request{SiteID: siteID, Path: path}, Base: base}, &result)
	return result, err
}

// PrepareSync saves a verified commit bundle under a stable, private artifact key.
func (c *Client) PrepareSync(ctx context.Context, siteID int64, path, base, key string) (SyncPreview, error) {
	if !syncKey.MatchString(key) {
		return SyncPreview{}, errors.New("invalid production sync artifact key")
	}
	var result SyncPreview
	err := c.call(ctx, syncPreviewRoute, syncPreviewRequest{request: request{SiteID: siteID, Path: path}, Base: base, Key: key}, &result)
	return result, err
}
