ALTER TABLE review_staging_approvals ADD COLUMN deployment_http_status INTEGER
    CHECK (deployment_http_status BETWEEN 200 AND 299);
