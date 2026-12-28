// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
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
	versionOutput, err := e.runWPCLIProbe(ctx, image, 1024, "version")
	if err != nil {
		return WPCLIReadiness{}, err
	}
	version := wpCLIVersion.FindStringSubmatch(strings.TrimSpace(string(versionOutput)))
	if len(version) == 0 || len(version[1]) > 64 {
		return WPCLIReadiness{}, errors.New("unexpected WP-CLI version output")
	}

	dump, err := e.runWPCLIProbe(ctx, image, 2*1024*1024, "cmd-dump")
	if err != nil {
		return WPCLIReadiness{}, err
	}
	if err := checkWPCLICommands(dump); err != nil {
		return WPCLIReadiness{}, err
	}
	return WPCLIReadiness{State: "ready", Version: version[1]}, nil
}

func (e Engine) runWPCLIProbe(ctx context.Context, image string, outputLimit int, command string) ([]byte, error) {
	return e.runWordPressRuntime(ctx, image, outputLimit, nil, nil, "wp", "--skip-packages", "cli", command)
}

func (e Engine) runWordPressRuntime(ctx context.Context, image string, outputLimit int, input io.Reader, options []string, program string, arguments ...string) ([]byte, error) {
	out := cappedBuffer{limit: outputLimit}
	if err := e.runWordPressCommand(ctx, image, input, &out, options, program, arguments...); err != nil {
		return nil, err
	}
	if out.overflow {
		return nil, errors.New("WordPress workload exceeded its output limit")
	}
	return out.data.Bytes(), nil
}

func (e Engine) runWordPressCommand(ctx context.Context, image string, input io.Reader, output io.Writer, options []string, program string, arguments ...string) error {
	var suffix [12]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	name := e.prefix() + hex.EncodeToString(suffix[:])
	uid := strconv.Itoa(os.Geteuid())
	gid := strconv.Itoa(os.Getegid())
	args := []string{"run", "--rm", "--name", name,
		"--label", "io.podnest.wp-maintainer.broker=" + e.Owner,
		"--pull=never", "--network=none", "--read-only", "--image-volume=ignore", "--cap-drop=ALL",
		"--security-opt=no-new-privileges", "--pids-limit=32", "--memory=128m", "--cpus=0.50",
		"--userns=keep-id", "--user", uid + ":" + gid, "--workdir", "/",
		"--env", "HOME=/tmp", "--env", "WP_CLI_CONFIG_PATH=/dev/null"}
	args = append(args, options...)
	args = append(args, "--entrypoint", program, image)
	cmd := exec.CommandContext(ctx, e.Binary, append(args, arguments...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = input, output, io.Discard
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		clean, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if cleanupErr := e.remove(clean, name); cleanupErr != nil {
			return fmt.Errorf("cleanup WordPress workload %s: %w", name, cleanupErr)
		}
		return fmt.Errorf("WordPress workload failed: %w", err)
	}
	return nil
}

type wpCLICommand struct {
	Name        string         `json:"name"`
	Subcommands []wpCLICommand `json:"subcommands"`
}

func checkWPCLICommands(data []byte) error {
	var root wpCLICommand
	if err := json.Unmarshal(data, &root); err != nil || root.Name != "wp" {
		return errors.New("unexpected WP-CLI command inventory")
	}
	commands := make(map[string]bool)
	for _, group := range root.Subcommands {
		for _, command := range group.Subcommands {
			commands[group.Name+" "+command.Name] = true
		}
	}
	for _, required := range []string{"core check-update", "plugin list", "theme list"} {
		if !commands[required] {
			return fmt.Errorf("WP-CLI image lacks the %q command", required)
		}
	}
	return nil
}
