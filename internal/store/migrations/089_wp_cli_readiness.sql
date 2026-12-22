ALTER TABLE staging_inspections ADD COLUMN wp_cli_state TEXT NOT NULL DEFAULT ''
    CHECK (wp_cli_state IN ('', 'not_configured', 'image_missing', 'ready', 'unavailable'));
ALTER TABLE staging_inspections ADD COLUMN wp_cli_version TEXT NOT NULL DEFAULT ''
    CHECK (length(wp_cli_version) <= 64 AND (wp_cli_state = 'ready') = (length(wp_cli_version) > 0));
