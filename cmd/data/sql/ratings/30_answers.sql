CREATE TEMP TABLE src_answer ON COMMIT DROP AS
SELECT x.id AS rating_id,
       md5(format('cc_audit_form/%s/q/%s', x.form_id, e.ord - 1))::uuid AS criterion_id,
       (e.v->>'score')::real AS score,
       nullif(e.v->>'comment', '') AS comment,
       to_timestamp((e.v->>'updated_at')::numeric / 1000) AS updated_at,
       (e.v->'updated_by'->>'id')::bigint AS updated_by,
       EXISTS (SELECT FROM audit.scorecard_criterion c
                WHERE c.id = md5(format('cc_audit_form/%s/q/%s', x.form_id, e.ord - 1))::uuid
                  AND c.scorecard_id = x.form_id) AS has_criterion
  FROM src_rating x
 CROSS JOIN LATERAL jsonb_array_elements(x.answers) WITH ORDINALITY AS e(v, ord)
 WHERE jsonb_typeof(e.v) = 'object';
