ALTER TABLE core_preparations ADD COLUMN previous_core_version TEXT NOT NULL DEFAULT ''
    CHECK (length(previous_core_version) <= 64 AND (previous_core_version = '' OR changed_paths IS NOT NULL));

ALTER TABLE completion_reports ADD COLUMN previous_core_version TEXT NOT NULL DEFAULT ''
    CHECK (length(previous_core_version) <= 64);
