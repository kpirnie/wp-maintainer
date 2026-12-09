ALTER TABLE staging_inspections ADD COLUMN file_report BLOB
    CHECK (length(file_report) <= 4194304);
