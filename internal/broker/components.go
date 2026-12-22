// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/managedfiles"
)

const packageInventoryRoute = "/v1/files/package-inventory"
const componentPackageRoute = "/v1/files/component-packages"
const componentPreparationRoute = "/v1/files/component-preparation"

var componentSlug = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$")
var componentVersion = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9.+_-]{0,63}$")
var componentEntry = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}[.]php$")

// ComponentRelease is the metadata that pins a registered plugin or theme without its host path.
type ComponentRelease struct {
	Kind    string `json:"kind"`
	Slug    string `json:"slug"`
	Entry   string `json:"entry,omitempty"`
	SHA256  string `json:"sha256"`
	Version string `json:"version"`
}

// ComponentArchive registers one host-owned package with the broker.
type ComponentArchive struct {
	ComponentRelease
	Path string `json:"path"`
}

// UpdateLayer identifies a saved update bundle in a chain starting at the staging receipt.
type UpdateLayer struct {
	Kind   string `json:"kind"`
	Key    string `json:"key"`
	Commit string `json:"commit"`
}

type componentPackageRequest struct {
	request
	Kind string `json:"kind"`
}

type componentPreparationRequest struct {
	scannerRequest
	Kind     string             `json:"kind"`
	Layers   []UpdateLayer      `json:"layers,omitempty"`
	Releases []ComponentRelease `json:"releases"`
}

// ComponentPreparation is a saved update bundle based on the preceding prepared commit.
type ComponentPreparation struct {
	SyncPreview
	Key string `json:"key"`
}

func componentKind(kind string) bool { return kind == "plugin" || kind == "theme" }

func validateComponentArchives(site Site) error {
	if len(site.Components) > 16 {
		return errors.New("register at most sixteen component packages per site")
	}
	seen := make(map[string]bool)
	remaining := int64(256 << 20)
	for _, pkg := range site.Components {
		key := pkg.Kind + ":" + strings.ToLower(pkg.Slug)
		if seen[key] || !componentKind(pkg.Kind) || !componentSlug.MatchString(pkg.Slug) ||
			!componentVersion.MatchString(pkg.Version) || len(pkg.SHA256) != 64 || !validObjectID(pkg.SHA256) ||
			(pkg.Kind == "plugin" && !componentEntry.MatchString(pkg.Entry)) ||
			(pkg.Kind == "theme" && pkg.Entry != "" && pkg.Entry != "style.css") {
			return errors.New("invalid or duplicate component package")
		}
		seen[key] = true
		if !filepath.IsAbs(pkg.Path) || filepath.Clean(pkg.Path) != pkg.Path ||
			overlap(pkg.Path, site.Host) || (site.Source != "" && overlap(pkg.Path, site.Source)) {
			return errors.New("component archive needs a canonical path outside the site workspaces")
		}
		if err := safeDirectory(filepath.Dir(pkg.Path)); err != nil {
			return err
		}
		info, err := os.Lstat(pkg.Path)
		if errors.Is(err, os.ErrNotExist) {
			return managedfiles.ErrUpdateArchiveMissing
		}
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > remaining {
			return errors.New("component archives must be regular files within the combined size limit")
		}
		remaining -= info.Size()
	}
	return nil
}

func componentReleases(site Site, kind string) []ComponentRelease {
	var releases []ComponentRelease
	for _, pkg := range site.Components {
		if pkg.Kind == kind {
			releases = append(releases, pkg.ComponentRelease)
		}
	}
	return releases
}

func matchesComponentReleases(registered, pinned []ComponentRelease) bool {
	if len(pinned) == 0 || len(registered) != len(pinned) {
		return false
	}
	bySlug := make(map[string]ComponentRelease, len(registered))
	for _, release := range registered {
		bySlug[release.Slug] = release
	}
	for _, release := range pinned {
		if expected, ok := bySlug[release.Slug]; !ok || expected != release {
			return false
		}
		delete(bySlug, release.Slug)
	}
	return true
}

func validComponentLayers(kind string, layers []UpdateLayer) bool {
	position := 0
	for _, layer := range layers {
		if !syncKey.MatchString(layer.Key) || (layer.Commit != "" && !validObjectID(layer.Commit)) {
			return false
		}
		switch {
		case layer.Kind == "core" && position == 0:
			position = 1
		case layer.Kind == "theme" && (kind == "plugin" || kind == "scan") && position <= 1:
			position = 2
		case layer.Kind == "plugin" && kind == "scan" && position <= 2:
			position = 3
		default:
			return false
		}
	}
	return true
}

