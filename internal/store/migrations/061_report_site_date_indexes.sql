CREATE INDEX completion_reports_site_verified ON completion_reports (site_id, verified_at);
CREATE INDEX audit_reports_site_inspected ON audit_reports (site_id, inspected_at);
