// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
)

const databaseRefreshCopyRoute = "/v1/wordpress/database-refresh-copy"

// PrepareDatabaseCandidate requests an isolated database copy and URL rewrite.
func (c *Client) PrepareDatabaseCandidate(ctx context.Context, siteID int64, workspace, key string) (string, error) {
	var result databaseExportCheck
	err := c.call(ctx, databaseRefreshCopyRoute, databaseCopyRequest{request: request{SiteID: siteID, Path: workspace}, Key: key}, &result)
	if err == responseStatusError(http.StatusNotFound) {
		return "candidate_not_configured", nil
	}
	return result.State, err
}

// DatabaseCandidateReceipt checks whether a keyed candidate copy finished.
func (c *Client) DatabaseCandidateReceipt(ctx context.Context, siteID int64, workspace, key string) (bool, error) {
	var result databaseExportCheck
	err := c.call(ctx, databaseRefreshReceiptRoute,
		databaseCopyRequest{request: request{SiteID: siteID, Path: workspace}, Key: key}, &result)
	if err == responseStatusError(http.StatusNotFound) {
		return false, nil
	}
	return result.State == "candidate_prepared", err
}

func (e Engine) copyDatabaseCandidate(ctx context.Context, site Site) (databaseExportCheck, error) {
	if site.DatabaseRefreshCandidate == nil {
		return databaseExportCheck{State: "candidate_not_configured"}, nil
	}
	plan, err := e.planDatabaseRefresh(ctx, site)
	if err != nil || plan.State != "compatible" {
		return databaseExportCheck{State: plan.State}, err
	}
	source := site.ProductionDatabase
	candidate, err := site.DatabaseRefreshCandidate.database(site, e.SyncArtifacts)
	if err != nil {
		return databaseExportCheck{}, err
	}
	sourceInput, err := databaseCopyInput(*source)
	if errors.Is(err, ErrDatabaseSocketUnavailable) {
		return databaseExportCheck{State: "source_socket_unavailable"}, nil
	}
	if err != nil {
		return databaseExportCheck{}, err
	}
	defer clear(sourceInput)
	targetInput, err := databaseCopyInput(candidate)
	if err != nil {
		return databaseExportCheck{}, err
	}
	defer clear(targetInput)

	requestContext := ctx
	ctx, cancel := context.WithTimeout(ctx, databaseTransferTimeout(site))
	defer cancel()
	read, write := io.Pipe()
	defer read.Close()
	defer write.Close()
	exported := make(chan error, 1)
	stream := &databaseCopyStream{output: write}
	go func() {
		err := e.runWordPressCommand(ctx, site.WPCLIImage, bytes.NewReader(sourceInput), stream,
			databaseCopyMount(source.Socket), "php", "-r", databaseExportStreamScript)
		write.CloseWithError(err)
		exported <- err
	}()
	sql := bufio.NewReader(read)
	if _, err := sql.Peek(1); err != nil {
		if exportErr := <-exported; exportErr != nil {
			log.Printf("production database export did not start for site %d: %v", site.ID, exportErr)
		}
		if requestContext.Err() == nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return databaseExportCheck{State: "source_export_timeout"}, nil
		}
		return databaseExportCheck{State: "source_export_not_started"}, nil
	}
	err = e.runWordPressCommand(ctx, site.WPCLIImage, io.MultiReader(bytes.NewReader(targetInput), sql), io.Discard,
		databaseCopyMount(candidate.Socket), "php", "-r", databaseImportScript)
	read.Close()
	if err != nil {
		cancel()
	}
	exportErr := <-exported
	if stream.limitExceeded {
		return databaseExportCheck{State: "copy_size_limit"}, nil
	}
	if (err != nil || exportErr != nil) && requestContext.Err() == nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return databaseExportCheck{State: "copy_transfer_timeout"}, nil
	}
	if err != nil {
		return databaseExportCheck{}, fmt.Errorf("import into staging candidate: %w", err)
	}
	if exportErr != nil {
		return databaseExportCheck{}, fmt.Errorf("export production snapshot: %w", exportErr)
	}
	if stream.bytes == 0 {
		return databaseExportCheck{}, errors.New("database copy received no SQL")
	}

	cancel()
	observed, err := e.inspectDatabase(requestContext, site.WPCLIImage, &candidate, "inventory")
	if err != nil {
		return databaseExportCheck{}, err
	}
	if observed.Unsupported || observed.Tables != plan.SourceTables ||
		!sameDatabaseURL(observed.Home, source.HomeURL) || !sameDatabaseURL(observed.SiteURL, source.SiteURL) {
		return databaseExportCheck{}, errors.New("database copy failed candidate verification")
	}
	if err := e.rewriteCandidateURLs(requestContext, site, candidate, observed); err != nil {
		return databaseExportCheck{}, fmt.Errorf("rewrite staging candidate URLs: %w", err)
	}
	verified, err := e.checkDatabaseIdentity(requestContext, site.WPCLIImage, &candidate)
	if err != nil || verified != "verified" {
		return databaseExportCheck{}, errors.New("rewritten staging candidate identity could not be verified")
	}
	return databaseExportCheck{State: "candidate_prepared", Bytes: stream.bytes, Tables: observed.Tables}, nil
}

func databaseCopyInput(database WordPressDatabase) ([]byte, error) {
	if err := database.checkPaths(); err != nil {
		return nil, err
	}
	password, err := readPrivateCredential(database.PasswordFile, 32)
	if err != nil {
		return nil, err
	}
	defer clear(password)
	data, err := json.Marshal([]any{database.Name, database.User, password, databaseExportLimit, database.TablePrefix, database.HomeURL, database.SiteURL})
	return append(data, '\n'), err
}

func databaseCopyMount(socket string) []string {
	return []string{"--interactive", "--mount", "type=bind,source=" + socket + ",target=/wordpress-db.sock,readonly,bind-nonrecursive"}
}

type databaseCopyStream struct {
	output        io.Writer
	bytes         int64
	limitExceeded bool
}

func (s *databaseCopyStream) Write(data []byte) (int, error) {
	if s.bytes+int64(len(data)) > databaseExportLimit {
		s.limitExceeded = true
		return 0, errors.New("database copy exceeded its byte limit")
	}
	n, err := s.output.Write(data)
	s.bytes += int64(n)
	return n, err
}

const databaseExportStreamScript = databaseDumpScript + `
$sent = stream_copy_to_stream($pipes[1], STDOUT);
fclose($pipes[1]);
if (proc_close($child) !== 0 || $sent === false || $sent === 0) {
    exit(2);
}
`

const databaseImportScript = `
[$database, $username, $secret] = json_decode(fgets(STDIN, 8192), true, 4, JSON_THROW_ON_ERROR);
$args = ["mariadb", "--no-defaults", "--protocol=socket", "--socket=/wordpress-db.sock",
    "--binary-mode", "--skip-reconnect", "--local-infile=0", "--user=" . $username, "--", $database];
$child = proc_open($args, [0 => ["pipe", "r"], 1 => ["file", "/dev/null", "w"], 2 => ["file", "/dev/null", "w"]],
    $pipes, null, ["PATH" => getenv("PATH"), "MYSQL_PWD" => base64_decode($secret, true)]);
if (!is_resource($child)) {
    exit(2);
}
$received = stream_copy_to_stream(STDIN, $pipes[0]);
fclose($pipes[0]);
if (proc_close($child) !== 0 || $received === false || $received === 0) {
    exit(2);
}
`
