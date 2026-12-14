CREATE TABLE scheduled_planning_issues (
    site_id INTEGER PRIMARY KEY REFERENCES sites(id) ON DELETE CASCADE,
    configuration_revision INTEGER NOT NULL,
    scheduled_date TEXT NOT NULL,
    due_at INTEGER NOT NULL,
    observed_at INTEGER NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('unconfigured', 'unavailable'))
) STRICT;
