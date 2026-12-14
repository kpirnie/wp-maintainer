ALTER TABLE audit_reports ADD COLUMN no_change_scan_coverage TEXT NOT NULL DEFAULT ''
    CHECK (no_change_scan_coverage IN ('', 'complete', 'limited'));
