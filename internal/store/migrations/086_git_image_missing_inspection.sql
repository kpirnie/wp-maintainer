ALTER TABLE staging_inspections ADD COLUMN git_image_missing INTEGER NOT NULL DEFAULT 0
    CHECK (git_image_missing = 0 OR (git_image_missing = 1 AND failure = 'git'));
