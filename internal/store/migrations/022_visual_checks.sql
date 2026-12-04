CREATE TABLE visual_checks (
    run_id INTEGER PRIMARY KEY REFERENCES runs(id),
    endpoint TEXT NOT NULL,
    request_key TEXT NOT NULL UNIQUE,
    project_id TEXT NOT NULL DEFAULT '',
    remote_run_id TEXT NOT NULL DEFAULT '',
    outcome TEXT NOT NULL DEFAULT '' CHECK (outcome IN ('', 'succeeded', 'failed')),
    CHECK (remote_run_id = '' OR project_id <> '')
) STRICT;
