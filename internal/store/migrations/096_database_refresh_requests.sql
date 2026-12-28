CREATE TABLE database_refresh_requests (
    attempt_id INTEGER PRIMARY KEY REFERENCES run_attempts(id) ON DELETE CASCADE,
    request_key TEXT NOT NULL UNIQUE CHECK (length(request_key) = 48 AND request_key NOT GLOB '*[^a-f0-9]*')
) STRICT;
