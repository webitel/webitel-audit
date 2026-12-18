-- Forms without a type of their engine ratings (expected: no rows)
SELECT f.id AS form_id, s.types AS audit_types, x.types AS engine_types
  FROM call_center.cc_audit_form f
  JOIN audit.scorecard s ON s.id = f.id
 CROSS JOIN LATERAL (SELECT array_agg(DISTINCT CASE WHEN r.call_id IS NOT NULL THEN 1 ELSE 2 END::smallint) AS types
                       FROM call_center.cc_audit_rate r
                      WHERE r.form_id = f.id
                        AND (r.call_id IS NULL) <> (r.conversation_id IS NULL)) AS x
 WHERE f.created_at >= current_setting('migrate_data.from')::timestamptz
   AND f.created_at < current_setting('migrate_data.to')::timestamptz
   AND NOT s.types @> coalesce(x.types, '{}')
 ORDER BY f.id;
