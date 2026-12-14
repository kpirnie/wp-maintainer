ALTER TABLE audit_reports ADD COLUMN scheduled_date TEXT NOT NULL DEFAULT '';
ALTER TABLE completion_reports ADD COLUMN scheduled_date TEXT NOT NULL DEFAULT '';