func (e Engine) prepareComponents(ctx context.Context, site Site, input componentPreparationRequest) (ComponentPreparation, error) {
	if err := safeArtifactRoot(e.SyncArtifacts); err != nil {
		return ComponentPreparation{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 85*time.Second)
	defer cancel()
	identity, err := json.Marshal(input)
	if err != nil {
		return ComponentPreparation{}, err
	}
	hash := sha256.Sum256(append([]byte("component:"), identity...))
	key := hex.EncodeToString(hash[:24])
	filename := input.Kind + ".bundle"
	base := input.Base
	if input.Commit != "" {
		base = input.Commit
	}
	for _, layer := range input.Layers {
		if layer.Commit != "" {
			base = layer.Commit
		}
	}
	saved, err := readNamedSyncArtifact(e.SyncArtifacts, key, site.ID, base, filename)
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		return ComponentPreparation{SyncPreview: saved, Key: key}, err
	}
	if err := validateComponentArchives(site); err != nil {
		return ComponentPreparation{}, err
	}
	checkout, err := e.checkoutPreparedStaging(ctx, site, input.scannerRequest, true)
	if err != nil {
		return ComponentPreparation{}, err
	}
	defer os.RemoveAll(checkout)
	git := func(args ...string) ([]byte, error) {
		result, err := e.runGitIn(ctx, site.Host, checkout, args...)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", args[0], err)
		}
		return result, nil
	}
	if err := e.applyUpdateLayers(ctx, site.ID, checkout, input.scannerRequest, input.Layers, git); err != nil {
		return ComponentPreparation{}, err
	}
	planned := make(map[string]string)
	componentChanges := make(map[string]int, len(input.Releases))
	previousVersions := make(map[string]string, len(input.Releases))
	budget := managedfiles.Budget{Entries: 50000, Bytes: 128 << 20}
	for _, pkg := range site.Components {
		if pkg.Kind != input.Kind {
			continue
		}
		componentChanges[pkg.Slug] = 0
		changes, previousVersion, err := managedfiles.ApplyComponentPackage(ctx, pkg.Path, managedfiles.ComponentPackage{
			Kind: pkg.Kind, Slug: pkg.Slug, Entry: pkg.Entry, Version: pkg.Version, SHA256: pkg.SHA256,
		}, checkout, e.SyncArtifacts, budget)
		if err != nil {
			return ComponentPreparation{}, fmt.Errorf("prepare %s %s: %w", pkg.Kind, pkg.Slug, err)
		}
		if previousVersion != "" {
			previousVersions[pkg.Slug] = previousVersion
		}
		for _, change := range changes {
			if (change.Before != nil && !change.Before.Directory) || (change.After != nil && !change.After.Directory) {
				planned[change.Path] = pkg.Slug
			}
		}
	}
	preview, bundle, err := commitComponents(git, checkout, base, input.Kind, planned, componentChanges)
	if err != nil {
		return ComponentPreparation{}, err
	}
	preview.PreviousComponentVersions = previousVersions
	saved, err = saveNamedSyncArtifact(e.SyncArtifacts, checkout, key, site.ID, preview, bundle, filename)
	return ComponentPreparation{SyncPreview: saved, Key: key}, err
}

func (e Engine) applyUpdateLayers(ctx context.Context, siteID int64, checkout string, staging scannerRequest,
	layers []UpdateLayer, git func(...string) ([]byte, error)) error {
	parent := staging.Base
	if staging.Commit != "" {
		parent = staging.Commit
	}
	for _, layer := range layers {
		if err := ctx.Err(); err != nil {
			return err
		}
		filename := layer.Kind + ".bundle"
		saved, err := readNamedSyncArtifact(e.SyncArtifacts, layer.Key, siteID, parent, filename)
		if err != nil {
			return err
		}
		if saved.Commit != layer.Commit {
			return errors.New("component input does not match its saved update receipt")
		}
		if saved.Changed == 0 {
			continue
		}
		if err := copyStagingBundle(filepath.Join(e.SyncArtifacts, layer.Key, filename), filepath.Join(checkout, ".git", filename)); err != nil {
			return err
		}
		if _, err := git("fetch", "--quiet", "--no-tags", "/scratch/.git/"+filename, "refs/heads/wp-maintainer-"+layer.Kind); err != nil {
			return err
		}
		parents, err := git("rev-list", "--parents", "-n", "1", "FETCH_HEAD")
		if err != nil || strings.TrimSpace(string(parents)) != layer.Commit+" "+parent {
			return errors.New("component input has an unexpected commit or parent")
		}
		tree, err := git("ls-tree", "-rlz", layer.Commit)
		if err != nil {
			return err
		}
		if err := checkSyncTree(tree); err != nil {
			return err
		}
		if _, err := git("checkout", "--quiet", "--detach", layer.Commit); err != nil {
			return err
		}
		parent = layer.Commit
	}
	return nil
}

