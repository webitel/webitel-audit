-- Form differences (expected: no rows)
WITH old_form AS (
    SELECT f.id, f.domain_id, f.name::text AS name, nullif(f.description, '')::text AS description, f.enabled,
           f.editable AND NOT EXISTS (SELECT FROM call_center.cc_audit_rate r WHERE r.form_id = f.id) AS editable,
           f.created_at, f.created_by,
           coalesce(f.updated_at, f.created_at) AS updated_at, f.updated_by
      FROM call_center.cc_audit_form f
     WHERE f.created_at >= current_setting('migrate_data.from')::timestamptz AND f.created_at < current_setting('migrate_data.to')::timestamptz
),
new_form AS (
    SELECT s.id, s.domain_id, s.name, s.description, s.enabled, s.editable, s.created_at,
           s.created_by, s.updated_at, s.updated_by
      FROM audit.scorecard s
     WHERE s.id IN (SELECT id FROM old_form)
        OR (s.created_at >= current_setting('migrate_data.from')::timestamptz AND s.created_at < current_setting('migrate_data.to')::timestamptz)
)
SELECT 'engine only' AS side, d.* FROM (TABLE old_form EXCEPT TABLE new_form) AS d
UNION ALL
SELECT 'audit only', d.* FROM (TABLE new_form EXCEPT TABLE old_form) AS d
ORDER BY 2, 1;
