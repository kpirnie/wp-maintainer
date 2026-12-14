ALTER TABLE run_events ADD COLUMN local_staging_http_status INTEGER CHECK (
    local_staging_http_status IS NULL
    OR (event = 'run.approve' AND attempt_id IS NOT NULL AND local_staging_http_status BETWEEN 200 AND 299)
);
