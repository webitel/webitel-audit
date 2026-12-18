-- Warnings for the ratings changed by this run (first 50 ids)
WITH touched AS (
    SELECT DISTINCT rating_id AS id FROM rating_change WHERE rating_id IS NOT NULL
),
warning AS (
    SELECT x.id, 'call without call_root_id: call_id is used as the root call' AS rule
      FROM src_rating x JOIN touched t USING (id)
     WHERE x.interaction_type = 1 AND x.call_root_id IS NULL
    UNION ALL
    SELECT x.id, 'call_created_at is null: created_at is used as interaction_created_at'
      FROM src_rating x JOIN touched t USING (id)
     WHERE x.call_created_at IS NULL
    UNION ALL
    SELECT x.id, 'chat rating keeps the chat.conversation id; DT-40 rates im_thread.thread_dialog periods'
      FROM src_rating x JOIN touched t USING (id)
     WHERE x.interaction_type = 2
    UNION ALL
    SELECT DISTINCT y.rating_id, 'answers past the last criterion of the form are not copied'
      FROM src_answer y JOIN touched t ON t.id = y.rating_id
     WHERE NOT y.has_criterion
    UNION ALL
    SELECT x.id, 'answer count differs from the criterion count of the form'
      FROM src_rating x JOIN touched t USING (id)
     WHERE jsonb_array_length(x.answers)
           <> (SELECT count(*) FROM audit.scorecard_criterion c WHERE c.scorecard_id = x.form_id)
)
SELECT rule, count(*) AS ratings, array_to_string((array_agg(id ORDER BY id))[1:50], ', ') AS ids
  FROM warning
 GROUP BY rule
 ORDER BY rule;
