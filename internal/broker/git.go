// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// GitImage is the verified multi-platform image for the Git preflight operation.
const GitImage = "docker.io/alpine/git:v2.54.1@sha256:27279f417b0d0f6267fe22468fb12ecc2dd84783e6b44a6642d1c31f61e174b7"

// ErrGitImageMissing indicates that the pinned Git image is absent from the broker image store.
var ErrGitImageMissing = errors.New("the pinned Git image is missing from local Podman storage")

const jobPrefix = "wpm-git-"

// Checkout describes local Git state. Divergence refers to cached upstream refs.
type Checkout struct {
	OperationPending bool   `json:"operation_pending,omitempty"`
	Head             string `json:"head"`
	Branch           string `json:"branch"`
	Dirty            bool   `json:"dirty"`
	Unborn           bool   `json:"unborn"`
	Detached         bool   `json:"detached"`
	Upstream         string `json:"upstream,omitempty"`
	Ahead            int    `json:"ahead"`
	Behind           int    `json:"behind"`
	HasCounts        bool   `json:"has_counts"`
}

// Engine launches the fixed read-only Git status operation.
type Engine struct {
	SyncArtifacts string
	Binary        string
	Owner         string
}

// Preflight inspects a registered checkout with its own bounded, networkless container.
func (e Engine) Preflight(ctx context.Context, workspace string) (Checkout, error) {
	data, err := e.runGit(ctx, workspace, "status", "--porcelain=v2", "--branch", "-z", "--untracked-files=normal")
	if err != nil {
		return Checkout{}, err
	}
	state, err := parseStatus(data)
	if err != nil {
		return Checkout{}, err
	}
	state.OperationPending, err = operationPending(workspace)
	return state, err
}

func operationPending(workspace string) (bool, error) {
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return false, err
	}
	defer root.Close()

	// Porcelain can report a clean working tree during an unfinished operation.
	for _, marker := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "BISECT_START", "rebase-apply", "rebase-merge", "sequencer"} {
		_, err := root.Lstat(".git/" + marker)
		if err == nil {
			return true, nil
		}
		if !os.IsNotExist(err) {
			return false, err
		}
	}
	return false, nil
}

