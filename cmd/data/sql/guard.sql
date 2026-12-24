-- Audit rows newer than every engine row (expected: none until the switch to webitel-audit)
SELECT t.tbl, t.audit_newest, t.engine_newest
  FROM (SELECT 'scorecard' AS tbl,
               (SELECT max(greatest(created_at, updated_at)) FROM audit.scorecard) AS audit_newest,
               (SELECT max(greatest(created_at, updated_at)) FROM call_center.cc_audit_form) AS engine_newest
        UNION ALL
        SELECT 'rating',
               (SELECT max(greatest(created_at, updated_at)) FROM audit.rating),
               (SELECT max(greatest(created_at, updated_at)) FROM call_center.cc_audit_rate)) AS t
 WHERE t.audit_newest > coalesce(t.engine_newest, '-infinity');
