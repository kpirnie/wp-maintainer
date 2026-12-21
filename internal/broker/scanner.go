// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/malwarescanner"
)

// ScannerImage pins the scanner image that emits report schema version 1.
const ScannerImage = "ghcr.io/kpirnie/wp-malware-scanner@sha256:47ccea989d133b7a3296838f3f7714e62f3e95e9a712f8df8ee3a84c0ea238d4"

const scannerRoute = "/v1/files/malware-scan"
const scannerReadinessRoute = "/v1/files/malware-scan-ready"
const scanTimeout = 5 * time.Minute

// ErrScannerImageMissing indicates that the pinned scanner image is absent from local storage.
var ErrScannerImageMissing = errors.New("the pinned malware scanner image is missing from local Podman storage")

var reportName = regexp.MustCompile("^wp-malware-scan-site-[0-9]{8}-[0-9]{6}-([a-f0-9]{32})[.]json$")

// ScannerReady checks whether the pinned image is already in the broker's local image store.
func (c *Client) ScannerReady(ctx context.Context, siteID int64, workspace string) (bool, error) {
	var result struct {
		Ready bool `json:"ready"`
	}
	err := c.call(ctx, scannerReadinessRoute, request{SiteID: siteID, Path: workspace}, &result)
	return result.Ready, err
}

func (e Engine) imageReady(ctx context.Context, image string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, e.Binary, "image", "exists", image)
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	var exited *exec.ExitError
	if ctx.Err() == nil && errors.As(err, &exited) && exited.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

func (e Engine) scanFiles(ctx context.Context, workspace string) (malwarescanner.Result, error) {
	if err := safeDirectory(workspace); err != nil {
		return malwarescanner.Result{}, err
	}
	reportDir, err := os.MkdirTemp("", "wpm-scanner-")
	if err != nil {
		return malwarescanner.Result{}, err
	}
	defer os.RemoveAll(reportDir)
	if !filepath.IsAbs(reportDir) || strings.ContainsAny(reportDir, ",:\"\r\n\x00") {
		return malwarescanner.Result{}, errors.New("invalid scanner scratch directory")
	}
	var suffix [12]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return malwarescanner.Result{}, err
	}
	name := e.prefix() + hex.EncodeToString(suffix[:])
	ctx, cancel := context.WithTimeout(ctx, scanTimeout)
	defer cancel()
	args := []string{"run", "--rm", "--name", name,
		"--label", "io.podnest.wp-maintainer.broker=" + e.Owner,
		"--pull=never", "--network=none", "--read-only", "--image-volume=ignore", "--cap-drop=ALL",
		"--security-opt=no-new-privileges", "--pids-limit=64", "--memory=1g", "--cpus=1",
		"--userns=keep-id", "--user", strconv.Itoa(os.Geteuid()) + ":" + strconv.Itoa(os.Getegid()),
		"--mount", "type=bind,source=" + workspace + ",target=/scan/site,readonly,bind-nonrecursive",
		"--mount", "type=bind,source=" + reportDir + ",target=/scan/reports,bind-nonrecursive",
		"--env", "AI_PROVIDER=none", "--env", "REPORT_FORMATS=json", "--env", "CLAMAV_ENABLED=false",
		"--env", "SCAN_WORKERS=2", "--env", "HTTP_TIMEOUT=3", ScannerImage,
	}
	cmd := exec.CommandContext(ctx, e.Binary, args...)
	// The scanner can log paths or finding details. Return only validated summary fields.
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	cmd.WaitDelay = 2 * time.Second
	started := time.Now()
	err = cmd.Run()
	finished := time.Now()
	exit := 0
	if err != nil {
		var exited *exec.ExitError
		if ctx.Err() != nil || !errors.As(err, &exited) || exited.ExitCode() < 1 || exited.ExitCode() > 2 {
			clean, stop := context.WithTimeout(context.Background(), 10*time.Second)
			defer stop()
			if cleanupErr := e.remove(clean, name); cleanupErr != nil {
				return malwarescanner.Result{}, fmt.Errorf("cleanup malware scanner workload: %w", cleanupErr)
			}
			if ctx.Err() == nil && exited != nil && exited.ExitCode() == 125 {
				if ready, probeErr := e.imageReady(ctx, ScannerImage); probeErr == nil && !ready {
					return malwarescanner.Result{}, ErrScannerImageMissing
				}
			}
			return malwarescanner.Result{}, fmt.Errorf("malware scanner workload failed: %w", err)
		}
		exit = exited.ExitCode()
	}
	return readScannerReport(reportDir, exit, malwarescanner.Expected{
		Started: started, Finished: finished, Filesystem: "/scan/site", AIProvider: "none",
	})
}

func readScannerReport(directory string, exit int, expected malwarescanner.Expected) (malwarescanner.Result, error) {
	dir, err := os.Open(directory)
	if err != nil {
		return malwarescanner.Result{}, err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(2)
	if err != nil && err != io.EOF {
		return malwarescanner.Result{}, err
	}
	if len(names) != 1 {
		return malwarescanner.Result{}, errors.New("scanner did not publish exactly one JSON report")
	}
	match := reportName.FindStringSubmatch(names[0])
	if match == nil {
		return malwarescanner.Result{}, errors.New("scanner report filename is invalid")
	}
	file, err := os.OpenFile(filepath.Join(directory, names[0]), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return malwarescanner.Result{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return malwarescanner.Result{}, errors.New("scanner report must be a regular file")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 {
		return malwarescanner.Result{}, errors.New("scanner report must have a single link")
	}
	result, err := malwarescanner.Parse(file, exit, expected)
	if err == nil && result.ScanID != match[1] {
		return malwarescanner.Result{}, errors.New("scanner report ID does not match its filename")
	}
	return result, err
}
