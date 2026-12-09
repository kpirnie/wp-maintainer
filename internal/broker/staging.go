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
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/managedfiles"
)

const stagingPreparationRoute = "/v1/files/staging-preparation"

type stagingPreparationRequest struct {
	request
	Base           string `json:"base"`
	ProductionBase string `json:"production_base"`
	ProductionKey  string `json:"production_key"`
}

// StagingPreparation describes a staging commit artifact or a merge conflict.
type StagingPreparation struct {
	SyncPreview
	Key      string `json:"key"`
	Conflict bool   `json:"conflict,omitempty"`
}

func (e Engine) prepareStaging(ctx context.Context, site Site, input stagingPreparationRequest) (StagingPreparation, error) {
	parent := e.SyncArtifacts
	if parent == "" {
		return StagingPreparation{}, errors.New("staging preparation requires production sync artifacts")
	}
	if err := safeArtifactRoot(parent); err != nil {
		return StagingPreparation{}, err
	}
	production, err := readSyncArtifact(parent, input.ProductionKey, site.ID, input.ProductionBase)
	if err != nil {
		return StagingPreparation{}, err
	}
	if len(input.Base) != len(production.Base) {
		return StagingPreparation{}, errors.New("production and staging use different Git object formats")
	}
	hash := sha256.Sum256([]byte("staging:" + input.ProductionKey + ":" + input.Base))
	key := hex.EncodeToString(hash[:24])
	const bundleName = "staging.bundle"
	saved, err := readNamedSyncArtifact(parent, key, site.ID, input.Base, bundleName)
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		return StagingPreparation{SyncPreview: saved, Key: key}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 85*time.Second)
	defer cancel()
	for _, base := range []string{input.Base, production.Base} {
		tree, err := e.runGit(ctx, site.Host, "ls-tree", "-rlz", base)
		if err != nil {
			return StagingPreparation{}, err
		}
		if err := checkSyncTree(tree); err != nil {
			return StagingPreparation{}, err
		}
	}
	root, err := os.MkdirTemp(parent, ".wpm-stage-")
	if err != nil {
		return StagingPreparation{}, err
	}
	defer os.RemoveAll(root)
	checkout := filepath.Join(root, "checkout")
	if err := os.Mkdir(checkout, 0700); err != nil {
		return StagingPreparation{}, err
	}
	git := func(args ...string) ([]byte, error) {
		result, err := e.runGitIn(ctx, site.Host, checkout, args...)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", args[0], err)
		}
		return result, nil
	}
	format := "sha1"
	if len(input.Base) == 64 {
		format = "sha256"
	}
	if _, err := git("init", "--quiet", "--template=", "--object-format="+format); err != nil {
		return StagingPreparation{}, err
	}
	if _, err := git("fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "--depth=1", "/workspace",
		input.Base, production.Base); err != nil {
		return StagingPreparation{}, err
	}
	if _, err := git("checkout", "--quiet", "--detach", input.Base); err != nil {
		return StagingPreparation{}, err
	}
	preview := SyncPreview{Base: input.Base}
	var bundle string
	if production.Changed > 0 {
		bundle = filepath.Join(parent, input.ProductionKey, "production.bundle")
		staged, conflict, err := applyProductionBundle(git, checkout, bundle, production, input.Base)
		if err != nil || conflict {
			return StagingPreparation{Conflict: conflict}, err
		}
		preview = staged
		bundle = ""
		if preview.Changed > 0 {
			bundle = filepath.Join(checkout, ".git", bundleName)
		}
	}
	saved, err = saveNamedSyncArtifact(parent, root, key, site.ID, preview, bundle, bundleName)
	return StagingPreparation{SyncPreview: saved, Key: key}, err
}

func applyProductionBundle(git func(...string) ([]byte, error), checkout, bundle string, production SyncPreview, staging string) (SyncPreview, bool, error) {
	local := filepath.Join(checkout, ".git", "incoming.bundle")
	if err := copyStagingBundle(bundle, local); err != nil {
		return SyncPreview{}, false, err
	}
	if _, err := git("fetch", "--quiet", "--no-tags", "/scratch/.git/incoming.bundle",
		"refs/heads/wp-maintainer-production"); err != nil {
		return SyncPreview{}, false, err
	}
	receipt, err := git("rev-list", "--parents", "-n", "1", "FETCH_HEAD")
	if err != nil || strings.TrimSpace(string(receipt)) != production.Commit+" "+production.Base {
		return SyncPreview{}, false, errors.New("production bundle commit does not match its saved receipt")
	}
	// Force Git's normal text merge so repository attributes cannot silently resolve conflicts.
	info := filepath.Join(checkout, ".git", "info")
	if err := os.MkdirAll(info, 0700); err != nil {
		return SyncPreview{}, false, err
	}
	if err := os.WriteFile(filepath.Join(info, "attributes"), []byte("* merge=text\\n"), 0600); err != nil {
		return SyncPreview{}, false, err
	}
	if _, err := git("cherry-pick", "--no-commit", production.Commit); err != nil {
		unmerged, inspectErr := git("ls-files", "--unmerged", "-z")
		if inspectErr == nil && len(unmerged) != 0 {
			return SyncPreview{}, true, nil
		}
		return SyncPreview{}, false, err
	}
	paths, err := git("diff", "--cached", "--name-only", "--no-renames", "-z", staging, "--")
	if err != nil {
		return SyncPreview{}, false, err
	}
	preview := SyncPreview{Base: staging}
	for name := range strings.SplitSeq(string(paths), "\x00") {
		if name != "" {
			if !managedfiles.Managed(name) {
				return SyncPreview{}, false, errors.New("staging commit would change an unmanaged path")
			}
			preview.Changed++
		}
	}
	if preview.Changed == 0 {
		return preview, false, nil
	}
	if _, err := git("commit", "--quiet", "--no-gpg-sign", "--author=WP Maintainer <maintainer@localhost>",
		"-m", "Apply managed production changes to staging"); err != nil {
		return SyncPreview{}, false, err
	}
	head, err := git("rev-parse", "--verify", "HEAD")
	if err != nil {
		return SyncPreview{}, false, err
	}
	preview.Commit = strings.TrimSpace(string(head))
	if !validObjectID(preview.Commit) {
		return SyncPreview{}, false, errors.New("invalid staging preparation commit")
	}
	const ref = "refs/heads/wp-maintainer-staging"
	if _, err := git("update-ref", ref, preview.Commit); err != nil {
		return SyncPreview{}, false, err
	}
	if _, err := git("bundle", "create", "/scratch/.git/staging.bundle", ref, "^"+staging); err != nil {
		return SyncPreview{}, false, err
	}
	return preview, false, nil
}

func copyStagingBundle(source, target string) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	written, err := io.Copy(output, io.LimitReader(input, maxSyncBundleBytes+1))
	closeErr := output.Close()
	if err := errors.Join(err, closeErr); err != nil {
		return err
	}
	if written <= 0 || written > maxSyncBundleBytes {
		return errors.New("staging bundle exceeds the copy limit")
	}
	return nil
}

// PrepareStaging carries a saved production change onto the pinned staging commit.
func (c *Client) PrepareStaging(ctx context.Context, siteID int64, path, base, productionBase, productionKey string) (StagingPreparation, error) {
	var result StagingPreparation
	err := c.call(ctx, stagingPreparationRoute, stagingPreparationRequest{
		request: request{SiteID: siteID, Path: path}, Base: base, ProductionBase: productionBase, ProductionKey: productionKey,
	}, &result)
	return result, err
}
