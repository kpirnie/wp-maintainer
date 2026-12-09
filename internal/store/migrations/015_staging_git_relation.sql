ALTER TABLE staging_inspections ADD COLUMN staging_relation TEXT NOT NULL DEFAULT ''
    CHECK (staging_relation IN ('', 'matching', 'unknown', 'ahead', 'behind', 'both'));
