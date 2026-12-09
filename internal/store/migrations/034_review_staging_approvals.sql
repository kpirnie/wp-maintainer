CREATE TABLE review_staging_approvals (
    run_id INTEGER PRIMARY KEY REFERENCES review_publications(run_id),
    commit_hash TEXT NOT NULL CHECK (length(commit_hash) IN (40, 64)),
    actor_id INTEGER REFERENCES accounts(id) ON DELETE SET NULL,
    approved_at INTEGER NOT NULL
) STRICT;
