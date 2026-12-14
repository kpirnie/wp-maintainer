ALTER TABLE health_checks ADD COLUMN url_mismatch INTEGER NOT NULL DEFAULT 0
    CHECK (url_mismatch = 0 OR (url_mismatch = 1 AND state = 'unconfigured'));
