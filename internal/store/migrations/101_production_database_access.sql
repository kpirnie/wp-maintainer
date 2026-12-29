ALTER TABLE staging_inspections ADD COLUMN production_database_access_denied INTEGER NOT NULL DEFAULT 0
    CHECK (production_database_access_denied IN (0, 1));