func commitComponents(git func(...string) ([]byte, error), checkout, base, kind string, planned map[string]string, componentChanges map[string]int) (SyncPreview, string, error) {
	preview := SyncPreview{Base: base, ComponentChanges: componentChanges}
	if len(planned) == 0 {
		return preview, "", nil
	}
	if _, err := git("add", "--force", "--all", "--", "."); err != nil {
		return SyncPreview{}, "", err
	}
	paths, err := git("diff", "--cached", "--name-only", "--no-renames", "-z", base, "--")
	if err != nil {
		return SyncPreview{}, "", err
	}
	for name := range strings.SplitSeq(string(paths), "\x00") {
		if name == "" {
			continue
		}
		slug, ok := planned[name]
		if !ok {
			return SyncPreview{}, "", errors.New("component update would change an unplanned path")
		}
		preview.ComponentChanges[slug]++
		preview.Changed++
	}
	if preview.Changed == 0 {
		return preview, "", nil
	}
	if _, err := git("commit", "--quiet", "--no-gpg-sign", "--author=WP Maintainer <maintainer@localhost>",
		"-m", "Update pinned WordPress "+kind+" packages"); err != nil {
		return SyncPreview{}, "", err
	}
	head, err := git("rev-parse", "--verify", "HEAD")
	if err != nil {
		return SyncPreview{}, "", err
	}
	preview.Commit = strings.TrimSpace(string(head))
	if !validObjectID(preview.Commit) {
		return SyncPreview{}, "", errors.New("invalid component update commit")
	}
	ref := "refs/heads/wp-maintainer-" + kind
	if _, err := git("update-ref", ref, preview.Commit); err != nil {
		return SyncPreview{}, "", err
	}
	filename := kind + ".bundle"
	if _, err := git("bundle", "create", "/scratch/.git/"+filename, ref, "^"+base); err != nil {
		return SyncPreview{}, "", err
	}
	return preview, filepath.Join(checkout, ".git", filename), nil
}

// PackageInventory is the registered WordPress package information observed at preflight.
type PackageInventory struct {
	CoreVersion string             `json:"core_version"`
	Plugins     []ComponentRelease `json:"plugins"`
	Themes      []ComponentRelease `json:"themes"`
	Unavailable []string           `json:"-"`
}

// RegisteredPackages reads one configuration snapshot, falling back to the older read-only routes.
func (c *Client) RegisteredPackages(ctx context.Context, siteID int64, path string) (PackageInventory, error) {
	var result PackageInventory
	err := c.call(ctx, packageInventoryRoute, request{SiteID: siteID, Path: path}, &result)
	if err != responseStatusError(http.StatusNotFound) {
		return result, err
	}
	core, err := c.CorePackageInfo(ctx, siteID, path)
	if err == nil {
		result.CoreVersion = core.Version
	} else {
		result.Unavailable = append(result.Unavailable, "WordPress core")
	}
	for _, group := range []struct {
		kind     string
		packages *[]ComponentRelease
	}{{"plugin", &result.Plugins}, {"theme", &result.Themes}} {
		*group.packages, err = c.ComponentPackages(ctx, siteID, path, group.kind)
		if err != nil {
			result.Unavailable = append(result.Unavailable, group.kind+"s")
		}
	}
	return result, nil
}

// ComponentPackages returns the ordered packages registered for one component kind.
func (c *Client) ComponentPackages(ctx context.Context, siteID int64, path, kind string) ([]ComponentRelease, error) {
	var result []ComponentRelease
	err := c.call(ctx, componentPackageRoute, componentPackageRequest{request: request{SiteID: siteID, Path: path}, Kind: kind}, &result)
	return result, err
}

// PrepareComponents builds a bundle for the registered packages on the saved update chain.
func (c *Client) PrepareComponents(ctx context.Context, siteID int64, path, base, commit, key, kind string, layers []UpdateLayer, releases []ComponentRelease) (ComponentPreparation, error) {
	var result ComponentPreparation
	err := c.call(ctx, componentPreparationRoute, componentPreparationRequest{
		scannerRequest: scannerRequest{request: request{SiteID: siteID, Path: path}, Base: base, Commit: commit, Key: key},
		Kind:           kind, Layers: layers, Releases: releases,
	}, &result)
	return result, packagePreparationError(err)
}
