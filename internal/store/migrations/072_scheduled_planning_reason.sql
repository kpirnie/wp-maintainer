ALTER TABLE scheduled_planning_issues ADD COLUMN reason TEXT NOT NULL DEFAULT ''
    CHECK (reason = '' OR (state = 'unconfigured'
        AND reason IN ('sync_setup', 'review_setup', 'core_package', 'update_packages')));
