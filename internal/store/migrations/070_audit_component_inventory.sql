ALTER TABLE staging_inspections ADD COLUMN plugin_versions TEXT CHECK (
    plugin_versions IS NULL OR (json_valid(plugin_versions) AND octet_length(plugin_versions) <= 16384));
ALTER TABLE staging_inspections ADD COLUMN theme_versions TEXT CHECK (
    theme_versions IS NULL OR (json_valid(theme_versions) AND octet_length(theme_versions) <= 16384));
ALTER TABLE audit_reports ADD COLUMN plugin_versions TEXT CHECK (
    plugin_versions IS NULL OR (json_valid(plugin_versions) AND octet_length(plugin_versions) <= 16384));
ALTER TABLE audit_reports ADD COLUMN theme_versions TEXT CHECK (
    theme_versions IS NULL OR (json_valid(theme_versions) AND octet_length(theme_versions) <= 16384));
