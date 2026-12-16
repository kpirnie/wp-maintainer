ALTER TABLE assembled_updates ADD COLUMN verified_head TEXT NOT NULL DEFAULT ''
    CHECK (verified_head = '' OR (length(verified_head) = length(staging_base)
        AND verified_head NOT GLOB '*[^0-9a-f]*'
        AND (changed_paths = 0 OR verified_head = prepared_commit)));
