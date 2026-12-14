ALTER TABLE completion_reports ADD COLUMN staging_approval_http_status INTEGER
    CHECK (staging_approval_http_status BETWEEN 200 AND 299);
