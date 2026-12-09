CREATE TABLE review_production_verifications (
    run_id INTEGER PRIMARY KEY REFERENCES review_production_handoffs(run_id),
    production_commit TEXT NOT NULL CHECK (length(production_commit) IN (40, 64)),
    actor_id INTEGER REFERENCES accounts(id) ON DELETE SET NULL,
    verified_at INTEGER NOT NULL
) STRICT;
