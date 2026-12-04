ALTER TABLE visual_checks ADD COLUMN summary TEXT NOT NULL DEFAULT ''
    CHECK (length(summary) <= 4096);
