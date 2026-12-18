-- Audit forms of the window that are not in engine (report only)
SELECT count(*) AS forms, string_agg(s.id::text, ', ' ORDER BY s.id) AS ids
  FROM audit.scorecard s
 WHERE s.created_at >= current_setting('migrate_data.from')::timestamptz
   AND s.created_at < current_setting('migrate_data.to')::timestamptz
   AND NOT EXISTS (SELECT FROM call_center.cc_audit_form f WHERE f.id = s.id)
HAVING count(*) > 0;
