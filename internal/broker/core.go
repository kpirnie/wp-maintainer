// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/managedfiles"
	"github.com/kpirnie/wp-maintainer/internal/wpversion"
)

const corePreparationRoute = "/v1/files/core-preparation"
const corePackageRoute = "/v1/files/core-package"

// ErrUpdatePackagesChanged indicates that a broker registration no longer matches the pinned package request.
var ErrUpdatePackagesChanged = errors.New("registered packages differ from the pinned update request")

// ErrUpdateArchiveMissing indicates that an archive is missing from the broker host.
var ErrUpdateArchiveMissing = errors.New("registered update archive is missing from the broker host")

// ErrUpdateArchiveChecksum indicates that preparation rejected an archive that did not match its pinned checksum.
var ErrUpdateArchiveChecksum = errors.New("update archive does not match its pinned checksum")

// ErrUpdateArchiveRelease indicates that a package header did not match the pinned release.
var ErrUpdateArchiveRelease = errors.New("update archive version or entry does not match the pinned release")

// ErrUpdateTargetMissing indicates that the prepared checkout lacks the pinned component entry.
var ErrUpdateTargetMissing = errors.New("update target is missing from the prepared checkout")

func packagePreparationError(err error) error {
	switch err {
	case responseStatusError(http.StatusGone):
		return ErrUpdateArchiveMissing
	case responseStatusError(http.StatusConflict):
		return ErrUpdatePackagesChanged
	case responseStatusError(http.StatusUnprocessableEntity):
		return ErrUpdateArchiveChecksum
	case responseStatusError(http.StatusPreconditionFailed):
		return ErrUpdateArchiveRelease
	case responseStatusError(http.StatusFailedDependency):
		return ErrUpdateTargetMissing
	default:
		return err
	}
}

// CoreRelease identifies the broker's current pinned package without exposing a host path.
type CoreRelease struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

type corePreparationRequest struct {
	scannerRequest
	Release *CoreRelease `json:"release,omitempty"`
}

// CorePackageInfo returns the package metadata used to pin an update request.
func (c *Client) CorePackageInfo(ctx context.Context, siteID int64, path string) (CoreRelease, error) {
	var result CoreRelease
	err := c.call(ctx, corePackageRoute, request{SiteID: siteID, Path: path}, &result)
	return result, err
}

func registeredCoreRelease(site Site) CoreRelease {
	if site.Core == nil || validateCorePackage(*site.Core) != nil {
		return CoreRelease{}
	}
	return CoreRelease{Version: site.Core.Version, SHA256: strings.ToLower(site.Core.SHA256)}
}

var coreRelease = regexp.MustCompile("^[0-9][0-9A-Za-z.+_-]{0,63}$")

// CorePackage pins the host-managed archive and version allowed for a site.
type CorePackage struct {
	Path    string `json:"path"`
	SHA256  string `json:"sha256"`
	Version string `json:"version"`
}

// CorePreparation is the saved artifact and the package release it contains.
type CorePreparation struct {
	SyncPreview
	Key     string `json:"key"`
	Version string `json:"version"`
}

func validateCorePackage(pkg CorePackage) error {
	if !filepath.IsAbs(pkg.Path) || filepath.Clean(pkg.Path) != pkg.Path ||
		len(pkg.SHA256) != 64 || !validObjectID(pkg.SHA256) || !coreRelease.MatchString(pkg.Version) {
		return errors.New("core package requires a canonical archive path, SHA-256 and release version")
	}
	if err := safeDirectory(filepath.Dir(pkg.Path)); err != nil {
		return err
	}
	info, err := os.Lstat(pkg.Path)
	if errors.Is(err, os.ErrNotExist) {
		return managedfiles.ErrUpdateArchiveMissing
	}
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("core package archive must be a regular file")
	}
	return nil
}

