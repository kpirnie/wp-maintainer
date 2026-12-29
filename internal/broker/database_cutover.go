// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const databaseCutoverReadinessRoute = "/v1/wordpress/database-cutover-readiness"
const databaseCutoverPlanRoute = "/v1/wordpress/database-cutover-plan"
const databaseCutoverRoute = "/v1/wordpress/database-cutover"
const databaseCutoverReceiptRoute = "/v1/wordpress/database-cutover-receipt"

// DatabaseCutover registers a dedicated staging account and a schema for the displaced tables.
type DatabaseCutover struct {
	PreviousSchema string `json:"previous_schema"`
	User           string `json:"user"`
	PasswordFile   string `json:"password_file"`
}

func (c DatabaseCutover) database(site Site, artifacts string) (WordPressDatabase, error) {
	if site.DatabaseRefreshCandidate == nil {
		return WordPressDatabase{}, errors.New("database cutover requires a staging candidate registration")
	}
	candidate, err := site.DatabaseRefreshCandidate.database(site, artifacts)
	if err != nil {
		return WordPressDatabase{}, err
	}
	staging, source := site.StagingDatabase, site.ProductionDatabase
	if strings.EqualFold(c.PreviousSchema, staging.Name) || strings.EqualFold(c.PreviousSchema, candidate.Name) ||
		c.User == staging.User || c.User == candidate.User || c.PasswordFile == staging.PasswordFile ||
		c.PasswordFile == candidate.PasswordFile || c.PasswordFile == source.PasswordFile {
		return WordPressDatabase{}, errors.New("database cutover requires a separate staging account, credential file, and previous schema")
	}
	candidate.Name, candidate.User, candidate.PasswordFile = c.PreviousSchema, c.User, c.PasswordFile
	return candidate, candidate.validate(site, artifacts)
}

type databaseCutoverPlan struct {
	State           string `json:"state"`
	ActiveTables    int    `json:"active_tables,omitempty"`
	CandidateTables int    `json:"candidate_tables,omitempty"`
	PreviousTables  int    `json:"previous_tables,omitempty"`
	SQLCode         int    `json:"sql_code,omitempty"`
}

// DatabaseCutoverReadiness checks staging capacity before candidate preparation.
func (c *Client) DatabaseCutoverReadiness(ctx context.Context, siteID int64, workspace string) (string, error) {
	return c.requestDatabaseCutover(ctx, databaseCutoverReadinessRoute, siteID, workspace, "")
}

// CheckDatabaseCutover revalidates the candidate without moving any tables.
func (c *Client) CheckDatabaseCutover(ctx context.Context, siteID int64, workspace, key string) (string, error) {
	return c.requestDatabaseCutover(ctx, databaseCutoverPlanRoute, siteID, workspace, key)
}

// ApplyDatabaseCutover moves the prepared candidate into the existing staging schema.
func (c *Client) ApplyDatabaseCutover(ctx context.Context, siteID int64, workspace, key string) (string, error) {
	return c.requestDatabaseCutover(ctx, databaseCutoverRoute, siteID, workspace, key)
}

// DatabaseCutoverReceipt reports whether the broker recorded a completed swap.
func (c *Client) DatabaseCutoverReceipt(ctx context.Context, siteID int64, workspace, key string) (bool, error) {
	state, err := c.requestDatabaseCutover(ctx, databaseCutoverReceiptRoute, siteID, workspace, key)
	if err == responseStatusError(http.StatusNotFound) {
		return false, nil
	}
	return state == "cutover_applied", err
}

func (c *Client) requestDatabaseCutover(ctx context.Context, route string, siteID int64, workspace, key string) (string, error) {
	var result databaseCutoverPlan
	err := c.call(ctx, route, databaseCopyRequest{request: request{SiteID: siteID, Path: workspace}, Key: key}, &result)
	return result.State, err
}

