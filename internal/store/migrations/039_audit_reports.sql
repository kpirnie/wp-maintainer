CREATE TABLE audit_reports (
    run_id INTEGER PRIMARY KEY REFERENCES runs(id),
    site_id INTEGER NOT NULL REFERENCES sites(id),
    site_name TEXT NOT NULL,
    client_name TEXT NOT NULL,
    inspected_at INTEGER NOT NULL,
    core_version TEXT NOT NULL,
    plugin_count INTEGER NOT NULL,
    theme_count INTEGER NOT NULL,
    comparison_recorded INTEGER NOT NULL CHECK (comparison_recorded IN (0, 1)),
    files_added INTEGER NOT NULL,
    files_modified INTEGER NOT NULL,
    files_removed INTEGER NOT NULL,
    files_replaced INTEGER NOT NULL
) STRICT;

CREATE INDEX audit_reports_site_run ON audit_reports(site_id, run_id DESC);
