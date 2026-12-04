CREATE TABLE assembled_updates (
    run_id INTEGER PRIMARY KEY REFERENCES staging_preparations(run_id),
    staging_base TEXT NOT NULL CHECK (length(staging_base) IN (40,64)),
    artifact_key TEXT NOT NULL CHECK (length(artifact_key) = 48),
    prepared_commit TEXT NOT NULL,
    changed_paths INTEGER NOT NULL,
    CHECK ((changed_paths = 0 AND prepared_commit = '')
        OR (changed_paths > 0 AND length(prepared_commit) IN (40,64)))
) STRICT;
