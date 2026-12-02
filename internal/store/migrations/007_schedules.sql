CREATE TABLE schedules (
    id INTEGER PRIMARY KEY,
    client_id INTEGER UNIQUE REFERENCES clients(id),
    site_id INTEGER UNIQUE REFERENCES sites(id),
    enabled INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    anchor_date TEXT NOT NULL,
    local_time TEXT NOT NULL,
    time_zone TEXT NOT NULL,
    frequency TEXT NOT NULL CHECK (frequency IN ('', 'daily', 'weekly', 'monthly')),
    interval INTEGER NOT NULL,
    CHECK ((client_id IS NULL) <> (site_id IS NULL)),
    CHECK ((enabled = 1 AND length(anchor_date) = 10 AND length(local_time) = 5
        AND length(time_zone) > 0 AND length(frequency) > 0 AND interval BETWEEN 1 AND 366)
        OR (enabled = 0 AND anchor_date = '' AND local_time = '' AND time_zone = '' AND frequency = '' AND interval = 0))
) STRICT;
