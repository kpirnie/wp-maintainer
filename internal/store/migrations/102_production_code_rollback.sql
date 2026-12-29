CREATE TABLE production_code_rollbacks (
    run_id INTEGER PRIMARY KEY REFERENCES review_production_verifications(run_id),
    approved_by INTEGER REFERENCES accounts(id) ON DELETE SET NULL,
    approved_at INTEGER NOT NULL,
    verified_commit TEXT CHECK (length(verified_commit) IN (40, 64)),
    verified_by INTEGER REFERENCES accounts(id) ON DELETE SET NULL,
    verified_at INTEGER
) STRICT;
