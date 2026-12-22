ALTER TABLE staging_inspections ADD COLUMN public_core_offer_state TEXT NOT NULL DEFAULT ''
    CHECK (public_core_offer_state IN ('', 'unavailable', 'no_offer', 'offered'));
ALTER TABLE staging_inspections ADD COLUMN public_core_offer_version TEXT NOT NULL DEFAULT ''
    CHECK (length(public_core_offer_version) <= 17 AND (public_core_offer_state = 'offered') = (length(public_core_offer_version) > 0));
