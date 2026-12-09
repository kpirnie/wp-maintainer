CREATE TABLE report_retention_default (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    days INTEGER NOT NULL CHECK (days BETWEEN 1 AND 3650)
) STRICT;

INSERT INTO report_retention_default VALUES (1, 90);

CREATE TABLE client_report_retention (
    client_id INTEGER PRIMARY KEY REFERENCES clients(id) ON DELETE CASCADE,
    days INTEGER NOT NULL CHECK (days BETWEEN 1 AND 3650)
) STRICT;
