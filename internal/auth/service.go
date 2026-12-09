// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/secrets"
)

var (
	// ErrCredentials indicates invalid credentials or a revoked session.
	ErrCredentials = errors.New("invalid credentials")
	// ErrRateLimit indicates that the current login window is exhausted.
	ErrRateLimit = errors.New("too many login attempts")
	// ErrBootstrapped indicates that the initial administrator already exists.
	ErrBootstrapped = errors.New("an account already exists")
)

// Service authenticates local accounts and manages their sessions.
type Service struct {
	db        *sql.DB
	vault     *secrets.Vault
	hashSlots chan struct{}
}

// New creates an authentication service backed by the application store.
func New(db *sql.DB, vault *secrets.Vault) *Service {
	return &Service{db: db, vault: vault, hashSlots: make(chan struct{}, 2)}
}

// Principal identifies the current authenticated account.
type Principal struct {
	ID       int64
	Username string
	Role     string
}

// Enrollment contains one-time provisioning information for an account.
type Enrollment struct {
	TOTPSecret    string
	RecoveryCodes []string
}

// NeedsBootstrap reports whether the initial administrator is still unconfigured.
func (s *Service) NeedsBootstrap(ctx context.Context) (bool, error) {
	var needed bool
	err := s.db.QueryRowContext(ctx, "SELECT NOT EXISTS (SELECT 1 FROM accounts)").Scan(&needed)
	return needed, err
}

