CREATE TABLE component_preparations (
    run_id INTEGER NOT NULL REFERENCES staging_preparations(run_id),
    kind TEXT NOT NULL CHECK (kind IN ('theme', 'plugin')),
    releases TEXT NOT NULL CHECK (length(releases) BETWEEN 2 AND 16384),
    artifact_key TEXT,
    prepared_commit TEXT,
    changed_paths INTEGER,
    PRIMARY KEY (run_id, kind),
    CHECK ((artifact_key IS NULL AND prepared_commit IS NULL AND changed_paths IS NULL)
        OR (artifact_key IS NOT NULL AND length(artifact_key) = 48 AND prepared_commit IS NOT NULL AND changed_paths IS NOT NULL
            AND ((changed_paths = 0 AND prepared_commit = '') OR (changed_paths > 0 AND length(prepared_commit) IN (40,64)))))
) STRICT, WITHOUT ROWID;
