ALTER TABLE run_events ADD COLUMN database_export_bytes INTEGER
    CHECK (database_export_bytes IS NULL OR database_export_bytes BETWEEN 1 AND 268435456);
