ALTER TABLE review_production_verifications ADD COLUMN report_pending INTEGER NOT NULL DEFAULT 0
    CHECK (report_pending IN (0, 1));
CREATE INDEX review_production_pending_reports ON review_production_verifications(run_id)
    WHERE report_pending = 1;
