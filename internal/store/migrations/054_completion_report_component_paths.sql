ALTER TABLE completion_reports ADD COLUMN theme_changed_paths INTEGER CHECK (theme_changed_paths >= 0);
ALTER TABLE completion_reports ADD COLUMN plugin_changed_paths INTEGER CHECK (plugin_changed_paths >= 0);
