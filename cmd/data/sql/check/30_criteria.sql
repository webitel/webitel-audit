-- Criterion differences (expected: no rows)
WITH scope AS (
    SELECT f.id, f.questions FROM call_center.cc_audit_form f
     WHERE f.created_at >= current_setting('migrate_data.from')::timestamptz AND f.created_at < current_setting('migrate_data.to')::timestamptz
),
old_criterion AS (
    SELECT md5(format('cc_audit_form/%s/q/%s', f.id, q.ord - 1))::uuid AS id,
           f.id AS scorecard_id,
           NULL::uuid AS group_id,
           (q.ord - 1)::int AS position,
           CASE q.v->>'type' WHEN 'score' THEN 1 WHEN 'options' THEN 2 WHEN 'yes' THEN 3 END AS type,
           coalesce(q.v->>'question', '') AS text,
           nullif(q.v->>'description', '') AS description,
           q.v->>'type' <> 'yes' AND coalesce(q.v->>'required', '') = 'true' AS required,
           coalesce(q.v->>'critical_violation', '') = 'true' AS critical,
           false AS allow_na,
           CASE WHEN q.v->>'type' = 'score' THEN coalesce(q.v->>'min', '0') END AS min_score,
           CASE WHEN q.v->>'type' = 'score' THEN coalesce(q.v->>'max', '0') END AS max_score,
           1::numeric AS weight,
           q.v->>'type' = 'yes' AND coalesce(q.v->>'critical_violation', '') = 'true' AS comment_required,
           NULL::smallint AS comment_threshold
      FROM scope f
     CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(f.questions) = 'array'
                                                  THEN f.questions ELSE '[]' END) WITH ORDINALITY AS q(v, ord)
),
new_criterion AS (
    SELECT c.id, c.scorecard_id, c.group_id, c.position::int, c.type::int, c.text, c.description, c.required,
           c.critical, c.allow_na, c.min_score::text, c.max_score::text, c.weight::numeric, c.comment_required,
           c.comment_threshold
      FROM audit.scorecard_criterion c
     WHERE c.scorecard_id IN (SELECT id FROM scope)
)
SELECT 'engine only' AS side, d.* FROM (TABLE old_criterion EXCEPT TABLE new_criterion) AS d
UNION ALL
SELECT 'audit only', d.* FROM (TABLE new_criterion EXCEPT TABLE old_criterion) AS d
ORDER BY 3, 5, 1;
