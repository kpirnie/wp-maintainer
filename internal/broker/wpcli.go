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
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const wpCLIReadinessRoute = "/v1/wordpress/cli-ready"

var wpCLIImage = regexp.MustCompile(`^[a-z0-9][a-z0-9./:_-]*@sha256:[a-f0-9]{64}$`)
var wpCLIVersion = regexp.MustCompile(`^WP-CLI ([0-9]+[.][0-9]+[.][0-9]+(?:[-+][a-zA-Z0-9.+-]+)?)$`)

// WPCLIReadiness describes whether the local broker can run WP-CLI.
type WPCLIReadiness struct {
	State   string `json:"state"`
	Version string `json:"version,omitempty"`
}

// WordPressCLI checks the site's registered WP-CLI image without opening WordPress.
func (c *Client) WordPressCLI(ctx context.Context, siteID int64, workspace string) (WPCLIReadiness, error) {
	var result WPCLIReadiness
	err := c.call(ctx, wpCLIReadinessRoute, request{SiteID: siteID, Path: workspace}, &result)
	if err == responseStatusError(http.StatusNotFound) {
		return WPCLIReadiness{}, nil
	}
	return result, err
}

func (e Engine) checkWPCLI(ctx context.Context, image string) (WPCLIReadiness, error) {
	if image == "" {
		return WPCLIReadiness{State: "not_configured"}, nil
	}
	ready, err := e.imageReady(ctx, image)
	if err != nil {
		return WPCLIReadiness{}, err
	}
	if !ready {
		return WPCLIReadiness{State: "image_missing"}, nil
	}

	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var suffix [12]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return WPCLIReadiness{}, err
	}
	name := e.prefix() + hex.EncodeToString(suffix[:])
	uid := strconv.Itoa(os.Geteuid())
	gid := strconv.Itoa(os.Getegid())
	out := cappedBuffer{limit: 1024}
	cmd := exec.CommandContext(ctx, e.Binary, "run", "--rm", "--name", name,
		"--label", "io.podnest.wp-maintainer.broker="+e.Owner,
		"--pull=never", "--network=none", "--read-only", "--image-volume=ignore", "--cap-drop=ALL",
		"--security-opt=no-new-privileges", "--pids-limit=32", "--memory=128m", "--cpus=0.50",
		"--userns=keep-id", "--user", uid+":"+gid, "--workdir", "/",
		"--env", "HOME=/tmp", "--env", "WP_CLI_CONFIG_PATH=/dev/null",
		"--entrypoint", "wp", image, "--skip-packages", "cli", "version")
	cmd.Stdout, cmd.Stderr = &out, io.Discard
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		clean, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if cleanupErr := e.remove(clean, name); cleanupErr != nil {
			return WPCLIReadiness{}, fmt.Errorf("cleanup WP-CLI workload %s: %w", name, cleanupErr)
		}
		return WPCLIReadiness{}, fmt.Errorf("WP-CLI workload failed: %w", err)
	}
	version := wpCLIVersion.FindStringSubmatch(strings.TrimSpace(out.data.String()))
	if out.overflow || len(version) == 0 || len(version[1]) > 64 {
		return WPCLIReadiness{}, errors.New("unexpected WP-CLI version output")
	}
	return WPCLIReadiness{State: "ready", Version: version[1]}, nil
}
