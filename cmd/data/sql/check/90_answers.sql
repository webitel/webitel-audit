-- Answer differences (expected: only answers of skipped ratings and answers past the last criterion)
WITH scope AS (
    SELECT r.id, r.form_id, r.answers FROM call_center.cc_audit_rate r
     WHERE r.created_at >= current_setting('migrate_data.from')::timestamptz
       AND r.created_at < current_setting('migrate_data.to')::timestamptz
),
old_answer AS (
    SELECT r.id AS rating_id,
           md5(format('cc_audit_form/%s/q/%s', r.form_id, e.ord - 1))::uuid AS criterion_id,
           CASE WHEN jsonb_typeof(e.v->'score') = 'number' THEN (e.v->>'score')::real END AS score,
           false AS na,
           CASE WHEN jsonb_typeof(e.v->'comment') = 'string' THEN nullif(e.v->>'comment', '') END AS comment,
           CASE WHEN jsonb_typeof(e.v->'updated_at') = 'number'
                THEN to_timestamp((e.v->>'updated_at')::numeric / 1000) END AS updated_at,
           CASE WHEN jsonb_typeof(e.v->'updated_by'->'id') = 'number'
                THEN (e.v->'updated_by'->>'id')::numeric::bigint END AS updated_by
      FROM scope r
     CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(r.answers) = 'array'
                                                  THEN r.answers ELSE '[]' END) WITH ORDINALITY AS e(v, ord)
     WHERE jsonb_typeof(e.v) = 'object'
),
new_answer AS (
    SELECT a.rating_id, a.criterion_id, a.score, a.na, a.comment, a.updated_at, a.updated_by
      FROM audit.rating_answer a
     WHERE a.rating_id IN (SELECT id FROM scope)
)
SELECT 'engine only' AS side, d.* FROM (TABLE old_answer EXCEPT TABLE new_answer) AS d
UNION ALL
SELECT 'audit only', d.* FROM (TABLE new_answer EXCEPT TABLE old_answer) AS d
ORDER BY 2, 3, 1;
