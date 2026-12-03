ALTER TABLE staging_inspections ADD COLUMN updates_branch TEXT NOT NULL DEFAULT '';
ALTER TABLE staging_inspections ADD COLUMN local_updates TEXT NOT NULL DEFAULT ''
    CHECK (local_updates IN ('', 'unknown', 'exists', 'clear'));
ALTER TABLE staging_inspections ADD COLUMN remote_updates TEXT NOT NULL DEFAULT ''
    CHECK (remote_updates IN ('', 'exists', 'clear'));
