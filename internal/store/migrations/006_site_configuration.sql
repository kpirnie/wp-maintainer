CREATE TABLE site_configurations (
    site_id INTEGER NOT NULL REFERENCES sites(id),
    revision INTEGER NOT NULL CHECK (revision > 0),
    workspace TEXT NOT NULL,
    live_url TEXT NOT NULL,
    local_url TEXT NOT NULL,
    public_staging_url TEXT NOT NULL,
    git_remote TEXT NOT NULL,
    production_branch TEXT NOT NULL,
    staging_branch TEXT NOT NULL,
    updates_prefix TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (site_id, revision)
) STRICT, WITHOUT ROWID;
