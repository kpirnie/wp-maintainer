ALTER TABLE staging_inspections ADD COLUMN production_database_state TEXT NOT NULL DEFAULT ''
    CHECK (production_database_state IN ('', 'not_configured', 'verified', 'identity_mismatch', 'unavailable'));
