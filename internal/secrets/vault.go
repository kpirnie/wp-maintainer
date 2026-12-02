// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package secrets

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"
)

const maxSecretBytes = 64 * 1024

// Ref identifies an immutable credential revision without exposing its value.
type Ref struct {
	Scope   string
	Name    string
	Version int64
}

// Vault stores and resolves encrypted credential versions for internal services.
type Vault struct {
	db   *sql.DB
	aead cipher.AEAD
}

// Open loads a 32-byte key from a private file external to the database.
func Open(db *sql.DB, keyPath string) (*Vault, error) {
	info, err := os.Stat(keyPath)
	if err != nil {
		return nil, fmt.Errorf("inspect secret key: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("secret key must be a regular file with owner-only permissions")
	}

	// Container secret mounts may use symlinks. Recheck the actual opened file.
	file, err := os.Open(keyPath)
	if err != nil {
		return nil, fmt.Errorf("open secret key: %w", err)
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("inspect opened secret key: %w", err)
	}
	if !os.SameFile(info, opened) || opened.Mode().Perm()&0077 != 0 || opened.Size() != 32 {
		return nil, fmt.Errorf("secret key must be a stable private file containing exactly 32 bytes")
	}

	var key [32]byte
	defer clear(key[:])
	if _, err := io.ReadFull(file, key[:]); err != nil {
		return nil, fmt.Errorf("read secret key: %w", err)
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, fmt.Errorf("initialize secret cipher: %w", err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, fmt.Errorf("initialize secret encryption: %w", err)
	}
	return &Vault{db: db, aead: aead}, nil
}

// Put encrypts a credential as a new version without changing existing references.
func (v *Vault) Put(ctx context.Context, scope, name string, value []byte) (Ref, error) {
	tx, err := v.db.BeginTx(ctx, nil)
	if err != nil {
		return Ref{}, fmt.Errorf("begin credential write: %w", err)
	}
	defer tx.Rollback()
	ref, err := v.PutTx(ctx, tx, scope, name, value)
	if err != nil {
		return Ref{}, err
	}
	if err := tx.Commit(); err != nil {
		return Ref{}, fmt.Errorf("commit credential version: %w", err)
	}
	return ref, nil
}

// PutTx reserves and encrypts a version inside an existing store write transaction.
func (v *Vault) PutTx(ctx context.Context, tx *sql.Tx, scope, name string, value []byte) (Ref, error) {
	ref := Ref{Scope: scope, Name: name}
	if !validIdentifier(scope) || !validIdentifier(name) || len(value) == 0 || len(value) > maxSecretBytes {
		return Ref{}, fmt.Errorf("invalid credential identifier or value length")
	}
	// The store starts immediate transactions so concurrent writers cannot reserve the same version.
	err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(version), 0) + 1 FROM secrets WHERE scope = ? AND name = ?`,
		scope, name).Scan(&ref.Version)
	if err != nil {
		return Ref{}, fmt.Errorf("allocate credential version: %w", err)
	}

	ciphertext := v.aead.Seal(nil, nil, value, associatedData(ref))
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO secrets (scope, name, version, ciphertext, created_at)
		VALUES (?, ?, ?, ?, ?)`, scope, name, ref.Version, ciphertext, time.Now().Unix()); err != nil {
		return Ref{}, fmt.Errorf("store encrypted credential: %w", err)
	}
	return ref, nil
}

// Resolve decrypts an exact version for an authorized internal operation.
// The caller owns the returned bytes and should clear them when finished.
func (v *Vault) Resolve(ctx context.Context, ref Ref) ([]byte, error) {
	if !validIdentifier(ref.Scope) || !validIdentifier(ref.Name) || ref.Version <= 0 {
		return nil, fmt.Errorf("invalid credential reference")
	}
	var ciphertext []byte
	err := v.db.QueryRowContext(ctx, `
		SELECT ciphertext FROM secrets WHERE scope = ? AND name = ? AND version = ?`,
		ref.Scope, ref.Name, ref.Version).Scan(&ciphertext)
	if err != nil {
		return nil, fmt.Errorf("load encrypted credential: %w", err)
	}
	value, err := v.aead.Open(nil, nil, ciphertext, associatedData(ref))
	if err != nil {
		return nil, fmt.Errorf("authenticate encrypted credential: %w", err)
	}
	return value, nil
}

func validIdentifier(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	for _, char := range value {
		if !(char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || char == '-' || char == '_' || char == ':' || char == '.') {
			return false
		}
	}
	return true
}

func associatedData(ref Ref) []byte {
	// Binding ciphertext to its version and identity prevents swapping values between rows.
	data, _ := json.Marshal(ref)
	return data
}
