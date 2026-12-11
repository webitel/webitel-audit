-- ACL differences (expected: no rows)
WITH scope AS (
    SELECT f.id FROM call_center.cc_audit_form f
     WHERE f.created_at >= current_setting('migrate_data.from')::timestamptz AND f.created_at < current_setting('migrate_data.to')::timestamptz
),
old_acl AS (
    SELECT a.dc, a.object, a.subject, a.access, a.grantor
      FROM call_center.cc_audit_form_acl a
     WHERE a.object IN (SELECT id FROM scope)
),
new_acl AS (
    SELECT a.dc, a.object::int, a.subject, a.access, a.grantor
      FROM audit.scorecard_acl a
     WHERE a.object IN (SELECT id FROM scope)
)
SELECT 'engine only' AS side, d.* FROM (TABLE old_acl EXCEPT TABLE new_acl) AS d
UNION ALL
SELECT 'audit only', d.* FROM (TABLE new_acl EXCEPT TABLE old_acl) AS d
ORDER BY 3, 4, 1;
