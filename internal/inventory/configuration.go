// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package inventory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// ErrActiveRun indicates that a site configuration is locked by an active run.
var ErrActiveRun = errors.New("site configuration is locked by an active maintenance run")

// ErrStaleConfiguration indicates that another operator saved a newer revision.
var ErrStaleConfiguration = errors.New("site settings changed; reload before saving")

// ErrWorkspaceOverlap indicates that another site already owns an overlapping workspace.
var ErrWorkspaceOverlap = errors.New("workspace overlaps another registered site")

// ErrConfiguration indicates invalid site settings.
var ErrConfiguration = errors.New("invalid site configuration")

// Configuration is the versioned core staging and Git configuration of one site.
type Configuration struct {
	Revision         int64
	Workspace        string
	LiveURL          string
	LocalURL         string
	PublicStagingURL string
	GitRemote        string
	ProductionBranch string
	StagingBranch    string
	UpdatesPrefix    string
}

// DefaultConfiguration supplies the default Git names for a new site.
func DefaultConfiguration() Configuration {
	return Configuration{GitRemote: "origin", ProductionBranch: "master", StagingBranch: "develop", UpdatesPrefix: "updates"}
}

const readConfiguration = `
	SELECT revision, workspace, live_url, local_url, public_staging_url, git_remote,
		production_branch, staging_branch, updates_prefix
	FROM site_configurations WHERE site_id = ? ORDER BY revision DESC LIMIT 1`

func readConfig(ctx context.Context, q siteQuerier, siteID int64) (Configuration, error) {
	var config Configuration
	err := q.QueryRowContext(ctx, readConfiguration, siteID).Scan(&config.Revision, &config.Workspace,
		&config.LiveURL, &config.LocalURL, &config.PublicStagingURL, &config.GitRemote,
		&config.ProductionBranch, &config.StagingBranch, &config.UpdatesPrefix)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultConfiguration(), nil
	}
	return config, err
}

// Configuration returns the current site settings to an authorized manager.
func (s *Service) Configuration(ctx context.Context, actorID, siteID int64) (Configuration, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Configuration{}, err
	}
	defer tx.Rollback()
	if err := RequireSiteManager(ctx, tx, actorID, siteID); err != nil {
		return Configuration{}, err
	}
	config, err := readConfig(ctx, tx, siteID)
	if err != nil {
		return Configuration{}, err
	}
	return config, tx.Commit()
}

// SaveConfiguration validates and records a new immutable revision for an idle site.
func (s *Service) SaveConfiguration(ctx context.Context, actorID, siteID int64, sitesRoot string, config Configuration) (Configuration, error) {
	if err := RequireEditableSite(ctx, s.db, actorID, siteID); err != nil {
		return Configuration{}, err
	}
	config, err := validateConfiguration(sitesRoot, config)
	if err != nil {
		return Configuration{}, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Configuration{}, err
	}
	defer tx.Rollback()
	if err := RequireEditableSite(ctx, tx, actorID, siteID); err != nil {
		return Configuration{}, err
	}

	var active bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM runs WHERE site_id = ?
			AND status IN ('queued', 'running', 'pausing', 'paused', 'cancelling'))`, siteID).Scan(&active); err != nil {
		return Configuration{}, err
	}
	if active {
		return Configuration{}, ErrActiveRun
	}
	current, err := readConfig(ctx, tx, siteID)
	if err != nil {
		return Configuration{}, err
	}
	if config.Revision != current.Revision {
		return Configuration{}, ErrStaleConfiguration
	}
	if config == current {
		return config, tx.Commit()
	}

	var overlap bool
	if err := tx.QueryRowContext(ctx, `
		WITH latest AS (SELECT site_id, max(revision) AS revision FROM site_configurations GROUP BY site_id)
		SELECT EXISTS (
			SELECT 1 FROM site_configurations c JOIN latest l USING (site_id, revision)
			WHERE c.site_id <> ?1 AND (
				c.workspace = ?2
				OR substr(c.workspace, 1, length(?2) + 1) = ?2 || '/'
				OR substr(?2, 1, length(c.workspace) + 1) = c.workspace || '/'
			)
		)`, siteID, config.Workspace).Scan(&overlap); err != nil {
		return Configuration{}, err
	}
	if overlap {
		return Configuration{}, ErrWorkspaceOverlap
	}

	config.Revision++
	_, err = tx.ExecContext(ctx, `
		INSERT INTO site_configurations VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		siteID, config.Revision, config.Workspace, config.LiveURL, config.LocalURL, config.PublicStagingURL,
		config.GitRemote, config.ProductionBranch, config.StagingBranch, config.UpdatesPrefix, time.Now().Unix())
	if err != nil {
		return Configuration{}, err
	}
	if err := record(ctx, tx, actorID, "site.configure", "site:"+strconv.FormatInt(siteID, 10)); err != nil {
		return Configuration{}, err
	}
	return config, tx.Commit()
}

