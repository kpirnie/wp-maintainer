CREATE TABLE account_factors (
    account_id INTEGER PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    secret_scope TEXT NOT NULL,
    secret_name TEXT NOT NULL,
    secret_version INTEGER NOT NULL,
    last_counter INTEGER NOT NULL DEFAULT -1,
    enrollment_verified_at INTEGER,
    FOREIGN KEY (secret_scope, secret_name, secret_version)
        REFERENCES secrets(scope, name, version)
) STRICT;

CREATE TABLE recovery_codes (
    account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    digest BLOB NOT NULL CHECK (length(digest) = 32),
    PRIMARY KEY (account_id, digest)
) STRICT, WITHOUT ROWID;

CREATE TABLE sessions (
    digest BLOB PRIMARY KEY CHECK (length(digest) = 32),
    account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    expires_at INTEGER NOT NULL
) STRICT, WITHOUT ROWID;

CREATE INDEX sessions_expiry_idx ON sessions (expires_at);
CREATE INDEX sessions_account_idx ON sessions (account_id);

CREATE TABLE login_attempts (
    bucket TEXT PRIMARY KEY,
    starts_at INTEGER NOT NULL,
    attempts INTEGER NOT NULL CHECK (attempts > 0)
) STRICT, WITHOUT ROWID;

CREATE INDEX login_attempts_start_idx ON login_attempts (starts_at);
