CREATE INDEX completion_reports_site_scheduled ON completion_reports (site_id, scheduled_date)
    WHERE scheduled_date <> '';
CREATE INDEX audit_reports_site_scheduled ON audit_reports (site_id, scheduled_date)
    WHERE scheduled_date <> '';
