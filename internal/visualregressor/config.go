// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package visualregressor

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// FromTokenFile configures Visual Regressor from an operator-owned private credential file.
func FromTokenFile(endpoint, name string) (*Client, error) {
	if endpoint == "" && name == "" {
		return nil, nil
	}
	if endpoint == "" || !filepath.IsAbs(name) || filepath.Clean(name) != name {
		return nil, errors.New("set the HTTPS origin and an absolute token file path")
	}
	// Avoid following substituted links or waiting on named pipes in service startup.
	file, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.New("could not open Visual Regressor token file")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("Visual Regressor token file must be regular and private")
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || (owner.Uid != 0 && int(owner.Uid) != os.Geteuid()) {
		return nil, errors.New("Visual Regressor token file owner is not trusted")
	}
	raw, err := io.ReadAll(io.LimitReader(file, 4099))
	defer clear(raw)
	if err != nil || len(raw) >= 4099 {
		return nil, errors.New("could not read Visual Regressor bearer token")
	}
	return New(endpoint, strings.TrimRight(string(raw), "\r\n"), nil)
}
