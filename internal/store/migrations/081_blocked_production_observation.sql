ALTER TABLE review_production_handoffs ADD COLUMN blocked_observation TEXT
    CHECK (blocked_observation IS NULL OR (length(blocked_observation) <= 512
        AND json_type(blocked_observation) = 'object'));
