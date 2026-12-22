ALTER TABLE staging_inspections ADD COLUMN public_plugin_offer_state TEXT NOT NULL DEFAULT ''
    CHECK (public_plugin_offer_state IN ('', 'checked', 'skipped', 'unavailable'));
ALTER TABLE staging_inspections ADD COLUMN public_theme_offer_state TEXT NOT NULL DEFAULT ''
    CHECK (public_theme_offer_state IN ('', 'checked', 'skipped', 'unavailable'));
ALTER TABLE audit_reports ADD COLUMN public_plugin_offer_state TEXT NOT NULL DEFAULT ''
    CHECK (public_plugin_offer_state IN ('', 'checked', 'skipped', 'unavailable'));
ALTER TABLE audit_reports ADD COLUMN public_theme_offer_state TEXT NOT NULL DEFAULT ''
    CHECK (public_theme_offer_state IN ('', 'checked', 'skipped', 'unavailable'));
