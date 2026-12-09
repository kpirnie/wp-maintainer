CREATE TABLE staging_preparations (
    run_id INTEGER PRIMARY KEY REFERENCES sync_preparations(run_id),
    staging_base TEXT NOT NULL,
    artifact_key TEXT,
    prepared_commit TEXT,
    changed_paths INTEGER,
    conflict INTEGER NOT NULL CHECK (conflict IN (0,1)),
    CHECK ((conflict = 1 AND artifact_key IS NULL AND prepared_commit IS NULL AND changed_paths IS NULL)
        OR (conflict = 0 AND artifact_key IS NOT NULL AND length(artifact_key) = 48
            AND changed_paths IS NOT NULL AND prepared_commit IS NOT NULL
            AND ((changed_paths = 0 AND prepared_commit = '') OR (changed_paths > 0 AND length(prepared_commit) IN (40,64)))))
) STRICT;