func (e Engine) prepareCore(ctx context.Context, site Site, input scannerRequest) (CorePreparation, error) {
	if site.Core == nil {
		return CorePreparation{}, errors.New("core package is not registered")
	}
	if err := safeArtifactRoot(e.SyncArtifacts); err != nil {
		return CorePreparation{}, err
	}
	base := input.Base
	if input.Commit != "" {
		base = input.Commit
	}
	hash := sha256.Sum256([]byte("core:" + input.Key + ":" + base + ":" + site.Core.Version + ":" + strings.ToLower(site.Core.SHA256)))
	key := hex.EncodeToString(hash[:24])
	const filename = "core.bundle"

	verified, err := readNamedSyncArtifact(e.SyncArtifacts, input.Key, site.ID, input.Base, "staging.bundle")
	if err != nil {
		return CorePreparation{}, err
	}
	if verified.Commit != input.Commit {
		return CorePreparation{}, errors.New("core preparation does not match the saved staging receipt")
	}
	saved, err := readNamedSyncArtifact(e.SyncArtifacts, key, site.ID, base, filename)
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		return CorePreparation{SyncPreview: saved, Key: key, Version: site.Core.Version}, err
	}
	if err := validateCorePackage(*site.Core); err != nil {
		return CorePreparation{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 85*time.Second)
	defer cancel()
	checkout, err := e.checkoutPreparedStaging(ctx, site, input, true)
	if err != nil {
		return CorePreparation{}, err
	}
	defer os.RemoveAll(checkout)
	git := func(args ...string) ([]byte, error) {
		result, err := e.runGitIn(ctx, site.Host, checkout, args...)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", args[0], err)
		}
		return result, nil
	}
	var previousVersion string
	if header, err := git("show", base+":wp-includes/version.php"); err == nil {
		previousVersion = wpversion.Parse(header[:min(len(header), 8192)])
	}
	changes, err := managedfiles.ApplyCorePackage(ctx, site.Core.Path, site.Core.SHA256, site.Core.Version,
		checkout, e.SyncArtifacts, managedfiles.Budget{Entries: 100000, Bytes: 2 << 30})
	if err != nil {
		return CorePreparation{}, err
	}
	preview := SyncPreview{Base: base, PreviousCoreVersion: previousVersion}
	if len(changes) == 0 {
		saved, err = saveNamedSyncArtifact(e.SyncArtifacts, checkout, key, site.ID, preview, "", filename)
		return CorePreparation{SyncPreview: saved, Key: key, Version: site.Core.Version}, err
	}
	if _, err := git("add", "--force", "--all", "--", "."); err != nil {
		return CorePreparation{}, err
	}
	paths, err := git("diff", "--cached", "--name-only", "--no-renames", "-z", base, "--")
	if err != nil {
		return CorePreparation{}, err
	}
	planned := make(map[string]bool, len(changes))
	for _, change := range changes {
		if (change.Before != nil && !change.Before.Directory) || (change.After != nil && !change.After.Directory) {
			planned[change.Path] = true
		}
	}
	for name := range strings.SplitSeq(string(paths), "\x00") {
		if name == "" {
			continue
		}
		if !planned[name] {
			return CorePreparation{}, errors.New("core preparation would commit an unexpected path")
		}
		preview.Changed++
	}
	var bundle string
	if preview.Changed > 0 {
		if _, err := git("commit", "--quiet", "--no-gpg-sign", "--author=WP Maintainer <maintainer@localhost>",
			"-m", "Update WordPress core to "+site.Core.Version); err != nil {
			return CorePreparation{}, err
		}
		head, err := git("rev-parse", "--verify", "HEAD")
		if err != nil {
			return CorePreparation{}, err
		}
		preview.Commit = strings.TrimSpace(string(head))
		if !validObjectID(preview.Commit) {
			return CorePreparation{}, errors.New("invalid WordPress core update commit")
		}
		const ref = "refs/heads/wp-maintainer-core"
		if _, err := git("update-ref", ref, preview.Commit); err != nil {
			return CorePreparation{}, err
		}
		if _, err := git("bundle", "create", "/scratch/.git/core.bundle", ref, "^"+base); err != nil {
			return CorePreparation{}, err
		}
		bundle = filepath.Join(checkout, ".git", filename)
	}
	saved, err = saveNamedSyncArtifact(e.SyncArtifacts, checkout, key, site.ID, preview, bundle, filename)
	return CorePreparation{SyncPreview: saved, Key: key, Version: site.Core.Version}, err
}

// PrepareCore applies the broker's registered core package to a saved staging bundle.
func (c *Client) PrepareCore(ctx context.Context, siteID int64, path, base, commit, key string, release CoreRelease) (CorePreparation, error) {
	var result CorePreparation
	err := c.call(ctx, corePreparationRoute, corePreparationRequest{
		scannerRequest: scannerRequest{request: request{SiteID: siteID, Path: path}, Base: base, Commit: commit, Key: key}, Release: &release,
	}, &result)
	return result, packagePreparationError(err)
}
