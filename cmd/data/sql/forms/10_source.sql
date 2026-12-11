CREATE TEMP TABLE src_form ON COMMIT DROP AS
SELECT f.id, f.domain_id, f.name, nullif(f.description, '') AS description, f.enabled,
       f.editable AND NOT EXISTS (SELECT FROM call_center.cc_audit_rate r WHERE r.form_id = f.id) AS editable,
       f.created_at, f.created_by, coalesce(f.updated_at, f.created_at) AS updated_at, f.updated_by,
       coalesce(f.questions, '[]') AS questions, coalesce(f.team_ids, '{}') AS team_ids
  FROM call_center.cc_audit_form f
 WHERE f.created_at >= current_setting('migrate_data.from')::timestamptz
   AND f.created_at < current_setting('migrate_data.to')::timestamptz;