func validateConfiguration(root string, config Configuration) (Configuration, error) {
	if err := validateWorkspace(root, config.Workspace); err != nil {
		return Configuration{}, err
	}
	addresses := []*string{&config.LiveURL, &config.LocalURL, &config.PublicStagingURL}
	authorities := make(map[string]bool, len(addresses))
	for _, address := range addresses {
		normalized, authority, err := normalizeSiteURL(*address)
		if err != nil {
			return Configuration{}, err
		}
		if authorities[authority] {
			return Configuration{}, fmt.Errorf("%w: environments must have distinct URL addresses", ErrConfiguration)
		}
		authorities[authority] = true
		*address = normalized
	}

	if !validGitName(config.GitRemote, false) || !validGitName(config.ProductionBranch, true) ||
		!validGitName(config.StagingBranch, true) || !validGitName(config.UpdatesPrefix, true) ||
		branchOverlap(config.ProductionBranch, config.StagingBranch) || branchOverlap(config.ProductionBranch, config.UpdatesPrefix) ||
		branchOverlap(config.StagingBranch, config.UpdatesPrefix) {
		return Configuration{}, fmt.Errorf("%w: use distinct valid Git branch names and a valid remote", ErrConfiguration)
	}
	return config, nil
}

func validateWorkspace(root, workspace string) error {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || root == "/" ||
		!filepath.IsAbs(workspace) || filepath.Clean(workspace) != workspace ||
		len(workspace) > 4096 || !strings.HasPrefix(workspace, root+string(filepath.Separator)) {
		return fmt.Errorf("%w: workspace must be below the configured sites directory", ErrConfiguration)
	}
	resolved, err := filepath.EvalSymlinks(workspace)
	if err != nil || resolved != workspace {
		return fmt.Errorf("%w: workspace must exist and must not traverse symlinks", ErrConfiguration)
	}
	for _, name := range []string{".git", "wp-admin", "wp-includes", "wp-content", "wp-content/plugins", "wp-content/themes"} {
		info, err := os.Lstat(filepath.Join(workspace, name))
		if err != nil || !info.IsDir() {
			return fmt.Errorf("%w: workspace requires the real directory %s", ErrConfiguration, name)
		}
	}
	for _, name := range []string{".git/HEAD", ".git/config", "wp-load.php", "wp-includes/version.php"} {
		info, err := os.Lstat(filepath.Join(workspace, name))
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("%w: workspace requires the regular file %s", ErrConfiguration, name)
		}
	}
	return nil
}

func normalizeSiteURL(value string) (string, string, error) {
	u, err := url.Parse(value)
	if err != nil || len(value) > 2048 || u.Hostname() == "" ||
		(u.Scheme != "https" && u.Scheme != "http") || u.User != nil ||
		u.Opaque != "" || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(u.Path, "\\\x00") {
		return "", "", fmt.Errorf("%w: use HTTP(S) URLs without credentials, queries, or fragments", ErrConfiguration)
	}
	normalizedPath := strings.TrimRight(u.Path, "/")
	if normalizedPath != "" && path.Clean(normalizedPath) != normalizedPath {
		return "", "", fmt.Errorf("%w: site URL must use a canonical path", ErrConfiguration)
	}
	if u.RawPath != "" || strings.ContainsFunc(normalizedPath, unicode.IsControl) {
		return "", "", fmt.Errorf("%w: site URL contains ambiguous path encoding", ErrConfiguration)
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" || !validURLHost(host) {
		return "", "", fmt.Errorf("%w: invalid site URL host", ErrConfiguration)
	}
	port := u.Port()
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", "", fmt.Errorf("%w: invalid site URL port", ErrConfiguration)
		}
		port = strconv.Itoa(n)
	}
	if (u.Scheme == "https" && port == "443") || (u.Scheme == "http" && port == "80") {
		port = ""
	}
	u.Host = host
	if port != "" {
		u.Host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		u.Host = "[" + host + "]"
	}
	u.Path = normalizedPath
	return u.String(), u.Host + u.EscapedPath(), nil
}

func validURLHost(host string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return len(host) <= 253
}

func validGitName(name string, allowSlash bool) bool {
	if name == "" || len(name) > 128 || strings.HasPrefix(name, "-") || strings.Contains(name, "..") ||
		strings.HasSuffix(name, ".") || !allowSlash && strings.Contains(name, "/") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
		for _, c := range part {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
				return false
			}
		}
	}
	return true
}

func branchOverlap(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}
