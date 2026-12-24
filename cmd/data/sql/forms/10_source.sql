CREATE TEMP TABLE src_form ON COMMIT DROP AS
WITH form AS (
    SELECT f.*
      FROM call_center.cc_audit_form f
     WHERE f.created_at >= current_setting('migrate_data.from')::timestamptz
       AND f.created_at < current_setting('migrate_data.to')::timestamptz
), usage AS (
    SELECT x.id, bool_or(x.rated) AS rated,
           array_agg(DISTINCT x.type ORDER BY x.type) FILTER (WHERE x.type IS NOT NULL) AS types
      FROM (SELECT r.form_id AS id, true AS rated,
                   CASE WHEN (r.call_id IS NULL) = (r.conversation_id IS NULL) THEN NULL
                        WHEN r.call_id IS NOT NULL THEN 1
                        ELSE 2 END::smallint AS type
              FROM call_center.cc_audit_rate r
              JOIN form f ON f.id = r.form_id
            UNION ALL
            SELECT s.id, false, unnest(s.types)
              FROM audit.scorecard s
              JOIN form f ON f.id = s.id AND f.domain_id = s.domain_id) AS x
     GROUP BY x.id
)
SELECT f.id, f.domain_id, f.name, nullif(f.description, '') AS description, f.enabled,
       f.editable AND NOT coalesce(u.rated, false) AS editable,
       f.created_at, f.created_by, coalesce(f.updated_at, f.created_at) AS updated_at, f.updated_by,
       coalesce(f.questions, '[]') AS questions, coalesce(f.team_ids, '{}') AS team_ids,
       coalesce(u.types, '{1}') AS types
  FROM form f
  LEFT JOIN usage u ON u.id = f.id;
