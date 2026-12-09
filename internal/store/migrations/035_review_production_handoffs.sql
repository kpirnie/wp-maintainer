CREATE TABLE review_production_handoffs (
    run_id INTEGER PRIMARY KEY REFERENCES review_staging_approvals(run_id),
    target_branch TEXT NOT NULL,
    target_head TEXT NOT NULL CHECK (length(target_head) IN (40, 64)),
    actor_id INTEGER REFERENCES accounts(id) ON DELETE SET NULL,
    confirmed_at INTEGER NOT NULL
) STRICT;
