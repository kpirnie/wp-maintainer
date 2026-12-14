ALTER TABLE audit_reports ADD COLUMN no_managed_changes INTEGER NOT NULL DEFAULT 0
    CHECK (no_managed_changes IN (0, 1));
