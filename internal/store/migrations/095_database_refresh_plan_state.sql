ALTER TABLE staging_inspections ADD COLUMN database_refresh_plan_state TEXT NOT NULL DEFAULT ''
    CHECK (database_refresh_plan_state IN ('', 'compatible', 'not_configured', 'prefix_mismatch', 'shared_server',
        'source_identity_mismatch', 'source_layout_unsupported', 'target_identity_mismatch', 'target_layout_unsupported', 'unavailable'));
