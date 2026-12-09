CREATE TABLE blackout_windows (
    id INTEGER PRIMARY KEY,
    client_id INTEGER REFERENCES clients(id),
    site_id INTEGER REFERENCES sites(id),
    name TEXT NOT NULL,
    starts_at INTEGER NOT NULL,
    ends_at INTEGER NOT NULL,
    anchor_date TEXT NOT NULL DEFAULT '',
    local_time TEXT NOT NULL DEFAULT '',
    time_zone TEXT NOT NULL DEFAULT '',
    frequency TEXT NOT NULL DEFAULT '',
    interval INTEGER NOT NULL DEFAULT 0,
    duration_minutes INTEGER NOT NULL DEFAULT 0,
    CHECK (client_id IS NULL OR site_id IS NULL),
    CHECK ((frequency = '' AND starts_at < ends_at AND duration_minutes = 0)
        OR (frequency IN ('daily','weekly','monthly') AND starts_at = 0 AND ends_at = 0
            AND duration_minutes BETWEEN 1 AND 527040 AND interval BETWEEN 1 AND 366))
) STRICT;

CREATE INDEX blackout_windows_client_idx ON blackout_windows(client_id);
CREATE INDEX blackout_windows_site_idx ON blackout_windows(site_id);

ALTER TABLE runs ADD COLUMN blackout_held_at INTEGER;

CREATE TABLE run_blackout_overrides (
    run_id INTEGER PRIMARY KEY REFERENCES runs(id),
    actor_id INTEGER NOT NULL REFERENCES accounts(id),
    reason TEXT NOT NULL CHECK (length(reason) BETWEEN 1 AND 500),
    created_at INTEGER NOT NULL
) STRICT;
