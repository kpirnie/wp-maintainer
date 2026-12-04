// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
)

const stagingBundleRoute = "/v1/files/staging-bundle"

type stagingBundleRequest struct {
	request
	Base    string `json:"base"`
	Commit  string `json:"commit"`
	Key     string `json:"key"`
	Updates bool   `json:"updates,omitempty"`
}

func (e Engine) openStagingBundle(siteID int64, input stagingBundleRequest) (*os.File, int64, error) {
	if err := safeArtifactRoot(e.SyncArtifacts); err != nil {
		return nil, 0, err
	}
	filename := "staging.bundle"
	if input.Updates {
		filename = assembledBundleName
	}
	saved, err := readNamedSyncArtifact(e.SyncArtifacts, input.Key, siteID, input.Base, filename)
	if err != nil {
		return nil, 0, err
	}
	if saved.Changed <= 0 || saved.Commit != input.Commit {
		return nil, 0, errors.New("staging bundle receipt does not match the saved artifact")
	}
	file, err := os.OpenFile(filepath.Join(e.SyncArtifacts, input.Key, filename),
		os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxSyncBundleBytes {
		file.Close()
		return nil, 0, errors.New("invalid staging bundle file")
	}
	return file, info.Size(), nil
}

// OpenStagingBundle streams the verified artifact matching a saved staging receipt.
func (c *Client) OpenStagingBundle(ctx context.Context, siteID int64, path, base, commit, key string, updates bool) (io.ReadCloser, int64, error) {
	response, err := c.request(ctx, stagingBundleRoute, stagingBundleRequest{
		request: request{SiteID: siteID, Path: path}, Base: base, Commit: commit, Key: key, Updates: updates,
	})
	if err != nil {
		return nil, 0, err
	}
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "application/octet-stream" ||
		response.ContentLength <= 0 || response.ContentLength > maxSyncBundleBytes {
		response.Body.Close()
		return nil, 0, errors.New("staging bundle is unavailable")
	}
	return response.Body, response.ContentLength, nil
}
