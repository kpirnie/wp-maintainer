CREATE TABLE sync_preparations (
    run_id INTEGER PRIMARY KEY REFERENCES runs(id),
    request_key TEXT NOT NULL UNIQUE,
    base_commit TEXT NOT NULL,
    prepared_commit TEXT,
    changed_paths INTEGER CHECK (changed_paths >= 0),
    CHECK ((changed_paths IS NULL) = (prepared_commit IS NULL)),
    CHECK ((changed_paths IS NULL AND prepared_commit IS NULL)
        OR (changed_paths = 0 AND prepared_commit = '')
        OR (changed_paths > 0 AND length(prepared_commit) IN (40,64)))
) STRICT;