func (e Engine) stagingRelation(ctx context.Context, workspace, local, remote string) string {
	if strings.EqualFold(local, remote) {
		return "matching"
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	// A shallow boundary can hide a common ancestor and make ahead/behind misleading.
	shallow, err := e.runGit(ctx, workspace, "rev-parse", "--is-shallow-repository")
	if err != nil || string(shallow) != "false\n" {
		return "unknown"
	}
	data, err := e.runGit(ctx, workspace, "rev-list", "--left-right", "--count", "--end-of-options", local+"..."+remote, "--")
	if err != nil {
		return "unknown"
	}
	left, right, ok := strings.Cut(strings.TrimSpace(string(data)), "\t")
	ahead, leftErr := strconv.ParseUint(left, 10, 64)
	behind, rightErr := strconv.ParseUint(right, 10, 64)
	switch {
	case !ok || leftErr != nil || rightErr != nil:
		return "unknown"
	case ahead > 0 && behind > 0:
		return "both"
	case ahead > 0:
		return "ahead"
	case behind > 0:
		return "behind"
	default:
		return "unknown"
	}
}

func (e Engine) updatesBranch(ctx context.Context, workspace, branch string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ref := "refs/heads/" + branch
	namespace, _, _ := strings.Cut(branch, "/")
	data, err := e.runGit(ctx, workspace, "for-each-ref", "--format=%(refname)", "--", "refs/heads/"+namespace)
	if err != nil {
		return "", err
	}
	for existing := range strings.SplitSeq(string(data), "\n") {
		if refsCollide(ref, existing) {
			return "exists", nil
		}
	}
	return "clear", nil
}

func (e Engine) remoteURL(ctx context.Context, workspace, remote string) (string, error) {
	if !gitRemoteName.MatchString(remote) {
		return "", errors.New("invalid Git remote name")
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	data, err := e.runGit(ctx, workspace, "config", "--local", "--no-includes", "--null", "--get-all", "remote."+remote+".url")
	if err != nil {
		return "", err
	}
	value, remaining, ok := strings.Cut(string(data), "\x00")
	if !ok || remaining != "" || len(value) == 0 || len(value) > 2048 {
		return "", errors.New("checkout must configure one URL for the selected remote")
	}
	return value, nil
}

func (e Engine) runGit(ctx context.Context, workspace string, operation ...string) ([]byte, error) {
	return e.runGitIn(ctx, workspace, "", operation...)
}

func (e Engine) runGitIn(ctx context.Context, workspace, scratch string, operation ...string) ([]byte, error) {
	return e.runGitJob(ctx, workspace, scratch, false, operation...)
}

func (e Engine) runGitJob(ctx context.Context, workspace, scratch string, tunneled bool, operation ...string) ([]byte, error) {
	if err := safeWorkspace(workspace); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	var suffix [12]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return nil, err
	}
	name := e.prefix() + hex.EncodeToString(suffix[:])
	out := cappedBuffer{limit: 1024 * 1024}

	// A nonrecursive mount prevents inherited mounts inside the checkout from entering the job.
	mount := "type=bind,source=" + workspace + ",target=/workspace,readonly,bind-nonrecursive"
	uid := strconv.Itoa(os.Geteuid())
	gid := strconv.Itoa(os.Getegid())
	args := []string{"run", "--rm", "--name", name,
		"--label", "io.podnest.wp-maintainer.broker=" + e.Owner,
		"--pull=never", "--network=none", "--read-only", "--image-volume=ignore", "--cap-drop=ALL",
		"--security-opt=no-new-privileges", "--pids-limit=32", "--memory=128m", "--cpus=0.50",
		"--userns=keep-id", "--user", uid + ":" + gid,
		"--mount", mount, "--env", "HOME=/tmp", "--env", "GIT_CONFIG_NOSYSTEM=1", "--env", "GIT_CONFIG_GLOBAL=/dev/null",
		// Compare actual objects without replacement or grafted history or lazy fetches.
		"--env", "GIT_NO_REPLACE_OBJECTS=1", "--env", "GIT_GRAFT_FILE=/dev/null", "--env", "GIT_NO_LAZY_FETCH=1",
		"--env", "GIT_TERMINAL_PROMPT=0", "--env", "GIT_OPTIONAL_LOCKS=0", "--env", "LC_ALL=C",
	}
	directory := "/workspace"
	protocol := "file"
	if tunneled {
		protocol = "https"
	}
	if scratch != "" {
		if err := safeDirectory(scratch); err != nil {
			return nil, err
		}
		directory = "/scratch"
		args = append(args, "--mount", "type=bind,source="+scratch+",target=/scratch,bind-nonrecursive",
			"--env", "GIT_ALLOW_PROTOCOL="+protocol, "--env", "GIT_COMMITTER_NAME=WP Maintainer",
			"--env", "GIT_COMMITTER_EMAIL=maintainer@localhost")
	}
	args = append(args, "--entrypoint", "git", GitImage,
		"--no-pager", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null",
		"-c", "core.untrackedCache=false", "-c", "status.aheadBehind=true",
		"-C", directory)
	if tunneled {
		args = append(args, "-c", "http.proxy=socks5h://localhost/scratch/.git/wpm-egress.sock",
			"-c", "http.followRedirects=false", "-c", "http.sslVerify=true", "-c", "credential.helper=")
	}
	cmd := exec.CommandContext(ctx, e.Binary, append(args, operation...)...)
	cmd.Stdout = &out
	cmd.Stderr = io.Discard
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		// The runtime can outlive its CLI connection. Clean only this broker-created name.
		clean, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if cleanupErr := e.remove(clean, name); cleanupErr != nil {
			return nil, fmt.Errorf("cleanup Git workload %s: %w", name, cleanupErr)
		}
		var exited *exec.ExitError
		if ctx.Err() == nil && errors.As(err, &exited) && exited.ExitCode() == 125 {
			if ready, probeErr := e.imageReady(ctx, GitImage); probeErr == nil && !ready {
				return nil, ErrGitImageMissing
			}
		}
		return nil, fmt.Errorf("Git workload failed: %w", err)
	}
	if out.overflow {
		return nil, fmt.Errorf("Git operation exceeded its output limit")
	}
	return out.data.Bytes(), nil
}

// CleanAbandoned removes only workloads owned by this broker instance.
// Call after acquiring the broker's exclusive host lock.
func (e Engine) CleanAbandoned(ctx context.Context) error {
	out := cappedBuffer{limit: 64 * 1024}
	cmd := exec.CommandContext(ctx, e.Binary, "ps", "--all",
		"--filter", "label=io.podnest.wp-maintainer.broker="+e.Owner, "--format", "{{.Names}}")
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("list abandoned Git workloads: %w", err)
	}
	if out.overflow {
		return fmt.Errorf("abandoned workload list exceeded its limit")
	}
	for name := range strings.SplitSeq(strings.TrimSpace(out.data.String()), "\n") {
		if name == "" {
			continue
		}
		if err := e.remove(ctx, name); err != nil {
			return fmt.Errorf("remove owned Git workload: %w", err)
		}
	}
	return nil
}

