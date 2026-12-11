-- Counts
WITH old_form AS (
    SELECT f.* FROM call_center.cc_audit_form f
     WHERE f.created_at >= current_setting('migrate_data.from')::timestamptz AND f.created_at < current_setting('migrate_data.to')::timestamptz
),
new_form AS (
    SELECT s.* FROM audit.scorecard s
     WHERE s.id IN (SELECT id FROM old_form)
        OR (s.created_at >= current_setting('migrate_data.from')::timestamptz AND s.created_at < current_setting('migrate_data.to')::timestamptz)
),
old_question AS (
    SELECT f.id AS form_id, q.v
      FROM old_form f
     CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(f.questions) = 'array'
                                                  THEN f.questions ELSE '[]' END) AS q(v)
),
old_rating AS (
    SELECT r.id, r.answers FROM call_center.cc_audit_rate r
     WHERE r.created_at >= current_setting('migrate_data.from')::timestamptz
       AND r.created_at < current_setting('migrate_data.to')::timestamptz
),
new_rating AS (
    SELECT a.id FROM audit.rating a
     WHERE a.id IN (SELECT id FROM old_rating)
        OR (a.created_at >= current_setting('migrate_data.from')::timestamptz
            AND a.created_at < current_setting('migrate_data.to')::timestamptz)
)
SELECT 'forms' AS item, (SELECT count(*) FROM old_form) AS engine, (SELECT count(*) FROM new_form) AS audit
UNION ALL
SELECT 'criteria', (SELECT count(*) FROM old_question),
       (SELECT count(*) FROM audit.scorecard_criterion c WHERE c.scorecard_id IN (SELECT id FROM new_form))
UNION ALL
SELECT 'options',
       (SELECT coalesce(sum(jsonb_array_length(q.v->'options')), 0) FROM old_question q
         WHERE q.v->>'type' = 'options' AND jsonb_typeof(q.v->'options') = 'array'),
       (SELECT count(*) FROM audit.scorecard_criterion_option o
          JOIN audit.scorecard_criterion c ON c.id = o.criterion_id
         WHERE c.scorecard_id IN (SELECT id FROM new_form))
UNION ALL
SELECT 'teams', (SELECT count(DISTINCT (f.id, u.team_id)) FROM old_form f CROSS JOIN LATERAL unnest(f.team_ids) AS u(team_id)),
       (SELECT count(*) FROM audit.scorecard_team t WHERE t.scorecard_id IN (SELECT id FROM new_form))
UNION ALL
SELECT 'acl', (SELECT count(*) FROM call_center.cc_audit_form_acl a WHERE a.object IN (SELECT id FROM old_form)),
       (SELECT count(*) FROM audit.scorecard_acl a WHERE a.object IN (SELECT id FROM new_form))
UNION ALL
SELECT 'ratings', (SELECT count(*) FROM old_rating), (SELECT count(*) FROM new_rating)
UNION ALL
SELECT 'answers',
       (SELECT count(*) FROM old_rating r
         CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(r.answers) = 'array'
                                                      THEN r.answers ELSE '[]' END) AS e(v)
         WHERE jsonb_typeof(e.v) = 'object'),
       (SELECT count(*) FROM audit.rating_answer a WHERE a.rating_id IN (SELECT id FROM new_rating));
