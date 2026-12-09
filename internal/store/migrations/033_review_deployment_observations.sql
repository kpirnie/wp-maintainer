ALTER TABLE review_publications ADD COLUMN deployment_checked_at INTEGER;
ALTER TABLE review_publications ADD COLUMN deployment_http_status INTEGER
    CHECK (deployment_http_status IS NULL OR deployment_http_status = 0 OR deployment_http_status BETWEEN 100 AND 599);
ALTER TABLE review_publications ADD COLUMN deployment_revision TEXT
    CHECK (deployment_revision IS NULL OR deployment_revision = '' OR length(deployment_revision) IN (40, 64));
