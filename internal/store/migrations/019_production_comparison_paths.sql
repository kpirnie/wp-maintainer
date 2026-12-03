ALTER TABLE staging_inspections ADD COLUMN file_paths TEXT NOT NULL DEFAULT 'null'
    CHECK (length(file_paths) <= 98304);