// Bootstrap creates the first administrator in a fresh data store.
func (s *Service) Bootstrap(ctx context.Context, username string, password []byte) (Enrollment, error) {
	username = normalizeUsername(username)
	if username == "" || len(password) < 12 || len(password) > 1024 {
		return Enrollment{}, fmt.Errorf("provide an ASCII username and a password between 12 and 1024 bytes")
	}

	needed, err := s.NeedsBootstrap(ctx)
	if err != nil {
		return Enrollment{}, err
	}
	if !needed {
		return Enrollment{}, ErrBootstrapped
	}
	select {
	case s.hashSlots <- struct{}{}:
		defer func() { <-s.hashSlots }()
	default:
		return Enrollment{}, ErrRateLimit
	}

	hash, err := hashPassword(password)
	if err != nil {
		return Enrollment{}, fmt.Errorf("hash password: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Enrollment{}, err
	}
	defer tx.Rollback()

	now := time.Now().Unix()
	result, err := tx.ExecContext(ctx, `
		INSERT INTO accounts (username, password_hash, role, created_at)
		SELECT ?, ?, 'admin', ? WHERE NOT EXISTS (SELECT 1 FROM accounts)`, username, hash, now)
	if err != nil {
		return Enrollment{}, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return Enrollment{}, err
	}
	if count == 0 {
		return Enrollment{}, ErrBootstrapped
	}
	id, err := result.LastInsertId()
	if err != nil {
		return Enrollment{}, err
	}

	enrollment, err := s.provisionFactor(ctx, tx, id)
	if err != nil {
		return Enrollment{}, err
	}
	if err := audit(ctx, tx, id, "account.bootstrap", now); err != nil {
		return Enrollment{}, err
	}
	if err := tx.Commit(); err != nil {
		return Enrollment{}, err
	}
	return enrollment, nil
}

func (s *Service) provisionFactor(ctx context.Context, tx *sql.Tx, id int64) (Enrollment, error) {
	var seed [20]byte
	defer clear(seed[:])
	if _, err := rand.Read(seed[:]); err != nil {
		return Enrollment{}, err
	}
	ref, err := s.vault.PutTx(ctx, tx, "account:"+strconv.FormatInt(id, 10), "totp", seed[:])
	if err != nil {
		return Enrollment{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO account_factors (account_id, secret_scope, secret_name, secret_version)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(account_id) DO UPDATE SET secret_scope = excluded.secret_scope,
			secret_name = excluded.secret_name, secret_version = excluded.secret_version,
			last_counter = -1, enrollment_verified_at = NULL`, id, ref.Scope, ref.Name, ref.Version); err != nil {
		return Enrollment{}, err
	}

	enrollment := Enrollment{TOTPSecret: base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(seed[:])}
	for range 10 {
		code := rand.Text()
		digest := sha256.Sum256([]byte(code))
		if _, err := tx.ExecContext(ctx, "INSERT INTO recovery_codes VALUES (?, ?)", id, digest[:]); err != nil {
			return Enrollment{}, err
		}
		enrollment.RecoveryCodes = append(enrollment.RecoveryCodes, code)
	}
	return enrollment, nil
}

// Login verifies a password and a TOTP or previously enrolled recovery code.
// source must identify the peer through a trusted transport, such as the direct peer IP.
func (s *Service) Login(ctx context.Context, source, username string, password []byte, factor string) (string, time.Time, error) {
	return s.login(ctx, source, username, password, factor, false)
}

// LoginLocal allows the un-enrolled bootstrap administrator to sign in on loopback preview.
func (s *Service) LoginLocal(ctx context.Context, source, username string, password []byte, factor string) (string, time.Time, error) {
	return s.login(ctx, source, username, password, factor, factor == "")
}

func (s *Service) login(ctx context.Context, source, username string, password []byte, factor string, preview bool) (string, time.Time, error) {
	now := time.Now().UTC()
	username = normalizeUsername(username)
	if len(source) == 0 || len(source) > 128 || len(password) > 1024 || len(factor) > 64 {
		return "", time.Time{}, ErrCredentials
	}
	if err := s.reserveAttempt(ctx, source, username, now.Unix()); err != nil {
		return "", time.Time{}, err
	}

	// Bound Argon2id's memory use even when login sources are distributed.
	select {
	case s.hashSlots <- struct{}{}:
		defer func() { <-s.hashSlots }()
	default:
		return "", time.Time{}, ErrRateLimit
	}

	var id int64
	var hash string
	var ref secrets.Ref
	err := s.db.QueryRowContext(ctx, `
		SELECT a.id, a.password_hash, f.secret_scope, f.secret_name, f.secret_version
		FROM accounts a JOIN account_factors f ON f.account_id = a.id
		WHERE a.username = ? AND a.disabled_at IS NULL`, username).
		Scan(&id, &hash, &ref.Scope, &ref.Name, &ref.Version)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", time.Time{}, err
	}
	if !checkPassword(hash, password) || err != nil {
		return "", time.Time{}, ErrCredentials
	}

	var counter int64
	if len(factor) == 6 {
		secret, err := s.vault.Resolve(ctx, ref)
		if err != nil {
			return "", time.Time{}, err
		}
		defer clear(secret)
		var valid bool
		counter, valid = totpCounter(secret, factor, now)
		if !valid {
			return "", time.Time{}, ErrCredentials
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", time.Time{}, err
	}
	defer tx.Rollback()

	// Revalidate the exact credentials under the same write lock that consumes the factor.
	var current bool
	err = tx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM accounts a JOIN account_factors f ON f.account_id = a.id
			WHERE a.id = ? AND a.disabled_at IS NULL AND a.password_hash = ?
				AND f.secret_scope = ? AND f.secret_name = ? AND f.secret_version = ?
		)`, id, hash, ref.Scope, ref.Name, ref.Version).Scan(&current)
	if err != nil {
		return "", time.Time{}, err
	}
	if !current {
		return "", time.Time{}, ErrCredentials
	}
	if preview {
		var allowed bool
		err := tx.QueryRowContext(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM accounts a JOIN account_factors f ON f.account_id = a.id
				WHERE a.id = ? AND a.role = 'admin' AND f.enrollment_verified_at IS NULL
					AND EXISTS (SELECT 1 FROM audit_events e
						WHERE e.actor_id = a.id AND e.action = 'account.bootstrap')
			)`, id).Scan(&allowed)
		if err != nil {
			return "", time.Time{}, err
		}
		if !allowed {
			return "", time.Time{}, ErrCredentials
		}
	} else if err := consumeFactor(ctx, tx, id, factor, counter, now.Unix()); err != nil {
		return "", time.Time{}, err
	}

	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", time.Time{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(random[:])
	if preview {
		token = "preview." + token
	}
	digest := sha256.Sum256([]byte(token))
	expires := now.Add(12 * time.Hour).Truncate(time.Second)
	if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at <= ?", now.Unix()); err != nil {
		return "", time.Time{}, err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO sessions VALUES (?, ?, ?)", digest[:], id, expires.Unix()); err != nil {
		return "", time.Time{}, err
	}
	action := "account.login.totp"
	if preview {
		action = "account.login.preview"
	} else if len(factor) != 6 {
		action = "account.login.recovery"
	}
	if err := audit(ctx, tx, id, action, now.Unix()); err != nil {
		return "", time.Time{}, err
	}
	if err := tx.Commit(); err != nil {
		return "", time.Time{}, err
	}
	return token, expires, nil
}

func consumeFactor(ctx context.Context, tx *sql.Tx, id int64, factor string, counter, now int64) error {
	var result sql.Result
	var err error
	if len(factor) == 6 {
		result, err = tx.ExecContext(ctx, `
			UPDATE account_factors
			SET last_counter = ?, enrollment_verified_at = COALESCE(enrollment_verified_at, ?)
			WHERE account_id = ? AND last_counter < ?`, counter, now, id, counter)
	} else {
		digest := sha256.Sum256([]byte(factor))
		result, err = tx.ExecContext(ctx, `
			DELETE FROM recovery_codes WHERE account_id = ? AND digest = ?
				AND EXISTS (SELECT 1 FROM account_factors
					WHERE account_id = ? AND enrollment_verified_at IS NOT NULL)`, id, digest[:], id)
	}
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrCredentials
	}
	return nil
}

// Authenticate resolves an unexpired session to the current enabled account.
func (s *Service) Authenticate(ctx context.Context, token string) (Principal, error) {
	return s.authenticate(ctx, token, false)
}

// AuthenticateLocal also accepts sessions issued for the loopback preview.
func (s *Service) AuthenticateLocal(ctx context.Context, token string) (Principal, error) {
	return s.authenticate(ctx, token, true)
}

func (s *Service) authenticate(ctx context.Context, token string, local bool) (Principal, error) {
	preview := isPreviewToken(token)
	if len(token) != 43 && !(local && preview) {
		return Principal{}, ErrCredentials
	}
	digest := sha256.Sum256([]byte(token))
	var actor Principal
	err := s.db.QueryRowContext(ctx, `
		SELECT a.id, a.username, a.role FROM sessions s JOIN accounts a ON a.id = s.account_id
		WHERE s.digest = ? AND s.expires_at > ? AND a.disabled_at IS NULL
			AND (NOT ? OR EXISTS (SELECT 1 FROM account_factors f
				WHERE f.account_id = a.id AND f.enrollment_verified_at IS NULL))`, digest[:], time.Now().Unix(), preview).
		Scan(&actor.ID, &actor.Username, &actor.Role)
	if errors.Is(err, sql.ErrNoRows) {
		return Principal{}, ErrCredentials
	}
	return actor, err
}

// Logout revokes a session token.
func (s *Service) Logout(ctx context.Context, token string) error {
	if len(token) != 43 && !isPreviewToken(token) {
		return nil
	}
	digest := sha256.Sum256([]byte(token))
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var id int64
	err = tx.QueryRowContext(ctx, "DELETE FROM sessions WHERE digest = ? RETURNING account_id", digest[:]).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := audit(ctx, tx, id, "account.logout", time.Now().Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

func normalizeUsername(username string) string {
	if len(username) == 0 || len(username) > 64 {
		return ""
	}
	for _, c := range username {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.') {
			return ""
		}
	}
	return strings.ToLower(username)
}

func audit(ctx context.Context, tx *sql.Tx, id int64, action string, now int64) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO audit_events (actor_id, action, subject, occurred_at) VALUES (?, ?, ?, ?)",
		id, action, "account:"+strconv.FormatInt(id, 10), now)
	return err
}

func isPreviewToken(token string) bool {
	return len(token) == 43+len("preview.") && strings.HasPrefix(token, "preview.")
}
