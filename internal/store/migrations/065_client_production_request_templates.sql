CREATE TABLE client_production_request_templates (
    client_id INTEGER PRIMARY KEY REFERENCES clients(id) ON DELETE CASCADE,
    title TEXT NOT NULL CHECK (octet_length(title) BETWEEN 1 AND 200),
    description TEXT NOT NULL CHECK (octet_length(description) BETWEEN 1 AND 1600)
) STRICT;
