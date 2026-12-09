ALTER TABLE staging_inspections ADD COLUMN comparison_state TEXT NOT NULL DEFAULT ''
    CHECK (comparison_state IN ('', 'not_configured', 'failed', 'compared'));
ALTER TABLE staging_inspections ADD COLUMN files_added INTEGER NOT NULL DEFAULT 0 CHECK (files_added >= 0);
ALTER TABLE staging_inspections ADD COLUMN files_modified INTEGER NOT NULL DEFAULT 0 CHECK (files_modified >= 0);
ALTER TABLE staging_inspections ADD COLUMN files_removed INTEGER NOT NULL DEFAULT 0 CHECK (files_removed >= 0);
ALTER TABLE staging_inspections ADD COLUMN files_replaced INTEGER NOT NULL DEFAULT 0 CHECK (files_replaced >= 0);
