ALTER TABLE review_publications ADD COLUMN staging_checked_at INTEGER;
ALTER TABLE review_publications ADD COLUMN staging_checked_head TEXT
    CHECK (staging_checked_head IS NULL OR staging_checked_head = '' OR length(staging_checked_head) IN (40, 64));
