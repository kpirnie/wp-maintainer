CREATE TABLE review_publications (
    run_id INTEGER PRIMARY KEY REFERENCES assembled_updates(run_id),
    branch TEXT NOT NULL CHECK (length(branch) BETWEEN 1 AND 137),
    commit_hash TEXT NOT NULL CHECK (length(commit_hash) IN (40,64))
) STRICT;
