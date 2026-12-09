CREATE TABLE health_checks (
    attempt_id INTEGER PRIMARY KEY REFERENCES run_attempts(id),
    state TEXT NOT NULL CHECK (state IN ('response', 'no_response', 'unconfigured', 'broker_error')),
    http_status INTEGER NOT NULL CHECK (
        (state = 'response' AND http_status BETWEEN 100 AND 599) OR
        (state <> 'response' AND http_status = 0)
    )
) STRICT;
