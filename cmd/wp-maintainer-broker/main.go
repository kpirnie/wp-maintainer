// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/broker"
)

func main() {
	if err := run(); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func run() error {
	socket := flag.String("socket", "", "absolute path of the private Unix socket")
	registry := flag.String("registry", "", "host-maintained JSON site allowlist")
	tokenPath := flag.String("token-file", "", "private file containing 32 random bytes")
	runtime := flag.String("podman", "/usr/bin/podman", "absolute path to the rootless Podman executable")
	artifactRoot := flag.String("sync-artifacts", "", "private directory for verified production sync bundles")
	flag.Parse()
	if os.Geteuid() == 0 {
		return errors.New("run the broker as a dedicated non-root Podman user")
	}
	if flag.NArg() != 0 || *registry == "" || *tokenPath == "" || !filepath.IsAbs(*runtime) {
		return errors.New("provide -socket, -registry, -token-file, and an absolute Podman executable path")
	}
	if !filepath.IsAbs(*socket) || filepath.Clean(*socket) != *socket || *socket == "/" {
		return errors.New("provide a canonical absolute broker socket path")
	}
	parent := filepath.Dir(*socket)
	info, err := os.Lstat(parent)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0027 != 0 {
		return errors.New("socket parent directory must be private and owned by the broker user")
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(owner.Uid) != os.Geteuid() {
		return errors.New("socket parent requires broker ownership")
	}
	resolved, err := filepath.EvalSymlinks(parent)
	if err != nil || resolved != parent {
		return errors.New("socket parent path must not traverse symlinks")
	}

	lock, err := os.OpenFile(*socket+".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("acquire broker lock: %w", err)
	}

	token, err := broker.ReadToken(*tokenPath)
	if err != nil {
		return fmt.Errorf("read broker token: %w", err)
	}
	sites, err := readRegistry(*registry)
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(*socket))
	engine := broker.Engine{Binary: *runtime, SyncArtifacts: *artifactRoot, Owner: hex.EncodeToString(sum[:8])}
	handler, err := broker.Handler(engine, sites, token)
	if err != nil {
		return err
	}
	startup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	err = engine.CleanAbandoned(startup)
	cancel()
	if err != nil {
		return err
	}
	if err := removeStaleSocket(*socket); err != nil {
		return err
	}

	listener, err := net.Listen("unix", *socket)
	if err != nil {
		return err
	}
	defer listener.Close()
	if err := os.Chmod(*socket, 0660); err != nil {
		return err
	}
	return serve(listener, handler)
}

func readRegistry(path string) ([]broker.Site, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open broker registry: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 || info.Size() > 256*1024 {
		return nil, errors.New("broker registry must be a protected JSON file of at most 256 KiB")
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || (owner.Uid != 0 && int(owner.Uid) != os.Geteuid()) {
		return nil, errors.New("broker registry owner is not trusted")
	}
	var sites []broker.Site
	decoder := json.NewDecoder(io.LimitReader(file, 256*1024))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&sites); err != nil {
		return nil, fmt.Errorf("decode broker registry: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, errors.New("unexpected additional broker registry input")
	}
	return sites, nil
}

func removeStaleSocket(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if info.Mode()&os.ModeSocket == 0 || !ok || int(owner.Uid) != os.Geteuid() {
		return errors.New("refuse to replace a non-broker socket path")
	}
	return os.Remove(path)
}
