CREATE TABLE scheduled_planning_issues_next (
    site_id INTEGER PRIMARY KEY REFERENCES sites(id) ON DELETE CASCADE,
    configuration_revision INTEGER NOT NULL,
    scheduled_date TEXT NOT NULL,
    due_at INTEGER NOT NULL,
    observed_at INTEGER NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('unconfigured', 'unavailable')),
    reason TEXT NOT NULL DEFAULT '' CHECK (reason = '' OR (state = 'unconfigured'
        AND reason IN ('sync_setup', 'review_setup', 'core_package', 'update_packages', 'local_health', 'scanner_image', 'visual_provider', 'visual_staging_endpoint', 'git_image')))
) STRICT;

INSERT INTO scheduled_planning_issues_next (site_id, configuration_revision, scheduled_date, due_at, observed_at, state, reason)
SELECT site_id, configuration_revision, scheduled_date, due_at, observed_at, state, reason
FROM scheduled_planning_issues;

DROP TABLE scheduled_planning_issues;
ALTER TABLE scheduled_planning_issues_next RENAME TO scheduled_planning_issues;
