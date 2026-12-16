// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode"
)

const maxSyncBundleBytes = 512 << 20

type syncArtifact struct {
	SiteID int64 `json:"site_id"`
	SyncPreview
}

func safeArtifactRoot(root string) error {
	if err := safeDirectory(root); err != nil {
		return errors.New("a canonical sync artifact directory is required")
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return errors.New("sync artifact directory must have mode 0700")
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(owner.Uid) != os.Geteuid() {
		return errors.New("sync artifact directory requires broker ownership")
	}
	return nil
}

func readSyncArtifact(parent, key string, siteID int64, base string) (SyncPreview, error) {
	return readNamedSyncArtifact(parent, key, siteID, base, "production.bundle")
}

func readNamedSyncArtifact(parent, key string, siteID int64, base, bundleName string) (SyncPreview, error) {
	dir := filepath.Join(parent, key)
	info, err := os.Lstat(dir)
	if err != nil {
		return SyncPreview{}, err
	}
	if !info.IsDir() {
		return SyncPreview{}, errors.New("invalid sync artifact directory")
	}
	var saved syncArtifact
	file, err := os.OpenFile(filepath.Join(dir, "manifest.json"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return SyncPreview{}, errors.New("could not open saved sync artifact manifest")
	}
	defer file.Close()
	componentBundle := bundleName == "theme.bundle" || bundleName == "plugin.bundle"
	maxManifestBytes := int64(4096)
	if componentBundle {
		maxManifestBytes = 32 << 10
	}
	info, err = file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxManifestBytes {
		return SyncPreview{}, errors.New("invalid sync artifact manifest file")
	}
	if err := decode(file, &saved); err != nil {
		return SyncPreview{}, err
	}
	if saved.SiteID != siteID || saved.Base != base || saved.Changed < 0 ||
		(saved.Changed == 0 && saved.Commit != "") || (saved.Changed > 0 && !validObjectID(saved.Commit)) {
		return SyncPreview{}, errors.New("sync artifact does not match requested site and base")
	}
	if saved.VerifiedHead != "" && (bundleName != assembledBundleName || !validObjectID(saved.VerifiedHead) ||
		(saved.Changed > 0 && saved.VerifiedHead != saved.Commit)) {
		return SyncPreview{}, errors.New("invalid verified head in assembled update artifact")
	}
	if saved.PreviousCoreVersion != "" && (bundleName != "core.bundle" || !coreRelease.MatchString(saved.PreviousCoreVersion)) {
		return SyncPreview{}, errors.New("invalid previous core version in sync artifact")
	}
	if saved.ComponentChanges != nil {
		if !componentBundle || len(saved.ComponentChanges) == 0 || len(saved.ComponentChanges) > 16 {
			return SyncPreview{}, errors.New("invalid component changes in sync artifact")
		}
		remaining := saved.Changed
		for slug, count := range saved.ComponentChanges {
			if !componentSlug.MatchString(slug) || count < 0 || count > remaining {
				return SyncPreview{}, errors.New("invalid component change count in sync artifact")
			}
			remaining -= count
		}
		if remaining != 0 {
			return SyncPreview{}, errors.New("component changes do not match sync artifact total")
		}
	}
	for slug, version := range saved.PreviousComponentVersions {
		if _, ok := saved.ComponentChanges[slug]; !ok || len(version) == 0 || len(version) > 256 || strings.ContainsFunc(version, unicode.IsControl) {
			return SyncPreview{}, errors.New("invalid previous component version in sync artifact")
		}
	}
	if saved.Changed > 0 {
		if err := checkBundle(filepath.Join(dir, bundleName)); err != nil {
			return SyncPreview{}, err
		}
	}
	return saved.SyncPreview, nil
}

func saveSyncArtifact(parent, root, key string, siteID int64, result SyncPreview, bundle string) (SyncPreview, error) {
	return saveNamedSyncArtifact(parent, root, key, siteID, result, bundle, "production.bundle")
}

func saveNamedSyncArtifact(parent, root, key string, siteID int64, result SyncPreview, bundle, bundleName string) (SyncPreview, error) {
	if key == "" {
		return result, nil
	}
	publish := filepath.Join(root, "publish")
	if err := os.Mkdir(publish, 0700); err != nil {
		return SyncPreview{}, err
	}
	if bundle != "" {
		if err := checkBundle(bundle); err != nil {
			return SyncPreview{}, err
		}
		if err := syncPath(bundle); err != nil {
			return SyncPreview{}, err
		}
		if err := os.Rename(bundle, filepath.Join(publish, bundleName)); err != nil {
			return SyncPreview{}, err
		}
	}
	data, err := json.Marshal(syncArtifact{SiteID: siteID, SyncPreview: result})
	if err != nil {
		return SyncPreview{}, err
	}
	manifest := filepath.Join(publish, "manifest.json")
	if err := os.WriteFile(manifest, data, 0600); err != nil {
		return SyncPreview{}, err
	}
	if err := syncPath(manifest); err != nil {
		return SyncPreview{}, err
	}
	if err := syncPath(publish); err != nil {
		return SyncPreview{}, err
	}
	// A completed artifact is a nonempty directory. Renaming cannot replace it.
	if err := os.Rename(publish, filepath.Join(parent, key)); err != nil {
		if errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EEXIST) {
			return readNamedSyncArtifact(parent, key, siteID, result.Base, bundleName)
		}
		return SyncPreview{}, err
	}
	return result, syncPath(parent)
}

func syncPath(name string) error {
	file, err := os.Open(name)
	if err != nil {
		return err
	}
	defer file.Close()
	return file.Sync()
}

func checkBundle(name string) error {
	info, err := os.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxSyncBundleBytes {
		return errors.New("invalid production sync bundle file")
	}
	return nil
}
