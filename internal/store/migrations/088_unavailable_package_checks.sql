ALTER TABLE staging_inspections ADD COLUMN unavailable_package_checks TEXT NOT NULL DEFAULT 'null'
    CHECK (length(unavailable_package_checks) <= 128 AND json_type(unavailable_package_checks) IN ('array', 'null'));
ALTER TABLE audit_reports ADD COLUMN unavailable_package_checks TEXT NOT NULL DEFAULT 'null'
    CHECK (length(unavailable_package_checks) <= 128 AND json_type(unavailable_package_checks) IN ('array', 'null'));
