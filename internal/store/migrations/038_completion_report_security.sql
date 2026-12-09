ALTER TABLE completion_reports ADD COLUMN filesystem_security TEXT NOT NULL DEFAULT ''
    CHECK (filesystem_security IN ('', 'clean', 'limited'));