func (e Engine) prefix() string { return jobPrefix + e.Owner + "-" }

func (e Engine) remove(ctx context.Context, name string) error {
	suffix, ok := strings.CutPrefix(name, e.prefix())
	if !ok || len(suffix) != 24 {
		return errors.New("unexpected broker workload name")
	}
	if _, err := hex.DecodeString(suffix); err != nil {
		return errors.New("unexpected broker workload name")
	}
	return exec.CommandContext(ctx, e.Binary, "rm", "--force", "--ignore", name).Run()
}

func safeDirectory(workspace string) error {
	if !filepath.IsAbs(workspace) || filepath.Clean(workspace) != workspace || workspace == "/" ||
		strings.ContainsAny(workspace, ",:\"\r\n\x00") {
		return errors.New("invalid broker workspace")
	}
	// Parents must be controlled by the broker operator so a site cannot swap
	// its mount point for another host path between validation and runtime binding.
	path := filepath.Dir(workspace)
	for {
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
			return errors.New("broker workspace requires protected real parent directories")
		}
		owner, ok := info.Sys().(*syscall.Stat_t)
		if !ok || (owner.Uid != 0 && int(owner.Uid) != os.Geteuid()) {
			return errors.New("broker workspace parent owner is not trusted")
		}
		if path == "/" {
			break
		}
		path = filepath.Dir(path)
	}
	info, err := os.Lstat(workspace)
	if err != nil || !info.IsDir() {
		return errors.New("broker requires a real workspace directory")
	}
	return nil
}

func safeWorkspace(workspace string) error {
	if err := safeDirectory(workspace); err != nil {
		return err
	}
	info, err := os.Lstat(filepath.Join(workspace, ".git"))
	if err != nil || !info.IsDir() {
		return errors.New("broker requires a real Git directory")
	}
	if _, err := os.Lstat(filepath.Join(workspace, ".gitmodules")); !os.IsNotExist(err) {
		return errors.New("broker preflight requires a checkout without submodules")
	}
	return nil
}

func parseStatus(output []byte) (Checkout, error) {
	var state Checkout
	for record := range bytes.SplitSeq(output, []byte{0}) {
		line := string(record)
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "# ") {
			state.Dirty = true
			// Once a changed entry appears, remaining records can include raw filenames.
			break
		}
		key, value, present := strings.Cut(strings.TrimPrefix(line, "# "), " ")
		if !present {
			return Checkout{}, errors.New("invalid Git status header")
		}
		switch key {
		case "branch.oid":
			if value == "(initial)" {
				state.Unborn = true
				continue
			}
			if len(value) != 40 && len(value) != 64 {
				return Checkout{}, errors.New("invalid Git commit identifier")
			}
			if _, err := hex.DecodeString(value); err != nil {
				return Checkout{}, errors.New("invalid Git commit identifier")
			}
			state.Head = value
		case "branch.head":
			state.Detached = value == "(detached)"
			if !state.Detached {
				state.Branch = value
			}
		case "branch.upstream":
			state.Upstream = value
		case "branch.ab":
			ahead, behind, ok := strings.Cut(value, " -")
			if !ok || !strings.HasPrefix(ahead, "+") {
				return Checkout{}, errors.New("invalid Git divergence header")
			}
			a, errA := strconv.Atoi(strings.TrimPrefix(ahead, "+"))
			b, errB := strconv.Atoi(behind)
			if errA != nil || errB != nil || a < 0 || b < 0 {
				return Checkout{}, errors.New("invalid Git divergence counts")
			}
			state.Ahead, state.Behind, state.HasCounts = a, b, true
		}
	}
	if (!state.Unborn && state.Head == "") || (!state.Detached && state.Branch == "") {
		return Checkout{}, errors.New("Git status omitted required branch metadata")
	}
	return state, nil
}

type cappedBuffer struct {
	data     bytes.Buffer
	limit    int
	overflow bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	n := min(len(p), b.limit-b.data.Len())
	b.overflow = b.overflow || n < len(p)
	_, _ = b.data.Write(p[:n])
	return len(p), nil
}
