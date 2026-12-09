// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/malwarescanner"
)

const stagingCheckoutTimeout = 85 * time.Second

type scannerRequest struct {
	request
	Base   string `json:"base,omitempty"`
	Commit string `json:"commit,omitempty"`
	Key    string `json:"key,omitempty"`
}

type scannerChainRequest struct {
	scannerRequest
	Layers []UpdateLayer `json:"layers,omitempty"`
}

func (e Engine) scanRequest(ctx context.Context, site Site, input scannerChainRequest) (malwarescanner.Result, error) {
	if input.Key == "" {
		return e.scanFiles(ctx, site.Host)
	}
	prepare, cancel := context.WithTimeout(ctx, stagingCheckoutTimeout)
	defer cancel()
	checkout, err := e.checkoutPreparedStaging(prepare, site, input.scannerRequest, len(input.Layers) > 0)
	if err != nil {
		return malwarescanner.Result{}, err
	}
	defer os.RemoveAll(checkout)
	head := input.Base
	if input.Commit != "" {
		head = input.Commit
	}
	if len(input.Layers) > 0 {
		git := func(args ...string) ([]byte, error) { return e.runGitIn(prepare, site.Host, checkout, args...) }
		if err := e.applyUpdateLayers(prepare, site.ID, checkout, input.scannerRequest, input.Layers, git); err != nil {
			return malwarescanner.Result{}, err
		}
		output, err := git("rev-parse", "--verify", "HEAD")
		if err != nil {
			return malwarescanner.Result{}, err
		}
		head = strings.TrimSpace(string(output))
		if !validObjectID(head) {
			return malwarescanner.Result{}, errors.New("invalid prepared scan commit")
		}
		if err := os.RemoveAll(filepath.Join(checkout, ".git")); err != nil {
			return malwarescanner.Result{}, err
		}
	}
	cancel()
	result, err := e.scanFiles(ctx, checkout)
	if err == nil {
		result.PreparedStaging = true
		result.PreparedUpdates = len(input.Layers) > 0
		result.PreparedCommit = head
	}
	return result, err
}

func (e Engine) checkoutPreparedStaging(ctx context.Context, site Site, input scannerRequest, keepGit bool) (string, error) {
	if err := safeArtifactRoot(e.SyncArtifacts); err != nil {
		return "", err
	}
	const filename = "staging.bundle"
	saved, err := readNamedSyncArtifact(e.SyncArtifacts, input.Key, site.ID, input.Base, filename)
	if err != nil {
		return "", err
	}
	if saved.Commit != input.Commit {
		return "", errors.New("staging checkout request does not match the saved commit")
	}
	ctx, cancel := context.WithTimeout(ctx, stagingCheckoutTimeout)
	defer cancel()

	tree, err := e.runGit(ctx, site.Host, "ls-tree", "-rlz", input.Base)
	if err != nil {
		return "", err
	}
	if err := checkSyncTree(tree); err != nil {
		return "", err
	}

	checkout, err := os.MkdirTemp(e.SyncArtifacts, ".wpm-scan-tree-")
	if err != nil {
		return "", err
	}
	success := false
	defer func() {
		if !success {
			os.RemoveAll(checkout)
		}
	}()
	git := func(args ...string) ([]byte, error) { return e.runGitIn(ctx, site.Host, checkout, args...) }
	format := "sha1"
	if len(input.Base) == 64 {
		format = "sha256"
	}
	if _, err := git("init", "--quiet", "--template=", "--object-format="+format); err != nil {
		return "", err
	}
	if _, err := git("fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "--depth=1", "/workspace", input.Base); err != nil {
		return "", err
	}

	head := input.Base
	gitDir := filepath.Join(checkout, ".git")
	if saved.Changed > 0 {
		if err := copyStagingBundle(filepath.Join(e.SyncArtifacts, input.Key, filename), filepath.Join(gitDir, filename)); err != nil {
			return "", err
		}
		if _, err := git("fetch", "--quiet", "--no-tags", "/scratch/.git/staging.bundle", "refs/heads/wp-maintainer-staging"); err != nil {
			return "", err
		}
		parents, err := git("rev-list", "--parents", "-n", "1", "FETCH_HEAD")
		if err != nil || strings.TrimSpace(string(parents)) != input.Commit+" "+input.Base {
			return "", errors.New("staging bundle commit does not match its saved receipt")
		}
		head = input.Commit
	}
	tree, err = git("ls-tree", "-rlz", head)
	if err != nil {
		return "", err
	}
	if err := checkSyncTree(tree); err != nil {
		return "", err
	}
	if _, err := git("checkout", "--quiet", "--detach", head); err != nil {
		return "", err
	}
	// This checkout belongs exclusively to the scan. Git metadata is outside its input scope.
	if !keepGit {
		if err := os.RemoveAll(gitDir); err != nil {
			return "", err
		}
	}
	success = true
	return checkout, nil
}
