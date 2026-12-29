ALTER TABLE audit_reports ADD COLUMN database_refresh_state TEXT NOT NULL DEFAULT ''
    CHECK (database_refresh_state IN ('', 'prepared', 'activated', 'failed', 'unknown'));
ALTER TABLE completion_reports ADD COLUMN database_refresh_state TEXT NOT NULL DEFAULT ''
    CHECK (database_refresh_state IN ('', 'prepared', 'activated', 'failed', 'unknown'));
