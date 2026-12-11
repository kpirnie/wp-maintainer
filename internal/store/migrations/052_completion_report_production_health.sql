ALTER TABLE review_production_verifications ADD COLUMN production_http_status INTEGER
    CHECK (production_http_status BETWEEN 200 AND 299);
ALTER TABLE completion_reports ADD COLUMN production_http_status INTEGER
    CHECK (production_http_status BETWEEN 200 AND 299);
