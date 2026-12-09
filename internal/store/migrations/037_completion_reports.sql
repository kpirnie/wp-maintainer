CREATE TABLE completion_reports (
    run_id INTEGER PRIMARY KEY REFERENCES review_production_verifications(run_id),
    site_id INTEGER NOT NULL REFERENCES sites(id),
    site_name TEXT NOT NULL,
    client_name TEXT NOT NULL,
    verified_at INTEGER NOT NULL,
    core_version TEXT NOT NULL,
    themes TEXT NOT NULL CHECK (json_valid(themes)),
    plugins TEXT NOT NULL CHECK (json_valid(plugins))
) STRICT;

CREATE INDEX completion_reports_site_run ON completion_reports(site_id, run_id DESC);
