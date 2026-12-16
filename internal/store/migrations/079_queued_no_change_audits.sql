ALTER TABLE assembled_updates ADD COLUMN audit_pending INTEGER NOT NULL DEFAULT 0
    CHECK (audit_pending = 0 OR (audit_pending = 1 AND changed_paths = 0));
CREATE INDEX assembled_updates_pending_audit ON assembled_updates (run_id) WHERE audit_pending = 1;
