// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

const databaseRefreshReceiptRoute = "/v1/wordpress/database-refresh-receipt"

type databaseCopyRequest struct {
	request
	Key string `json:"key,omitempty"`
}

func (e Engine) databaseReceiptPath(site Site, key string) (string, error) {
	if err := safeArtifactRoot(e.SyncArtifacts); err != nil {
		return "", err
	}
	registration, err := json.Marshal([]any{site.ID, site.Application, site.Host, site.WPCLIImage,
		site.ProductionDatabase, site.StagingDatabase, site.DatabaseRefreshCandidate, key})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(registration)
	return filepath.Join(e.SyncArtifacts, "database-refresh-"+hex.EncodeToString(digest[:])+".json"), nil
}

func readDatabaseReceipt(path string) (databaseExportCheck, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return databaseExportCheck{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 256 {
		return databaseExportCheck{}, errors.New("invalid database refresh receipt file")
	}
	var receipt databaseExportCheck
	if err := decode(io.LimitReader(file, 257), &receipt); err != nil ||
		receipt.State != "candidate_prepared" || receipt.Bytes <= 0 || receipt.Bytes > databaseExportLimit {
		return databaseExportCheck{}, errors.New("invalid database refresh receipt")
	}
	return receipt, nil
}

func saveDatabaseReceipt(path string, result databaseExportCheck) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".database-refresh-")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	err = json.NewEncoder(temp).Encode(result)
	if err == nil {
		err = temp.Sync()
	}
	if err := errors.Join(err, temp.Close()); err != nil {
		return err
	}
	if err := os.Link(temp.Name(), path); err != nil {
		return err
	}
	return syncPath(filepath.Dir(path))
}
