CREATE TABLE core_preparations (
    run_id INTEGER PRIMARY KEY REFERENCES staging_preparations(run_id),
    package_version TEXT NOT NULL CHECK (length(package_version) BETWEEN 1 AND 64),
    package_sha256 TEXT NOT NULL CHECK (length(package_sha256) = 64),
    artifact_key TEXT,
    prepared_commit TEXT,
    changed_paths INTEGER,
    CHECK ((artifact_key IS NULL AND prepared_commit IS NULL AND changed_paths IS NULL)
        OR (artifact_key IS NOT NULL AND length(artifact_key) = 48 AND changed_paths IS NOT NULL AND prepared_commit IS NOT NULL
            AND ((changed_paths = 0 AND prepared_commit = '') OR (changed_paths > 0 AND length(prepared_commit) IN (40,64)))))
) STRICT;
