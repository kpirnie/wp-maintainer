// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const stagingDatabaseRoute = "/v1/wordpress/staging-database"

var stagingDatabaseName = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)
var stagingDatabaseUser = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,80}$`)
var stagingOptionsPrefix = regexp.MustCompile(`^[A-Za-z0-9_]{1,57}$`)

// StagingDatabase registers the local SQL socket and expected WordPress identity.
type StagingDatabase struct {
	Socket       string `json:"socket"`
	Name         string `json:"name"`
	User         string `json:"user"`
	PasswordFile string `json:"password_file"`
	TablePrefix  string `json:"table_prefix"`
	HomeURL      string `json:"home_url"`
	SiteURL      string `json:"site_url"`
}

// StagingDatabaseState reports the saved WordPress identity at the site's registered staging database.
func (c *Client) StagingDatabaseState(ctx context.Context, siteID int64, workspace string) (string, error) {
	var result struct {
		State string `json:"state"`
	}
	err := c.call(ctx, stagingDatabaseRoute, request{SiteID: siteID, Path: workspace}, &result)
	if err == responseStatusError(http.StatusNotFound) {
		return "", nil
	}
	return result.State, err
}

func (d StagingDatabase) validate(site Site, artifacts string) error {
	if site.WPCLIImage == "" || !stagingDatabaseName.MatchString(d.Name) || !stagingDatabaseUser.MatchString(d.User) ||
		!stagingOptionsPrefix.MatchString(d.TablePrefix) {
		return errors.New("staging database requires a pinned WP-CLI image and valid database, user, and table prefix")
	}
	if _, err := healthURL(d.HomeURL); err != nil {
		return errors.New("invalid staging database home URL")
	}
	if _, err := healthURL(d.SiteURL); err != nil {
		return errors.New("invalid staging database site URL")
	}
	if production, ok := site.Health["production"]; ok &&
		(sameDatabaseURL(d.HomeURL, production.URL) || sameDatabaseURL(d.SiteURL, production.URL)) {
		return errors.New("staging database URLs overlap the registered production health URL")
	}
	for _, filename := range []string{d.Socket, d.PasswordFile} {
		if !filepath.IsAbs(filename) || filepath.Clean(filename) != filename ||
			strings.ContainsAny(filename, ",:\"\r\n\x00") || overlap(filename, site.Host) ||
			(site.Source != "" && overlap(filename, site.Source)) || (artifacts != "" && overlap(filename, artifacts)) {
			return errors.New("staging database requires protected socket and password paths outside site and artifact directories")
		}
	}
	if d.Socket == d.PasswordFile {
		return errors.New("staging database socket and password must use different paths")
	}
	return nil
}

func (d StagingDatabase) checkPaths() error {
	for _, filename := range []string{d.Socket, d.PasswordFile} {
		dir := filepath.Dir(filename)
		if err := safeDirectory(dir); err != nil {
			return err
		}
		info, err := os.Lstat(dir)
		if err != nil || info.Mode().Perm()&0022 != 0 {
			return errors.New("staging database parent directory must be protected")
		}
		owner, ok := info.Sys().(*syscall.Stat_t)
		if !ok || (owner.Uid != 0 && int(owner.Uid) != os.Geteuid()) {
			return errors.New("staging database parent directory owner is not trusted")
		}
	}
	info, err := os.Lstat(d.Socket)
	if err != nil || info.Mode()&os.ModeSocket == 0 {
		return errors.New("staging database requires a real Unix socket")
	}
	return nil
}

func (e Engine) checkStagingDatabase(ctx context.Context, site Site) (string, error) {
	d := site.StagingDatabase
	if d == nil {
		return "not_configured", nil
	}
	if err := d.checkPaths(); err != nil {
		return "", err
	}
	password, err := readPrivateCredential(d.PasswordFile, 32)
	if err != nil {
		return "", err
	}
	defer clear(password)
	input, err := json.Marshal([]any{d.Name, d.User, password, d.TablePrefix})
	if err != nil {
		return "", err
	}
	defer clear(input)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	mount := "type=bind,source=" + d.Socket + ",target=/staging-db.sock,readonly,bind-nonrecursive"
	data, err := e.runWordPressRuntime(ctx, site.WPCLIImage, 8192, bytes.NewReader(input),
		[]string{"--interactive", "--mount", mount}, "php", "-r", stagingDatabaseIdentityScript)
	if err != nil {
		return "", err
	}
	var identity map[string]string
	if err := json.Unmarshal(data, &identity); err != nil {
		return "", errors.New("invalid staging database identity response")
	}
	if !sameDatabaseURL(identity["home"], d.HomeURL) || !sameDatabaseURL(identity["siteurl"], d.SiteURL) {
		return "identity_mismatch", nil
	}
	return "verified", nil
}

func sameDatabaseURL(value, expected string) bool {
	observedURL, err := healthURL(value)
	expectedURL, expectedErr := healthURL(expected)
	return err == nil && expectedErr == nil &&
		strings.TrimSuffix(observedURL.String(), "/") == strings.TrimSuffix(expectedURL.String(), "/")
}

const stagingDatabaseIdentityScript = `
[$database, $username, $secret, $prefix] = json_decode(stream_get_contents(STDIN), true, 4, JSON_THROW_ON_ERROR);
mysqli_report(MYSQLI_REPORT_ERROR | MYSQLI_REPORT_STRICT);
$db = mysqli_init();
$db->options(MYSQLI_OPT_CONNECT_TIMEOUT, 4);
$db->real_connect("localhost", $username, base64_decode($secret, true), $database, 0, "/staging-db.sock");
$db->begin_transaction(MYSQLI_TRANS_START_READ_ONLY);
$result = $db->query("SELECT option_name, LEFT(option_value, 2049) FROM \x60" . $prefix . "options\x60 WHERE option_name IN ('home', 'siteurl') LIMIT 3");
$identity = [];
while ($row = $result->fetch_row()) {
    if (array_key_exists($row[0], $identity)) {
        exit(2);
    }
    $identity[$row[0]] = $row[1];
}
$db->rollback();
echo json_encode((object) $identity, JSON_THROW_ON_ERROR);
`
