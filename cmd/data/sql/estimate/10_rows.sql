-- Engine rows by created_at period; the copy writes at most this many rows (snapshots: one per rated form)
WITH form AS (
    SELECT f.created_at,
           CASE WHEN jsonb_typeof(f.questions) = 'array' THEN f.questions ELSE '[]' END AS questions,
           (SELECT count(DISTINCT u) FROM unnest(f.team_ids) AS u) AS teams,
           (SELECT count(*) FROM call_center.cc_audit_form_acl a WHERE a.object = f.id) AS acl
      FROM call_center.cc_audit_form f
     WHERE f.created_at >= current_setting('migrate_data.from')::timestamptz
       AND f.created_at < current_setting('migrate_data.to')::timestamptz
),
rating AS (
    SELECT r.created_at, r.form_id,
           (SELECT count(*)
              FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.answers) = 'array' THEN r.answers ELSE '[]' END) AS e(v)
             WHERE jsonb_typeof(e.v) = 'object') AS answers
      FROM call_center.cc_audit_rate r
     WHERE r.created_at >= current_setting('migrate_data.from')::timestamptz
       AND r.created_at < current_setting('migrate_data.to')::timestamptz
),
item AS (
    SELECT f.created_at, 1 AS forms, jsonb_array_length(f.questions) AS criteria,
           (SELECT coalesce(sum(jsonb_array_length(q.v->'options')), 0)
              FROM jsonb_array_elements(f.questions) AS q(v)
             WHERE q.v->>'type' = 'options' AND jsonb_typeof(q.v->'options') = 'array') AS options,
           f.teams, f.acl, NULL::int AS form_id, 0 AS ratings, 0 AS answers
      FROM form f
    UNION ALL
    SELECT r.created_at, 0, 0, 0, 0, 0, r.form_id, 1, r.answers
      FROM rating r
),
period AS (
    SELECT to_char(created_at, CASE current_setting('migrate_data.by') WHEN 'month' THEN 'YYYY-MM' ELSE 'YYYY' END)
               AS period,
           i.*
      FROM item i
)
SELECT coalesce(period, 'total') AS period,
       sum(forms) AS forms, sum(criteria) AS criteria, sum(options) AS options, sum(teams) AS teams, sum(acl) AS acl,
       count(DISTINCT form_id) AS snapshots, sum(ratings) AS ratings, sum(answers) AS answers,
       sum(forms + criteria + options + teams + acl + ratings + answers) + count(DISTINCT form_id) AS rows
  FROM period
 GROUP BY ROLLUP (period)
 ORDER BY period IS NULL, period;
