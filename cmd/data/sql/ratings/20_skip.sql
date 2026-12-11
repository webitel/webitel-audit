CREATE TEMP TABLE skip_rating (rating_id bigint PRIMARY KEY, reason text NOT NULL) ON COMMIT DROP;

INSERT INTO skip_rating
SELECT x.id, 'call_id and conversation_id are both set or both empty'
  FROM src_rating x
 WHERE (x.call_id IS NULL) = (x.conversation_id IS NULL)
ON CONFLICT DO NOTHING;

INSERT INTO skip_rating
SELECT x.id, 'call_id is not a uuid' FROM src_rating x WHERE x.call_id IS NOT NULL AND x.interaction_id IS NULL
ON CONFLICT DO NOTHING;

INSERT INTO skip_rating
SELECT x.id, 'form is not in audit (skipped or outside the windows run so far)'
  FROM src_rating x
 WHERE EXISTS (SELECT FROM skip s WHERE s.form_id = x.form_id)
    OR NOT EXISTS (SELECT FROM audit.scorecard s WHERE s.id = x.form_id AND s.domain_id = x.domain_id)
ON CONFLICT DO NOTHING;

INSERT INTO skip_rating
SELECT x.id, 'answers is not an array' FROM src_rating x WHERE jsonb_typeof(x.answers) <> 'array'
ON CONFLICT DO NOTHING;

INSERT INTO skip_rating
SELECT DISTINCT x.id, 'answer has a value of a wrong type'
  FROM src_rating x
 CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(x.answers) = 'array'
                                              THEN x.answers ELSE '[]' END) AS e(v)
 WHERE jsonb_typeof(e.v) NOT IN ('object', 'null')
    OR (jsonb_typeof(e.v) = 'object'
        AND (coalesce(jsonb_typeof(e.v->'score'), 'null') <> 'number'
          OR coalesce(jsonb_typeof(e.v->'comment'), 'string') NOT IN ('string', 'null')
          OR coalesce(jsonb_typeof(e.v->'updated_at'), 'number') NOT IN ('number', 'null')
          OR coalesce(jsonb_typeof(e.v->'updated_by'), 'null') NOT IN ('object', 'null')
          OR (jsonb_typeof(e.v->'updated_by') = 'object'
              AND coalesce(jsonb_typeof(e.v->'updated_by'->'id'), 'null') <> 'number')))
ON CONFLICT DO NOTHING;

INSERT INTO skip_rating
SELECT x.id, 'id belongs to an audit rating of another domain or interaction'
  FROM src_rating x
  JOIN audit.rating a ON a.id = x.id
 WHERE (a.domain_id, a.interaction_type, a.interaction_id)
       IS DISTINCT FROM (x.domain_id, x.interaction_type, x.interaction_id)
ON CONFLICT DO NOTHING;

INSERT INTO skip_rating
SELECT x.id, 'interaction is rated by another audit rating'
  FROM src_rating x
  JOIN audit.rating a ON a.interaction_id = x.interaction_id AND a.interaction_type = x.interaction_type
 WHERE a.id <> x.id
ON CONFLICT DO NOTHING;

DELETE FROM src_rating x USING skip_rating s WHERE s.rating_id = x.id;

INSERT INTO skip_rating
SELECT x.id, 'operator of the root call is rated by another rating'
  FROM src_rating x
 WHERE x.interaction_type = 1
   AND x.rated_user_id IS NOT NULL
   AND (EXISTS (SELECT FROM audit.rating a
                 WHERE a.interaction_type = 1 AND a.interaction_parent_id = x.interaction_parent_id
                   AND a.rated_user_id = x.rated_user_id AND a.id <> x.id)
     OR EXISTS (SELECT FROM src_rating y
                 WHERE y.interaction_type = 1 AND y.interaction_parent_id = x.interaction_parent_id
                   AND y.rated_user_id = x.rated_user_id AND y.id < x.id))
ON CONFLICT DO NOTHING;

DELETE FROM src_rating x USING skip_rating s WHERE s.rating_id = x.id;
