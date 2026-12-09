ALTER TABLE staging_inspections ADD COLUMN compared_staging_core TEXT NOT NULL DEFAULT '';
ALTER TABLE staging_inspections ADD COLUMN compared_production_core TEXT NOT NULL DEFAULT '';
UPDATE staging_inspections SET
    compared_staging_core = COALESCE(json_extract(CAST(file_report AS TEXT), '$.wordpress_core.staging'), ''),
    compared_production_core = COALESCE(json_extract(CAST(file_report AS TEXT), '$.wordpress_core.production'), '')
WHERE CASE WHEN json_valid(CAST(file_report AS TEXT))
    THEN json_extract(CAST(file_report AS TEXT), '$.schema_version') = 2 ELSE 0 END;
