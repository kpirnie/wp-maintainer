ALTER TABLE audit_reports ADD COLUMN saved_run_status TEXT NOT NULL DEFAULT ''
    CHECK (saved_run_status IN ('', 'paused', 'cancelled', 'failed', 'completed'));
