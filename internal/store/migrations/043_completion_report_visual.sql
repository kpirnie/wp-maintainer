ALTER TABLE completion_reports ADD COLUMN visual_comparisons INTEGER NOT NULL DEFAULT 0
    CHECK (visual_comparisons BETWEEN 0 AND 10000);
