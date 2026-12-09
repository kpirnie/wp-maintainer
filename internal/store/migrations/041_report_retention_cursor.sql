CREATE TABLE report_retention_cursor (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    finished_date TEXT NOT NULL
) STRICT;
