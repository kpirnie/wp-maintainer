ALTER TABLE audit_reports ADD COLUMN prepared_packages TEXT NOT NULL DEFAULT '[]'
    CHECK (prepared_packages = '[]' OR (no_managed_changes = 1
        AND length(prepared_packages) <= 8192 AND json_type(prepared_packages) = 'array'));
