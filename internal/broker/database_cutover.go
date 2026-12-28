// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

const databaseCutoverPlanRoute = "/v1/wordpress/database-cutover-plan"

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
}

func (e Engine) planDatabaseCutover(ctx context.Context, site Site, key string) (databaseCutoverPlan, error) {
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
	verified, err := e.verifyDatabaseCandidate(ctx, site, key)
	if err != nil || verified.State != "candidate_verified" {
		return databaseCutoverPlan{State: verified.State}, err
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
		password, staging.TablePrefix, verified.Tables})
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
	return result, nil
}

const databaseCutoverPlanScript = `
[$active, $candidate, $previous, $user, $secret, $prefix, $expected] =
    json_decode(stream_get_contents(STDIN), true, 4, JSON_THROW_ON_ERROR);
function report_state($state) {
    echo json_encode(["state" => $state], JSON_THROW_ON_ERROR);
    exit;
}
mysqli_report(MYSQLI_REPORT_ERROR | MYSQLI_REPORT_STRICT);
$db = mysqli_init();
$db->options(MYSQLI_OPT_CONNECT_TIMEOUT, 4);
$db->real_connect("localhost", $user, base64_decode($secret, true), $previous, 0, "/wordpress-db.sock");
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
echo json_encode(["state" => "cutover_compatible", "active_tables" => count($live),
    "candidate_tables" => count($next)], JSON_THROW_ON_ERROR);
`
