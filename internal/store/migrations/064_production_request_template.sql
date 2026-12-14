CREATE TABLE production_request_template (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    title TEXT NOT NULL CHECK (octet_length(title) BETWEEN 1 AND 200),
    description TEXT NOT NULL CHECK (octet_length(description) BETWEEN 1 AND 1600)
) STRICT;
