ALTER TABLE runs ADD COLUMN review_visual_required INTEGER NOT NULL DEFAULT 0 CHECK (review_visual_required IN (0, 1));

CREATE TABLE review_visual_checks (
    check_run_id INTEGER PRIMARY KEY REFERENCES runs(id),
    review_run_id INTEGER NOT NULL REFERENCES review_publications(run_id),
    reviewed_commit TEXT NOT NULL CHECK (length(reviewed_commit) IN (40, 64))
) STRICT;

CREATE INDEX review_visual_checks_review ON review_visual_checks(review_run_id, check_run_id DESC);
