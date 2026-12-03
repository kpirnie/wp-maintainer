CREATE TABLE resource_limits (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    workers INTEGER NOT NULL CHECK (workers BETWEEN 1 AND 64),
    cpu_ceiling INTEGER NOT NULL CHECK (cpu_ceiling BETWEEN 1 AND 100),
    memory_floor_mib INTEGER NOT NULL CHECK (memory_floor_mib BETWEEN 0 AND 4000000),
    disk_floor_mib INTEGER NOT NULL CHECK (disk_floor_mib BETWEEN 0 AND 400000000)
) STRICT;

INSERT INTO resource_limits (singleton, workers, cpu_ceiling, memory_floor_mib, disk_floor_mib)
VALUES (1, 1, 85, 512, 2048);

ALTER TABLE run_attempts ADD COLUMN reserved_memory_mib INTEGER NOT NULL DEFAULT 0 CHECK (reserved_memory_mib >= 0);
ALTER TABLE run_attempts ADD COLUMN reserved_disk_mib INTEGER NOT NULL DEFAULT 0 CHECK (reserved_disk_mib >= 0);
