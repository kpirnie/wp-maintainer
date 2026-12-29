ALTER TABLE staging_inspections ADD COLUMN production_database_socket_unavailable INTEGER NOT NULL DEFAULT 0
    CHECK (production_database_socket_unavailable IN (0, 1));
