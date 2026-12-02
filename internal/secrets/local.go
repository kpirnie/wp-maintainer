// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package secrets

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// OpenManaged opens the operator's existing key override or manages a key in the private state directory.
func OpenManaged(db *sql.DB, dataDir, override string) (*Vault, error) {
	if override != "" {
		return Open(db, override)
	}
	path := filepath.Join(dataDir, "vault.key")
	vault, err := Open(db, path)
	if !errors.Is(err, os.ErrNotExist) {
		return vault, err
	}

	var existing bool
	if err := db.QueryRow("SELECT EXISTS (SELECT 1 FROM secrets)").Scan(&existing); err != nil {
		return nil, fmt.Errorf("check existing encrypted credentials: %w", err)
	}
	if existing {
		vault, err := Open(db, path)
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("existing credentials require the original vault key")
		}
		return vault, err
	}

	var key [32]byte
	defer clear(key[:])
	if _, err := rand.Read(key[:]); err != nil {
		return nil, err
	}
	file, err := os.CreateTemp(dataDir, ".vault-key-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(key[:])
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		return nil, errors.Join(err, closeErr)
	}
	// Publish the complete file atomically without replacing a concurrent startup's key.
	if err := os.Link(file.Name(), path); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("save managed vault key: %w", err)
	}
	directory, err := os.Open(dataDir)
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	if err := directory.Sync(); err != nil {
		return nil, err
	}
	return Open(db, path)
}
