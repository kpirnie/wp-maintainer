ALTER TABLE staging_inspections ADD COLUMN preflight_blocked INTEGER NOT NULL DEFAULT 1
    CHECK (preflight_blocked IN (0, 1));
ALTER TABLE staging_inspections ADD COLUMN git_operation_pending INTEGER NOT NULL DEFAULT 0
    CHECK (git_operation_pending IN (0, 1));