func (e Engine) databaseCutover(ctx context.Context, site Site, key string, activate bool) (databaseCutoverPlan, error) {
	if site.DatabaseCutover == nil {
		return databaseCutoverPlan{State: "cutover_not_configured"}, nil
	}
	active, err := e.checkDatabaseIdentity(ctx, site.WPCLIImage, site.StagingDatabase)
	if err != nil {
		return databaseCutoverPlan{}, err
	}
	if active != "verified" {
		return databaseCutoverPlan{State: "active_identity_mismatch"}, nil
	}
	var expectedTables int
	if key != "" {
		verified, err := e.verifyDatabaseCandidate(ctx, site, key)
		if err != nil || verified.State != "candidate_verified" {
			return databaseCutoverPlan{State: verified.State}, err
		}
		expectedTables = verified.Tables
	} else if activate {
		return databaseCutoverPlan{}, errors.New("database cutover requires a prepared candidate receipt")
	}
	previous, err := site.DatabaseCutover.database(site, e.SyncArtifacts)
	if err != nil {
		return databaseCutoverPlan{}, err
	}
	if err := previous.checkPaths(); err != nil {
		return databaseCutoverPlan{}, err
	}
	password, err := readPrivateCredential(previous.PasswordFile, 32)
	if err != nil {
		return databaseCutoverPlan{}, err
	}
	defer clear(password)
	staging := site.StagingDatabase
	input, err := json.Marshal([]any{staging.Name, site.DatabaseRefreshCandidate.Name, previous.Name, previous.User,
		password, staging.TablePrefix, expectedTables, activate, staging.HomeURL, staging.SiteURL})
	if err != nil {
		return databaseCutoverPlan{}, err
	}
	defer clear(input)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	data, err := e.runWordPressRuntime(ctx, site.WPCLIImage, 512, bytes.NewReader(input),
		databaseCopyMount(previous.Socket), "php", "-r", databaseCutoverPlanScript)
	if err != nil {
		return databaseCutoverPlan{}, err
	}
	var result databaseCutoverPlan
	if err := json.Unmarshal(data, &result); err != nil {
		return databaseCutoverPlan{}, errors.New("invalid database cutover plan response")
	}
	if result.SQLCode != 0 {
		return databaseCutoverPlan{}, fmt.Errorf("staging table rename returned SQL code %d", result.SQLCode)
	}
	return result, nil
}

