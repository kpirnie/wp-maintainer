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
	"os"
	"path/filepath"
	"strings"

	"github.com/kpirnie/wp-maintainer/internal/managedfiles"
)

const assembleUpdatesRoute = "/v1/files/assemble-updates"
const assembledBundleName = "updates.bundle"

// AssembledUpdates identifies an incremental bundle containing the complete update history.
type AssembledUpdates struct {
	SyncPreview
	Key string `json:"key"`
}

func (e Engine) assembleUpdates(ctx context.Context, site Site, input scannerChainRequest) (AssembledUpdates, error) {
	if err := safeArtifactRoot(e.SyncArtifacts); err != nil {
		return AssembledUpdates{}, err
	}
	identity, err := json.Marshal(input)
	if err != nil {
		return AssembledUpdates{}, err
	}
	hash := sha256.Sum256(append([]byte("assemble:"), identity...))
	key := hex.EncodeToString(hash[:24])
	saved, err := readNamedSyncArtifact(e.SyncArtifacts, key, site.ID, input.Base, assembledBundleName)
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		return AssembledUpdates{SyncPreview: saved, Key: key}, err
	}

	ctx, cancel := context.WithTimeout(ctx, stagingCheckoutTimeout)
	defer cancel()
	checkout, err := e.checkoutPreparedStaging(ctx, site, input.scannerRequest, true)
	if err != nil {
		return AssembledUpdates{}, err
	}
	defer os.RemoveAll(checkout)
	git := func(args ...string) ([]byte, error) { return e.runGitIn(ctx, site.Host, checkout, args...) }
	if err := e.applyUpdateLayers(ctx, site.ID, checkout, input.scannerRequest, input.Layers, git); err != nil {
		return AssembledUpdates{}, err
	}
	output, err := git("rev-parse", "--verify", "HEAD")
	if err != nil {
		return AssembledUpdates{}, err
	}
	head := strings.TrimSpace(string(output))
	if !validObjectID(head) {
		return AssembledUpdates{}, errors.New("invalid assembled update commit")
	}
	preview := SyncPreview{Base: input.Base}
	if head == input.Base {
		saved, err = saveNamedSyncArtifact(e.SyncArtifacts, checkout, key, site.ID, preview, "", assembledBundleName)
		return AssembledUpdates{SyncPreview: saved, Key: key}, err
	}
	paths, err := git("diff", "--name-only", "--no-renames", "-z", input.Base, head, "--")
	if err != nil {
		return AssembledUpdates{}, err
	}
	for name := range strings.SplitSeq(string(paths), "\x00") {
		if name == "" {
			continue
		}
		if !managedfiles.Managed(name) {
			return AssembledUpdates{}, errors.New("assembled update changes an unmanaged path")
		}
		preview.Changed++
	}
	if preview.Changed == 0 {
		saved, err = saveNamedSyncArtifact(e.SyncArtifacts, checkout, key, site.ID, preview, "", assembledBundleName)
		return AssembledUpdates{SyncPreview: saved, Key: key}, err
	}

	if preview.Changed == 0 {
		saved, err = saveNamedSyncArtifact(e.SyncArtifacts, checkout, key, site.ID, preview, "", assembledBundleName)
		return AssembledUpdates{SyncPreview: saved, Key: key}, err
	}
	preview.Commit = head
	const ref = "refs/heads/wp-maintainer-updates"
	if _, err := git("update-ref", ref, head); err != nil {
		return AssembledUpdates{}, err
	}
	if _, err := git("bundle", "create", "/scratch/.git/"+assembledBundleName, ref, "^"+input.Base); err != nil {
		return AssembledUpdates{}, err
	}
	saved, err = saveNamedSyncArtifact(e.SyncArtifacts, checkout, key, site.ID, preview,
		filepath.Join(checkout, ".git", assembledBundleName), assembledBundleName)
	return AssembledUpdates{SyncPreview: saved, Key: key}, err
}

// AssembleUpdates builds one verified bundle from the saved staging and package chain.
func (c *Client) AssembleUpdates(ctx context.Context, siteID int64, path, base, commit, key string, layers []UpdateLayer) (AssembledUpdates, error) {
	var result AssembledUpdates
	err := c.call(ctx, assembleUpdatesRoute, scannerChainRequest{
		scannerRequest: scannerRequest{request: request{SiteID: siteID, Path: path}, Base: base, Commit: commit, Key: key},
		Layers:         layers,
	}, &result)
	return result, err
}
