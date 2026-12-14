ALTER TABLE completion_reports ADD COLUMN core_changed_paths INTEGER CHECK (core_changed_paths >= 0);