const databaseCutoverPlanScript = `
[$active, $candidate, $previous, $user, $secret, $prefix, $expected, $activate, $home, $site] =
    json_decode(stream_get_contents(STDIN), true, 4, JSON_THROW_ON_ERROR);
function report_state($state) {
    echo json_encode(["state" => $state], JSON_THROW_ON_ERROR);
    exit;
}
mysqli_report(MYSQLI_REPORT_ERROR | MYSQLI_REPORT_STRICT);
$db = mysqli_init();
$db->options(MYSQLI_OPT_CONNECT_TIMEOUT, 4);
$db->real_connect("localhost", $user, base64_decode($secret, true), $previous, 0, "/wordpress-db.sock");
if ($activate) {
    $lock = "wpm-db-" . substr(hash("sha256", $active), 0, 48);
    $locked = $db->query("SELECT GET_LOCK('" . $lock . "', 0)")->fetch_row()[0];
    if ($locked !== "1" && $locked !== 1) {
        report_state("cutover_busy");
    }
}
$version = $db->query("SELECT VERSION()")->fetch_row()[0];
if (!preg_match('/^([0-9]+\.[0-9]+\.[0-9]+)-MariaDB(?:-|$)/i', $version, $match) ||
    version_compare($match[1], "10.6.1", "<")) {
    report_state("server_unsupported");
}
foreach ([$active, $candidate, $previous] as $schema) {
    $quote = "'" . $schema . "'";
    $grant = $db->query("SELECT 1 FROM information_schema.SCHEMA_PRIVILEGES WHERE TABLE_SCHEMA = " . $quote .
        " AND PRIVILEGE_TYPE = 'SELECT' AND GRANTEE = CONCAT(QUOTE(SUBSTRING_INDEX(CURRENT_USER(), '@', 1)), '@', QUOTE(SUBSTRING_INDEX(CURRENT_USER(), '@', -1))) LIMIT 1");
    if ($grant->num_rows !== 1) {
        report_state("schema_access_missing");
    }
}
function table_names(mysqli $db, string $schema, string $prefix): array {
    $rows = $db->query("SELECT TABLE_NAME, TABLE_TYPE, ENGINE FROM information_schema.TABLES WHERE TABLE_SCHEMA = '" .
        $schema . "' ORDER BY TABLE_NAME LIMIT 1025");
    if ($rows->num_rows > 1024) {
        report_state("schema_unsupported");
    }
    $names = [];
    while ($row = $rows->fetch_row()) {
        if ($row[1] !== "BASE TABLE" || $row[2] !== "InnoDB" || !str_starts_with($row[0], $prefix) ||
            !preg_match('/^[A-Za-z0-9_]{1,64}$/D', $row[0])) {
            report_state("schema_unsupported");
        }
        $names[] = $row[0];
    }
    return $names;
}
if (table_names($db, $previous, $prefix) !== []) {
    report_state("previous_schema_occupied");
}
$live = table_names($db, $active, $prefix);
$next = table_names($db, $candidate, $prefix);
if ($expected === 0 && $next !== []) {
    report_state("candidate_occupied");
}
if ($live === [] || count($next) !== $expected) {
    report_state("schema_changed");
}
$schemas = "'" . $active . "','" . $candidate . "','" . $previous . "'";
$objects = $db->query("SELECT
    EXISTS (SELECT 1 FROM information_schema.KEY_COLUMN_USAGE WHERE REFERENCED_TABLE_NAME IS NOT NULL
        AND (TABLE_SCHEMA IN (" . $schemas . ") OR REFERENCED_TABLE_SCHEMA IN (" . $schemas . "))) OR
    EXISTS (SELECT 1 FROM information_schema.TRIGGERS WHERE TRIGGER_SCHEMA IN (" . $schemas . ")) OR
    EXISTS (SELECT 1 FROM information_schema.ROUTINES WHERE ROUTINE_SCHEMA IN (" . $schemas . ")) OR
    EXISTS (SELECT 1 FROM information_schema.EVENTS WHERE EVENT_SCHEMA IN (" . $schemas . "))");
if ((int) $objects->fetch_row()[0] !== 0) {
    report_state("schema_unsupported");
}
function identity_matches(mysqli $db, string $schema, string $prefix, string $home, string $site): bool {
    $rows = $db->query("SELECT option_name, LEFT(option_value, 2049) FROM \x60" . $schema . "\x60.\x60" .
        $prefix . "options\x60 WHERE option_name IN ('home','siteurl') LIMIT 3");
    $map = [];
    while ($row = $rows->fetch_row()) {
        if (isset($map[$row[0]])) {
            return false;
        }
        $map[$row[0]] = $row[1];
    }
    return rtrim($map["home"] ?? "", "/") === rtrim($home, "/") &&
        rtrim($map["siteurl"] ?? "", "/") === rtrim($site, "/");
}
if ($expected === 0) {
    if (!identity_matches($db, $active, $prefix, $home, $site)) {
        report_state("identity_changed");
    }
    report_state("cutover_ready");
}
if (!identity_matches($db, $active, $prefix, $home, $site) ||
    !identity_matches($db, $candidate, $prefix, $home, $site)) {
    report_state("identity_changed");
}
if ($activate) {
    $moves = [];
    foreach ($live as $name) {
        $moves[] = "\x60" . $active . "\x60.\x60" . $name . "\x60 TO \x60" . $previous . "\x60.\x60" . $name . "\x60";
    }
    foreach ($next as $name) {
        $moves[] = "\x60" . $candidate . "\x60.\x60" . $name . "\x60 TO \x60" . $active . "\x60.\x60" . $name . "\x60";
    }
    $db->query("SET SESSION lock_wait_timeout = 5");
    try {
        $db->query("RENAME TABLE " . implode(", ", $moves));
    } catch (mysqli_sql_exception $failure) {
        echo json_encode(["sql_code" => $failure->getCode()], JSON_THROW_ON_ERROR);
        exit;
    }
    if (table_names($db, $active, $prefix) !== $next || table_names($db, $previous, $prefix) !== $live ||
        table_names($db, $candidate, $prefix) !== [] || !identity_matches($db, $active, $prefix, $home, $site)) {
        exit(2);
    }
    echo json_encode(["state" => "cutover_applied", "active_tables" => count($next),
        "previous_tables" => count($live)], JSON_THROW_ON_ERROR);
    exit;
}
echo json_encode(["state" => "cutover_compatible", "active_tables" => count($live),
    "candidate_tables" => count($next)], JSON_THROW_ON_ERROR);
`
