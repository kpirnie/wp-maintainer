// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/managedfiles"
)

const publishReviewRoute = "/v1/files/publish-review"
const reviewStatusRoute = "/v1/files/review-status"
const reviewArtifactRoute = "/v1/files/review-artifact"

type reviewRequest struct {
	stagingBundleRequest
	Branch     string `json:"branch"`
	Production string `json:"production"`
	Staging    string `json:"staging"`
	Remote     string `json:"remote"`
	Rollback   bool   `json:"rollback,omitempty"`
}

// ReviewPublication describes a branch observed at the prepared commit.
type ReviewPublication struct {
	Branch string `json:"branch"`
	Commit string `json:"commit"`
}

func (e Engine) publishReview(ctx context.Context, site Site, remote *remoteProbe, input reviewRequest) (ReviewPublication, error) {
	separator := strings.LastIndexByte(input.Branch, '/')
	if separator <= 0 || input.Branch[:separator] != remote.reviewPrefix ||
		refsCollide(input.Branch, input.Production) || refsCollide(input.Branch, input.Staging) {
		return ReviewPublication{}, errors.New("review branch is outside the registered publishing scope")
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	configured, err := e.remoteURL(ctx, site.Host, input.Remote)
	if err != nil {
		return ReviewPublication{}, err
	}
	u, err := gitRepositoryURL(configured)
	if err != nil || u.String() != remote.repo.String() {
		return ReviewPublication{}, errors.New("checkout remote differs from the approved review repository")
	}
	if err := safeArtifactRoot(e.SyncArtifacts); err != nil {
		return ReviewPublication{}, err
	}
	saved, err := readNamedSyncArtifact(e.SyncArtifacts, input.Key, site.ID, input.Base, assembledBundleName)
	if err != nil {
		return ReviewPublication{}, err
	}
	if saved.Changed <= 0 || saved.Commit != input.Commit {
		return ReviewPublication{}, errors.New("review commit differs from the saved update bundle")
	}

	checkout, err := os.MkdirTemp(e.SyncArtifacts, ".wpm-review-")
	if err != nil {
		return ReviewPublication{}, err
	}
	defer os.RemoveAll(checkout)
	git := func(args ...string) ([]byte, error) { return e.runGitIn(ctx, site.Host, checkout, args...) }
	format := "sha1"
	if len(input.Base) == 64 {
		format = "sha256"
	}
	if _, err := git("init", "--quiet", "--template=", "--object-format="+format); err != nil {
		return ReviewPublication{}, err
	}
	if _, err := git("fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "--depth=1", "/workspace", input.Base); err != nil {
		return ReviewPublication{}, err
	}
	dir := filepath.Join(checkout, ".git")
	if err := copyStagingBundle(filepath.Join(e.SyncArtifacts, input.Key, assembledBundleName), filepath.Join(dir, assembledBundleName)); err != nil {
		return ReviewPublication{}, err
	}
	if _, err := git("fetch", "--quiet", "--no-tags", "/scratch/.git/"+assembledBundleName, "refs/heads/wp-maintainer-updates"); err != nil {
		return ReviewPublication{}, err
	}
	head, err := git("rev-parse", "--verify", "FETCH_HEAD")
	if err != nil || strings.TrimSpace(string(head)) != input.Commit {
		return ReviewPublication{}, errors.New("review bundle contains an unexpected commit")
	}
	if _, err := git("merge-base", "--is-ancestor", input.Base, input.Commit); err != nil {
		return ReviewPublication{}, errors.New("prepared review commit does not descend from the staging base")
	}

	token, err := readGitToken(remote.publishTokenFile)
	if err != nil {
		return ReviewPublication{}, err
	}
	defer clear(token)
	auth := base64.StdEncoding.EncodeToString(append([]byte(remote.username+":"), token...))
	// The credential is confined to private scratch and never appears in Git arguments or logs.
	if err := os.WriteFile(filepath.Join(dir, "review-auth"), []byte("[http]\n\textraHeader = Authorization: Basic "+auth+"\n"), 0600); err != nil {
		return ReviewPublication{}, err
	}
	tunneled := func(args ...string) ([]byte, error) {
		return e.runTunneledGit(ctx, site.Host, checkout, remote, append([]string{"-c", "include.path=/scratch/.git/review-auth"}, args...)...)
	}
	if err := publishReviewRef(tunneled, remote.repo.String(), input); err != nil {
		return ReviewPublication{}, err
	}
	return ReviewPublication{Branch: input.Branch, Commit: input.Commit}, nil
}

func publishReviewRef(git func(...string) ([]byte, error), endpoint string, input reviewRequest) error {
	review := "refs/heads/" + input.Branch
	staging := "refs/heads/" + input.Staging
	read := func() (string, string, error) {
		output, err := git("ls-remote", "--refs", endpoint, review, staging)
		if err != nil {
			return "", "", err
		}
		var reviewHead, stagingHead string
		for line := range strings.SplitSeq(strings.TrimSpace(string(output)), "\n") {
			if line == "" {
				continue
			}
			head, ref, ok := strings.Cut(line, "\t")
			if !ok || !validObjectID(head) {
				return "", "", errors.New("invalid Git remote branch response")
			}
			switch ref {
			case review:
				if reviewHead != "" {
					return "", "", errors.New("duplicate review ref")
				}
				reviewHead = head
			case staging:
				if stagingHead != "" {
					return "", "", errors.New("duplicate staging ref")
				}
				stagingHead = head
			default:
				return "", "", errors.New("unexpected Git branch response")
			}
		}
		return reviewHead, stagingHead, nil
	}
	existing, upstream, err := read()
	if err != nil {
		return err
	}
	if existing == input.Commit {
		return nil
	}
	if existing != "" || upstream != input.Base {
		return errors.New("review branch exists or staging moved after preflight")
	}
	// An empty expected ref is a create-only lease. It also prevents overwriting
	// a branch created between discovery and the push.
	_, pushErr := git("push", "--porcelain", "--no-verify", "--force-with-lease="+review+":", endpoint, input.Commit+":"+review)
	existing, _, err = read()
	if err == nil && existing == input.Commit {
		return nil
	}
	return fmt.Errorf("could not verify review branch after push: %w", errors.Join(pushErr, err, errors.New("review commit not observed")))
}

// PublishReview requests create-only publication of the saved review bundle.
func (c *Client) PublishReview(ctx context.Context, siteID int64, path, base, commit, key, branch, production, staging, remote string) (ReviewPublication, error) {
	var result ReviewPublication
	err := c.call(ctx, publishReviewRoute, reviewRequest{
		stagingBundleRequest: stagingBundleRequest{
			request: request{SiteID: siteID, Path: path}, Base: base, Commit: commit, Key: key,
		},
		Branch: branch, Production: production, Staging: staging, Remote: remote,
	}, &result)
	return result, err
}

// VerifyReviewArtifact verifies the exact saved bundle receipt before approval.
func (c *Client) VerifyReviewArtifact(ctx context.Context, siteID int64, path, base, commit, key string) error {
	var result struct{}
	return c.call(ctx, reviewArtifactRoute, stagingBundleRequest{
		request: request{SiteID: siteID, Path: path}, Base: base, Commit: commit, Key: key,
	}, &result)
}

// ReviewBranchStatus reports the review, staging, and production refs observed together.
type ReviewBranchStatus struct {
	Repository         string `json:"repository,omitempty"`
	Confirmed          bool   `json:"confirmed"`
	StagingHead        string `json:"staging_head,omitempty"`
	ProductionHead     string `json:"production_head,omitempty"`
	ProductionVerified bool   `json:"production_verified,omitempty"`
	ProductionIssue    string `json:"production_issue,omitempty"`
}

// ConfirmReviewBranch checks the approved commit against a fresh read-only Git advertisement.
func (c *Client) ConfirmReviewBranch(ctx context.Context, siteID int64, path, commit, branch, production, staging, remote string) (bool, error) {
	result, err := c.ReadReviewBranchStatus(ctx, siteID, path, commit, branch, production, staging, remote)
	return result.Confirmed, err
}

// ReadReviewBranchStatus checks the approved review ref and reads both target heads.
func (c *Client) ReadReviewBranchStatus(ctx context.Context, siteID int64, path, commit, branch, production, staging, remote string) (ReviewBranchStatus, error) {
	return c.readReviewStatus(ctx, siteID, path, "", commit, branch, production, staging, remote, false)
}

// CheckReviewProduction verifies ancestry and managed files for the observed production ref.
func (c *Client) CheckReviewProduction(ctx context.Context, siteID int64, path, productionBase, commit, branch, production, staging, remote string) (ReviewBranchStatus, error) {
	return c.readReviewStatus(ctx, siteID, path, productionBase, commit, branch, production, staging, remote, false)
}

// CheckReviewRollback verifies that a new production commit restores the previous managed files.
func (c *Client) CheckReviewRollback(ctx context.Context, siteID int64, path, released, previous, branch, production, staging, remote string) (ReviewBranchStatus, error) {
	return c.readReviewStatus(ctx, siteID, path, released, previous, branch, production, staging, remote, true)
}

func (c *Client) readReviewStatus(ctx context.Context, siteID int64, path, productionBase, commit, branch, production, staging, remote string, rollback bool) (ReviewBranchStatus, error) {
	var result ReviewBranchStatus
	err := c.call(ctx, reviewStatusRoute, reviewRequest{
		stagingBundleRequest: stagingBundleRequest{request: request{SiteID: siteID, Path: path}, Base: productionBase, Commit: commit},
		Branch:               branch, Production: production, Staging: staging, Remote: remote, Rollback: rollback,
	}, &result)
	return result, err
}

func verifyReviewProduction(git func(...string) ([]byte, error), base, approved, production string) string {
	if production == "" || production == base {
		return "production_not_promoted"
	}
	if _, err := git("merge-base", "--is-ancestor", base, production); err != nil {
		return "ancestry_unverified"
	}
	if _, err := git("merge-base", "--is-ancestor", approved, production); err != nil {
		return "ancestry_unverified"
	}
	paths, err := git("diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--ignore-submodules=none", "--name-only", "-z", approved, production, "--")
	if err != nil {
		return "tree_unverified"
	}
	for name := range strings.SplitSeq(string(paths), "\x00") {
		if managedfiles.Managed(name) {
			return "managed_files_differ"
		}
	}
	return ""
}

func verifyReviewRollback(git func(...string) ([]byte, error), released, previous, production string) string {
	if issue := verifyReviewProduction(git, released, previous, production); issue != "" {
		return issue
	}
	paths, err := git("diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--ignore-submodules=none", "--name-only", "-z", released, production, "--")
	if err != nil {
		return "tree_unverified"
	}
	for name := range strings.SplitSeq(string(paths), "\x00") {
		if name != "" && !managedfiles.Managed(name) {
			return "unmanaged_files_differ"
		}
	}
	return ""
}
