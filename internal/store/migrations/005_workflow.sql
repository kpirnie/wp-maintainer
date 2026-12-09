CREATE TABLE runs (
    id INTEGER PRIMARY KEY,
    site_id INTEGER NOT NULL REFERENCES sites(id),
    workspace TEXT NOT NULL,
    scheduled_date TEXT,
    not_before INTEGER NOT NULL,
    priority INTEGER NOT NULL,
    exclusive INTEGER NOT NULL CHECK (exclusive IN (0, 1)),
    configuration_revision TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('queued', 'running', 'pausing', 'paused', 'cancelling', 'cancelled', 'completed', 'failed')),
    pause_reason TEXT CHECK (pause_reason IN ('operator', 'approval', 'reconciliation')),
    interrupted_status TEXT CHECK (interrupted_status IN ('running', 'pausing', 'cancelling')),
    current_step INTEGER NOT NULL DEFAULT 0 CHECK (current_step >= 0),
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    CHECK ((status = 'paused') = (pause_reason IS NOT NULL)),
    CHECK ((pause_reason IS 'reconciliation') = (interrupted_status IS NOT NULL))
) STRICT;

CREATE UNIQUE INDEX runs_one_active_site ON runs (site_id)
WHERE status IN ('queued', 'running', 'pausing', 'paused', 'cancelling');

CREATE UNIQUE INDEX runs_scheduled_once ON runs (site_id, scheduled_date)
WHERE scheduled_date IS NOT NULL;

CREATE INDEX runs_queue ON runs (status, priority DESC, not_before, id);

CREATE TABLE run_steps (
    run_id INTEGER NOT NULL REFERENCES runs(id),
    position INTEGER NOT NULL CHECK (position >= 0),
    name TEXT NOT NULL,
    approval_required INTEGER NOT NULL CHECK (approval_required IN (0, 1)),
    PRIMARY KEY (run_id, position),
    UNIQUE (run_id, name)
) STRICT, WITHOUT ROWID;

CREATE TABLE run_attempts (
    id INTEGER PRIMARY KEY,
    run_id INTEGER NOT NULL,
    step INTEGER NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('running', 'succeeded', 'failed', 'unknown', 'no_effect')),
    started_at INTEGER NOT NULL,
    ended_at INTEGER,
    FOREIGN KEY (run_id, step) REFERENCES run_steps(run_id, position),
    CHECK ((status = 'running') = (ended_at IS NULL))
) STRICT;

CREATE UNIQUE INDEX run_attempts_open ON run_attempts (run_id)
WHERE status IN ('running', 'unknown');

CREATE TABLE run_events (
    id INTEGER PRIMARY KEY,
    run_id INTEGER NOT NULL REFERENCES runs(id),
    actor_id INTEGER REFERENCES accounts(id) ON DELETE SET NULL,
    event TEXT NOT NULL,
    attempt_id INTEGER REFERENCES run_attempts(id),
    occurred_at INTEGER NOT NULL
) STRICT;

CREATE INDEX run_events_run ON run_events (run_id, id);
