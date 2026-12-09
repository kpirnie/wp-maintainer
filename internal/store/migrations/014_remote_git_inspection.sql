ALTER TABLE staging_inspections ADD COLUMN remote_state TEXT NOT NULL DEFAULT 'not_checked'
    CHECK (remote_state IN ('not_checked', 'not_configured', 'verified', 'missing', 'failed'));
ALTER TABLE staging_inspections ADD COLUMN production_ref TEXT NOT NULL DEFAULT '';
ALTER TABLE staging_inspections ADD COLUMN staging_ref TEXT NOT NULL DEFAULT '';
ALTER TABLE staging_inspections ADD COLUMN production_head TEXT NOT NULL DEFAULT '';
ALTER TABLE staging_inspections ADD COLUMN staging_head TEXT NOT NULL DEFAULT '';
