// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package store

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "github.com/mattn/go-sqlite3"
)

// Open initializes or opens an on-disk data store and applies pending migrations.
// The caller owns the returned database and must close it.
func Open(ctx context.Context, dataDir string) (*sql.DB, error) {
	if dataDir == "" {
		return nil, fmt.Errorf("data directory is required")
	}

	path, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve data directory: %w", err)
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}

	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect data directory: %w", err)
	}
	// SQLite will create its journal alongside the database. Protect the entire directory.
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("data directory must be a real directory with owner-only permissions")
	}

	databasePath := filepath.Join(path, "maintainer.db")
	info, err = os.Lstat(databasePath)
	if err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return nil, fmt.Errorf("database must be a regular file with owner-only permissions")
		}
	} else if os.IsNotExist(err) {
		file, createErr := os.OpenFile(databasePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		switch {
		case createErr == nil:
			if err := file.Close(); err != nil {
				return nil, fmt.Errorf("close new database file: %w", err)
			}
		case os.IsExist(createErr):
			return nil, fmt.Errorf("database was created concurrently, retry opening it")
		default:
			return nil, fmt.Errorf("create database file: %w", createErr)
		}
	} else {
		return nil, fmt.Errorf("inspect database file: %w", err)
	}

	dsn := url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(databasePath),
		RawQuery: "mode=rw&_busy_timeout=5000&_foreign_keys=on&_journal_mode=WAL&_synchronous=FULL&_txlock=immediate",
	}
	db, err := sql.Open("sqlite3", dsn.String())
	if err != nil {
		return nil, fmt.Errorf("open SQLite: %w", err)
	}

	if err := migrate(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}
