ALTER TABLE run_events ADD COLUMN request_number INTEGER
    CHECK (request_number IS NULL OR (event = 'review.production_request_recorded' AND request_number > 0));
