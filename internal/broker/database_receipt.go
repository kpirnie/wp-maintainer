// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"context"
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
const databaseRefreshVerifyRoute = "/v1/wordpress/database-refresh-verify"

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

func (e Engine) cutoverReceiptPath(site Site, key string) (string, error) {
	path, err := e.databaseReceiptPath(site, key)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal([]any{filepath.Base(path), site.DatabaseCutover})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(data)
	return filepath.Join(e.SyncArtifacts, "database-cutover-"+hex.EncodeToString(digest[:])+".json"), nil
}

func readDatabaseReceiptJSON(path string, receipt any) error {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 256 {
		return errors.New("invalid database receipt file")
	}
	return decode(io.LimitReader(file, 257), receipt)
}

func readDatabaseReceipt(path string) (databaseExportCheck, error) {
	var receipt databaseExportCheck
	if err := readDatabaseReceiptJSON(path, &receipt); err != nil {
		return databaseExportCheck{}, err
	}
	if receipt.State != "candidate_prepared" || receipt.Bytes <= 0 || receipt.Bytes > databaseExportLimit ||
		receipt.Tables < 0 || receipt.Tables > 1024 {
		return databaseExportCheck{}, errors.New("invalid database refresh receipt")
	}
	return receipt, nil
}

func readCutoverReceipt(path string) (databaseCutoverPlan, error) {
	var receipt databaseCutoverPlan
	if err := readDatabaseReceiptJSON(path, &receipt); err != nil {
		return databaseCutoverPlan{}, err
	}
	if receipt.State != "cutover_applied" || receipt.ActiveTables <= 0 || receipt.ActiveTables > 1024 ||
		receipt.PreviousTables <= 0 || receipt.PreviousTables > 1024 || receipt.CandidateTables != 0 || receipt.SQLCode != 0 {
		return databaseCutoverPlan{}, errors.New("invalid database cutover receipt")
	}
	return receipt, nil
}

func saveDatabaseReceipt(path string, result any) error {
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

func (e Engine) verifyDatabaseCandidate(ctx context.Context, site Site, key string) (databaseExportCheck, error) {
	if site.DatabaseRefreshCandidate == nil {
		return databaseExportCheck{State: "candidate_not_configured"}, nil
	}
	path, err := e.databaseReceiptPath(site, key)
	if err != nil {
		return databaseExportCheck{}, err
	}
	receipt, err := readDatabaseReceipt(path)
	if errors.Is(err, os.ErrNotExist) {
		return databaseExportCheck{State: "receipt_missing"}, nil
	}
	if err != nil {
		return databaseExportCheck{}, err
	}
	candidate, err := site.DatabaseRefreshCandidate.database(site, e.SyncArtifacts)
	if err != nil {
		return databaseExportCheck{}, err
	}
	current, err := e.inspectDatabase(ctx, site.WPCLIImage, &candidate, "inventory")
	if err != nil {
		return databaseExportCheck{}, err
	}
	if current.Unsupported || current.Tables == 0 || (receipt.Tables != 0 && current.Tables != receipt.Tables) ||
		!sameDatabaseURL(current.Home, candidate.HomeURL) || !sameDatabaseURL(current.SiteURL, candidate.SiteURL) {
		return databaseExportCheck{State: "candidate_mismatch"}, nil
	}
	return databaseExportCheck{State: "candidate_verified", Tables: current.Tables}, nil
}
