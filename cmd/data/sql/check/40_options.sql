-- Option differences (expected: no rows)
WITH scope AS (
    SELECT f.id, f.questions FROM call_center.cc_audit_form f
     WHERE f.created_at >= current_setting('migrate_data.from')::timestamptz AND f.created_at < current_setting('migrate_data.to')::timestamptz
),
old_option AS (
    SELECT md5(format('cc_audit_form/%s/q/%s/o/%s', f.id, q.ord - 1, o.ord - 1))::uuid AS id,
           md5(format('cc_audit_form/%s/q/%s', f.id, q.ord - 1))::uuid AS criterion_id,
           f.id AS scorecard_id,
           (o.ord - 1)::int AS position,
           coalesce(o.v->>'name', '') AS name,
           CASE coalesce(jsonb_typeof(o.v->'score'), 'null')
                WHEN 'number' THEN (o.v->>'score')::real
                WHEN 'null' THEN 0::real
                ELSE 'NaN'::real END AS score,
           false AS comment_required
      FROM scope f
     CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(f.questions) = 'array'
                                                  THEN f.questions ELSE '[]' END) WITH ORDINALITY AS q(v, ord)
     CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN q.v->>'type' = 'options' AND jsonb_typeof(q.v->'options') = 'array'
                                                  THEN q.v->'options' ELSE '[]' END) WITH ORDINALITY AS o(v, ord)
),
new_option AS (
    SELECT o.id, o.criterion_id, c.scorecard_id, o.position::int, o.name, o.score, o.comment_required
      FROM audit.scorecard_criterion_option o
      JOIN audit.scorecard_criterion c ON c.id = o.criterion_id
     WHERE c.scorecard_id IN (SELECT id FROM scope)
)
SELECT 'engine only' AS side, d.* FROM (TABLE old_option EXCEPT TABLE new_option) AS d
UNION ALL
SELECT 'audit only', d.* FROM (TABLE new_option EXCEPT TABLE old_option) AS d
ORDER BY 4, 3, 5, 1;
