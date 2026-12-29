ALTER TABLE staging_inspections ADD COLUMN database_refresh_plan_detail TEXT NOT NULL DEFAULT ''
    CHECK (database_refresh_plan_detail IN ('', 'source_multisite', 'target_multisite'));
