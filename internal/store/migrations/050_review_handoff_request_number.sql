ALTER TABLE review_production_handoffs ADD COLUMN request_number INTEGER
    CHECK (request_number IS NULL OR request_number > 0);
