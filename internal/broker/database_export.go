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
	"time"
)

const databaseExportCheckRoute = "/v1/wordpress/database-export-check"
const databaseExportLimit = 256 << 20
const maxDatabaseTransferSeconds = 180

func databaseTransferTimeout(site Site) time.Duration {
	if site.DatabaseTransferTimeoutSeconds == 0 {
		return 55 * time.Second
	}
	return time.Duration(site.DatabaseTransferTimeoutSeconds) * time.Second
}

type databaseExportCheck struct {
	State  string `json:"state"`
	Bytes  int64  `json:"bytes,omitempty"`
	Tables int    `json:"tables,omitempty"`
}

// CheckDatabaseExport verifies that the registered production database can be exported.
func (c *Client) CheckDatabaseExport(ctx context.Context, siteID int64, workspace string) (string, int64, error) {
	var result databaseExportCheck
	err := c.call(ctx, databaseExportCheckRoute, request{SiteID: siteID, Path: workspace}, &result)
	if err == responseStatusError(http.StatusNotFound) {
		return "not_configured", 0, nil
	}
	return result.State, result.Bytes, err
}

func (e Engine) checkDatabaseExport(ctx context.Context, site Site) (databaseExportCheck, error) {
	plan, err := e.inspectRefreshSource(ctx, site)
	if err != nil || plan.State != "source_verified" {
		return databaseExportCheck{State: plan.State}, err
	}
	source := site.ProductionDatabase
	input, err := databaseCopyInput(*source)
	if errors.Is(err, ErrDatabaseSocketUnavailable) {
		return databaseExportCheck{State: "source_socket_unavailable"}, nil
	}
	if err != nil {
		return databaseExportCheck{}, err
	}
	defer clear(input)
	transfer, cancel := context.WithTimeout(ctx, databaseTransferTimeout(site))
	defer cancel()
	mount := "type=bind,source=" + source.Socket + ",target=/wordpress-db.sock,readonly,bind-nonrecursive"
	data, err := e.runWordPressRuntime(transfer, site.WPCLIImage, 256, bytes.NewReader(input),
		[]string{"--interactive", "--mount", mount}, "php", "-r", databaseExportCheckScript)
	if err != nil {
		if ctx.Err() == nil && errors.Is(transfer.Err(), context.DeadlineExceeded) {
			return databaseExportCheck{State: "transfer_timeout"}, nil
		}
		return databaseExportCheck{}, err
	}
	var result databaseExportCheck
	if err := json.Unmarshal(data, &result); err != nil ||
		(result.State != "exported" && result.State != "size_limit") ||
		(result.State == "exported" && (result.Bytes <= 0 || result.Bytes > databaseExportLimit)) ||
		(result.State == "size_limit" && result.Bytes != 0) {
		return databaseExportCheck{}, errors.New("invalid database export check response")
	}
	return result, nil
}

const databaseDumpScript = `
[$database, $username, $secret, $limit, $prefix, $home, $site] =
    json_decode(stream_get_contents(STDIN), true, 4, JSON_THROW_ON_ERROR);
function normalized_export_url(string $url): array|false {
    $parts = parse_url($url);
    if ($parts === false || !isset($parts["scheme"], $parts["host"])) {
        return false;
    }
    $parts["host"] = strtolower($parts["host"]);
    $parts["path"] = rtrim($parts["path"] ?? "", "/");
    return $parts;
}
mysqli_report(MYSQLI_REPORT_ERROR | MYSQLI_REPORT_STRICT);
$identityConnection = mysqli_init();
$identityConnection->options(MYSQLI_OPT_CONNECT_TIMEOUT, 4);
$identityConnection->real_connect("localhost", $username, base64_decode($secret, true), $database, 0, "/wordpress-db.sock");
$rows = $identityConnection->query("SELECT option_name, LEFT(option_value, 2049) FROM \x60" . $prefix .
    "options\x60 WHERE option_name IN ('home', 'siteurl') LIMIT 3");
$identity = [];
while ($row = $rows->fetch_row()) {
    if (isset($identity[$row[0]])) {
        exit(2);
    }
    $identity[$row[0]] = $row[1];
}
$identityConnection->close();
if (normalized_export_url($identity["home"] ?? "") !== normalized_export_url($home) ||
    normalized_export_url($identity["siteurl"] ?? "") !== normalized_export_url($site)) {
    exit(2);
}
$args = ["mariadb-dump", "--no-defaults", "--protocol=socket", "--socket=/wordpress-db.sock",
    "--user=" . $username, "--single-transaction", "--quick", "--skip-lock-tables", "--skip-add-locks",
    "--skip-disable-keys", "--skip-triggers", "--skip-routines", "--skip-events", "--skip-add-drop-table", "--hex-blob", "--", $database];
$child = proc_open($args, [0 => ["file", "/dev/null", "r"], 1 => ["pipe", "w"], 2 => ["file", "/dev/null", "w"]],
    $pipes, null, ["PATH" => getenv("PATH"), "MYSQL_PWD" => base64_decode($secret, true)]);
if (!is_resource($child)) {
    exit(2);
}
`

const databaseExportCheckScript = databaseDumpScript + `
$count = 0;
while (!feof($pipes[1])) {
    $data = fread($pipes[1], 65536);
    if ($data === false) {
        fclose($pipes[1]);
        proc_terminate($child);
        proc_close($child);
        exit(2);
    }
    $count += strlen($data);
    if ($count > $limit) {
        fclose($pipes[1]);
        proc_terminate($child);
        proc_close($child);
        echo '{"state":"size_limit"}';
        exit;
    }
}
fclose($pipes[1]);
if (proc_close($child) !== 0 || $count === 0) {
    exit(2);
}
echo json_encode(["state" => "exported", "bytes" => $count], JSON_THROW_ON_ERROR);
`
