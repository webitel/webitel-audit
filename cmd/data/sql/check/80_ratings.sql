-- Rating differences (expected: only the skipped ratings and the ratings made through the new API)
WITH old_rating AS (
    SELECT r.id, r.domain_id, r.form_id AS scorecard_id,
           CASE WHEN r.call_id IS NOT NULL THEN 1 ELSE 2 END AS interaction_type,
           CASE WHEN r.call_id IS NULL THEN r.conversation_id
                WHEN r.call_id ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN r.call_id::uuid
                END AS interaction_id,
           CASE WHEN r.call_id ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                THEN coalesce(r.call_root_id, r.call_id::uuid) END AS interaction_parent_id,
           coalesce(r.call_created_at, r.created_at) AS interaction_created_at,
           r.rated_user_id, nullif(r.comment, '')::text AS comment, r.score_required::numeric, r.score_optional::numeric,
           coalesce(r.select_yes_count, 0)::int AS select_yes_count, coalesce(r.critical_count, 0)::int AS critical_count,
           r.created_at, r.created_by, r.updated_at, r.updated_by
      FROM call_center.cc_audit_rate r
     WHERE r.created_at >= current_setting('migrate_data.from')::timestamptz
       AND r.created_at < current_setting('migrate_data.to')::timestamptz
),
new_rating AS (
    SELECT a.id, a.domain_id, a.scorecard_id, a.interaction_type::int, a.interaction_id, a.interaction_parent_id,
           a.interaction_created_at, a.rated_user_id, a.comment, a.score_required::numeric, a.score_optional::numeric,
           a.select_yes_count, a.critical_count, a.created_at, a.created_by, a.updated_at, a.updated_by
      FROM audit.rating a
     WHERE a.id IN (SELECT id FROM old_rating)
        OR (a.created_at >= current_setting('migrate_data.from')::timestamptz
            AND a.created_at < current_setting('migrate_data.to')::timestamptz)
)
SELECT 'engine only' AS side, d.* FROM (TABLE old_rating EXCEPT TABLE new_rating) AS d
UNION ALL
SELECT 'audit only', d.* FROM (TABLE new_rating EXCEPT TABLE old_rating) AS d
ORDER BY 2, 1;
