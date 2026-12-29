-- Audit ratings of the window that are not in engine (report only; first 50 ids)
SELECT count(*) AS ratings, array_to_string((array_agg(a.id ORDER BY a.id))[1:50], ', ') AS ids
  FROM audit.rating a
 WHERE a.created_at >= current_setting('migrate_data.from')::timestamptz
   AND a.created_at < current_setting('migrate_data.to')::timestamptz
   AND NOT EXISTS (SELECT FROM call_center.cc_audit_rate r WHERE r.id = a.id)
HAVING count(*) > 0;
