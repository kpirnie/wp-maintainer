CREATE TABLE secrets (
    scope TEXT NOT NULL CHECK (length(scope) BETWEEN 1 AND 128),
    name TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 128),
    version INTEGER NOT NULL CHECK (version > 0),
    ciphertext BLOB NOT NULL CHECK (length(ciphertext) >= 28),
    created_at INTEGER NOT NULL,
    PRIMARY KEY (scope, name, version)
) STRICT, WITHOUT ROWID;
