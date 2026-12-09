ALTER TABLE clients ADD COLUMN status TEXT NOT NULL DEFAULT 'active'
    CHECK (status IN ('active', 'disabled', 'archived'));

ALTER TABLE sites ADD COLUMN status TEXT NOT NULL DEFAULT 'active'
    CHECK (status IN ('active', 'disabled', 'archived'));

ALTER TABLE clients ADD COLUMN maintenance_resumed_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sites ADD COLUMN maintenance_resumed_at INTEGER NOT NULL DEFAULT 0;
