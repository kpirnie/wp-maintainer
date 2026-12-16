ALTER TABLE component_preparations ADD COLUMN previous_component_versions TEXT NOT NULL DEFAULT 'null'
    CHECK (previous_component_versions = 'null' OR (component_changes IS NOT NULL
        AND length(previous_component_versions) <= 32768 AND json_type(previous_component_versions) = 'object'));
