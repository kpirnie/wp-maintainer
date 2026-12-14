ALTER TABLE staging_inspections ADD COLUMN registered_core_version TEXT NOT NULL DEFAULT '';
ALTER TABLE audit_reports ADD COLUMN registered_core_version TEXT NOT NULL DEFAULT '';
