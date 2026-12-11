ALTER TABLE review_production_handoffs RENAME COLUMN github_repository TO request_repository;
UPDATE review_production_handoffs
SET request_repository = 'https://github.com' || request_repository
WHERE request_repository <> '';
