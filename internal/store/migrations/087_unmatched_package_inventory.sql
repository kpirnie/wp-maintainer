ALTER TABLE staging_inspections ADD COLUMN unmatched_packages TEXT NOT NULL DEFAULT 'null'
    CHECK (length(unmatched_packages) <= 8192 AND json_type(unmatched_packages) IN ('array', 'null'));
ALTER TABLE audit_reports ADD COLUMN unmatched_packages TEXT NOT NULL DEFAULT 'null'
    CHECK (length(unmatched_packages) <= 8192 AND json_type(unmatched_packages) IN ('array', 'null'));
