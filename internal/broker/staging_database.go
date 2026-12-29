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
const productionDatabaseRoute = "/v1/wordpress/production-database"

// ErrDatabaseSocketUnavailable indicates that a registered database socket could not be reached.
var ErrDatabaseSocketUnavailable = errors.New("WordPress database socket is unavailable")

// ErrDatabaseAccessDenied indicates that database credentials or read grants were refused.
var ErrDatabaseAccessDenied = errors.New("WordPress database access was denied")

var stagingDatabaseName = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)
var stagingDatabaseUser = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,80}$`)
var stagingOptionsPrefix = regexp.MustCompile(`^[A-Za-z0-9_]{1,57}$`)

// WordPressDatabase registers a local SQL socket and expected WordPress identity.
type WordPressDatabase struct {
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
	return c.databaseState(ctx, stagingDatabaseRoute, siteID, workspace)
}

// ProductionDatabaseState checks the WordPress identity of the registered production database.
func (c *Client) ProductionDatabaseState(ctx context.Context, siteID int64, workspace string) (string, error) {
	return c.databaseState(ctx, productionDatabaseRoute, siteID, workspace)
}

func (c *Client) databaseState(ctx context.Context, route string, siteID int64, workspace string) (string, error) {
	var result struct {
		State string `json:"state"`
	}
	err := c.call(ctx, route, request{SiteID: siteID, Path: workspace}, &result)
	if err == responseStatusError(http.StatusNotFound) {
		return "", nil
	}
	if err == responseStatusError(http.StatusFailedDependency) {
		return "", ErrDatabaseSocketUnavailable
	}
	if err == responseStatusError(http.StatusUnprocessableEntity) {
		return "", ErrDatabaseAccessDenied
	}
	return result.State, err
}

func (d WordPressDatabase) validate(site Site, artifacts string) error {
	if site.WPCLIImage == "" || !stagingDatabaseName.MatchString(d.Name) || !stagingDatabaseUser.MatchString(d.User) ||
		!stagingOptionsPrefix.MatchString(d.TablePrefix) {
		return errors.New("WordPress database requires a pinned WP-CLI image and valid database, user, and table prefix")
	}
	if _, err := healthURL(d.HomeURL); err != nil {
		return errors.New("invalid WordPress database home URL")
	}
	if _, err := healthURL(d.SiteURL); err != nil {
		return errors.New("invalid WordPress database site URL")
	}
	for _, filename := range []string{d.Socket, d.PasswordFile} {
		if !filepath.IsAbs(filename) || filepath.Clean(filename) != filename ||
			strings.ContainsAny(filename, ",:\"\r\n\x00") || overlap(filename, site.Host) ||
			(site.Source != "" && overlap(filename, site.Source)) || (artifacts != "" && overlap(filename, artifacts)) {
			return errors.New("WordPress database requires protected socket and password paths outside site and artifact directories")
		}
	}
	if d.Socket == d.PasswordFile {
		return errors.New("WordPress database socket and password must use different paths")
	}
	return nil
}

func (d WordPressDatabase) checkPaths() error {
	for _, filename := range []string{d.Socket, d.PasswordFile} {
		dir := filepath.Dir(filename)
		if err := safeDirectory(dir); err != nil {
			return err
		}
		info, err := os.Lstat(dir)
		if err != nil || info.Mode().Perm()&0022 != 0 {
			return errors.New("WordPress database parent directory must be protected")
		}
		owner, ok := info.Sys().(*syscall.Stat_t)
		if !ok || (owner.Uid != 0 && int(owner.Uid) != os.Geteuid()) {
			return errors.New("WordPress database parent directory owner is not trusted")
		}
	}
	info, err := os.Lstat(d.Socket)
	if errors.Is(err, os.ErrNotExist) || (err == nil && info.Mode()&os.ModeSocket == 0) {
		return ErrDatabaseSocketUnavailable
	}
	if err != nil {
		return err
	}
	return nil
}

func (e Engine) checkDatabaseIdentity(ctx context.Context, image string, d *WordPressDatabase) (string, error) {
	if d == nil {
		return "not_configured", nil
	}
	data, err := e.inspectDatabase(ctx, image, d, "identity")
	if err != nil {
		return "", err
	}
	if !sameDatabaseURL(data.Home, d.HomeURL) || !sameDatabaseURL(data.SiteURL, d.SiteURL) {
		return "identity_mismatch", nil
	}
	return "verified", nil
}

type databaseInspection struct {
	Home              string `json:"home"`
	SiteURL           string `json:"siteurl"`
	Tables            int    `json:"tables"`
	Unsupported       bool   `json:"unsupported"`
	Multisite         bool   `json:"multisite"`
	SocketUnavailable bool   `json:"socket_unavailable"`
	AccessDenied      bool   `json:"access_denied"`
}

func (e Engine) inspectDatabase(ctx context.Context, image string, d *WordPressDatabase, mode string) (databaseInspection, error) {
	var result databaseInspection
	if err := d.checkPaths(); err != nil {
		return result, err
	}
	password, err := readPrivateCredential(d.PasswordFile, 32)
	if err != nil {
		return result, err
	}
	defer clear(password)
	input, err := json.Marshal([]any{d.Name, d.User, password, d.TablePrefix, mode})
	if err != nil {
		return result, err
	}
	defer clear(input)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	mount := "type=bind,source=" + d.Socket + ",target=/wordpress-db.sock,readonly,bind-nonrecursive"
	data, err := e.runWordPressRuntime(ctx, image, 8192, bytes.NewReader(input),
		[]string{"--interactive", "--mount", mount}, "php", "-r", databaseIdentityScript)
	if err != nil {
		return result, err
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return result, errors.New("invalid WordPress database identity response")
	}
	if result.SocketUnavailable {
		return result, ErrDatabaseSocketUnavailable
	}
	if result.AccessDenied {
		return result, ErrDatabaseAccessDenied
	}
	return result, nil
}

func sameDatabaseURL(value, expected string) bool {
	observedURL, err := healthURL(value)
	expectedURL, expectedErr := healthURL(expected)
	return err == nil && expectedErr == nil &&
		strings.TrimSuffix(observedURL.String(), "/") == strings.TrimSuffix(expectedURL.String(), "/")
}

const databaseIdentityScript = `
[$database, $username, $secret, $prefix, $mode] = json_decode(stream_get_contents(STDIN), true, 4, JSON_THROW_ON_ERROR);
mysqli_report(MYSQLI_REPORT_ERROR | MYSQLI_REPORT_STRICT);
$db = mysqli_init();
$db->options(MYSQLI_OPT_CONNECT_TIMEOUT, 4);
try {
    $db->real_connect("localhost", $username, base64_decode($secret, true), $database, 0, "/wordpress-db.sock");
} catch (mysqli_sql_exception $failure) {
    if (in_array($failure->getCode(), [2002, 2003, 2006, 2013, 2055], true)) {
        echo '{"socket_unavailable":true}';
        exit;
    }
    if (in_array($failure->getCode(), [1044, 1045], true)) {
        echo '{"access_denied":true}';
        exit;
    }
    throw $failure;
}
$db->begin_transaction(MYSQLI_TRANS_START_READ_ONLY);
if ($mode !== "identity") {
    $grant = $db->query("SELECT 1 FROM information_schema.SCHEMA_PRIVILEGES WHERE TABLE_SCHEMA = DATABASE() AND PRIVILEGE_TYPE = 'SELECT' AND GRANTEE = CONCAT(QUOTE(SUBSTRING_INDEX(CURRENT_USER(), '@', 1)), '@', QUOTE(SUBSTRING_INDEX(CURRENT_USER(), '@', -1))) LIMIT 1");
    if ($grant->num_rows !== 1) {
        echo '{"access_denied":true}';
        exit;
    }
}
if ($mode === "candidate") {
    $result = $db->query("SELECT
        (SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE()) +
        (SELECT COUNT(*) FROM information_schema.ROUTINES WHERE ROUTINE_SCHEMA = DATABASE()) +
        (SELECT COUNT(*) FROM information_schema.EVENTS WHERE EVENT_SCHEMA = DATABASE())");
    $count = (int) $result->fetch_row()[0];
    $db->rollback();
    echo json_encode(["tables" => $count], JSON_THROW_ON_ERROR);
    exit;
}
$result = $db->query("SELECT option_name, LEFT(option_value, 2049) FROM \x60" . $prefix . "options\x60 WHERE option_name IN ('home', 'siteurl') LIMIT 3");
$identity = [];
while ($row = $result->fetch_row()) {
    if (array_key_exists($row[0], $identity)) {
        exit(2);
    }
    $identity[$row[0]] = $row[1];
}
if ($mode === "inventory") {
    $tables = $db->query("SELECT TABLE_NAME, TABLE_TYPE, ENGINE FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE() LIMIT 1025");
    $identity["tables"] = $tables->num_rows;
    $without_keys = $db->query("SELECT 1 FROM information_schema.TABLES AS t WHERE t.TABLE_SCHEMA = DATABASE()
        AND NOT EXISTS (SELECT 1 FROM information_schema.STATISTICS AS i WHERE i.TABLE_SCHEMA = t.TABLE_SCHEMA
            AND i.TABLE_NAME = t.TABLE_NAME AND i.INDEX_NAME = 'PRIMARY') LIMIT 1");
    $identity["unsupported"] = $tables->num_rows > 1024 || $without_keys->num_rows > 0;
    while ($table = $tables->fetch_row()) {
        if (in_array($table[0], [$prefix . "blogs", $prefix . "site", $prefix . "sitemeta"], true)) {
            $identity["multisite"] = true;
            $identity["unsupported"] = true;
        }
        if ($table[1] !== "BASE TABLE" || $table[2] !== "InnoDB" ||
            !str_starts_with($table[0], $prefix) || !preg_match('/^[a-zA-Z0-9_]{1,64}$/D', $table[0])) {
            $identity["unsupported"] = true;
        }
    }
}
$db->rollback();
echo json_encode((object) $identity, JSON_THROW_ON_ERROR);
`
