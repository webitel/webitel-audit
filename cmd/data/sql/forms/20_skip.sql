CREATE TEMP TABLE skip (form_id int PRIMARY KEY, reason text NOT NULL) ON COMMIT DROP;

INSERT INTO skip
SELECT f.id, 'created_by is null' FROM src_form f WHERE f.created_by IS NULL
ON CONFLICT DO NOTHING;

INSERT INTO skip
SELECT f.id, 'id belongs to an audit form of another domain'
  FROM src_form f
  JOIN audit.scorecard s ON s.id = f.id AND s.domain_id <> f.domain_id
ON CONFLICT DO NOTHING;

INSERT INTO skip
SELECT f.id, 'name is taken by another audit form'
  FROM src_form f
  JOIN audit.scorecard s ON s.domain_id = f.domain_id AND s.name = f.name AND s.id <> f.id
ON CONFLICT DO NOTHING;

INSERT INTO skip
SELECT f.id, 'questions is not an array' FROM src_form f WHERE jsonb_typeof(f.questions) <> 'array'
ON CONFLICT DO NOTHING;

INSERT INTO skip
SELECT DISTINCT f.id, 'question has an unknown type or a value of a wrong type'
  FROM src_form f
 CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(f.questions) = 'array'
                                              THEN f.questions ELSE '[]' END) AS q(v)
 WHERE jsonb_typeof(q.v) <> 'object'
    OR q.v->>'type' IS NULL
    OR q.v->>'type' NOT IN ('score', 'options', 'yes')
    OR coalesce(jsonb_typeof(q.v->'question'), 'string') NOT IN ('string', 'null')
    OR coalesce(jsonb_typeof(q.v->'description'), 'string') NOT IN ('string', 'null')
    OR coalesce(jsonb_typeof(q.v->'required'), 'boolean') NOT IN ('boolean', 'null')
    OR coalesce(jsonb_typeof(q.v->'critical_violation'), 'boolean') NOT IN ('boolean', 'null')
    OR (q.v->>'type' = 'score' AND EXISTS (
          SELECT FROM unnest(ARRAY[q.v->'min', q.v->'max']) AS m(v)
           WHERE CASE coalesce(jsonb_typeof(m.v), 'null')
                      WHEN 'null' THEN false
                      WHEN 'number' THEN (m.v)::numeric <> trunc((m.v)::numeric)
                                      OR (m.v)::numeric NOT BETWEEN -32768 AND 32767
                      ELSE true END))
    OR (q.v->>'type' = 'options' AND coalesce(jsonb_typeof(q.v->'options'), 'null') NOT IN ('array', 'null'))
    OR (q.v->>'type' = 'options' AND EXISTS (
          SELECT FROM jsonb_array_elements(CASE WHEN jsonb_typeof(q.v->'options') = 'array'
                                                THEN q.v->'options' ELSE '[]' END) AS o(v)
           WHERE jsonb_typeof(o.v) <> 'object'
              OR coalesce(jsonb_typeof(o.v->'name'), 'string') NOT IN ('string', 'null')
              OR coalesce(jsonb_typeof(o.v->'score'), 'number') NOT IN ('number', 'null')))
ON CONFLICT DO NOTHING;

DELETE FROM src_form f USING skip s WHERE s.form_id = f.id;
