CREATE TEMP TABLE src_criterion ON COMMIT DROP AS
SELECT md5(format('cc_audit_form/%s/q/%s', f.id, q.ord - 1))::uuid AS id,
       f.id AS scorecard_id,
       (q.ord - 1)::smallint AS position,
       CASE q.v->>'type' WHEN 'score' THEN 1 WHEN 'options' THEN 2 WHEN 'yes' THEN 3 END::smallint AS type,
       coalesce(q.v->>'question', '') AS text,
       nullif(q.v->>'description', '') AS description,
       q.v->>'type' <> 'yes' AND coalesce((q.v->>'required')::boolean, false) AS required,
       coalesce((q.v->>'critical_violation')::boolean, false) AS critical,
       CASE WHEN q.v->>'type' = 'score' THEN coalesce((q.v->>'min')::numeric, 0)::smallint END AS min_score,
       CASE WHEN q.v->>'type' = 'score' THEN coalesce((q.v->>'max')::numeric, 0)::smallint END AS max_score,
       q.v->>'type' = 'yes' AND coalesce((q.v->>'critical_violation')::boolean, false) AS comment_required,
       CASE WHEN q.v->>'type' = 'options' AND jsonb_typeof(q.v->'options') = 'array'
            THEN q.v->'options' ELSE '[]' END AS options
  FROM src_form f
 CROSS JOIN LATERAL jsonb_array_elements(f.questions) WITH ORDINALITY AS q(v, ord);

CREATE TEMP TABLE src_option ON COMMIT DROP AS
SELECT md5(format('cc_audit_form/%s/q/%s/o/%s', c.scorecard_id, c.position, o.ord - 1))::uuid AS id,
       c.id AS criterion_id,
       c.scorecard_id,
       (o.ord - 1)::smallint AS position,
       coalesce(o.v->>'name', '') AS name,
       coalesce((o.v->>'score')::real, 0) AS score
  FROM src_criterion c
 CROSS JOIN LATERAL jsonb_array_elements(c.options) WITH ORDINALITY AS o(v, ord);

CREATE TEMP TABLE src_team ON COMMIT DROP AS
SELECT DISTINCT f.id AS scorecard_id, t.id AS team_id, f.domain_id
  FROM src_form f
 CROSS JOIN LATERAL unnest(f.team_ids) AS u(team_id)
  JOIN call_center.cc_team t ON t.id = u.team_id AND t.domain_id = f.domain_id;

CREATE TEMP TABLE src_acl ON COMMIT DROP AS
SELECT a.dc, a.object, a.grantor, a.subject, a.access
  FROM call_center.cc_audit_form_acl a
  JOIN src_form f ON f.id = a.object;
