ALTER TABLE health_checks ADD COLUMN deployment_revision TEXT NOT NULL DEFAULT ''
    CHECK (deployment_revision = '' OR (
        state = 'response' AND http_status BETWEEN 200 AND 299
        AND length(deployment_revision) IN (40, 64)
        AND deployment_revision NOT GLOB '*[^0-9a-f]*'
    ));
