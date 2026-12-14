ALTER TABLE component_preparations ADD COLUMN component_changes TEXT
    CHECK (component_changes IS NULL OR (changed_paths IS NOT NULL
        AND length(component_changes) <= 4096 AND json_type(component_changes) = 'object'));
