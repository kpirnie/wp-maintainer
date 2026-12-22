ALTER TABLE staging_inspections ADD COLUMN staging_database_state TEXT NOT NULL DEFAULT ''
    CHECK (staging_database_state IN ('', 'not_configured', 'verified', 'identity_mismatch', 'unavailable'));
